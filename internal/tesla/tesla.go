// Package tesla talks to cars. Fleet is the real thing; Sim is a stand-in that
// behaves the same way, used by the demo and the tests.
package tesla

import (
	"context"
	"errors"
	"time"
)

// Car is everything the app needs from a vehicle connection.
type Car interface {
	// Command runs one command. It returns ErrAsleep without waking the car.
	Command(ctx context.Context, auth Auth, vin, name string, params map[string]any) error
	// Online reports whether the car is reachable. It never wakes the car.
	Online(ctx context.Context, auth Auth, vin string) (bool, error)
	// Wake asks a sleeping car to come online. It returns before the car is up.
	Wake(ctx context.Context, auth Auth, vin string) error
	// Status reads live data if the car is awake and Tesla's last saved copy if
	// not. It never wakes the car.
	Status(ctx context.Context, auth Auth, vin string) (Status, error)
}

// Auth is a user's current access token and the regional server it belongs to.
type Auth struct {
	Token string
	Host  string // for example fleet-api.prd.na.vn.cloud.tesla.com
}

// Status is the part of the car's state we show and speak.
type Status struct {
	Asleep         bool      `json:"asleep"`
	AsOf           time.Time `json:"as_of"`
	Battery        int       `json:"battery"`
	RangeMiles     int       `json:"range_miles"`
	Charging       string    `json:"charging"`
	ChargeLimit    int       `json:"charge_limit"`
	ChargePortOpen bool      `json:"charge_port_open"`
	Locked         bool      `json:"locked"`
	ClimateOn      bool      `json:"climate_on"`
	InsideF        int       `json:"inside_f"`
	TargetF        int       `json:"target_f"`
	Sentry         bool      `json:"sentry"`
	TrunkOpen      bool      `json:"trunk_open"`
	FrunkOpen      bool      `json:"frunk_open"`
	WindowsOpen    bool      `json:"windows_open"`
}

// Vehicle is one car on a Tesla account.
type Vehicle struct {
	VIN  string `json:"vin"`
	Name string `json:"name"`
}

var (
	ErrAsleep      = errors.New("the car is asleep")
	ErrNotPaired   = errors.New("the app's key is not on the car")
	ErrToken       = errors.New("Tesla rejected the access token")
	ErrSignIn      = errors.New("the Tesla sign in has expired")
	ErrMobileOff   = errors.New("mobile access is turned off in the car")
	ErrScope       = errors.New("the app was not given permission for this")
	ErrRateLimited = errors.New("Tesla is limiting requests")
	ErrNoData      = errors.New("no saved data for this car")
	// ErrUnclear means the car may or may not have run the command.
	ErrUnclear = errors.New("no clear answer from the car")
)

// Refused means the car got the command and said no.
type Refused struct{ Reason string }

func (e *Refused) Error() string { return e.Reason }

func toF(c float64) int { return int(c*9/5 + 32 + 0.5) }

// ToC converts for commands. Tesla always takes Celsius.
func ToC(f int) float64 { return (float64(f) - 32) * 5 / 9 }
