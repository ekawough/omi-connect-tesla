// Tesla Connect for Omi: say it to your Omi, and your Tesla does it.
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/teslamotors/vehicle-command/pkg/protocol"

	"github.com/ekawough/omi-connect-tesla/internal/app"
	"github.com/ekawough/omi-connect-tesla/internal/store"
	"github.com/ekawough/omi-connect-tesla/internal/tesla"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	var err error
	switch cmd := strings.Join(os.Args[1:], " "); cmd {
	case "", "serve":
		err = serve()
	case "keygen":
		err = keygen()
	case "register":
		err = register()
	default:
		err = fmt.Errorf("unknown command %q. Use serve, keygen, or register", cmd)
	}
	if err != nil {
		slog.Error("stopped", "err", err)
		os.Exit(1)
	}
}

func env(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return fallback
}

func serve() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	port := env("PORT", "3000")
	cfg := app.Config{
		BaseURL: strings.TrimSuffix(env("APP_URL", "http://localhost:"+port), "/"),
		Secret:  env("APP_SECRET", ""), OmiKey: env("OMI_WEBHOOK_KEY", ""),
		OmiAppID: env("OMI_APP_ID", ""), OmiAppSecret: env("OMI_APP_SECRET", ""),
		OmiAPI: env("OMI_API_URL", ""),
	}

	var db store.Store
	if dsn := env("DATABASE_URL", ""); dsn != "" {
		if len(cfg.Secret) < 32 {
			return errors.New("APP_SECRET must be at least 32 characters. Make one with: openssl rand -hex 32")
		}
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		pg, err := store.Open(c, dsn, cfg.Secret)
		cancel()
		if err != nil {
			return err
		}
		defer pg.Close()
		db = pg
	} else {
		slog.Warn("DATABASE_URL is not set. Accounts are kept in memory and lost on restart, and real cars are off.")
		db = store.NewMemory()
		if cfg.Secret == "" {
			b := make([]byte, 32)
			_, _ = rand.Read(b)
			cfg.Secret = fmt.Sprintf("%x", b)
		}
	}

	var fleet app.Fleet
	var oauth *tesla.OAuth
	id, secret, key := env("TESLA_CLIENT_ID", ""), env("TESLA_CLIENT_SECRET", ""), env("TESLA_PRIVATE_KEY", "")
	switch {
	case id == "" && secret == "" && key == "":
		slog.Warn("Tesla keys are not set. Only the demo car works.")
	case id == "" || secret == "":
		return errors.New("set both TESLA_CLIENT_ID and TESLA_CLIENT_SECRET, or neither")
	case env("DATABASE_URL", "") == "":
		return errors.New("real cars need DATABASE_URL, so sign ins survive a restart")
	default:
		if key == "" {
			// No key given, so make one the first time and keep it encrypted in
			// the database. Nobody ever has to see or copy it.
			c, cancel := context.WithTimeout(ctx, 20*time.Second)
			var err error
			key, err = db.Secret(c, "tesla-private-key", newKey)
			cancel()
			if err != nil {
				return err
			}
		}
		priv, err := parseKey(key)
		if err != nil {
			return err
		}
		if cfg.PublicKeyPEM, err = publicPEM(priv); err != nil {
			return err
		}
		scalar := make([]byte, 32)
		priv.D.FillBytes(scalar)
		// Go keeps only two idle connections per server by default. Keeping more
		// saves commands from setting up a new secure connection.
		if t, ok := http.DefaultTransport.(*http.Transport); ok {
			t.MaxIdleConnsPerHost, t.IdleConnTimeout = 32, 5*time.Minute
		}
		fleet = tesla.NewFleet(protocol.UnmarshalECDHPrivateKey(scalar))
		oauth = &tesla.OAuth{ClientID: id, ClientSecret: secret, RedirectURL: cfg.BaseURL + "/callback"}
	}
	if cfg.OmiKey == "" {
		slog.Warn("OMI_WEBHOOK_KEY is not set. Calls from Omi will be refused.")
	}

	a := app.New(cfg, db, fleet, tesla.NewSim(350*time.Millisecond, 4*time.Second), oauth)
	a.LoadOwner(ctx)
	if err := a.LoadOmiApp(ctx); err != nil {
		return err
	}
	go a.KeepSignedIn(ctx)

	srv := &http.Server{Addr: ":" + port, Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	if fleet != nil {
		go keepRegistering(ctx)
	}
	slog.Info("ready", "port", port, "url", cfg.BaseURL, "tesla", fleet != nil)
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	// Let commands that are already on their way to a car finish.
	c, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	err := srv.Shutdown(c)
	a.Wait(c)
	return err
}

// parseKey accepts the PEM text as is, or with \n written out, which is how some
// hosts store it.
func parseKey(s string) (*ecdsa.PrivateKey, error) {
	bad := errors.New("TESLA_PRIVATE_KEY is not a P-256 private key in PEM form. Make one with: omi-connect-tesla keygen")
	b, _ := pem.Decode([]byte(strings.ReplaceAll(s, `\n`, "\n")))
	if b == nil {
		return nil, bad
	}
	k, err := x509.ParseECPrivateKey(b.Bytes)
	if err != nil {
		any, err := x509.ParsePKCS8PrivateKey(b.Bytes)
		if err != nil {
			return nil, bad
		}
		var ok bool
		if k, ok = any.(*ecdsa.PrivateKey); !ok {
			return nil, bad
		}
	}
	if k.Curve != elliptic.P256() {
		return nil, bad
	}
	return k, nil
}

func publicPEM(k *ecdsa.PrivateKey) (string, error) {
	b, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: b})), err
}

func newKey() (string, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	b, err := x509.MarshalECPrivateKey(k)
	return string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: b})), err
}

func keygen() error {
	k, err := newKey()
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "This is the key that opens your car. Save it as TESLA_PRIVATE_KEY and nowhere else.")
	_, err = fmt.Print(k)
	return err
}

// keepRegistering registers with Tesla at every start, which is harmless to
// repeat. Tesla fetches our public key while it does, so the first try can come
// before the host has switched traffic to this copy.
func keepRegistering(ctx context.Context) {
	for wait := 15 * time.Second; wait <= 8*time.Minute; wait *= 2 {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		err := register()
		if err == nil {
			slog.Info("registered with Tesla")
			return
		}
		slog.Warn("could not register with Tesla yet", "err", err)
	}
	slog.Error("gave up registering with Tesla. Real cars will refuse commands until a restart succeeds")
}

// register tells Tesla which domain and public key belong to this app. The server
// does this by itself at start; the command is there to run it by hand.
func register() error {
	u, err := url.Parse(env("APP_URL", ""))
	if err != nil || u.Scheme != "https" {
		return errors.New("APP_URL must be the live https address")
	}
	client := &http.Client{Timeout: 30 * time.Second}
	for _, region := range []string{"na", "eu"} {
		base := "https://fleet-api.prd." + region + ".vn.cloud.tesla.com"
		res, err := client.PostForm("https://fleet-auth.prd.vn.cloud.tesla.com/oauth2/v3/token", url.Values{
			"grant_type": {"client_credentials"}, "client_id": {env("TESLA_CLIENT_ID", "")}, "client_secret": {env("TESLA_CLIENT_SECRET", "")},
			"audience": {base}, "scope": {"openid vehicle_device_data vehicle_cmds vehicle_charging_cmds"},
		})
		if err != nil {
			return err
		}
		var t struct {
			Access string `json:"access_token"`
		}
		err = json.NewDecoder(res.Body).Decode(&t)
		res.Body.Close()
		if err != nil || t.Access == "" {
			return fmt.Errorf("Tesla did not accept the client id and secret (%d)", res.StatusCode)
		}
		body, _ := json.Marshal(map[string]string{"domain": u.Hostname()})
		req, err := http.NewRequest(http.MethodPost, base+"/api/1/partner_accounts", bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+t.Access)
		req.Header.Set("Content-Type", "application/json")
		res, err = client.Do(req)
		if err != nil {
			return err
		}
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("Tesla refused %s in region %s (%d): %s", u.Hostname(), region, res.StatusCode, msg)
		}
		fmt.Printf("Registered %s in region %s\n", u.Hostname(), region)
	}
	return nil
}
