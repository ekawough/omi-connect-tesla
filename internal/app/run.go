package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/ekawough/omi-connect-tesla/internal/store"
	"github.com/ekawough/omi-connect-tesla/internal/tesla"
	"github.com/ekawough/omi-connect-tesla/internal/voice"
)

// Result is what happened, in words the person can read or hear.
type Result struct {
	OK     bool          `json:"ok"`
	Text   string        `json:"text"`
	Woke   bool          `json:"woke"`
	Millis int           `json:"ms"`
	Status *tesla.Status `json:"status,omitempty"`
}

const perMinute = 20 // Tesla allows 30 commands a minute per car

// Run does one action and records it. waking is called once if the car has to be
// woken first; it may be nil.
func (a *App) Run(ctx context.Context, uid string, act voice.Action, source string, waking func()) Result {
	a.running.Add(1)
	defer a.running.Done()
	start := time.Now()
	// The command must finish and be recorded even if the caller hangs up.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.giveUp+15*time.Second)
	defer cancel()

	res, err := a.run(ctx, uid, act, waking)
	res.Millis = int(time.Since(start).Milliseconds())
	res.OK = err == nil
	if err != nil {
		res.Text = explain(err)
	}
	if !strings.HasSuffix(res.Text, ".") {
		res.Text += "."
	}
	slog.Info("command", "user", who(uid), "action", act.Name, "source", source, "ok", res.OK, "woke", res.Woke, "ms", res.Millis, "err", errText(err))
	if errors.Is(err, store.ErrNone) || (act.Name == "status" && source == "dashboard") {
		return res // nothing to attach it to, or just the page refreshing itself
	}
	e := store.Entry{Action: act.Name, Source: source, OK: res.OK, Detail: res.Text, Woke: res.Woke, Millis: res.Millis, At: start}
	if err := a.store(uid).AddEntry(ctx, uid, e); err != nil {
		slog.Error("saving history", "user", who(uid), "err", err)
	}
	return res
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

var (
	errTooMany  = errors.New("too many commands")
	errNoWake   = errors.New("the car did not wake up")
	errNotSetUp = errors.New("Tesla is not set up on this server")
)

func (a *App) run(ctx context.Context, uid string, act voice.Action, waking func()) (Result, error) {
	acct, err := a.account(ctx, uid)
	if err != nil {
		return Result{}, err
	}
	car := a.car(acct)
	if car == nil {
		return Result{}, errNotSetUp
	}
	if !a.allow(uid) {
		return Result{}, errTooMany
	}
	auth, err := a.auth(ctx, acct)
	if err != nil {
		return Result{}, err
	}
	if act.Name == "status" {
		st, err := car.Status(ctx, auth, acct.VIN)
		if errors.Is(err, tesla.ErrToken) {
			if auth, err = a.renew(ctx, uid, auth.Token); err == nil {
				st, err = car.Status(ctx, auth, acct.VIN)
			}
		}
		if err != nil {
			return Result{}, err
		}
		return Result{Text: describe(st), Status: &st}, nil
	}

	unlock, err := a.lock(ctx, acct.VIN)
	if err != nil {
		return Result{}, err
	}
	defer unlock()

	cmd := voice.Catalog[act.Name]
	params := cmd.Params
	switch act.Name {
	case "set_temp":
		c := tesla.ToC(act.Value)
		params = map[string]any{"driver_temp": c, "passenger_temp": c}
	case "charge_limit":
		params = map[string]any{"percent": float64(act.Value)}
	}
	j := job{a: a, car: car, auth: auth, uid: uid, vin: acct.VIN, repeats: cmd.Repeats, waking: waking}
	if act.Name == "seat_heat_on" {
		// The car refuses seat heating while the climate is off.
		if err = j.do(ctx, "auto_conditioning_start", nil); err != nil {
			return Result{Woke: j.woke}, err
		}
	}
	err = j.do(ctx, cmd.Tesla, params)
	if err == nil && act.Name == "set_temp" {
		// Setting a number does not turn the climate on, but people expect it to.
		err = j.do(ctx, "auto_conditioning_start", nil)
	}
	return Result{Text: act.DoneText(), Woke: j.woke}, err
}

// job sends commands to one car, waking it only if it turns out to be asleep.
type job struct {
	a        *App
	car      tesla.Car
	auth     tesla.Auth
	uid, vin string
	repeats  bool
	waking   func()
	woke     bool
}

// do sends first and asks questions later. An awake car answers right away, with
// no wake call, no state check, and no fixed pause in front of the command.
func (j *job) do(ctx context.Context, name string, params map[string]any) error {
	renewed, retried := false, false
	for {
		c, cancel := context.WithTimeout(ctx, 12*time.Second)
		err := j.car.Command(c, j.auth, j.vin, name, params)
		cancel()
		switch {
		case errors.Is(err, tesla.ErrAsleep):
			if j.woke {
				return errNoWake
			}
			if err := j.wake(ctx); err != nil {
				return err
			}
		case errors.Is(err, tesla.ErrToken) && !renewed:
			renewed = true
			if j.auth, err = j.a.renew(ctx, j.uid, j.auth.Token); err != nil {
				return err
			}
		case errors.Is(err, tesla.ErrUnclear) && !j.repeats && !retried:
			retried = true // locking twice is harmless, honking twice is not
		default:
			return err
		}
	}
}

func (j *job) wake(ctx context.Context) error {
	j.woke = true
	if j.waking != nil {
		j.waking()
	}
	ctx, cancel := context.WithTimeout(ctx, j.a.giveUp)
	defer cancel()
	if err := j.car.Wake(ctx, j.auth, j.vin); err != nil {
		return err
	}
	again := time.After(j.a.wakeAgain)
	tick := time.NewTicker(j.a.pollEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return errNoWake
		case <-again:
			_ = j.car.Wake(ctx, j.auth, j.vin)
		case <-tick.C:
			// One failed check is not a reason to stop. The timeout is.
			if on, err := j.car.Online(ctx, j.auth, j.vin); err == nil && on {
				return nil
			}
		}
	}
}

// lock keeps commands to one car in order.
func (a *App) lock(ctx context.Context, vin string) (func(), error) {
	a.mu.Lock()
	l := a.locks[vin]
	if l == nil {
		l = make(chan struct{}, 1)
		a.locks[vin] = l
	}
	a.mu.Unlock()
	select {
	case l <- struct{}{}:
		return func() { <-l }, nil
	case <-ctx.Done():
		return nil, errTooMany
	}
}

func (a *App) allow(uid string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.recent) > 10000 {
		a.recent = map[string][]time.Time{}
	}
	keep := a.recent[uid][:0]
	for _, t := range a.recent[uid] {
		if time.Since(t) < time.Minute {
			keep = append(keep, t)
		}
	}
	if len(keep) >= perMinute {
		a.recent[uid] = keep
		return false
	}
	a.recent[uid] = append(keep, time.Now())
	return true
}

func explain(err error) string {
	var no *tesla.Refused
	switch {
	case errors.As(err, &no):
		switch strings.ToLower(no.Reason) {
		case "disconnected":
			return "The car says it is not plugged in."
		case "complete":
			return "The car is already charged to its limit."
		}
		return "The car said no: " + no.Reason + "."
	case errors.Is(err, store.ErrNone):
		return "No Tesla is connected yet. Open this app in Omi to connect one."
	case errors.Is(err, tesla.ErrSignIn), errors.Is(err, tesla.ErrToken):
		return "Your Tesla sign in has expired. Open this app in Omi and connect again."
	case errors.Is(err, tesla.ErrNotPaired):
		return "Your car has not approved this app yet. Open this app in Omi and tap Approve in the Tesla app."
	case errors.Is(err, tesla.ErrMobileOff):
		return "Mobile access is off in the car. Turn it on under Controls, then Safety."
	case errors.Is(err, tesla.ErrScope):
		return "Tesla did not give this app permission for that. Connect again and allow every item."
	case errors.Is(err, tesla.ErrRateLimited), errors.Is(err, errTooMany):
		return "Too many commands in a row. Try again in a minute."
	case errors.Is(err, errNoWake), errors.Is(err, tesla.ErrAsleep):
		return "The car did not wake up. It may have no signal. Nothing was changed."
	case errors.Is(err, tesla.ErrUnclear):
		return "The car did not answer, so this may not have worked. Please check it."
	case errors.Is(err, tesla.ErrNoData):
		return "The car is asleep and Tesla has no saved reading for it."
	case errors.Is(err, errNotSetUp):
		return "This server is not set up for real cars yet."
	}
	return "Something went wrong, and nothing was sent to the car. Please try again."
}

func describe(s tesla.Status) string {
	parts := []string{fmt.Sprintf("Battery is at %d percent, about %d miles", s.Battery, s.RangeMiles)}
	if s.Charging == "Charging" {
		parts[0] += ", and charging"
	}
	if s.Locked {
		parts = append(parts, "The car is locked")
	} else {
		parts = append(parts, "The car is unlocked")
	}
	var open []string
	for _, x := range []struct {
		on   bool
		name string
	}{{s.TrunkOpen, "trunk"}, {s.FrunkOpen, "frunk"}, {s.WindowsOpen, "a window"}} {
		if x.on {
			open = append(open, x.name)
		}
	}
	if len(open) > 0 {
		parts = append(parts, "Open: "+strings.Join(open, ", "))
	}
	if s.Asleep {
		parts = append(parts, "It is asleep, so this is from "+ago(s.AsOf))
	}
	return strings.Join(parts, ". ") + "."
}

func ago(t time.Time) string {
	d := time.Since(t)
	n, unit := int(d.Minutes()), "minute"
	switch {
	case d < 2*time.Minute:
		return "a moment ago"
	case d >= 48*time.Hour:
		n, unit = int(d.Hours()/24), "day"
	case d >= 2*time.Hour:
		n, unit = int(d.Hours()), "hour"
	}
	return fmt.Sprintf("%d %ss ago", n, unit)
}
