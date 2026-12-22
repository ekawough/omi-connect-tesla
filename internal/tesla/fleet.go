package tesla

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/teslamotors/vehicle-command/pkg/account"
	"github.com/teslamotors/vehicle-command/pkg/cache"
	"github.com/teslamotors/vehicle-command/pkg/connector/inet"
	"github.com/teslamotors/vehicle-command/pkg/protocol"
	"github.com/teslamotors/vehicle-command/pkg/protocol/protobuf/universalmessage"
	"github.com/teslamotors/vehicle-command/pkg/proxy"
)

const DefaultHost = "fleet-api.prd.na.vn.cloud.tesla.com"

// Fleet sends commands through Tesla's Fleet API, signed with the app's key.
//
// It calls Tesla's own Go library directly. The usual setup runs Tesla's
// separate proxy program; doing it in process removes a server and two network
// hops, and lets a door command open a session with only the door computer
// instead of also waiting for the touchscreen computer.
type Fleet struct {
	key      protocol.ECDHPrivateKey
	sessions *cache.SessionCache
	client   *http.Client
	legacy   sync.Map // VINs of older cars that take unsigned commands
}

func NewFleet(key protocol.ECDHPrivateKey) *Fleet {
	return &Fleet{key: key, sessions: cache.New(10000), client: &http.Client{Timeout: 15 * time.Second}}
}

// Commands handled by the door computer. Everything else goes to the touchscreen.
var security = map[string]bool{"door_lock": true, "door_unlock": true, "actuate_trunk": true, "remote_start_drive": true}

func (f *Fleet) Command(ctx context.Context, auth Auth, vin, name string, params map[string]any) error {
	if _, old := f.legacy.Load(vin); old {
		return f.unsigned(ctx, auth, vin, name, params)
	}
	acct, err := account.New(auth.Token, "omi-connect-tesla")
	if err != nil {
		return ErrToken
	}
	if auth.Host != "" {
		acct.Host = auth.Host
	}
	run, err := proxy.ExtractCommandAction(ctx, name, params)
	if err != nil {
		return fmt.Errorf("building %s: %w", name, err)
	}
	car, err := acct.GetVehicle(ctx, vin, f.key, f.sessions)
	if err != nil {
		return classify(err)
	}
	if err := car.Connect(ctx); err != nil {
		return classify(err)
	}
	defer car.Disconnect()

	domain := protocol.DomainInfotainment
	if security[name] {
		domain = protocol.DomainVCSEC
	}
	err = car.StartSession(ctx, []universalmessage.Domain{domain})
	if errors.Is(err, protocol.ErrProtocolNotSupported) {
		f.legacy.Store(vin, true)
		return f.unsigned(ctx, auth, vin, name, params)
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			// Only the handshake ran, so the command itself was never sent.
			return errors.New("the car did not answer in time")
		}
		return classify(err)
	}
	defer func() { _ = car.UpdateCachedSessions(f.sessions) }()
	return classify(run(car))
}

func classify(err error) error {
	var h *inet.HTTPError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, inet.ErrVehicleNotAwake):
		return ErrAsleep
	case errors.Is(err, protocol.ErrKeyNotPaired):
		return ErrNotPaired
	case errors.As(err, &h):
		return httpError(h.Code, h.Message)
	case protocol.IsNominalError(err):
		return refusal(err.Error())
	case errors.Is(err, context.DeadlineExceeded), protocol.MayHaveSucceeded(err):
		return fmt.Errorf("%w: %v", ErrUnclear, err)
	}
	return err
}

func httpError(code int, body string) error {
	low := strings.ToLower(body)
	switch {
	case strings.Contains(low, "mobile_access_disabled"):
		return ErrMobileOff
	case code == http.StatusUnauthorized:
		return ErrToken
	case code == http.StatusForbidden:
		return ErrScope
	case code == http.StatusRequestTimeout:
		return ErrAsleep
	case code == http.StatusTooManyRequests:
		return ErrRateLimited
	case code >= 500:
		return fmt.Errorf("%w: Tesla returned %d", ErrUnclear, code)
	}
	if len(body) > 200 {
		body = body[:200]
	}
	return fmt.Errorf("Tesla returned %d: %s", code, body)
}

// refusal drops Tesla's prefix, and treats "it already is" as success.
func refusal(reason string) error {
	if i := strings.LastIndex(reason, ": "); i >= 0 {
		reason = reason[i+2:]
	}
	switch strings.ReplaceAll(strings.ToLower(reason), " ", "_") {
	case "already_set", "is_charging", "requested", "not_charging", "already_closed", "already_open":
		return nil
	}
	return &Refused{Reason: strings.ReplaceAll(reason, "_", " ")}
}

func (f *Fleet) unsigned(ctx context.Context, auth Auth, vin, name string, params map[string]any) error {
	var out struct {
		Result bool   `json:"result"`
		Reason string `json:"reason"`
	}
	if params == nil {
		params = map[string]any{}
	}
	if err := f.call(ctx, auth, http.MethodPost, "/api/1/vehicles/"+vin+"/command/"+name, params, &out); err != nil {
		return err
	}
	if !out.Result {
		return refusal(out.Reason)
	}
	return nil
}

// call makes one plain Fleet API request and decodes its "response" field.
func (f *Fleet) call(ctx context.Context, auth Auth, method, path string, body, out any) error {
	host := auth.Host
	if host == "" {
		host = DefaultHost
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+host+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+auth.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "omi-connect-tesla")
	res, err := f.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnclear, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnclear, err)
	}
	if res.StatusCode != http.StatusOK {
		return httpError(res.StatusCode, string(b))
	}
	wrapped := struct {
		Response any `json:"response"`
	}{out}
	if err := json.Unmarshal(b, &wrapped); err != nil {
		return fmt.Errorf("reading Tesla's answer to %s: %w", path, err)
	}
	return nil
}

func (f *Fleet) Online(ctx context.Context, auth Auth, vin string) (bool, error) {
	var v struct {
		State string `json:"state"`
	}
	err := f.call(ctx, auth, http.MethodGet, "/api/1/vehicles/"+vin, nil, &v)
	return v.State == "online", err
}

func (f *Fleet) Wake(ctx context.Context, auth Auth, vin string) error {
	err := f.call(ctx, auth, http.MethodPost, "/api/1/vehicles/"+vin+"/wake_up", map[string]any{}, nil)
	if errors.Is(err, ErrAsleep) {
		return nil // Tesla can answer 408 while the car is still coming up
	}
	return err
}

// Vehicles lists the cars on an account.
func (f *Fleet) Vehicles(ctx context.Context, auth Auth) ([]Vehicle, error) {
	var list []struct {
		VIN  string `json:"vin"`
		Name string `json:"display_name"`
	}
	if err := f.call(ctx, auth, http.MethodGet, "/api/1/vehicles", nil, &list); err != nil {
		return nil, err
	}
	out := []Vehicle{}
	for _, v := range list {
		if len(v.VIN) == 17 {
			if v.Name == "" {
				v.Name = "My Tesla"
			}
			out = append(out, Vehicle{v.VIN, v.Name})
		}
	}
	return out, nil
}

// Region finds which regional server an account lives on.
func (f *Fleet) Region(ctx context.Context, token string) (string, error) {
	var r struct {
		URL string `json:"fleet_api_base_url"`
	}
	if err := f.call(ctx, Auth{Token: token}, http.MethodGet, "/api/1/users/region", nil, &r); err != nil {
		return "", err
	}
	u, err := url.Parse(r.URL)
	if err != nil || !inet.ValidTeslaDomainSuffix(u.Host) {
		return "", fmt.Errorf("unexpected region address %q", r.URL)
	}
	return u.Host, nil
}

type vehicleData struct {
	Charge struct {
		Timestamp int64   `json:"timestamp"`
		Level     int     `json:"battery_level"`
		Range     float64 `json:"battery_range"`
		State     string  `json:"charging_state"`
		Limit     int     `json:"charge_limit_soc"`
		Port      bool    `json:"charge_port_door_open"`
	} `json:"charge_state"`
	Climate struct {
		On     bool     `json:"is_climate_on"`
		Inside *float64 `json:"inside_temp"`
		Target float64  `json:"driver_temp_setting"`
	} `json:"climate_state"`
	Vehicle struct {
		Locked bool `json:"locked"`
		Sentry bool `json:"sentry_mode"`
		Front  int  `json:"ft"`
		Rear   int  `json:"rt"`
		FD     int  `json:"fd_window"`
		FP     int  `json:"fp_window"`
		RD     int  `json:"rd_window"`
		RP     int  `json:"rp_window"`
	} `json:"vehicle_state"`
}

func (f *Fleet) Status(ctx context.Context, auth Auth, vin string) (Status, error) {
	var d vehicleData
	online, err := f.Online(ctx, auth, vin)
	if err != nil {
		return Status{}, err
	}
	if online {
		q := url.QueryEscape("charge_state;climate_state;vehicle_state")
		err = f.call(ctx, auth, http.MethodGet, "/api/1/vehicles/"+vin+"/vehicle_data?endpoints="+q, nil, &d)
	}
	asleep := !online || errors.Is(err, ErrAsleep)
	if asleep {
		err = f.call(ctx, auth, http.MethodGet, "/api/1/vehicles/"+vin+"/vehicle_data_cached", nil, &d)
	}
	if err != nil {
		if asleep && strings.HasPrefix(err.Error(), "Tesla returned 4") {
			err = ErrNoData // 404: nothing saved. 412: this car does not save any.
		}
		return Status{Asleep: asleep}, err
	}
	s := Status{
		Asleep: asleep, AsOf: time.Now(),
		Battery: d.Charge.Level, RangeMiles: int(d.Charge.Range + 0.5), Charging: d.Charge.State,
		ChargeLimit: d.Charge.Limit, ChargePortOpen: d.Charge.Port,
		Locked: d.Vehicle.Locked, Sentry: d.Vehicle.Sentry,
		FrunkOpen: d.Vehicle.Front != 0, TrunkOpen: d.Vehicle.Rear != 0,
		WindowsOpen: d.Vehicle.FD+d.Vehicle.FP+d.Vehicle.RD+d.Vehicle.RP != 0,
		ClimateOn:   d.Climate.On, TargetF: toF(d.Climate.Target),
	}
	if d.Climate.Inside != nil {
		s.InsideF = toF(*d.Climate.Inside)
	}
	if asleep && d.Charge.Timestamp > 0 {
		s.AsOf = time.UnixMilli(d.Charge.Timestamp)
	}
	return s, nil
}

// Paired reports whether the car has approved the app's key. Older cars do not
// need a key and count as paired.
func (f *Fleet) Paired(ctx context.Context, auth Auth, vin string) (bool, error) {
	var s struct {
		Unpaired []string `json:"unpaired_vins"`
		Info     map[string]struct {
			Required *bool `json:"vehicle_command_protocol_required"`
		} `json:"vehicle_info"`
	}
	if err := f.call(ctx, auth, http.MethodPost, "/api/1/vehicles/fleet_status", map[string]any{"vins": []string{vin}}, &s); err != nil {
		return false, err
	}
	if v, ok := s.Info[vin]; ok && v.Required != nil && !*v.Required {
		return true, nil
	}
	for _, u := range s.Unpaired {
		if u == vin {
			return false, nil
		}
	}
	return true, nil
}
