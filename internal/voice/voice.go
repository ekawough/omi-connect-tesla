// Package voice turns a line of transcript into car commands.
//
// It is a fixed grammar on purpose. It answers in microseconds, costs nothing,
// and cannot be talked into a command that is not on the list. Loose requests
// go through Omi chat, where Omi's own AI picks one of our tools.
package voice

import (
	"regexp"
	"strconv"
	"strings"
)

// Action is one thing to do. Name is a key in the catalog (see catalog.go).
type Action struct {
	Name  string `json:"name"`
	Value int    `json:"value,omitempty"` // temperature in F, or charge percent
}

// Key identifies an action together with its value, for duplicate checks.
func (a Action) Key() string { return a.Name + ":" + strconv.Itoa(a.Value) }

// Heard is what one line of transcript contained.
type Heard struct {
	Wake    bool     // the wake phrase was said
	Actions []Action // the commands that followed it, in order
	Open    bool     // the wake phrase ended the line, so a command may come next
}

var (
	// "Hey Tesla" anywhere, or "Tesla" at the start of a sentence. "My Tesla" and
	// "a Tesla" in the middle of a sentence never count.
	wakeRE  = regexp.MustCompile(`(?:^|[.!?]\s*|\b(?:hey|hay|hi|ok|okay|yo)[,.!]?\s+)(?:hey[,.!]?\s+|ok(?:ay)?[,.!]?\s+)?(?:tesla|tessla|tesler)\b[,.!?:;]*\s*`)
	spaceRE = regexp.MustCompile(`\s+`)
	junkRE  = regexp.MustCompile(`[^a-z0-9.,!? ]`)
	leadRE  = regexp.MustCompile(`^(?:please|kindly|can you|could you|would you|will you|can we|could we|go ahead and|go ahead|go and|go|i need you to|i want you to|id like you to|i would like you to|i need to|i want to|id like to|we need to|we want to|lets|let us|you can|quickly|quick|just|now|so|well|yeah|yes|okay|ok|hey|um|uh|and|then|also|to|my|[,\s])\s*`)
	// After a command, only these may follow. Anything else means the person was
	// talking about the car, not to it.
	endRE  = regexp.MustCompile(`^(?:\s*(?:please|now|for me|for us|right now|thanks|thank you|real quick|quickly|quick|already|okay|ok))*\s*(?:$|[.!?])`)
	joinRE = regexp.MustCompile(`^(?:\s*(?:please|now|for me|for us|right now|quickly|quick))*\s*(?:,\s*(?:and\s+|then\s+)?|(?:and\s+then|and|then)\s+)`)
)

const maxActions = 4

func normalize(s string) string {
	s = strings.ToLower(s)
	s = strings.NewReplacer("'", "", "’", "", "-", " ", "°", " degrees", "%", " percent", "a.c.", "ac", "a/c", "ac").Replace(s)
	s = junkRE.ReplaceAllString(s, " ")
	return strings.TrimSpace(spaceRE.ReplaceAllString(s, " "))
}

// Parse looks for the wake phrase and the commands right after it.
func Parse(text string) Heard {
	s := normalize(text)
	var h Heard
	for _, loc := range wakeRE.FindAllStringIndex(s, -1) {
		h.Wake = true
		rest := s[loc[1]:]
		if strings.Trim(rest, " .,!?") == "" {
			h.Open = true
			continue
		}
		h.Actions = append(h.Actions, parseCommands(rest)...)
		h.Open = false
	}
	if len(h.Actions) > maxActions {
		h.Actions = h.Actions[:maxActions]
	}
	return h
}

// ParseCommand reads commands with no wake phrase. It is used for the line that
// follows a bare "Hey Tesla", and for the text box on the dashboard.
func ParseCommand(text string) []Action {
	return parseCommands(normalize(text))
}

func parseCommands(s string) []Action {
	var out []Action
	for len(out) < maxActions {
		for {
			t := leadRE.ReplaceAllString(s, "")
			if t == s {
				break
			}
			s = t
		}
		a, n, ok := matchOne(s)
		if !ok {
			return out
		}
		s = s[n:]
		if endRE.MatchString(s) {
			return append(out, a)
		}
		j := joinRE.FindString(s)
		if j == "" {
			return out // trailing words we do not understand: ignore this command
		}
		// "lock the car and I'll see you later" still means lock.
		out = append(out, a)
		s = s[len(j):]
	}
	return out
}

func matchOne(s string) (Action, int, bool) {
	best, bestLen := Action{}, 0
	for _, r := range rules {
		m := r.re.FindStringSubmatchIndex(s)
		if m == nil || m[1] <= bestLen {
			continue
		}
		a := Action{Name: r.name}
		for i := 2; i+1 < len(m); i += 2 {
			if m[i] >= 0 {
				a.Value, _ = strconv.Atoi(s[m[i]:m[i+1]])
			}
		}
		if c := Catalog[a.Name]; c.Max > 0 && (a.Value < c.Min || a.Value > c.Max) {
			continue
		}
		best, bestLen = a, m[1]
	}
	return best, bestLen, bestLen > 0
}
