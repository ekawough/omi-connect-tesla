package app

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestSetup(t *testing.T) {
	r := newRig(t)
	r.app.useOmiApp(omiApp{})
	post := func(path, body string) int {
		res, err := http.Post(r.srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	good := "sk_" + strings.Repeat("ab", 16)
	for _, c := range []struct {
		path, body string
		want       int
	}{
		{"/api/setup/open", `{"key":""}`, 403},
		{"/api/setup/open", `{"key":"wrong"}`, 403},
		{"/api/setup/open", `{"key":"k"}`, 200},
		{"/api/setup/save", `{"key":"wrong","id":"01ABCDEFGH","appKey":"` + good + `"}`, 403},
		{"/api/setup/save", `{"key":"k","id":"../x","appKey":"` + good + `"}`, 400},
		{"/api/setup/save", `{"key":"k","id":"01ABCDEFGH","appKey":"nope"}`, 400},
	} {
		if got := post(c.path, c.body); got != c.want {
			t.Errorf("%s %s: %d, want %d", c.path, c.body, got, c.want)
		}
	}
	if id, _ := r.app.omiApp(); id != "" {
		t.Fatal("a refused save was kept")
	}
	if got := post("/api/setup/save", `{"key":"k","id":"01ABCDEFGH","appKey":"`+good+`"}`); got != 200 {
		t.Fatalf("save: %d", got)
	}
	r.app.useOmiApp(omiApp{}) // as after a restart
	if err := r.app.LoadOmiApp(context.Background()); err != nil {
		t.Fatal(err)
	}
	if id, key := r.app.omiApp(); id != "01ABCDEFGH" || key != good {
		t.Fatalf("after a restart: %q", id)
	}
	// With no key on the server, an empty key must not open anything.
	r.app.cfg.OmiKey = ""
	if got := post("/api/setup/open", `{"key":""}`); got != 403 {
		t.Fatalf("no key set: %d", got)
	}
}
