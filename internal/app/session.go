package app

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Signing in works like this. Omi opens our page with the user's id in the
// address, but anyone can type an id, so that proves nothing. We send a code to
// that person's Omi app, and only someone holding the phone can type it back.
// It also stops a stranger from tricking someone into connecting their car to
// the stranger's Omi.

const (
	sessionCookie = "session"
	stateCookie   = "tesla_state"
	beginCookie   = "tesla_begin" // what a new person ticked and chose before Tesla sign in
	sessionFor    = 30 * 24 * time.Hour
	codeFor       = 10 * time.Minute
	codeTries     = 5
	codesPerHour  = 4
)

func (a *App) sign(purpose, s string) string {
	m := hmac.New(sha256.New, []byte(a.cfg.Secret))
	m.Write([]byte(purpose + "\x00" + s))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (a *App) seal(purpose, value string, until time.Time) string {
	body := base64.RawURLEncoding.EncodeToString([]byte(value)) + "." + strconv.FormatInt(until.Unix(), 10)
	return body + "." + a.sign(purpose, body)
}

func (a *App) unseal(purpose, s string) (string, bool) {
	i := strings.LastIndex(s, ".")
	if i < 0 || !hmac.Equal([]byte(s[i+1:]), []byte(a.sign(purpose, s[:i]))) {
		return "", false
	}
	v, exp, _ := strings.Cut(s[:i], ".")
	n, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || time.Now().Unix() > n {
		return "", false
	}
	b, err := base64.RawURLEncoding.DecodeString(v)
	return string(b), err == nil
}

func (a *App) setCookie(w http.ResponseWriter, name, value string, age time.Duration) {
	c := &http.Cookie{Name: name, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(a.cfg.BaseURL, "https:")}
	if value == "" {
		c.MaxAge = -1
	} else {
		c.Value, c.MaxAge = a.seal(name, value, time.Now().Add(age)), int(age.Seconds())
	}
	http.SetCookie(w, c)
}

func (a *App) cookie(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	v, _ := a.unseal(name, c.Value)
	return v
}

type code struct {
	hash  [32]byte
	until time.Time
	tries int
}

type codes struct {
	mu   sync.Mutex
	live map[string]*code
	sent map[string][]time.Time
}

func newCodes() codes { return codes{live: map[string]*code{}, sent: map[string][]time.Time{}} }

// issue makes a code, or returns "" if this user has asked for too many.
func (c *codes) issue(uid string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.sent) > 10000 {
		c.live, c.sent = map[string]*code{}, map[string][]time.Time{}
	}
	var recent []time.Time
	for _, t := range c.sent[uid] {
		if time.Since(t) < time.Hour {
			recent = append(recent, t)
		}
	}
	if len(recent) >= codesPerHour {
		return ""
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return ""
	}
	s := fmt.Sprintf("%06d", n)
	c.sent[uid] = append(recent, time.Now())
	c.live[uid] = &code{hash: sha256.Sum256([]byte(uid + s)), until: time.Now().Add(codeFor)}
	return s
}

// check spends a try, and the code itself when it is right.
func (c *codes) check(uid, s string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := c.live[uid]
	if k == nil || time.Now().After(k.until) || k.tries >= codeTries {
		return false
	}
	k.tries++
	h := sha256.Sum256([]byte(uid + s))
	if subtle.ConstantTimeCompare(h[:], k.hash[:]) != 1 {
		return false
	}
	delete(c.live, uid)
	return true
}

func random() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
