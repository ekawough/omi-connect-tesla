// Package store keeps accounts and command history. Postgres is the real one;
// Memory backs the demo page and the tests.
package store

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/ekawough/omi-connect-tesla/internal/tesla"
)

var ErrNone = errors.New("no account")

// Account is one Omi user and the Tesla connected to them.
type Account struct {
	UID      string
	VIN      string
	CarName  string
	Vehicles []tesla.Vehicle
	Host     string // regional Fleet API server
	Tokens   tesla.Tokens
	// OwnerVoice opens the car only when Omi is sure the owner spoke. It is on
	// until the owner has read the risk and turned it off.
	OwnerVoice  bool
	VoiceChosen time.Time // when they chose, or zero
	// PrivacyAgreed and PrivacyVersion are the record that they ticked the
	// privacy policy box: when, and which version of the policy.
	PrivacyAgreed  time.Time
	PrivacyVersion string
	RiskAgreed     time.Time // when they accepted the quick unlock risk, or zero
	SignedOut      bool      // Tesla no longer accepts our sign in; the owner must redo it
	Demo           bool      // uses the simulated car
}

// Entry is one line of history. What the person said is never stored.
type Entry struct {
	Action string    `json:"action"`
	Source string    `json:"source"` // voice, chat, or dashboard
	OK     bool      `json:"ok"`
	Detail string    `json:"detail"`
	Woke   bool      `json:"woke"`
	Millis int       `json:"ms"`
	At     time.Time `json:"at"`
}

type Store interface {
	Get(ctx context.Context, uid string) (Account, error)
	// Save creates or replaces an account, tokens included.
	Save(ctx context.Context, a Account) error
	// SetCar and SetOwnerVoice change one setting and leave the tokens alone.
	SetCar(ctx context.Context, uid, vin, name string) error
	SetOwnerVoice(ctx context.Context, uid string, on bool) error
	// SetPrivacy records that they agreed to this version of the policy now.
	SetPrivacy(ctx context.Context, uid, version string) error
	Delete(ctx context.Context, uid string) error
	// Refresh replaces the tokens while holding a lock on the account. Tesla's
	// refresh tokens work once, so two refreshes must never run side by side. If
	// the saved access token is no longer stale, someone else already did it.
	Refresh(ctx context.Context, uid, stale string, trade func(refresh string) (tesla.Tokens, error)) (Account, error)
	// Expiring lists connected accounts whose access token ends before t.
	Expiring(ctx context.Context, t time.Time) ([]string, error)
	AddEntry(ctx context.Context, uid string, e Entry) error
	Entries(ctx context.Context, uid string, n int) ([]Entry, error)
	// Secret returns a value the server made for itself, making it the first time.
	Secret(ctx context.Context, name string, create func() (string, error)) (string, error)
	SetSecret(ctx context.Context, name, value string) error
	Ping(ctx context.Context) error
}

// Memory is a Store that forgets everything when the process stops.
type Memory struct {
	mu       sync.Mutex
	refresh  sync.Mutex
	accounts map[string]Account
	entries  map[string][]Entry
	secrets  map[string]string
	Max      int // most accounts to hold; 0 means no limit
}

func NewMemory() *Memory {
	return &Memory{accounts: map[string]Account{}, entries: map[string][]Entry{}, secrets: map[string]string{}}
}

func (m *Memory) Get(_ context.Context, uid string) (Account, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.accounts[uid]
	if !ok {
		return Account{}, ErrNone
	}
	return a, nil
}

func (m *Memory) Save(_ context.Context, a Account) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Max > 0 && len(m.accounts) >= m.Max {
		m.accounts, m.entries = map[string]Account{}, map[string][]Entry{}
	}
	m.accounts[a.UID] = a
	return nil
}

func (m *Memory) change(uid string, f func(*Account)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.accounts[uid]
	if !ok {
		return ErrNone
	}
	f(&a)
	m.accounts[uid] = a
	return nil
}

func (m *Memory) SetCar(_ context.Context, uid, vin, name string) error {
	return m.change(uid, func(a *Account) { a.VIN, a.CarName = vin, name })
}

func (m *Memory) SetOwnerVoice(_ context.Context, uid string, on bool) error {
	return m.change(uid, func(a *Account) {
		a.OwnerVoice, a.VoiceChosen = on, time.Now()
		if !on {
			a.RiskAgreed = time.Now()
		}
	})
}

func (m *Memory) SetPrivacy(_ context.Context, uid, version string) error {
	return m.change(uid, func(a *Account) { a.PrivacyAgreed, a.PrivacyVersion = time.Now(), version })
}

func (m *Memory) Delete(_ context.Context, uid string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.accounts, uid)
	delete(m.entries, uid)
	return nil
}

func (m *Memory) Refresh(ctx context.Context, uid, stale string, trade func(string) (tesla.Tokens, error)) (Account, error) {
	m.refresh.Lock()
	defer m.refresh.Unlock()
	a, err := m.Get(ctx, uid)
	if err != nil || a.Tokens.Access != stale {
		return a, err
	}
	t, err := trade(a.Tokens.Refresh)
	if err != nil {
		if errors.Is(err, tesla.ErrSignIn) {
			_ = m.change(uid, func(a *Account) { a.SignedOut = true })
		}
		return a, err
	}
	a.Tokens = t
	return a, m.change(uid, func(a *Account) { a.Tokens = t })
}

func (m *Memory) Expiring(_ context.Context, t time.Time) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for uid, a := range m.accounts {
		if !a.Demo && !a.SignedOut && a.Tokens.Expires.Before(t) {
			out = append(out, uid)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (m *Memory) AddEntry(_ context.Context, uid string, e Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := append([]Entry{e}, m.entries[uid]...)
	if len(l) > 50 {
		l = l[:50]
	}
	m.entries[uid] = l
	return nil
}

func (m *Memory) Entries(_ context.Context, uid string, n int) ([]Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.entries[uid]
	if len(l) > n {
		l = l[:n]
	}
	return append([]Entry{}, l...), nil
}

func (m *Memory) Ping(context.Context) error { return nil }

func (m *Memory) Secret(_ context.Context, name string, create func() (string, error)) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.secrets[name]; ok {
		return s, nil
	}
	s, err := create()
	if err == nil {
		m.secrets[name] = s
	}
	return s, err
}

func (m *Memory) SetSecret(_ context.Context, name, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.secrets[name] = value
	return nil
}
