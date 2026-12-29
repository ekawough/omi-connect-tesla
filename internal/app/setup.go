package app

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"rsc.io/qr"

	"github.com/ekawough/omi-connect-tesla/internal/store"
)

// The setup page is for the owner of the server. It shows what to paste into
// Omi's "Create an App" form, and takes the app id and key that Omi gives back.
// The setup key is OMI_WEBHOOK_KEY, which only the owner can see.

const omiAppSecret = "omi-app"

type omiApp struct{ ID, Key string }

var (
	omiID  = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
	omiKey = regexp.MustCompile(`^sk_[0-9a-f]{32}$`)
)

// LoadOmiApp reads the Omi app saved from the setup page. OMI_APP_ID and
// OMI_APP_SECRET win when they are set.
func (a *App) LoadOmiApp(ctx context.Context) error {
	if id, _ := a.omiApp(); id != "" {
		return nil
	}
	s, err := a.db.Secret(ctx, omiAppSecret, func() (string, error) { return "", store.ErrNone })
	if errors.Is(err, store.ErrNone) {
		return nil
	}
	if err != nil {
		return err
	}
	var v omiApp
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return err
	}
	a.useOmiApp(v)
	return nil
}

// omiApp returns the id and key, or two empty strings while either is missing.
func (a *App) omiApp() (id, key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg.OmiAppID == "" || a.cfg.OmiAppSecret == "" {
		return "", ""
	}
	return a.cfg.OmiAppID, a.cfg.OmiAppSecret
}

func (a *App) useOmiApp(v omiApp) {
	a.mu.Lock()
	a.cfg.OmiAppID, a.cfg.OmiAppSecret = v.ID, v.Key
	a.mu.Unlock()
}

func (a *App) rightKey(s string) bool {
	return a.cfg.OmiKey != "" && subtle.ConstantTimeCompare([]byte(s), []byte(a.cfg.OmiKey)) == 1
}

func (a *App) setupPage(w http.ResponseWriter, _ *http.Request) {
	a.page(w, http.StatusOK, "setup.html", nil)
}

func (a *App) setupOpen(w http.ResponseWriter, r *http.Request) {
	var in struct{ Key string }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in) != nil || !a.rightKey(strings.TrimSpace(in.Key)) {
		fail(w, http.StatusForbidden, "That is not the setup key.")
		return
	}
	q := "?key=" + url.QueryEscape(a.cfg.OmiKey)
	// After the #, so the key never reaches a server log.
	code, err := qr.Encode(a.cfg.BaseURL+"/setup#"+a.cfg.OmiKey, qr.M)
	if err != nil {
		fail(w, http.StatusInternalServerError, "Something went wrong. Please try again.")
		return
	}
	id, _ := a.omiApp()
	w.Header().Set("Cache-Control", "no-store")
	reply(w, http.StatusOK, map[string]any{
		"webhook": a.cfg.BaseURL + "/omi/webhook" + q,
		"home":    a.cfg.BaseURL + "/",
		"tools":   a.cfg.BaseURL + "/.well-known/omi-tools.json" + q,
		"qr":      "data:image/png;base64," + base64.StdEncoding.EncodeToString(code.PNG()),
		"done":    id != "",
	})
}

func (a *App) setupSave(w http.ResponseWriter, r *http.Request) {
	var in struct{ Key, ID, AppKey string }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in) != nil || !a.rightKey(strings.TrimSpace(in.Key)) {
		fail(w, http.StatusForbidden, "That is not the setup key.")
		return
	}
	v := omiApp{strings.TrimSpace(in.ID), strings.TrimSpace(in.AppKey)}
	switch {
	case !omiID.MatchString(v.ID):
		fail(w, http.StatusBadRequest, "That does not look like an App ID. Copy it from the top of your app's edit page in Omi.")
		return
	case !omiKey.MatchString(v.Key):
		fail(w, http.StatusBadRequest, "That does not look like an API key. It starts with sk_ and Omi shows it only once, so make a new one if you lost it.")
		return
	}
	if err := a.checkOmiApp(r.Context(), v); err != nil {
		slog.Warn("checking the Omi app", "err", err)
		fail(w, http.StatusBadRequest, "Omi did not accept that App ID and API key together. Check that both come from the same app.")
		return
	}
	b, _ := json.Marshal(v)
	if err := a.db.SetSecret(r.Context(), omiAppSecret, string(b)); err != nil {
		slog.Error("saving the Omi app", "err", err)
		fail(w, http.StatusInternalServerError, "Could not save that. Please try again.")
		return
	}
	a.useOmiApp(v)
	slog.Info("Omi app saved from the setup page")
	reply(w, http.StatusOK, map[string]bool{"ok": true})
}

// checkOmiApp asks Omi to notify a user who does not exist. Omi checks the key
// before it looks for the user, so nobody gets a message and a wrong key shows.
func (a *App) checkOmiApp(ctx context.Context, v omiApp) error {
	u := a.cfg.OmiAPI + "/v2/integrations/" + url.PathEscape(v.ID) + "/notification?uid=setup-check&message=setup"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	if err != nil {
		return errors.New("bad Omi address")
	}
	req.Header.Set("Authorization", "Bearer "+v.Key)
	res, err := a.http.Do(req)
	if err != nil {
		slog.Warn("could not reach Omi to check the key, saving it anyway")
		return nil
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 300))
	if res.StatusCode == http.StatusUnauthorized || strings.Contains(string(b), "Invalid API key") {
		return fmt.Errorf("Omi returned %d: %s", res.StatusCode, b)
	}
	return nil
}
