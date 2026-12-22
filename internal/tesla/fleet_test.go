package tesla

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/teslamotors/vehicle-command/pkg/protocol"
	"github.com/teslamotors/vehicle-command/pkg/protocol/protobuf/carserver"
	"github.com/teslamotors/vehicle-command/pkg/protocol/protobuf/signatures"
	um "github.com/teslamotors/vehicle-command/pkg/protocol/protobuf/universalmessage"
	"github.com/teslamotors/vehicle-command/pkg/protocol/protobuf/vcsec"
)

const vin = "5YJ30123456789ABC"

// testCar stands where Tesla's servers and the car would be. Its checks are
// written from Tesla's published protocol, not borrowed from Tesla's library,
// so a command only counts if it was really signed for this car.
type testCar struct {
	t       *testing.T
	mu      sync.Mutex
	private *ecdh.PrivateKey
	paired  bool
	asleep  int // status code to answer with while asleep, 0 when awake
	legacy  bool
	epoch   []byte
	counter uint32
	born    time.Time
	refuse  string
	mute    bool // takes commands, never confirms them
	reply   func(path string) (int, string)
	log     []string
}

func newTestCar(t *testing.T) (*testCar, *Fleet) {
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	c := &testCar{t: t, private: k, paired: true}
	c.reboot()
	key, err := newTestKey()
	if err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	http.DefaultTransport = c
	t.Cleanup(func() { http.DefaultTransport = old })
	return c, NewFleet(key)
}

func newTestKey() (protocol.ECDHPrivateKey, error) {
	for {
		b := make([]byte, 32)
		_, _ = rand.Read(b)
		if k := protocol.UnmarshalECDHPrivateKey(b); k != nil {
			return k, nil
		}
	}
}

func (c *testCar) reboot() {
	c.epoch = make([]byte, 16)
	_, _ = rand.Read(c.epoch)
	c.counter, c.born = 0, time.Now().Add(-time.Minute)
}

func (c *testCar) clock() uint32 { return uint32(time.Since(c.born).Seconds()) }

func (c *testCar) mac(signer []byte, label string) func(...[]byte) []byte {
	pub, err := ecdh.P256().NewPublicKey(signer)
	if err != nil {
		c.t.Fatal(err)
	}
	shared, _ := c.private.ECDH(pub)
	k := sha1.Sum(shared)
	sub := hmac.New(sha256.New, k[:16])
	sub.Write([]byte(label))
	return func(parts ...[]byte) []byte {
		m := hmac.New(sha256.New, sub.Sum(nil))
		for _, p := range parts {
			m.Write(p)
		}
		return m.Sum(nil)
	}
}

func field(tag signatures.Tag, v []byte) []byte { return append([]byte{byte(tag), byte(len(v))}, v...) }
func u32(v uint32) []byte                       { return binary.BigEndian.AppendUint32(nil, v) }

func (c *testCar) sessionInfo(out *um.RoutableMessage, signer, challenge []byte) {
	info, _ := proto.Marshal(&signatures.SessionInfo{Counter: c.counter, PublicKey: c.private.PublicKey().Bytes(), Epoch: c.epoch, ClockTime: c.clock()})
	tag := c.mac(signer, "session info")(
		field(signatures.Tag_TAG_SIGNATURE_TYPE, []byte{byte(signatures.SignatureType_SIGNATURE_TYPE_HMAC)}),
		field(signatures.Tag_TAG_PERSONALIZATION, []byte(vin)), field(signatures.Tag_TAG_CHALLENGE, challenge), []byte{255}, info)
	out.Payload = &um.RoutableMessage_SessionInfo{SessionInfo: info}
	out.SubSigData = &um.RoutableMessage_SignatureData{SignatureData: &signatures.SignatureData{
		SigType: &signatures.SignatureData_SessionInfoTag{SessionInfoTag: &signatures.HMAC_Signature_Data{Tag: tag}}}}
}

func (c *testCar) fault(out *um.RoutableMessage, f um.MessageFault_E) {
	out.SignedMessageStatus = &um.MessageStatus{OperationStatus: um.OperationStatus_E_OPERATIONSTATUS_ERROR, SignedMessageFault: f}
}

func (c *testCar) signed(in *um.RoutableMessage) *um.RoutableMessage {
	domain := in.GetToDestination().GetDomain()
	out := &um.RoutableMessage{ToDestination: in.FromDestination, FromDestination: in.ToDestination, RequestUuid: in.Uuid}
	if req := in.GetSessionInfoRequest(); req != nil {
		c.log = append(c.log, "hello:"+domain.String()[7:])
		if !c.paired {
			c.fault(out, um.MessageFault_E_MESSAGEFAULT_ERROR_UNKNOWN_KEY_ID)
			return out
		}
		c.sessionInfo(out, req.PublicKey, in.Uuid)
		return out
	}
	sig := in.GetSignatureData()
	signer := sig.GetSignerIdentity().GetPublicKey()
	d := sig.GetHMAC_PersonalizedData()
	if d == nil {
		c.t.Error("a command arrived without a signature")
		return out
	}
	if !bytes.Equal(d.Epoch, c.epoch) {
		c.fault(out, um.MessageFault_E_MESSAGEFAULT_ERROR_INCORRECT_EPOCH)
		c.sessionInfo(out, signer, in.Uuid)
		return out
	}
	parts := [][]byte{
		field(signatures.Tag_TAG_SIGNATURE_TYPE, []byte{byte(signatures.SignatureType_SIGNATURE_TYPE_HMAC_PERSONALIZED)}),
		field(signatures.Tag_TAG_DOMAIN, []byte{byte(domain)}), field(signatures.Tag_TAG_PERSONALIZATION, []byte(vin)),
		field(signatures.Tag_TAG_EPOCH, c.epoch), field(signatures.Tag_TAG_EXPIRES_AT, u32(d.ExpiresAt)), field(signatures.Tag_TAG_COUNTER, u32(d.Counter)),
	}
	if in.Flags > 0 {
		parts = append(parts, field(signatures.Tag_TAG_FLAGS, u32(in.Flags)))
	}
	want := c.mac(signer, "authenticated command")(append(parts, []byte{255}, in.GetProtobufMessageAsBytes())...)
	if !hmac.Equal(want, d.Tag) || d.ExpiresAt < c.clock() || d.Counter <= c.counter {
		c.t.Errorf("rejected a command: tag ok %v, expires %d at %d, counter %d after %d", hmac.Equal(want, d.Tag), d.ExpiresAt, c.clock(), d.Counter, c.counter)
		c.fault(out, um.MessageFault_E_MESSAGEFAULT_ERROR_INVALID_SIGNATURE)
		return out
	}
	c.counter = d.Counter

	var answer []byte
	if domain == um.Domain_DOMAIN_VEHICLE_SECURITY {
		var m vcsec.UnsignedMessage
		if err := proto.Unmarshal(in.GetProtobufMessageAsBytes(), &m); err != nil {
			c.t.Error(err)
		}
		if m.GetClosureMoveRequest() != nil {
			c.log = append(c.log, strings.TrimSpace(m.GetClosureMoveRequest().String()))
		} else {
			c.log = append(c.log, m.GetRKEAction().String())
		}
	} else {
		var m carserver.Action
		if err := proto.Unmarshal(in.GetProtobufMessageAsBytes(), &m); err != nil {
			c.t.Error(err)
		}
		c.log = append(c.log, strings.ReplaceAll(m.GetVehicleAction().String(), "  ", " "))
		st := &carserver.ActionStatus{}
		if c.refuse != "" {
			st.Result = carserver.OperationStatus_E_OPERATIONSTATUS_ERROR
			st.ResultReason = &carserver.ResultReason{Reason: &carserver.ResultReason_PlainText{PlainText: c.refuse}}
		}
		answer, _ = proto.Marshal(&carserver.Response{ActionStatus: st})
	}
	out.Payload = &um.RoutableMessage_ProtobufMessageAsBytes{ProtobufMessageAsBytes: answer}
	return out
}

func (c *testCar) RoundTrip(r *http.Request) (*http.Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	res := func(code int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/1/vehicles/"+vin)
	if c.reply != nil {
		c.log = append(c.log, path)
		return res(c.reply(path))
	}
	if c.asleep != 0 {
		c.log = append(c.log, "asleep")
		return res(c.asleep, `{"response":null,"error":"vehicle unavailable: vehicle is offline or asleep"}`)
	}
	if path != "/signed_command" {
		b, _ := io.ReadAll(r.Body)
		c.log = append(c.log, path+" "+string(b))
		return res(200, `{"response":{"result":true,"reason":""}}`)
	}
	if c.legacy {
		return res(422, `{"error":"vehicle does not support signed commands"}`)
	}
	var body struct {
		M []byte `json:"routable_message"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	var in um.RoutableMessage
	if err := proto.Unmarshal(body.M, &in); err != nil {
		c.t.Error(err)
	}
	out := c.signed(&in)
	if c.mute && in.GetSessionInfoRequest() == nil {
		return res(500, `{"error":"internal"}`)
	}
	b, _ := proto.Marshal(out)
	return res(200, `{"response":"`+base64.StdEncoding.EncodeToString(b)+`"}`)
}

var auth = Auth{Token: "h." + base64.RawStdEncoding.EncodeToString([]byte(`{"aud":["https://fleet-api.prd.na.vn.cloud.tesla.com"],"ou_code":"NA"}`)) + ".s"}

func send(t *testing.T, f *Fleet, name string, params map[string]any) (error, time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	err := f.Command(ctx, auth, vin, name, params)
	return err, time.Since(start)
}

func TestSignedCommands(t *testing.T) {
	c, f := newTestCar(t)
	for _, x := range []struct {
		name   string
		params map[string]any
	}{{"door_unlock", nil}, {"door_lock", nil}, {"honk_horn", nil}, {"set_temps", map[string]any{"driver_temp": 22.0, "passenger_temp": 22.0}}} {
		if err, _ := send(t, f, x.name, x.params); err != nil {
			t.Errorf("%s: %v", x.name, err)
		}
	}
	t.Log(strings.Join(c.log, "\n"))
	// One hello per computer, and unlocking never waits for the touchscreen.
	want := []string{"hello:VEHICLE_SECURITY", "RKE_ACTION_UNLOCK", "RKE_ACTION_LOCK", "hello:INFOTAINMENT", "Horn", "hvacTemperature"}
	if len(c.log) != len(want) {
		t.Fatalf("got %q", c.log)
	}
	for i, w := range want {
		if !strings.Contains(strings.ToLower(c.log[i]), strings.ToLower(w)) {
			t.Errorf("step %d is %q, want %q", i, c.log[i], w)
		}
	}
}

func TestSleepingCarFailsFast(t *testing.T) {
	for _, code := range []int{408, 503} {
		for _, warm := range []bool{false, true} {
			c, f := newTestCar(t)
			if warm { // with a session already saved, no hello goes first
				_, _ = send(t, f, "door_lock", nil)
				_, _ = send(t, f, "honk_horn", nil)
			}
			c.asleep = code
			for _, name := range []string{"door_unlock", "honk_horn"} {
				err, took := send(t, f, name, nil)
				if !errors.Is(err, ErrAsleep) || took > time.Second {
					t.Errorf("%d warm=%v %s: %v after %v", code, warm, name, err, took)
				}
			}
		}
	}
}

func TestCarRestarted(t *testing.T) {
	c, f := newTestCar(t)
	_, _ = send(t, f, "door_lock", nil)
	c.reboot() // the saved session is now useless
	if err, took := send(t, f, "door_unlock", nil); err != nil || took > 2*time.Second {
		t.Errorf("%v after %v", err, took)
	}
}

func TestKeyNotOnCar(t *testing.T) {
	c, f := newTestCar(t)
	c.paired = false
	if err, _ := send(t, f, "door_unlock", nil); !errors.Is(err, ErrNotPaired) {
		t.Error(err)
	}
}

func TestCarSaysNo(t *testing.T) {
	c, f := newTestCar(t)
	c.refuse = "disconnected"
	err, _ := send(t, f, "charge_start", nil)
	var no *Refused
	if !errors.As(err, &no) || no.Reason != "disconnected" {
		t.Error(err)
	}
	c.refuse = "already_set"
	if err, _ := send(t, f, "set_charge_limit", map[string]any{"percent": 80.0}); err != nil {
		t.Errorf("already done counts as done: %v", err)
	}
}

func TestLostAnswerIsNotRepeated(t *testing.T) {
	c, f := newTestCar(t)
	c.mute = true
	err, _ := send(t, f, "honk_horn", nil)
	honks := 0
	for _, l := range c.log {
		if strings.Contains(l, "Horn") {
			honks++
		}
	}
	if !errors.Is(err, ErrUnclear) || honks != 1 {
		t.Errorf("%v, honked %d times", err, honks)
	}
}

func TestOlderCars(t *testing.T) {
	c, f := newTestCar(t)
	c.legacy = true
	for range 2 {
		if err, _ := send(t, f, "door_unlock", nil); err != nil {
			t.Error(err)
		}
	}
	if len(c.log) != 2 || c.log[0] != "/command/door_unlock {}" {
		t.Errorf("%q", c.log)
	}
}

func TestTeslaErrors(t *testing.T) {
	for _, x := range []struct {
		code int
		body string
		want error
	}{{401, "", ErrToken}, {403, "missing scopes", ErrScope}, {403, `{"error":"mobile_access_disabled"}`, ErrMobileOff}, {429, "", ErrRateLimited}} {
		c, f := newTestCar(t)
		c.reply = func(string) (int, string) { return x.code, x.body }
		if err, took := send(t, f, "door_lock", nil); !errors.Is(err, x.want) || took > time.Second {
			t.Errorf("%d: %v after %v, want %v", x.code, err, took, x.want)
		}
	}
}

func TestStatusNeverWakes(t *testing.T) {
	const data = `{"response":{"charge_state":{"timestamp":1766400000000,"battery_level":71,"battery_range":200.6,"charging_state":"Disconnected","charge_limit_soc":80},"climate_state":{"inside_temp":21.5,"driver_temp_setting":21},"vehicle_state":{"locked":true,"rt":1}}}`
	for _, state := range []string{"online", "asleep"} {
		c, f := newTestCar(t)
		c.reply = func(p string) (int, string) {
			switch p {
			case "":
				return 200, `{"response":{"state":"` + state + `"}}`
			case "/vehicle_data", "/vehicle_data_cached":
				return 200, data
			}
			t.Errorf("unexpected call to %s", p)
			return 500, ""
		}
		s, err := f.Status(context.Background(), auth, vin)
		if err != nil || s.Asleep != (state == "asleep") || s.Battery != 71 || s.RangeMiles != 201 || s.InsideF != 71 || !s.TrunkOpen || !s.Locked {
			t.Errorf("%s: %+v %v", state, s, err)
		}
		if s.Asleep && s.AsOf.UnixMilli() != 1766400000000 {
			t.Errorf("reading is dated %v", s.AsOf)
		}
	}
	c, f := newTestCar(t)
	c.reply = func(p string) (int, string) {
		if p == "" {
			return 200, `{"response":{"state":"asleep"}}`
		}
		return 412, `{}`
	}
	if _, err := f.Status(context.Background(), auth, vin); !errors.Is(err, ErrNoData) {
		t.Error(err)
	}
}
