package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ekawough/omi-connect-tesla/internal/tesla"
)

//go:embed schema.sql
var schema string

// Postgres stores accounts with the Tesla tokens encrypted.
type Postgres struct {
	db   *pgxpool.Pool
	aead cipher.AEAD
}

// Open connects and creates the tables if they are missing.
func Open(ctx context.Context, dsn, secret string) (*Postgres, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("DATABASE_URL is not a valid Postgres address") // the real error can echo the password
	}
	cfg.MaxConns = 10
	cfg.MinConns = 1 // keep one open, so the first command of the day is not slower
	// Works through Supabase's connection pooler, which drops prepared statements.
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(ctx, schema, pgx.QueryExecModeSimpleProtocol); err != nil {
		db.Close()
		return nil, fmt.Errorf("setting up tables: %w", err)
	}
	k := sha256.Sum256([]byte("tokens:" + secret))
	block, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	return &Postgres{db, aead}, err
}

func (p *Postgres) Close() { p.db.Close() }

// seal ties each token to its owner, so rows cannot be swapped.
func (p *Postgres) seal(uid, s string) []byte {
	n := make([]byte, p.aead.NonceSize())
	if _, err := rand.Read(n); err != nil {
		panic(err)
	}
	return p.aead.Seal(n, n, []byte(s), []byte(uid))
}

func (p *Postgres) open(uid string, b []byte) (string, error) {
	n := p.aead.NonceSize()
	if len(b) < n {
		return "", errors.New("saved secret is damaged")
	}
	s, err := p.aead.Open(nil, b[:n], b[n:], []byte(uid))
	if err != nil {
		return "", errors.New("saved secret cannot be read: APP_SECRET has changed")
	}
	return string(s), nil
}

const selectAccount = `select uid, vin, car_name, vehicles::text, host, access_token, refresh_token, expires_at, owner_voice, signed_out, demo, voice_chosen_at, privacy_agreed_at, privacy_version, risk_agreed_at
	from tesla_connect.accounts where uid = $1`

func (p *Postgres) scan(row pgx.Row) (Account, error) {
	var a Account
	var cars string
	var at, rt []byte
	var chosen, agreed, risk *time.Time
	err := row.Scan(&a.UID, &a.VIN, &a.CarName, &cars, &a.Host, &at, &rt, &a.Tokens.Expires, &a.OwnerVoice, &a.SignedOut, &a.Demo, &chosen, &agreed, &a.PrivacyVersion, &risk)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNone
	}
	if err != nil {
		return a, err
	}
	if chosen != nil {
		a.VoiceChosen = *chosen
	}
	if agreed != nil {
		a.PrivacyAgreed = *agreed
	}
	if risk != nil {
		a.RiskAgreed = *risk
	}
	if err := json.Unmarshal([]byte(cars), &a.Vehicles); err != nil {
		return a, err
	}
	if a.Tokens.Access, err = p.open(a.UID, at); err != nil {
		return a, err
	}
	a.Tokens.Refresh, err = p.open(a.UID, rt)
	return a, err
}

func (p *Postgres) Get(ctx context.Context, uid string) (Account, error) {
	return p.scan(p.db.QueryRow(ctx, selectAccount, uid))
}

func (p *Postgres) Save(ctx context.Context, a Account) error {
	if a.Vehicles == nil {
		a.Vehicles = []tesla.Vehicle{}
	}
	cars, err := json.Marshal(a.Vehicles)
	if err != nil {
		return err
	}
	var chosen, agreed, risk *time.Time
	if !a.RiskAgreed.IsZero() {
		risk = &a.RiskAgreed
	}
	if !a.VoiceChosen.IsZero() {
		chosen = &a.VoiceChosen
	}
	if !a.PrivacyAgreed.IsZero() {
		agreed = &a.PrivacyAgreed
	}
	_, err = p.db.Exec(ctx, `insert into tesla_connect.accounts
		(uid, vin, car_name, vehicles, host, access_token, refresh_token, expires_at, owner_voice, signed_out, demo, voice_chosen_at, privacy_agreed_at, privacy_version, risk_agreed_at)
		values ($1,$2,$3,$4::jsonb,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
		on conflict (uid) do update set vin=excluded.vin, car_name=excluded.car_name, vehicles=excluded.vehicles,
		host=excluded.host, access_token=excluded.access_token, refresh_token=excluded.refresh_token,
		expires_at=excluded.expires_at, owner_voice=excluded.owner_voice, signed_out=excluded.signed_out,
		demo=excluded.demo, voice_chosen_at=excluded.voice_chosen_at,
		privacy_agreed_at=excluded.privacy_agreed_at, privacy_version=excluded.privacy_version,
		risk_agreed_at=excluded.risk_agreed_at, updated_at=now()`,
		a.UID, a.VIN, a.CarName, string(cars), a.Host, p.seal(a.UID, a.Tokens.Access), p.seal(a.UID, a.Tokens.Refresh),
		a.Tokens.Expires, a.OwnerVoice, a.SignedOut, a.Demo, chosen, agreed, a.PrivacyVersion, risk)
	return err
}

func (p *Postgres) SetCar(ctx context.Context, uid, vin, name string) error {
	_, err := p.db.Exec(ctx, `update tesla_connect.accounts set vin=$2, car_name=$3, updated_at=now() where uid=$1`, uid, vin, name)
	return err
}

func (p *Postgres) SetOwnerVoice(ctx context.Context, uid string, on bool) error {
	if !on {
		// Turning it off means they read the risk and accepted it. Keep that.
		if _, err := p.db.Exec(ctx, `insert into tesla_connect.consents (uid, version) values ($1,'quick unlock risk '||$2)`, uid, RiskVersion); err != nil {
			return err
		}
	}
	_, err := p.db.Exec(ctx, `update tesla_connect.accounts set owner_voice=$2, voice_chosen_at=now(),
		risk_agreed_at=case when $2 then risk_agreed_at else now() end, updated_at=now() where uid=$1`, uid, on)
	return err
}

// RiskVersion is the date of the quick unlock risk wording people accept.
const RiskVersion = "2026-12-28"

func (p *Postgres) SetPrivacy(ctx context.Context, uid, version string) error {
	if _, err := p.db.Exec(ctx, `insert into tesla_connect.consents (uid, version) values ($1,$2)`, uid, version); err != nil {
		return err
	}
	_, err := p.db.Exec(ctx, `update tesla_connect.accounts set privacy_agreed_at=now(), privacy_version=$2, updated_at=now() where uid=$1`, uid, version)
	return err
}

func (p *Postgres) Delete(ctx context.Context, uid string) error {
	_, err := p.db.Exec(ctx, `delete from tesla_connect.accounts where uid=$1`, uid)
	return err
}

func (p *Postgres) Refresh(ctx context.Context, uid, stale string, trade func(string) (tesla.Tokens, error)) (Account, error) {
	tx, err := p.db.Begin(ctx)
	if err != nil {
		return Account{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	a, err := p.scan(tx.QueryRow(ctx, selectAccount+" for update", uid))
	if err != nil || a.Tokens.Access != stale {
		return a, err
	}
	t, err := trade(a.Tokens.Refresh)
	// From here the old refresh token may be spent, so saving must not be cut
	// short by a caller that stopped waiting.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if errors.Is(err, tesla.ErrSignIn) {
		if _, e := tx.Exec(ctx, `update tesla_connect.accounts set signed_out=true, updated_at=now() where uid=$1`, uid); e == nil {
			_ = tx.Commit(ctx)
		}
		return a, err
	}
	if err != nil {
		return a, err
	}
	a.Tokens = t
	if _, err := tx.Exec(ctx, `update tesla_connect.accounts set access_token=$2, refresh_token=$3, expires_at=$4, updated_at=now() where uid=$1`,
		uid, p.seal(uid, t.Access), p.seal(uid, t.Refresh), t.Expires); err != nil {
		return a, err
	}
	return a, tx.Commit(ctx)
}

func (p *Postgres) Expiring(ctx context.Context, t time.Time) ([]string, error) {
	rows, err := p.db.Query(ctx, `select uid from tesla_connect.accounts where not demo and not signed_out and expires_at < $1 order by expires_at limit 500`, t)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (p *Postgres) AddEntry(ctx context.Context, uid string, e Entry) error {
	_, err := p.db.Exec(ctx, `insert into tesla_connect.commands (uid, action, source, ok, detail, woke, ms, at) values ($1,$2,$3,$4,$5,$6,$7,$8)`,
		uid, e.Action, e.Source, e.OK, e.Detail, e.Woke, e.Millis, e.At)
	return err
}

func (p *Postgres) Entries(ctx context.Context, uid string, n int) ([]Entry, error) {
	rows, err := p.db.Query(ctx, `select action, source, ok, detail, woke, ms, at from tesla_connect.commands where uid=$1 order by at desc, id desc limit $2`, uid, n)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Entry])
}

func (p *Postgres) Ping(ctx context.Context) error { return p.db.Ping(ctx) }

func (p *Postgres) Secret(ctx context.Context, name string, create func() (string, error)) (string, error) {
	label := "secret:" + name
	read := func() (string, error) {
		var b []byte
		if err := p.db.QueryRow(ctx, "select value from tesla_connect.secrets where name = $1", name).Scan(&b); err != nil {
			return "", err
		}
		return p.open(label, b)
	}
	s, err := read()
	if !errors.Is(err, pgx.ErrNoRows) {
		return s, err
	}
	if s, err = create(); err != nil {
		return "", err
	}
	if _, err := p.db.Exec(ctx, "insert into tesla_connect.secrets (name, value) values ($1, $2) on conflict do nothing", name, p.seal(label, s)); err != nil {
		return "", err
	}
	return read() // another copy may have saved first, and its value wins
}

func (p *Postgres) SetSecret(ctx context.Context, name, value string) error {
	_, err := p.db.Exec(ctx, `insert into tesla_connect.secrets (name, value) values ($1, $2)
		on conflict (name) do update set value = excluded.value`, name, p.seal("secret:"+name, value))
	return err
}
