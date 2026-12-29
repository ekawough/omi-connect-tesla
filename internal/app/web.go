package app

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ekawough/omi-connect-tesla/internal/store"
	"github.com/ekawough/omi-connect-tesla/internal/tesla"
	"github.com/ekawough/omi-connect-tesla/internal/voice"
)

//go:embed web
var files embed.FS

var pages = template.Must(template.ParseFS(files, "web/*.html"))

func (a *App) Handler() http.Handler {
	m := http.NewServeMux()

	// Called by Omi.
	m.HandleFunc("POST /omi/webhook", a.fromOmi(a.hearOmi))
	m.HandleFunc("GET /.well-known/omi-tools.json", a.fromOmi(a.manifest))
	m.HandleFunc("POST /omi/tools/control", a.fromOmi(a.chatTool(false)))
	m.HandleFunc("POST /omi/tools/status", a.fromOmi(a.chatTool(true)))
	m.HandleFunc("GET /setup-check", a.setupCheck)

	// Called by Tesla.
	m.HandleFunc("GET /.well-known/appspecific/com.tesla.3p.public-key.pem", a.publicKey)
	m.HandleFunc("GET /callback", a.teslaCallback)

	// Pages.
	m.HandleFunc("GET /{$}", a.home)
	m.HandleFunc("GET /demo", a.startDemo)
	m.HandleFunc("GET /privacy", func(w http.ResponseWriter, _ *http.Request) { a.page(w, http.StatusOK, "privacy.html", nil) })
	m.HandleFunc("GET /setup", a.setupPage)
	m.HandleFunc("GET /connect", a.signedIn(a.connect))
	static, _ := fs.Sub(files, "web/static")
	m.Handle("GET /static/", http.StripPrefix("/static/", cacheFor(time.Hour, http.FileServerFS(static))))

	// Called by our pages.
	m.HandleFunc("POST /api/setup/open", a.setupOpen)
	m.HandleFunc("POST /api/setup/save", a.setupSave)
	m.HandleFunc("POST /api/code", a.sendCode)
	m.HandleFunc("POST /api/login", a.login)
	m.HandleFunc("GET /api/state", a.signedIn(a.state))
	m.HandleFunc("GET /api/status", a.carScreen(a.status))
	m.HandleFunc("POST /api/run", a.carScreen(a.runButton))
	m.HandleFunc("POST /api/say", a.carScreen(a.say))
	m.HandleFunc("POST /api/settings", a.signedIn(a.settings))
	m.HandleFunc("POST /api/begin", a.signedIn(a.begin))
	m.HandleFunc("POST /api/demo-car", a.signedIn(a.useDemoCar))
	m.HandleFunc("POST /api/sleep", a.carScreen(a.sleep))
	m.HandleFunc("POST /api/disconnect", a.signedIn(a.disconnect))

	m.HandleFunc("GET /health", a.health)

	return secure(recovered(http.NewCrossOriginProtection().Handler(m)))
}

func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Strict-Transport-Security", "max-age=31536000")
		next.ServeHTTP(w, r)
	})
}

func recovered(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if e := recover(); e != nil {
				slog.Error("panic", "path", r.URL.Path, "err", e)
				reply(w, http.StatusInternalServerError, map[string]string{"error": "Something went wrong. Please try again."})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func cacheFor(d time.Duration, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		next.ServeHTTP(w, r)
	})
}

type ctxKey struct{}

func (a *App) signedIn(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		uid := a.cookie(r, sessionCookie)
		if uid == "" {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				fail(w, http.StatusUnauthorized, "Please open this page from the Omi app again.")
			} else {
				http.Redirect(w, r, "/", http.StatusSeeOther)
			}
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
		next(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, uid)))
	}
}

func user(r *http.Request) string { return r.Context().Value(ctxKey{}).(string) }

func fail(w http.ResponseWriter, code int, text string) {
	reply(w, code, map[string]string{"error": text})
}

func (a *App) page(w http.ResponseWriter, code int, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	if err := pages.ExecuteTemplate(w, name, data); err != nil {
		slog.Error("page", "name", name, "err", err)
	}
}

func (a *App) home(w http.ResponseWriter, r *http.Request) {
	uid, session := r.URL.Query().Get("uid"), a.cookie(r, sessionCookie)
	switch {
	case session != "" && (uid == "" || uid == session):
		// Everyone, the owner too, gets the connect and settings page. Only a
		// pretend car has a screen with buttons, because it has no Omi to talk to.
		name := "connect.html"
		if isDemo(session) {
			name = "dashboard.html"
		}
		a.page(w, http.StatusOK, name, map[string]any{"Demo": isDemo(session)})
	case uid != "" && !isDemo(uid):
		a.page(w, http.StatusOK, "login.html", map[string]string{"UID": uid})
	default:
		a.page(w, http.StatusOK, "welcome.html", nil)
	}
}

func (a *App) startDemo(w http.ResponseWriter, r *http.Request) {
	uid := a.cookie(r, sessionCookie)
	if !isDemo(uid) {
		uid = "demo_" + random()
	}
	if _, err := a.demo.Get(r.Context(), uid); err != nil {
		_ = a.demo.Save(r.Context(), demoAccount(uid))
	}
	a.setCookie(w, sessionCookie, uid, 24*time.Hour)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func demoAccount(uid string) store.Account {
	return store.Account{UID: uid, VIN: "DEMO" + uid, CarName: "Demo car", OwnerVoice: true, Demo: true}
}

func (a *App) sendCode(w http.ResponseWriter, r *http.Request) {
	var in struct{ UID string }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil || in.UID == "" || isDemo(in.UID) || len(in.UID) > 128 {
		fail(w, http.StatusBadRequest, "Please open this page from the Omi app again.")
		return
	}
	c := a.codes.issue(in.UID)
	if c == "" {
		fail(w, http.StatusTooManyRequests, "Too many codes. Please wait an hour and try again.")
		return
	}
	if err := a.sendNotification(in.UID, "Your Tesla Connect code is "+c+". Only type it on a page you opened yourself."); err != nil {
		slog.Error("sending code", "user", who(in.UID), "err", err)
		fail(w, http.StatusBadGateway, "Omi could not deliver the code. Check that Tesla Connect is turned on in your Omi apps, then try again.")
		return
	}
	reply(w, http.StatusOK, struct{}{})
}

func (a *App) login(w http.ResponseWriter, r *http.Request) {
	var in struct{ UID, Code string }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil || !a.codes.check(in.UID, strings.TrimSpace(in.Code)) {
		fail(w, http.StatusUnauthorized, "That code is wrong or too old. Check it, or send a new one.")
		return
	}
	a.setCookie(w, sessionCookie, in.UID, sessionFor)
	reply(w, http.StatusOK, struct{}{})
}

func (a *App) connect(w http.ResponseWriter, r *http.Request) {
	if isDemo(user(r)) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	// A first sign in needs the privacy box ticked, which /api/begin recorded.
	// Signing in again does not, and cannot change any choice.
	begin := a.cookie(r, beginCookie)
	a.setCookie(w, beginCookie, "", 0)
	if _, err := a.account(r.Context(), user(r)); err == nil {
		begin = ""
	} else if !strings.HasPrefix(begin, "agree") {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if a.oauth == nil || a.fleet == nil {
		a.problem(w, http.StatusServiceUnavailable, "Tesla sign in is not set up on this server yet. You can still use the demo car.")
		return
	}
	state := random()
	// What they ticked and chose rides along, and is saved when Tesla sends them back.
	a.setCookie(w, stateCookie, user(r)+"|"+state+"|"+begin, 15*time.Minute)
	http.Redirect(w, r, a.oauth.AuthorizeURL(state), http.StatusSeeOther)
}

// begin records what a new person ticked and chose, before they go to Tesla. It
// is a POST from our own page, so a link from somewhere else cannot do it.
func (a *App) begin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Privacy bool   `json:"privacy"`
		Voice   string `json:"voice"`
		Risk    bool   `json:"risk"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || !in.Privacy || (in.Voice != "quick" && in.Voice != "strict") {
		fail(w, http.StatusBadRequest, "Please agree to the privacy policy and choose how it unlocks.")
		return
	}
	if in.Voice == "quick" && !in.Risk {
		fail(w, http.StatusBadRequest, "Please tick the box to accept the risk of quick unlock.")
		return
	}
	a.setCookie(w, beginCookie, "agree|"+in.Voice, 15*time.Minute)
	reply(w, http.StatusOK, struct{}{})
}

func (a *App) problem(w http.ResponseWriter, code int, text string) {
	a.page(w, code, "problem.html", map[string]string{"Text": text})
}

func (a *App) teslaCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	uid, session := a.cookie(r, stateCookie), a.cookie(r, sessionCookie)
	want, state, _ := strings.Cut(uid, "|")
	state, extra, _ := strings.Cut(state, "|")
	agree, voice, _ := strings.Cut(extra, "|")
	a.setCookie(w, stateCookie, "", 0)
	if a.oauth == nil || a.fleet == nil || state == "" || q.Get("state") != state || want != session {
		a.problem(w, http.StatusBadRequest, "This Tesla sign in link is old or was opened in a different browser. Please start again.")
		return
	}
	if q.Get("error") != "" || q.Get("code") == "" {
		a.problem(w, http.StatusBadRequest, "Tesla did not finish the sign in, so nothing was connected.")
		return
	}
	acct, err := a.link(r.Context(), session, q.Get("code"), agree == "agree", voice)
	if err != nil {
		slog.Error("connecting", "user", who(session), "err", err)
		text := "Tesla did not finish the sign in. Please try again."
		if errors.Is(err, errNoCars) {
			text = "That Tesla account has no car on it. Sign in with the account you use in the Tesla app."
		} else if errors.Is(err, tesla.ErrScope) {
			text = "Tesla did not share your car with this app. Try again and allow every item on the list."
		}
		a.problem(w, http.StatusBadGateway, text)
		return
	}
	slog.Info("connected", "user", who(session), "cars", len(acct.Vehicles))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

var errNoCars = errors.New("no cars on the account")

// PrivacyVersion is the date of the privacy policy people agree to. Change it
// with the policy, and everyone is asked again.
const PrivacyVersion = "2026-12-28"

// link saves a Tesla sign in. agreed says they ticked the privacy box just now,
// and voice is "quick" or "strict" if they chose how it unlocks on the way in.
func (a *App) link(ctx context.Context, uid, code string, agreed bool, voice string) (store.Account, error) {
	acct := store.Account{UID: uid, OwnerVoice: true}
	if old, err := a.db.Get(ctx, uid); err == nil {
		acct.OwnerVoice, acct.VoiceChosen, acct.VIN = old.OwnerVoice, old.VoiceChosen, old.VIN
		acct.PrivacyAgreed, acct.PrivacyVersion, acct.RiskAgreed = old.PrivacyAgreed, old.PrivacyVersion, old.RiskAgreed
		voice = "" // an existing account changes this only in its settings
	}

	var err error
	if acct.Tokens, err = a.oauth.Exchange(ctx, code); err != nil {
		return acct, err
	}
	if acct.Host, err = a.fleet.Region(ctx, acct.Tokens.Access); err != nil {
		slog.Warn("finding region, using North America", "err", err)
		acct.Host = tesla.DefaultHost
	}
	if acct.Vehicles, err = a.fleet.Vehicles(ctx, tesla.Auth{Token: acct.Tokens.Access, Host: acct.Host}); err != nil {
		return acct, err
	}
	if len(acct.Vehicles) == 0 {
		return acct, errNoCars
	}
	pick := acct.Vehicles[0]
	for _, v := range acct.Vehicles {
		if v.VIN == acct.VIN {
			pick = v
		}
	}
	acct.VIN, acct.CarName = pick.VIN, pick.Name
	if err := a.db.Save(ctx, acct); err != nil {
		return acct, err
	}
	if agreed {
		if err := a.db.SetPrivacy(ctx, uid, PrivacyVersion); err != nil {
			return acct, err
		}
		acct.PrivacyAgreed, acct.PrivacyVersion = time.Now(), PrivacyVersion
	}
	if voice == "quick" || voice == "strict" {
		if err := a.db.SetOwnerVoice(ctx, uid, voice == "strict"); err != nil {
			return acct, err
		}
		acct.OwnerVoice, acct.VoiceChosen = voice == "strict", time.Now()
	}
	a.remember(acct)
	a.claimOwner(ctx, uid)
	return acct, nil
}

// state is what the dashboard needs to draw. It never talks to the car. The page
// polls it, so the check of the key with Tesla only runs when asked for.
func (a *App) state(w http.ResponseWriter, r *http.Request) {
	uid := user(r)
	type car struct {
		Name   string `json:"name"`
		ID     int    `json:"id"`
		Chosen bool   `json:"chosen"`
	}
	out := struct {
		Connected  bool          `json:"connected"`
		SignedOut  bool          `json:"signed_out"`
		Demo       bool          `json:"demo"`
		CarName    string        `json:"car_name"`
		Cars       []car         `json:"cars"`
		OwnerVoice bool          `json:"owner_voice"`
		Chosen     bool          `json:"voice_chosen"`
		Privacy    bool          `json:"privacy_agreed"`
		PairURL    string        `json:"pair_url,omitempty"`
		KeyUnknown bool          `json:"key_unknown,omitempty"` // Tesla did not say if the car approved us
		History    []store.Entry `json:"history"`
	}{Cars: []car{}, History: []store.Entry{}}
	acct, err := a.account(r.Context(), uid)
	if errors.Is(err, store.ErrNone) && isDemo(uid) {
		acct, err = demoAccount(uid), nil // the server restarted; start the demo over
		_ = a.demo.Save(r.Context(), acct)
	}
	if errors.Is(err, store.ErrNone) {
		reply(w, http.StatusOK, out)
		return
	}
	if err != nil {
		slog.Error("loading account", "user", who(uid), "err", err)
		fail(w, http.StatusServiceUnavailable, "We could not load your account. Please try again.")
		return
	}
	out.Connected, out.SignedOut, out.Demo, out.CarName, out.OwnerVoice, out.Chosen = true, acct.SignedOut, acct.Demo, acct.CarName, acct.OwnerVoice, !acct.VoiceChosen.IsZero() && (acct.OwnerVoice || acct.Demo || !acct.RiskAgreed.IsZero())
	out.Privacy = acct.Demo || acct.PrivacyVersion == PrivacyVersion
	for i, v := range acct.Vehicles {
		out.Cars = append(out.Cars, car{v.Name, i, v.VIN == acct.VIN})
	}
	if h, err := a.store(uid).Entries(r.Context(), uid, 10); err == nil {
		out.History = h
	}
	if r.URL.Query().Get("key") != "" && !acct.Demo && !acct.SignedOut && a.fleet != nil {
		paired := false
		auth, err := a.auth(r.Context(), acct)
		if err == nil {
			paired, err = a.fleet.Paired(r.Context(), auth, acct.VIN)
		}
		out.KeyUnknown = err != nil
		if err == nil && !paired {
			out.PairURL = "https://tesla.com/_ak/" + a.domain()
		}
	}
	reply(w, http.StatusOK, out)
}

func (a *App) status(w http.ResponseWriter, r *http.Request) {
	reply(w, http.StatusOK, a.Run(r.Context(), user(r), voice.Action{Name: "status"}, "dashboard", nil))
}

func (a *App) runButton(w http.ResponseWriter, r *http.Request) {
	var act voice.Action
	if json.NewDecoder(r.Body).Decode(&act) != nil || checkAction(act) != "" {
		fail(w, http.StatusBadRequest, "That is not something this app can do.")
		return
	}
	reply(w, http.StatusOK, a.Run(r.Context(), user(r), act, "dashboard", nil))
}

// say runs a typed or spoken line through the same path as a line from Omi.
func (a *App) say(w http.ResponseWriter, r *http.Request) {
	var in struct{ Text string }
	if json.NewDecoder(r.Body).Decode(&in) != nil || len(in.Text) > 500 {
		fail(w, http.StatusBadRequest, "Please type a shorter command.")
		return
	}
	orders := a.ear.hear(user(r), []segment{{ID: random(), Text: in.Text, IsUser: true}}, time.Now())
	if len(orders) == 0 {
		h := voice.Parse(in.Text)
		text := "Nothing in that is a command, so the car did nothing."
		if h.Open {
			text = "Listening. Now say the command."
		} else if !h.Wake {
			text = "Start with \"Hey Tesla\". Without it, the car does nothing."
		}
		reply(w, http.StatusOK, map[string]any{"heard": false, "text": text})
		return
	}
	// The page can wait, so unlike Omi it gets the final answer.
	text, later := a.obey(r.Context(), user(r), orders, "voice")
	if later != nil {
		text = <-later
	}
	reply(w, http.StatusOK, map[string]any{"heard": true, "text": text})
}

func (a *App) settings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		OwnerVoice *bool `json:"owner_voice"`
		Privacy    bool  `json:"privacy"`
		Risk       bool  `json:"risk"`
		Car        *int  `json:"car"`
	}
	uid := user(r)
	acct, err := a.account(r.Context(), uid)
	if json.NewDecoder(r.Body).Decode(&in) != nil || err != nil {
		fail(w, http.StatusBadRequest, "That setting could not be saved.")
		return
	}
	if in.Privacy {
		err = a.store(uid).SetPrivacy(r.Context(), uid, PrivacyVersion)
	}
	if err == nil && in.OwnerVoice != nil && !*in.OwnerVoice && !in.Risk && !acct.Demo {
		fail(w, http.StatusBadRequest, "Please tick the box to accept the risk of quick unlock.")
		return
	}
	if err == nil && in.OwnerVoice != nil {
		err = a.store(uid).SetOwnerVoice(r.Context(), uid, *in.OwnerVoice)
	}
	if err == nil && in.Car != nil {
		if *in.Car < 0 || *in.Car >= len(acct.Vehicles) {
			fail(w, http.StatusBadRequest, "That car is not on your account.")
			return
		}
		v := acct.Vehicles[*in.Car]
		err = a.store(uid).SetCar(r.Context(), uid, v.VIN, v.Name)
	}
	a.forget(uid)
	if err != nil {
		slog.Error("saving settings", "user", who(uid), "err", err)
		fail(w, http.StatusServiceUnavailable, "That setting could not be saved. Please try again.")
		return
	}
	reply(w, http.StatusOK, struct{}{})
}

// useDemoCar lets an Omi user try voice commands before connecting a real car.
func (a *App) useDemoCar(w http.ResponseWriter, r *http.Request) {
	uid := user(r)
	if _, err := a.store(uid).Get(r.Context(), uid); !errors.Is(err, store.ErrNone) {
		fail(w, http.StatusConflict, "A car is already connected.")
		return
	}
	acct := demoAccount(uid)
	if err := a.store(uid).Save(r.Context(), acct); err != nil {
		fail(w, http.StatusServiceUnavailable, "The demo car could not be started. Please try again.")
		return
	}
	a.remember(acct)
	reply(w, http.StatusOK, struct{}{})
}

func (a *App) sleep(w http.ResponseWriter, r *http.Request) {
	acct, err := a.account(r.Context(), user(r))
	if err != nil || !acct.Demo {
		fail(w, http.StatusBadRequest, "Only the demo car can be put to sleep.")
		return
	}
	a.sim.Sleep(acct.VIN)
	reply(w, http.StatusOK, struct{}{})
}

func (a *App) disconnect(w http.ResponseWriter, r *http.Request) {
	uid := user(r)
	acct, _ := a.account(r.Context(), uid)
	if err := a.store(uid).Delete(r.Context(), uid); err != nil {
		slog.Error("disconnecting", "user", who(uid), "err", err)
		fail(w, http.StatusServiceUnavailable, "We could not disconnect. Please try again.")
		return
	}
	a.forget(uid)
	out := map[string]string{}
	if isDemo(uid) {
		a.setCookie(w, sessionCookie, "", 0)
	} else if !acct.Demo && a.oauth != nil {
		out["revoke_url"] = tesla.RevokeURL + "?" + url.Values{"revoke_client_id": {a.oauth.ClientID}, "back_url": {a.cfg.BaseURL}}.Encode()
	}
	reply(w, http.StatusOK, out)
}

func (a *App) publicKey(w http.ResponseWriter, _ *http.Request) {
	if a.cfg.PublicKeyPEM == "" {
		fail(w, http.StatusNotFound, "no key is set up")
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	_, _ = w.Write([]byte(a.cfg.PublicKeyPEM))
}

func (a *App) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	id, _ := a.omiApp()
	out := map[string]any{"ok": true, "tesla": a.fleet != nil, "omi": id != ""}
	code := http.StatusOK
	if err := a.db.Ping(ctx); err != nil {
		out["ok"], code = false, http.StatusServiceUnavailable
	}
	reply(w, code, out)
}
