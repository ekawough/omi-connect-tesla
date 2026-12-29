package app

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/ekawough/omi-connect-tesla/internal/store"
)

// People who install this app already have the Tesla app, so they only get a page
// that connects their car. The screen with the car and its buttons is for the
// person who runs this server, which is whoever connected a Tesla first, and for
// the public demo car.

const ownerSecret = "owner"

// LoadOwner finds the owner on a server that had an account before it knew one.
func (a *App) LoadOwner(ctx context.Context) {
	// Tokens never last this long, so this lists every connected Tesla.
	l, listErr := a.db.Expiring(ctx, time.Now().AddDate(10, 0, 0))
	uid, err := a.db.Secret(ctx, ownerSecret, func() (string, error) {
		if listErr != nil || len(l) != 1 {
			return "", store.ErrNone
		}
		return l[0], nil
	})
	if err == nil {
		a.useOwner(uid)
	}
}

// claimOwner makes uid the owner if there is none yet.
func (a *App) claimOwner(ctx context.Context, uid string) {
	uid, err := a.db.Secret(ctx, ownerSecret, func() (string, error) { return uid, nil })
	if err != nil {
		slog.Error("saving the owner", "err", err)
		return
	}
	a.useOwner(uid)
}

func (a *App) useOwner(uid string) {
	a.mu.Lock()
	a.owner = uid
	a.mu.Unlock()
}

func (a *App) hasCarScreen(uid string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return isDemo(uid) || (uid != "" && uid == a.owner)
}

// carScreen guards what only the car screen calls.
func (a *App) carScreen(next http.HandlerFunc) http.HandlerFunc {
	return a.signedIn(func(w http.ResponseWriter, r *http.Request) {
		if !a.hasCarScreen(user(r)) {
			fail(w, http.StatusForbidden, "Say it to your Omi instead.")
			return
		}
		next(w, r)
	})
}
