package voice

import (
	"fmt"
	"regexp"
	"strings"
)

// Command describes one action: what Tesla calls it and what we tell the person.
type Command struct {
	Tesla  string         // Fleet API command name; empty for a status question
	Params map[string]any // fixed parameters
	Doing  string         // "Unlocking"
	Done   string         // "Unlocked"
	// Opens marks actions that let someone into the car or drive it. By default
	// these run only when Omi says the speaker is the owner.
	Opens bool
	// Repeats marks actions that are felt twice if sent twice, so we never retry
	// them after an unclear answer.
	Repeats  bool
	Min, Max int // allowed range of Value, when the action takes one
}

// Catalog is every action the app can take. Nothing outside it can be sent.
var Catalog = map[string]Command{
	"lock":              {Tesla: "door_lock", Doing: "Locking", Done: "Your car is locked"},
	"unlock":            {Tesla: "door_unlock", Doing: "Unlocking", Done: "Your car is unlocked", Opens: true},
	"trunk":             {Tesla: "actuate_trunk", Params: map[string]any{"which_trunk": "rear"}, Doing: "Moving the trunk", Done: "The trunk is moving", Opens: true, Repeats: true},
	"frunk":             {Tesla: "actuate_trunk", Params: map[string]any{"which_trunk": "front"}, Doing: "Opening the frunk", Done: "The frunk is open", Opens: true, Repeats: true},
	"climate_on":        {Tesla: "auto_conditioning_start", Doing: "Turning climate on", Done: "Climate is on"},
	"climate_off":       {Tesla: "auto_conditioning_stop", Doing: "Turning climate off", Done: "Climate is off"},
	"set_temp":          {Tesla: "set_temps", Doing: "Setting the temperature", Done: "Climate is set to %d degrees", Min: 60, Max: 82},
	"defrost":           {Tesla: "set_preconditioning_max", Params: map[string]any{"on": true, "manual_override": false}, Doing: "Starting defrost", Done: "Defrost is on"},
	"seat_heat_on":      {Tesla: "remote_seat_heater_request", Params: map[string]any{"seat_position": 0.0, "level": 3.0}, Doing: "Warming your seat", Done: "Your seat heater is on high"},
	"seat_heat_off":     {Tesla: "remote_seat_heater_request", Params: map[string]any{"seat_position": 0.0, "level": 0.0}, Doing: "Turning your seat heater off", Done: "Your seat heater is off"},
	"charge_start":      {Tesla: "charge_start", Doing: "Starting the charge", Done: "Charging has started"},
	"charge_stop":       {Tesla: "charge_stop", Doing: "Stopping the charge", Done: "Charging has stopped"},
	"charge_limit":      {Tesla: "set_charge_limit", Doing: "Setting the charge limit", Done: "Your charge limit is %d percent", Min: 50, Max: 100},
	"charge_port_open":  {Tesla: "charge_port_door_open", Doing: "Opening the charge port", Done: "The charge port is open"},
	"charge_port_close": {Tesla: "charge_port_door_close", Doing: "Closing the charge port", Done: "The charge port is closed"},
	"flash":             {Tesla: "flash_lights", Doing: "Flashing the lights", Done: "The lights flashed", Repeats: true},
	"honk":              {Tesla: "honk_horn", Doing: "Honking", Done: "The horn honked", Repeats: true},
	"windows_vent":      {Tesla: "window_control", Params: map[string]any{"command": "vent", "lat": 0.0, "lon": 0.0}, Doing: "Venting the windows", Done: "The windows are vented", Opens: true},
	"windows_close":     {Tesla: "window_control", Params: map[string]any{"command": "close", "lat": 0.0, "lon": 0.0}, Doing: "Closing the windows", Done: "The windows are closed"},
	"sentry_on":         {Tesla: "set_sentry_mode", Params: map[string]any{"on": true}, Doing: "Turning Sentry on", Done: "Sentry Mode is on"},
	"sentry_off":        {Tesla: "set_sentry_mode", Params: map[string]any{"on": false}, Doing: "Turning Sentry off", Done: "Sentry Mode is off"},
	"remote_start":      {Tesla: "remote_start_drive", Doing: "Starting the car", Done: "Your car is ready to drive for two minutes", Opens: true},
	"status":            {Doing: "Checking your car"},
}

// DoneText is the confirmation for a finished action.
func (a Action) DoneText() string {
	c := Catalog[a.Name]
	if strings.Contains(c.Done, "%d") {
		return fmt.Sprintf(c.Done, a.Value)
	}
	return c.Done
}

type rule struct {
	name string
	re   *regexp.Regexp
}

// det is the small word in front of a thing. People say "my car", "our car",
// "this car" and "the car" and mean the same.
const det = `(?:(?:the|my|our|your|this|that|a|all the|all) )`

const car = `(?: ` + det + `?(?:whole |entire |damn )?(?:car doors?|cars?|tesla|doors?|vehicle|truck|cybertruck|ride|model [3sxy]|it))?`

func r(name, pattern string) rule {
	for _, old := range []string{"(?:the |my |your )", "(?:the |my )", "(?:the )"} {
		pattern = strings.ReplaceAll(pattern, old, det)
	}
	return rule{name, regexp.MustCompile(`^(?:` + pattern + `)\b`)}
}

// The longest match wins, so order does not matter.
var rules = []rule{
	r("lock", `lock(?: up)?`+car+`(?: up)?`),
	r("unlock", `(?:unlock|un lock|on lock)`+car+`|open (?:up )?(?:the |my )?(?:car doors?|car|doors?)`),
	r("trunk", `(?:open|pop|close|shut) (?:the |my )?(?:rear )?(?:trunk|boot|hatch|liftgate)`),
	r("frunk", `(?:open|pop) (?:the |my )?(?:frunk|front trunk|front)`),
	r("climate_on", `(?:turn on|start) (?:the |my )?(?:ac|air|air conditioning|climate|climate control|heat|heater)|turn (?:the |my )?(?:ac|air|climate|heat|heater) on|(?:warm|heat|cool)(?: up| down)?`+car+`(?: up| down)?|precondition`+car),
	r("climate_off", `(?:turn off|stop) (?:the |my )?(?:ac|air|air conditioning|climate|climate control|heat|heater)|turn (?:the |my )?(?:ac|air|climate|heat|heater) off`),
	r("set_temp", `(?:set|turn|change|warm|heat|cool) (?:up |down )?(?:(?:the |my )?(?:temperature|temp|climate|ac|heat|car|it) )?(?:up |down )?(?:to|at) ([0-9]{2})(?: degrees)?`),
	r("defrost", `defrost`+car+`|(?:turn on|start) (?:the |my )?defrost(?:er)?|defrost (?:the |my )?wind(?:ow|shield)s?`),
	r("seat_heat_on", `(?:turn on|start) (?:the |my )?(?:seat heater|heated seat|seat heat)s?|(?:warm|heat)(?: up)? (?:the |my )?seats?`),
	r("seat_heat_off", `(?:turn off|stop) (?:the |my )?(?:seat heater|heated seat|seat heat)s?`),
	r("charge_start", `(?:start|begin|resume) charging`+car+`|charge(?: up)?(?: (?:the |my )?(?:car|tesla|it))`),
	r("charge_stop", `(?:stop|pause|end) charging`+car),
	r("charge_limit", `(?:set|change) (?:the |my )?charge limit (?:to|at) ([0-9]{2,3})(?: ?percent)?|(?:charge) (?:(?:the |my )?(?:car|tesla|it) )?to ([0-9]{2,3})(?: ?percent)?`),
	r("charge_port_open", `(?:open|pop|unlock) (?:the |my )?(?:charge|charging|charger) ?(?:port|door)`),
	r("charge_port_close", `(?:close|shut) (?:the |my )?(?:charge|charging|charger) ?(?:port|door)`),
	r("flash", `flash (?:the |my |your )?(?:head)?lights?|(?:find|where is|wheres|where) (?:the |my )?(?:car|tesla)`),
	r("honk", `honk(?: (?:the |my |your )?horn)?|beep(?: (?:the |my |your )?horn)?`),
	r("windows_vent", `(?:vent|crack|open) (?:the |my )?windows?`),
	r("windows_close", `(?:close|shut|roll up) (?:the |my )?windows?`),
	r("sentry_on", `(?:turn on|start|enable) (?:the )?sentry(?: mode)?|turn (?:the )?sentry(?: mode)? on|sentry(?: mode)? on`),
	r("sentry_off", `(?:turn off|stop|disable) (?:the )?sentry(?: mode)?|turn (?:the )?sentry(?: mode)? off|sentry(?: mode)? off`),
	r("remote_start", `(?:remote start|start)`+car),
	r("status", `(?:status|(?:whats|what is|hows|how is|check|check on) (?:the |my )?(?:battery|charge|range|car|tesla|status)(?: (?:level|status|doing|at))?|how much (?:battery|charge|range)(?: (?:do i have|is left|left|have i got))?(?: left)?|(?:is|are) (?:the |my )?(?:car|tesla|doors?|it) (?:locked|unlocked|charging))`),
}
