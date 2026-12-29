package store

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ekawough/omi-connect-tesla/internal/tesla"
)

func TestMemory(t *testing.T) { check(t, NewMemory()) }

// Set TEST_DATABASE_URL to an empty scratch database to run this one.
func TestPostgres(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	p, err := Open(ctx, dsn, "secret one")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if _, err := p.db.Exec(ctx, "truncate tesla_connect.accounts, tesla_connect.secrets cascade"); err != nil {
		t.Fatal(err)
	}
	check(t, p)

	// Tokens must not be readable in the table, or with another secret.
	_ = p.Save(ctx, Account{UID: "enc", Tokens: tesla.Tokens{Access: "plain-access", Refresh: "plain-refresh", Expires: time.Now()}})
	var raw string
	if err := p.db.QueryRow(ctx, "select encode(access_token,'escape')||encode(refresh_token,'escape') from tesla_connect.accounts where uid='enc'").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "plain") {
		t.Error("tokens are stored in the clear")
	}
	q, err := Open(ctx, dsn, "secret two") // also proves the setup can run twice
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	if _, err := q.Get(ctx, "enc"); err == nil {
		t.Error("another secret could read the tokens")
	}
	if _, err := q.Secret(ctx, "k", func() (string, error) { return "replaced", nil }); err == nil {
		t.Error("another secret read or replaced the saved key")
	}
}

func check(t *testing.T, s Store) {
	ctx := context.Background()
	for _, v := range []string{"first", "second"} {
		if got, err := s.Secret(ctx, "k", func() (string, error) { return v, nil }); got != "first" || err != nil {
			t.Fatalf("secret: %q, %v", got, err)
		}
	}
	if err := s.SetSecret(ctx, "k", "third"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Secret(ctx, "k", nil); got != "third" || err != nil {
		t.Fatalf("replaced secret: %q, %v", got, err)
	}
	if _, err := s.Get(ctx, "nobody"); !errors.Is(err, ErrNone) {
		t.Fatalf("missing account: %v", err)
	}
	soon := time.Now().Add(time.Minute).Truncate(time.Millisecond)
	a := Account{UID: "u", VIN: "v1", CarName: "One", Vehicles: []tesla.Vehicle{{VIN: "v1", Name: "One"}, {VIN: "v2", Name: "Two"}}, Host: "h", OwnerVoice: true,
		Tokens: tesla.Tokens{Access: "a1", Refresh: "r1", Expires: soon}}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.Save(ctx, a))
	must(s.SetCar(ctx, "u", "v2", "Two"))
	must(s.SetOwnerVoice(ctx, "u", false))
	got, err := s.Get(ctx, "u")
	must(err)
	if got.VIN != "v2" || got.OwnerVoice || time.Since(got.VoiceChosen) > time.Minute || got.Tokens.Access != "a1" || got.Tokens.Refresh != "r1" || !got.Tokens.Expires.Equal(soon) || len(got.Vehicles) != 2 {
		t.Fatalf("round trip: %+v", got)
	}
	if l, err := s.Expiring(ctx, time.Now().Add(time.Hour)); err != nil || len(l) != 1 {
		t.Fatalf("expiring: %v %v", l, err)
	}

	// Refresh tokens work once, so ten callers at once must make one trade.
	var trades atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			b, err := s.Refresh(ctx, "u", "a1", func(r string) (tesla.Tokens, error) {
				if r != "r1" {
					t.Errorf("traded %q", r)
				}
				trades.Add(1)
				time.Sleep(20 * time.Millisecond)
				return tesla.Tokens{Access: "a2", Refresh: "r2", Expires: time.Now().Add(8 * time.Hour)}, nil
			})
			if err != nil || b.Tokens.Access != "a2" {
				t.Errorf("refresh: %v %v", b.Tokens, err)
			}
		})
	}
	wg.Wait()
	if trades.Load() != 1 {
		t.Errorf("%d trades", trades.Load())
	}

	// The caller hanging up mid trade must not lose the new token.
	c, cancel := context.WithCancel(ctx)
	_, _ = s.Refresh(c, "u", "a2", func(string) (tesla.Tokens, error) {
		cancel()
		return tesla.Tokens{Access: "a3", Refresh: "r3", Expires: time.Now().Add(8 * time.Hour)}, nil
	})
	if got, _ = s.Get(ctx, "u"); got.Tokens.Refresh != "r3" {
		t.Errorf("after a hang up the saved token is %q", got.Tokens.Refresh)
	}

	_, err = s.Refresh(ctx, "u", "a3", func(string) (tesla.Tokens, error) { return tesla.Tokens{}, tesla.ErrSignIn })
	if got, _ = s.Get(ctx, "u"); !errors.Is(err, tesla.ErrSignIn) || !got.SignedOut {
		t.Errorf("rejected sign in: %v %v", err, got.SignedOut)
	}

	for i := range 3 {
		must(s.AddEntry(ctx, "u", Entry{Action: "lock", Source: "voice", OK: true, Detail: "d", Millis: i, At: time.Now().Add(time.Duration(i) * time.Second)}))
	}
	h, err := s.Entries(ctx, "u", 2)
	must(err)
	if len(h) != 2 || h[0].Millis != 2 {
		t.Errorf("history: %+v", h)
	}
	must(s.Delete(ctx, "u"))
	if _, err := s.Get(ctx, "u"); !errors.Is(err, ErrNone) {
		t.Error("still there after delete")
	}
	must(s.Ping(ctx))
}
