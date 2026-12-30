package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ekawough/omi-connect-tesla/internal/store"
	"github.com/ekawough/omi-connect-tesla/internal/tesla"
	"github.com/ekawough/omi-connect-tesla/internal/voice"
)

type fakeFleet struct {
	*tesla.Sim
	cars   []tesla.Vehicle
	paired bool
}

func (f *fakeFleet) Vehicles(context.Context, tesla.Auth) ([]tesla.Vehicle, error) {
	return f.cars, nil
}
func (f *fakeFleet) Region(context.Context, string) (string, error)           { return "fleet-api.test", nil }
func (f *fakeFleet) Paired(context.Context, tesla.Auth, string) (bool, error) { return f.paired, nil }

type rig struct {
	t     *testing.T
	app   *App
	db    *store.Memory
	sim   *tesla.Sim
	fleet *fakeFleet
	srv   *httptest.Server
	mu    sync.Mutex
	notes []string
	trade int // times a token was issued
	deny  bool
}

const owner = "owner-uid"

func newRig(t *testing.T) *rig {
	r := &rig{t: t, db: store.NewMemory(), sim: tesla.NewSim(0, 30*time.Millisecond)}
	r.fleet = &fakeFleet{Sim: r.sim, paired: true, cars: []tesla.Vehicle{{VIN: "5YJ30000000000001", Name: "Blue"}, {VIN: "5YJ30000000000002", Name: "Red"}}}
	omi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path != "/v2/integrations/app1/notification" || q.Header.Get("Authorization") != "Bearer appsecret" {
			w.WriteHeader(403)
			return
		}
		r.mu.Lock()
		r.notes = append(r.notes, q.URL.Query().Get("message"))
		r.mu.Unlock()
	}))
	t.Cleanup(omi.Close)
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.trade++
		if r.deny {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":"login_required"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "fresh", "refresh_token": "next", "expires_in": 28800})
	}))
	t.Cleanup(tokens.Close)
	oauth := &tesla.OAuth{ClientID: "id", ClientSecret: "s", RedirectURL: "http://x/callback", TokenURL: tokens.URL}
	r.app = New(Config{BaseURL: "http://x", Secret: "test secret", OmiKey: "k", OmiAppID: "app1", OmiAppSecret: "appsecret", OmiAPI: omi.URL}, r.db, r.fleet, r.sim, oauth)
	r.app.pollEvery, r.app.wakeAgain, r.app.giveUp, r.app.replyWithin = 5*time.Millisecond, 60*time.Millisecond, 200*time.Millisecond, 500*time.Millisecond
	r.srv = httptest.NewServer(r.app.Handler())
	t.Cleanup(func() { r.app.Wait(context.Background()); r.srv.Close() })
	return r
}

func (r *rig) connect() {
	_ = r.db.Save(context.Background(), store.Account{UID: owner, VIN: r.fleet.cars[0].VIN, CarName: "Blue", Vehicles: r.fleet.cars, OwnerVoice: true,
		Tokens: tesla.Tokens{Access: "a1", Refresh: "r1", Expires: time.Now().Add(time.Hour)}})
}

// omi posts transcript the way Omi's server does and returns the notification.
func (r *rig) omi(id, text string, isUser bool) string {
	r.t.Helper()
	return r.omiVoice(id, text, isUser, "")
}

func (r *rig) omiVoice(id, text string, isUser bool, voice string) string {
	r.t.Helper()
	b, _ := json.Marshal(map[string]any{"session_id": owner, "segments": []map[string]any{{"id": id, "text": text, "is_user": isUser, "speaker_identity_status": voice, "start": 1.5, "end": 3}}})
	res, err := http.Post(r.srv.URL+"/omi/webhook?key=k&uid="+owner, "application/json", strings.NewReader(string(b)))
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	var out struct{ Message string }
	_ = json.NewDecoder(res.Body).Decode(&out)
	if res.StatusCode != 200 {
		r.t.Fatalf("status %d", res.StatusCode)
	}
	return out.Message
}

func (r *rig) sent() []string {
	var out []string
	for _, c := range r.sim.Log() {
		if c != "online?" {
			out = append(out, c)
		}
	}
	return out
}

func (r *rig) want(what string, got, want any) {
	r.t.Helper()
	if !reflect.DeepEqual(got, want) {
		r.t.Errorf("%s: got %#v, want %#v", what, got, want)
	}
}

func TestAwakeCarGetsOnlyTheCommand(t *testing.T) {
	r := newRig(t)
	r.connect()
	r.want("reply", r.omi("s1", "Hey Tesla, unlock my car.", true), "Your car is unlocked.")
	r.want("calls", r.sent(), []string{"door_unlock"}) // no wake, no check first
	r.want("extra notifications", len(r.notes), 0)
}

func TestSleepingCarIsWokenOnceAndReportsBack(t *testing.T) {
	r := newRig(t)
	r.connect()
	r.sim.Sleep(r.fleet.cars[0].VIN)
	r.want("reply", r.omi("s1", "Hey Tesla lock the car", true), "Waking your car. Locking in a moment.")
	r.app.Wait(context.Background())
	r.want("calls", r.sent(), []string{"door_lock", "wake", "door_lock"})
	r.want("notifications", r.notes, []string{"Your car is locked."})
}

func TestCarThatNeverWakes(t *testing.T) {
	r := newRig(t)
	r.connect()
	r.sim.WakeTime = time.Hour
	r.sim.Sleep(r.fleet.cars[0].VIN)
	r.omi("s1", "Hey Tesla lock the car", true)
	r.app.Wait(context.Background())
	r.want("wakes stay under Tesla's limit of 3 a minute", r.sent(), []string{"door_lock", "wake", "wake"})
	if len(r.notes) != 1 || !strings.Contains(r.notes[0], "did not wake up") {
		t.Errorf("notifications: %q", r.notes)
	}
}

func TestRepeatedTranscriptRunsOnce(t *testing.T) {
	r := newRig(t)
	r.connect()
	r.omi("s1", "Hey Tesla honk", true)
	r.omi("s1", "Hey Tesla honk.", true)
	r.omi("s2", "Hey Tesla, honk", true)
	r.want("calls", r.sent(), []string{"honk_horn"})
}

func TestCommandAfterAPause(t *testing.T) {
	r := newRig(t)
	r.connect()
	r.want("first half", r.omi("s1", "Hey Tesla.", true), "")
	r.want("second half", r.omi("s2", "Pop the trunk.", true), "The trunk is moving.")
	r.want("later talk", r.omi("s3", "Open the frunk.", true), "")
	r.want("calls", r.sent(), []string{"actuate_trunk"})
}

func TestWhoseVoiceOpensTheCar(t *testing.T) {
	r := newRig(t)
	r.connect()
	try := func(id, line, voice string) string { return r.omiVoice(id, "Hey Tesla, "+line, false, voice) }
	has := func(what, got, want string) {
		t.Helper()
		if !strings.Contains(got, want) {
			t.Errorf("%s: %q", what, got)
		}
	}
	has("strict, not sure", try("a", "unlock the car", "unknown"), "choose quick unlock")
	has("strict, older Omi", try("b", "pop the trunk", ""), "choose quick unlock")
	has("strict, someone else", try("c", "pop the frunk", "no_match"), "someone else")
	r.want("nothing sent", len(r.sent()), 0)
	r.want("lock is fine for anyone", try("d", "lock the car", "no_match"), "Your car is locked.")

	_ = r.db.SetOwnerVoice(context.Background(), owner, false)
	r.app.forget(owner)
	has("quick, someone else", try("e", "close the windows", "not_user"), "")
	has("quick, someone else", try("f", "vent the windows", "not_user"), "someone else")
	has("quick, start", try("g", "start the car", "unknown"), "was not started")
	sent := len(r.sent())
	r.app.ear = newEar() // forget the earlier tries
	r.want("quick, not sure", try("h", "unlock the car", "unknown"), "Your car is unlocked.")
	r.want("one more call", len(r.sent()), sent+1)
}

func TestUnclearAnswers(t *testing.T) {
	r := newRig(t)
	r.connect()
	r.sim.Fail = func(string) error { return tesla.ErrUnclear }
	r.omi("s1", "Hey Tesla, lock the car", true)
	r.omi("s2", "Hey Tesla, honk", true)
	r.want("lock is retried, honk is not", r.sent(), []string{"door_lock", "door_lock", "honk_horn"})
}

func TestFailureStopsTheRest(t *testing.T) {
	r := newRig(t)
	r.connect()
	r.sim.Fail = func(string) error { return &tesla.Refused{Reason: "vehicle is in drive"} }
	r.want("reply", r.omi("s1", "Hey Tesla, honk and flash the lights", true), "The car said no: vehicle is in drive.")
	r.want("calls", r.sent(), []string{"honk_horn"})
}

func TestTokenRenewal(t *testing.T) {
	r := newRig(t)
	r.connect()
	n := 0
	r.sim.Fail = func(string) error {
		if n++; n == 1 {
			return tesla.ErrToken
		}
		return nil
	}
	r.want("reply", r.omi("s1", "Hey Tesla lock", true), "Your car is locked.")
	a, _ := r.db.Get(context.Background(), owner)
	r.want("saved", []string{a.Tokens.Access, a.Tokens.Refresh}, []string{"fresh", "next"})
	r.want("trades", r.trade, 1)
}

func TestManyCommandsShareOneRenewal(t *testing.T) {
	r := newRig(t)
	r.connect()
	_ = r.db.Save(context.Background(), store.Account{UID: owner, VIN: r.fleet.cars[0].VIN, Tokens: tesla.Tokens{Access: "old", Refresh: "r", Expires: time.Now()}})
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() { r.app.Run(context.Background(), owner, voice.Action{Name: "lock"}, "chat", nil) })
	}
	wg.Wait()
	r.want("trades", r.trade, 1)
}

func TestExpiredSignIn(t *testing.T) {
	r := newRig(t)
	r.connect()
	r.deny = true
	r.sim.Fail = func(string) error { return tesla.ErrToken }
	if got := r.omi("s1", "Hey Tesla lock", true); !strings.Contains(got, "expired") {
		t.Errorf("reply %q", got)
	}
	a, _ := r.db.Get(context.Background(), owner)
	r.want("marked", a.SignedOut, true)
}

func TestBackgroundRenewal(t *testing.T) {
	r := newRig(t)
	_ = r.db.Save(context.Background(), store.Account{UID: owner, Tokens: tesla.Tokens{Access: "old", Refresh: "r", Expires: time.Now().Add(10 * time.Minute)}})
	r.app.renewExpiring(context.Background())
	r.app.renewExpiring(context.Background())
	r.want("trades", r.trade, 1)
	r.want("the car was left alone", len(r.sim.Log()), 0)
}

func TestPersonIsToldOnceWhenTeslaSignsThemOut(t *testing.T) {
	r := newRig(t)
	_ = r.db.Save(context.Background(), store.Account{UID: owner, Tokens: tesla.Tokens{Access: "old", Refresh: "r", Expires: time.Now().Add(10 * time.Minute)}})
	r.deny = true
	r.app.renewExpiring(context.Background())
	r.app.renewExpiring(context.Background())
	if len(r.notes) != 1 || !strings.Contains(r.notes[0], "Sign in to Tesla") {
		t.Errorf("notifications: %q", r.notes)
	}
}

func TestTemperatureTurnsClimateOn(t *testing.T) {
	r := newRig(t)
	r.connect()
	r.want("reply", r.omi("s1", "Hey Tesla, set the temperature to 72", true), "Climate is set to 72 degrees.")
	r.want("calls", r.sent(), []string{"set_temps", "auto_conditioning_start"})
	st, _ := r.sim.Status(context.Background(), tesla.Auth{}, r.fleet.cars[0].VIN)
	r.want("target", st.TargetF, 72)
}

func TestRateLimit(t *testing.T) {
	r := newRig(t)
	r.connect()
	for range perMinute + 5 {
		r.app.Run(context.Background(), owner, voice.Action{Name: "lock"}, "chat", nil)
	}
	r.want("calls", len(r.sent()), perMinute)
}

func TestStrangersAreRefused(t *testing.T) {
	r := newRig(t)
	r.connect()
	body := `{"segments":[{"text":"Hey Tesla unlock","is_user":true}],"uid":"` + owner + `","action":"unlock"}`
	for _, p := range []string{"/omi/webhook?uid=" + owner, "/omi/webhook?uid=" + owner + "&key=wrong", "/omi/tools/control", "/omi/tools/status?key="} {
		res, err := http.Post(r.srv.URL+p, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.want(p, res.StatusCode, 401)
	}
	res, _ := http.Get(r.srv.URL + "/.well-known/omi-tools.json")
	r.want("manifest without the key", res.StatusCode, 401)
	res, _ = http.Post(r.srv.URL+"/api/run", "application/json", strings.NewReader(`{"name":"unlock"}`))
	r.want("dashboard without signing in", res.StatusCode, 401)
	r.want("calls", len(r.sim.Log()), 0)
}

func TestTranscriptShapes(t *testing.T) {
	for _, b := range []string{`[{"text":"a"}]`, `{"segments":[{"text":"a"}]}`, `{"transcript_segments":[{"text":"a"}]}`} {
		s, err := readSegments([]byte(b))
		if err != nil || len(s) != 1 {
			t.Errorf("%s: %v %v", b, s, err)
		}
	}
}

func TestChatTools(t *testing.T) {
	r := newRig(t)
	res, _ := http.Get(r.srv.URL + "/.well-known/omi-tools.json?key=k")
	var m struct {
		Tools []struct{ Name, Endpoint, Description string }
	}
	_ = json.NewDecoder(res.Body).Decode(&m)
	r.want("tools", len(m.Tools), 2)
	call := func(i int, body string) string {
		u, _ := url.Parse(m.Tools[i].Endpoint)
		res, err := http.Post(r.srv.URL+u.RequestURI(), "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.want("code", res.StatusCode, 200) // even for problems, or Omi turns the app off
		var o struct{ Result string }
		_ = json.NewDecoder(res.Body).Decode(&o)
		return o.Result
	}
	if got := call(0, `{"uid":"`+owner+`","action":"lock"}`); !strings.Contains(got, "No Tesla is connected") {
		t.Errorf("not connected: %q", got)
	}
	r.connect()
	r.want("lock", call(0, `{"uid":"`+owner+`","action":"lock"}`), "Your car is locked.")
	r.want("limit", call(0, `{"uid":"`+owner+`","action":"charge_limit","value":85}`), "Your charge limit is 85 percent.")
	r.want("bad limit", call(0, `{"uid":"`+owner+`","action":"charge_limit","value":5}`), "Give a number from 50 to 100.")
	r.want("unknown", call(0, `{"uid":"`+owner+`","action":"erase_user_data"}`), "This app cannot do that.")
	r.sim.Sleep(r.fleet.cars[0].VIN)
	if got := call(1, `{"uid":"`+owner+`"}`); !strings.Contains(got, "76 percent") || !strings.Contains(got, "asleep") {
		t.Errorf("status: %q", got)
	}
	for _, c := range r.sent() {
		if c == "wake" {
			t.Error("asking for status woke the car")
		}
	}
}

func browser(t *testing.T) *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func post(t *testing.T, c *http.Client, u, body string) (int, string) {
	t.Helper()
	res, err := c.Post(u, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func (r *rig) signIn(c *http.Client, uid string) {
	r.t.Helper()
	if code, b := post(r.t, c, r.srv.URL+"/api/code", `{"uid":"`+uid+`"}`); code != 200 {
		r.t.Fatal(code, b)
	}
	r.mu.Lock()
	digits := regexp.MustCompile(`\d{6}`).FindString(r.notes[len(r.notes)-1])
	r.mu.Unlock()
	if code, b := post(r.t, c, r.srv.URL+"/api/login", `{"uid":"`+uid+`","code":"`+digits+`"}`); code != 200 {
		r.t.Fatal(code, b)
	}
}

func TestSignInAndConnect(t *testing.T) {
	r := newRig(t)
	c := browser(t)
	r.signIn(c, owner)

	res, _ := c.Get(r.srv.URL + "/connect")
	r.want("no sign in before agreeing to the privacy policy", res.Header.Get("Location"), "/")
	if code, _ := post(t, c, r.srv.URL+"/api/begin", `{"privacy":true,"voice":"quick"}`); code != 400 {
		t.Error("quick unlock without accepting the risk", code)
	}
	if code, _ := post(t, c, r.srv.URL+"/api/begin", `{"privacy":true,"voice":"strict"}`); code != 200 {
		t.Error("begin", code)
	}
	res, _ = c.Get(r.srv.URL + "/connect")
	u, _ := url.Parse(res.Header.Get("Location"))
	r.want("sent to Tesla", u.Host, "auth.tesla.com")
	state := u.Query().Get("state")

	other := browser(t) // someone else's browser, holding a link we made
	res, _ = other.Get(r.srv.URL + "/callback?code=x&state=" + state)
	r.want("other browser", res.StatusCode, 400)
	if _, err := r.db.Get(context.Background(), owner); !errors.Is(err, store.ErrNone) {
		t.Fatal("connected from the wrong browser")
	}

	res, _ = c.Get(r.srv.URL + "/callback?code=x&state=" + state)
	r.want("back from Tesla", res.StatusCode, 303)
	a, err := r.db.Get(context.Background(), owner)
	if err != nil {
		t.Fatal(err)
	}
	r.want("car", a.CarName, "Blue")
	r.want("careful by default", a.OwnerVoice, true)
	if a.VoiceChosen.IsZero() {
		t.Error("the choice made before sign in was not saved")
	}
	r.want("privacy version on record", a.PrivacyVersion, PrivacyVersion)
	if a.PrivacyAgreed.IsZero() {
		t.Error("no time on the privacy record")
	}

	if code, _ := post(t, c, r.srv.URL+"/api/settings", `{"car":1}`); code != 200 {
		t.Error("changing car", code)
	}
	a, _ = r.db.Get(context.Background(), owner)
	r.want("other car", a.CarName, "Red")
	code, _ := post(t, c, r.srv.URL+"/api/settings", `{"car":7}`)
	r.want("car that is not theirs", code, 400)

	code, b := post(t, c, r.srv.URL+"/api/run", `{"name":"lock"}`)
	r.want("button", code, 200)
	if !strings.Contains(b, "Your car is locked") {
		t.Error(b)
	}
	_, b = post(t, c, r.srv.URL+"/api/disconnect", `{}`)
	if !strings.Contains(b, "revoke") {
		t.Error(b)
	}
	if _, err := r.db.Get(context.Background(), owner); !errors.Is(err, store.ErrNone) {
		t.Error("still connected")
	}
}

func TestOnlyTheOwnerGetsTheCarScreen(t *testing.T) {
	r := newRig(t)
	r.connect()
	ctx := context.Background()
	r.app.LoadOwner(ctx) // a server that already had one account
	page := func(c *http.Client) string {
		res, err := c.Get(r.srv.URL + "/")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return string(b)
	}
	c := browser(t)
	r.signIn(c, owner)
	if b := page(c); !strings.Contains(b, "connect.js") || strings.Contains(b, "app.js") {
		t.Error("the owner did not get the settings page")
	}

	g := browser(t)
	r.signIn(g, "guest")
	if !strings.Contains(page(g), "connect.js") {
		t.Error("a new person did not get the connect page")
	}
	if _, err := r.app.link(ctx, "guest", "code", true, ""); err != nil {
		t.Fatal(err)
	}
	if b := page(g); !strings.Contains(b, "connect.js") || strings.Contains(b, "app.js") {
		t.Error("a connected person got the car screen")
	}
	for _, p := range []string{"/api/run", "/api/say", "/api/sleep"} {
		if code, _ := post(t, g, r.srv.URL+p, `{"name":"unlock","text":"Hey Tesla, unlock the car"}`); code != 403 {
			t.Errorf("%s: %d", p, code)
		}
	}
	r.want("calls to the car", len(r.sent()), 0)
	if code, _ := post(t, g, r.srv.URL+"/api/settings", `{"owner_voice":false}`); code != 400 {
		t.Error("quick unlock was saved without the risk being accepted", code)
	}
	if code, _ := post(t, g, r.srv.URL+"/api/settings", `{"owner_voice":false,"risk":true}`); code != 200 {
		t.Error("settings", code)
	}
	if a, _ := r.db.Get(ctx, "guest"); a.OwnerVoice || a.VoiceChosen.IsZero() {
		t.Error("the choice was not recorded")
	}
	if a, err := r.app.link(ctx, "guest", "code", false, ""); err != nil || a.OwnerVoice || a.VoiceChosen.IsZero() {
		t.Error("signing in again lost the choice")
	}
	r.fleet.paired = false
	res, _ := g.Get(r.srv.URL + "/api/state?key=1")
	b, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(b), "tesla.com/_ak/") {
		t.Errorf("no link to approve the key: %s", b)
	}
	if code, _ := post(t, g, r.srv.URL+"/api/disconnect", `{}`); code != 200 {
		t.Error("disconnect", code)
	}
}

func TestNoOwnerIsGuessedAmongMany(t *testing.T) {
	r := newRig(t)
	r.connect()
	a, _ := r.db.Get(context.Background(), owner)
	a.UID = "second"
	_ = r.db.Save(context.Background(), a)
	r.app.LoadOwner(context.Background())
	if r.app.hasCarScreen(owner) || r.app.hasCarScreen("second") || r.app.hasCarScreen("") {
		t.Error("an owner was guessed")
	}
}

func TestCodesCannotBeGuessed(t *testing.T) {
	r := newRig(t)
	c := browser(t)
	post(t, c, r.srv.URL+"/api/code", `{"uid":"`+owner+`"}`)
	digits := regexp.MustCompile(`\d{6}`).FindString(r.notes[0])
	wrong := "000000"
	if digits == wrong {
		wrong = "111111"
	}
	for range codeTries {
		post(t, c, r.srv.URL+"/api/login", `{"uid":"`+owner+`","code":"`+wrong+`"}`)
	}
	code, _ := post(t, c, r.srv.URL+"/api/login", `{"uid":"`+owner+`","code":"`+digits+`"}`)
	r.want("right code after too many wrong ones", code, 401)
	for range 10 {
		post(t, c, r.srv.URL+"/api/code", `{"uid":"`+owner+`"}`)
	}
	r.want("codes sent in an hour", len(r.notes), codesPerHour)
}

func TestForgedCookies(t *testing.T) {
	r := newRig(t)
	r.connect()
	good := r.app.seal(sessionCookie, owner, time.Now().Add(time.Hour))
	for name, v := range map[string]string{
		"expired":       r.app.seal(sessionCookie, owner, time.Now().Add(-time.Second)),
		"other purpose": r.app.seal(stateCookie, owner, time.Now().Add(time.Hour)),
		"changed":       "x" + good,
		"unsigned":      good[:strings.LastIndex(good, ".")] + ".",
	} {
		q, _ := http.NewRequest("GET", r.srv.URL+"/api/state", nil)
		q.AddCookie(&http.Cookie{Name: sessionCookie, Value: v})
		res, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		r.want(name, res.StatusCode, 401)
	}
}

func TestOtherSitesCannotPressButtons(t *testing.T) {
	r := newRig(t)
	r.connect()
	q, _ := http.NewRequest("POST", r.srv.URL+"/api/run", strings.NewReader(`{"name":"unlock"}`))
	q.Header.Set("Origin", "https://evil.example")
	q.Header.Set("Sec-Fetch-Site", "cross-site")
	q.AddCookie(&http.Cookie{Name: sessionCookie, Value: r.app.seal(sessionCookie, owner, time.Now().Add(time.Hour))})
	res, _ := http.DefaultClient.Do(q)
	r.want("code", res.StatusCode, 403)
	r.want("calls", len(r.sent()), 0)
}

func TestDemo(t *testing.T) {
	r := newRig(t)
	r.connect()
	c := browser(t)
	if res, _ := c.Get(r.srv.URL + "/demo"); res.StatusCode != 303 {
		t.Fatal(res.StatusCode)
	}
	_, b := post(t, c, r.srv.URL+"/api/sleep", `{}`)
	_, b = post(t, c, r.srv.URL+"/api/say", `{"text":"Hey Tesla unlock the car and pop the trunk"}`)
	if !strings.Contains(b, "unlocked") || !strings.Contains(b, "trunk") {
		t.Error(b)
	}
	_, b = post(t, c, r.srv.URL+"/api/say", `{"text":"unlock the car"}`)
	if !strings.Contains(b, "Start with") {
		t.Error(b)
	}
	st, _ := r.sim.Status(context.Background(), tesla.Auth{}, r.fleet.cars[0].VIN)
	r.want("the real car was left alone", st.Locked, true)
	res, _ := http.Post(r.srv.URL+"/omi/webhook?key=k&uid=demo_x", "application/json", strings.NewReader("[]"))
	r.want("demo ids from Omi", res.StatusCode, 400)
}

func TestHistoryHoldsNoSpeech(t *testing.T) {
	r := newRig(t)
	r.connect()
	r.omi("s1", "My pin is 4321. Hey Tesla, lock the car. Then I told her everything", true)
	h, _ := r.db.Entries(context.Background(), owner, 10)
	b, _ := json.Marshal(h)
	if len(h) != 1 || strings.Contains(string(b), "4321") || strings.Contains(string(b), "told") {
		t.Errorf("history: %s", b)
	}
}
