package tesla

import (
	"context"
	"sync"
	"time"
)

// Sim is a pretend car for the demo page and the tests. It sleeps, takes time to
// wake, and refuses things for the same reasons a real car does.
type Sim struct {
	CommandTime time.Duration // how long an awake car takes to answer
	WakeTime    time.Duration // how long it takes to come online

	mu   sync.Mutex
	cars map[string]*simCar

	// Used by tests.
	Fail  func(name string) error // an error to return instead of running
	Calls []string                // everything the car was asked to do
}

type simCar struct {
	Status
	wakesAt time.Time
}

func NewSim(command, wake time.Duration) *Sim {
	return &Sim{CommandTime: command, WakeTime: wake, cars: map[string]*simCar{}}
}

// car must be called with the lock held.
func (s *Sim) car(vin string) *simCar {
	c := s.cars[vin]
	if c == nil {
		if len(s.cars) > 5000 { // demo visitors come and go
			s.cars = map[string]*simCar{}
		}
		c = &simCar{Status: Status{Battery: 76, RangeMiles: 228, Charging: "Disconnected", ChargeLimit: 80, Locked: true, InsideF: 58, TargetF: 70}}
		s.cars[vin] = c
	}
	if c.Asleep && !c.wakesAt.IsZero() && !time.Now().Before(c.wakesAt) {
		c.Asleep, c.wakesAt = false, time.Time{}
	}
	return c
}

// Sleep puts a car to sleep.
func (s *Sim) Sleep(vin string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.car(vin)
	c.Asleep, c.wakesAt, c.AsOf = true, time.Time{}, time.Now()
}

// Log returns a copy of the calls made so far.
func (s *Sim) Log() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.Calls...)
}

func (s *Sim) note(what string) {
	if len(s.Calls) < 1000 {
		s.Calls = append(s.Calls, what)
	}
}

func (s *Sim) Online(_ context.Context, _ Auth, vin string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("online?")
	return !s.car(vin).Asleep, nil
}

func (s *Sim) Wake(_ context.Context, _ Auth, vin string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("wake")
	if c := s.car(vin); c.Asleep && c.wakesAt.IsZero() {
		c.wakesAt = time.Now().Add(s.WakeTime)
	}
	return nil
}

func (s *Sim) Status(_ context.Context, _ Auth, vin string) (Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.car(vin).Status
	if !st.Asleep {
		st.AsOf = time.Now()
	}
	return st, nil
}

func (s *Sim) Command(ctx context.Context, _ Auth, vin, name string, p map[string]any) error {
	s.mu.Lock()
	c := s.car(vin)
	asleep := c.Asleep
	fail := s.Fail
	s.note(name)
	s.mu.Unlock()
	if asleep {
		return ErrAsleep
	}
	select {
	case <-time.After(s.CommandTime):
	case <-ctx.Done():
		return ErrUnclear
	}
	if fail != nil {
		if err := fail(name); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch name {
	case "door_lock":
		c.Locked = true
	case "door_unlock":
		c.Locked = false
	case "actuate_trunk":
		if p["which_trunk"] == "front" {
			c.FrunkOpen = true
		} else {
			c.TrunkOpen = !c.TrunkOpen
		}
	case "auto_conditioning_start", "set_preconditioning_max":
		c.ClimateOn = true
	case "auto_conditioning_stop":
		c.ClimateOn = false
	case "set_temps":
		c.TargetF = toF(p["driver_temp"].(float64))
	case "charge_start":
		if !c.ChargePortOpen {
			return &Refused{"disconnected"}
		}
		c.Charging = "Charging"
	case "charge_stop":
		if c.Charging == "Charging" {
			c.Charging = "Stopped"
		}
	case "set_charge_limit":
		c.ChargeLimit = int(p["percent"].(float64))
	case "charge_port_door_open":
		c.ChargePortOpen = true
	case "charge_port_door_close":
		c.ChargePortOpen, c.Charging = false, "Disconnected"
	case "window_control":
		c.WindowsOpen = p["command"] == "vent"
	case "set_sentry_mode":
		c.Sentry = p["on"] == true
	}
	return nil
}
