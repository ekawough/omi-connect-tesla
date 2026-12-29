package voice

import (
	"reflect"
	"testing"
)

func names(as []Action) []string {
	out := []string{}
	for _, a := range as {
		out = append(out, a.Name)
	}
	return out
}

func TestCommands(t *testing.T) {
	for text, want := range map[string][]string{
		"Hey Tesla, unlock my car.":                              {"unlock"},
		"Tesla, unlock my car":                                   {"unlock"},
		"Hey Tesla, unlock our car":                              {"unlock"},
		"Hey Tesla, unlock the car.":                             {"unlock"},
		"Hey Tesla unlock this car for us":                       {"unlock"},
		"Hey Tesla, I need you to unlock the doors":              {"unlock"},
		"Hey Tesla, go ahead and unlock my Tesla quick":          {"unlock"},
		"Hey Tesla, lets unlock the truck":                       {"unlock"},
		"Hey Tesla, open the car doors":                          {"unlock"},
		"Hey Tesla, lock my car.":                                {"lock"},
		"Hey Tesla, could we lock our car now":                   {"lock"},
		"Hey Tesla, okay, lock up the car already":               {"lock"},
		"Hey Tesla unlock the whole car":                         {"unlock"},
		"Hey Tesla lock all the doors":                           {"lock"},
		"Hey Tesla I want to unlock my car doors":                {"unlock"},
		"Hey Tesla pop our frunk":                                {"frunk"},
		"Hey Tesla open up the car":                              {"unlock"},
		"Hey Tesla go unlock my damn car":                        {"unlock"},
		"Hey Tesla open our trunk":                               {"trunk"},
		"Hey Tesla warm up our car":                              {"climate_on"},
		"hey tesla lock":                                         {"lock"},
		"Hey, Tesla. Lock the car, please.":                      {"lock"},
		"Okay Tesla can you please lock it":                      {"lock"},
		"So anyway. Hey Tesla, pop the trunk!":                   {"trunk"},
		"Hey Tesla pop the frunk":                                {"frunk"},
		"Hey Tesla, turn on the A/C":                             {"climate_on"},
		"Hey Tesla, turn the heat off":                           {"climate_off"},
		"Hey Tesla warm up the car":                              {"climate_on"},
		"Hey Tesla heat up my seat":                              {"seat_heat_on"},
		"Hey Tesla start my car":                                 {"remote_start"},
		"Hey Tesla start charging":                               {"charge_start"},
		"Hey Tesla start the climate":                            {"climate_on"},
		"Hey Tesla unlock the charge port":                       {"charge_port_open"},
		"Hey Tesla, where's my car?":                             {"flash"},
		"Hey Tesla, what's my battery?":                          {"status"},
		"Hey Tesla, is my car locked?":                           {"status"},
		"Hey Tesla, how much battery is left":                    {"status"},
		"Hey Tesla, lock the car and turn on sentry mode":        {"lock", "sentry_on"},
		"Hey Tesla, set the temp to 70, then honk.":              {"set_temp", "honk"},
		"Hey Tesla lock the car and I'll see you at the meeting": {"lock"},
		"Hey Tesla unlock. Hey Tesla honk.":                      {"unlock", "honk"},
	} {
		if got := names(Parse(text).Actions); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %v, want %v", text, got, want)
		}
	}
}

// Each of these is ordinary talk. A match here would move a real car.
func TestTalkingAboutTheCarDoesNothing(t *testing.T) {
	for _, text := range []string{
		"I love my Tesla. Lock the door behind you.",
		"I had to unlock my car this morning",
		"Did you unlock the Tesla?",
		"The Tesla unlock button is broken",
		"Tesla unlocked a new feature this week",
		"Tesla stock is up two percent",
		"Hey Tesla, don't unlock the car",
		"Hey Tesla, never open the trunk",
		"Hey Tesla, dont ever unlock our car",
		"Tesla said they will unlock the car tomorrow",
		"Hey Tesla unlock the car wash",
		"Hey Tesla unlock the full potential of your team",
		"Tesla lock screen looks nice",
		"Tesla opens the charge port when it feels like it",
		"What time is it? Five o'clock",
		"Hey Tesla set the temperature to 7",
		"Hey Tesla set the temperature to 99",
		"Hey Tesla charge limit",
		"Hey Tesla set the charge limit to 20",
		"unlock my car",
		"",
	} {
		if got := Parse(text).Actions; len(got) != 0 {
			t.Errorf("%q: ran %v", text, got)
		}
	}
}

func TestValues(t *testing.T) {
	for text, want := range map[string]Action{
		"Hey Tesla set the temperature to 72 degrees": {"set_temp", 72},
		"Hey Tesla, cool the car down to 68°":         {"set_temp", 68},
		"Hey Tesla set my charge limit to 80%":        {"charge_limit", 80},
		"Hey Tesla charge to 90 percent":              {"charge_limit", 90},
	} {
		got := Parse(text).Actions
		if len(got) != 1 || got[0] != want {
			t.Errorf("%q: got %v, want %v", text, got, want)
		}
	}
}

func TestWakePhraseAlone(t *testing.T) {
	if h := Parse("Hey Tesla."); !h.Wake || !h.Open || len(h.Actions) != 0 {
		t.Errorf("got %+v", h)
	}
	if got := names(ParseCommand("Unlock the car.")); !reflect.DeepEqual(got, []string{"unlock"}) {
		t.Errorf("got %v", got)
	}
}

func TestCatalogIsComplete(t *testing.T) {
	for _, r := range rules {
		c, ok := Catalog[r.name]
		if !ok || c.Doing == "" || (c.Tesla != "" && c.Done == "") {
			t.Errorf("rule %q has no full catalog entry", r.name)
		}
	}
}
