// Package app is the server: it hears commands from Omi, runs them on the car,
// and serves the dashboard.
package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/ekawough/omi-connect-tesla/internal/store"
	"github.com/ekawough/omi-connect-tesla/internal/tesla"
)

type Config struct {
	BaseURL      string // public address, no trailing slash
	Secret       string // signs cookies and encrypts tokens
	OmiKey       string // secret in the addresses given to Omi, so only Omi can call them
	OmiAppID     string
	OmiAppSecret string
	OmiAPI       string // https://api.omi.me unless testing
	PublicKeyPEM string // the app's public key, which Tesla fetches from us
}

// Fleet is the live connection plus the account calls used while signing in.
type Fleet interface {
	tesla.Car
	Vehicles(ctx context.Context, a tesla.Auth) ([]tesla.Vehicle, error)
	Region(ctx context.Context, token string) (string, error)
	Paired(ctx context.Context, a tesla.Auth, vin string) (bool, error)
}

type App struct {
	cfg   Config
	db    store.Store
	demo  *store.Memory // accounts of demo visitors
	fleet Fleet         // nil until Tesla keys are set; the demo still works
	sim   *tesla.Sim
	oauth *tesla.OAuth
	http  *http.Client
	ear   ear
	codes codes

	mu       sync.Mutex
	owner    string // the one person who gets the car screen
	accounts map[string]cached
	locks    map[string]chan struct{} // one command at a time per car
	recent   map[string][]time.Time   // command times, for the rate limit

	running sync.WaitGroup // commands still in progress, so a restart can wait

	// Timings, shortened in tests.
	replyWithin time.Duration // how long Omi's request may wait for the result
	pollEvery   time.Duration
	wakeAgain   time.Duration
	giveUp      time.Duration
}

type cached struct {
	store.Account
	at time.Time
}

func New(cfg Config, db store.Store, fleet Fleet, sim *tesla.Sim, oauth *tesla.OAuth) *App {
	if cfg.OmiAPI == "" {
		cfg.OmiAPI = "https://api.omi.me"
	}
	demo := store.NewMemory()
	demo.Max = 5000
	return &App{
		cfg: cfg, db: db, demo: demo, fleet: fleet, sim: sim, oauth: oauth,
		http: &http.Client{Timeout: 10 * time.Second},
		ear:  newEar(), codes: newCodes(),
		accounts: map[string]cached{}, locks: map[string]chan struct{}{}, recent: map[string][]time.Time{},
		replyWithin: 2500 * time.Millisecond, pollEvery: 1500 * time.Millisecond, wakeAgain: 20 * time.Second, giveUp: 50 * time.Second,
	}
}

// Wait blocks until running commands finish or ctx ends.
func (a *App) Wait(ctx context.Context) {
	done := make(chan struct{})
	go func() { a.running.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (a *App) domain() string {
	u, err := url.Parse(a.cfg.BaseURL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// who is a short stand-in for a user id in logs.
func who(uid string) string {
	h := sha256.Sum256([]byte(uid))
	return hex.EncodeToString(h[:4])
}

func isDemo(uid string) bool { return len(uid) > 5 && uid[:5] == "demo_" }

func (a *App) store(uid string) store.Store {
	if isDemo(uid) {
		return a.demo
	}
	return a.db
}

// account reads through a short cache, so a voice command does not wait on the
// database.
func (a *App) account(ctx context.Context, uid string) (store.Account, error) {
	a.mu.Lock()
	c, ok := a.accounts[uid]
	a.mu.Unlock()
	if ok && time.Since(c.at) < 10*time.Minute {
		return c.Account, nil
	}
	acct, err := a.store(uid).Get(ctx, uid)
	if err != nil {
		return acct, err
	}
	a.remember(acct)
	return acct, nil
}

func (a *App) remember(acct store.Account) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.accounts) > 10000 {
		a.accounts = map[string]cached{}
	}
	a.accounts[acct.UID] = cached{acct, time.Now()}
}

func (a *App) forget(uid string) {
	a.mu.Lock()
	delete(a.accounts, uid)
	a.mu.Unlock()
}

func (a *App) car(acct store.Account) tesla.Car {
	if acct.Demo {
		return a.sim
	}
	if a.fleet == nil {
		return nil
	}
	return a.fleet
}

// auth returns a token that is good for at least two more minutes.
func (a *App) auth(ctx context.Context, acct store.Account) (tesla.Auth, error) {
	if acct.Demo {
		return tesla.Auth{}, nil
	}
	if acct.SignedOut {
		return tesla.Auth{}, tesla.ErrSignIn
	}
	if time.Until(acct.Tokens.Expires) < 2*time.Minute {
		return a.renew(ctx, acct.UID, acct.Tokens.Access)
	}
	return tesla.Auth{Token: acct.Tokens.Access, Host: acct.Host}, nil
}

func (a *App) renew(ctx context.Context, uid, stale string) (tesla.Auth, error) {
	acct, err := a.db.Refresh(ctx, uid, stale, func(refresh string) (tesla.Tokens, error) {
		// Not tied to the caller: once Tesla has the request, the old token is spent.
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		return a.oauth.Refresh(c, refresh)
	})
	if err != nil {
		a.forget(uid)
		return tesla.Auth{}, err
	}
	a.remember(acct)
	return tesla.Auth{Token: acct.Tokens.Access, Host: acct.Host}, nil
}

// KeepSignedIn renews tokens before they run out, so a voice command never has
// to wait for it. It only talks to Tesla's sign in server and never to a car.
func (a *App) KeepSignedIn(ctx context.Context) {
	if a.oauth == nil {
		return
	}
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		a.renewExpiring(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *App) renewExpiring(ctx context.Context) {
	uids, err := a.db.Expiring(ctx, time.Now().Add(30*time.Minute))
	if err != nil {
		slog.Error("listing expiring sign ins", "err", err)
		return
	}
	for _, uid := range uids {
		acct, err := a.db.Get(ctx, uid)
		if err == nil {
			_, err = a.renew(ctx, uid, acct.Tokens.Access)
		}
		if err != nil {
			slog.Warn("renewing sign in", "user", who(uid), "err", err)
		}
		if errors.Is(err, tesla.ErrSignIn) {
			// Tesla ended the sign in. The account is now marked signed out and is
			// not listed again, so the person is told once, not every five minutes.
			a.notify(uid, "Tesla Connect: Tesla signed this app out, so voice commands are off for now. Open Tesla Connect in Omi and tap Sign in to Tesla. It takes a minute.")
		}
	}
}
