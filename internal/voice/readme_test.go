package voice

import (
	"os"
	"strings"
	"testing"
)

// Every phrase the README promises has to work.
func TestReadmePhrases(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, _ := strings.Cut(string(b), "| Say | What happens |\n|---|---|\n")
	table, _, _ = strings.Cut(table, "\n\n")
	n := 0
	for _, row := range strings.Split(table, "\n") {
		for _, p := range strings.Split(strings.Split(row, "|")[1], ", ") {
			n++
			if h := Parse("Hey Tesla, " + strings.TrimSpace(p) + "."); len(h.Actions) != 1 {
				t.Errorf("%q gave %v", p, h.Actions)
			}
		}
	}
	if n < 20 {
		t.Errorf("only found %d phrases", n)
	}
}
