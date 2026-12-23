package tesla

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	authorizeURL = "https://auth.tesla.com/oauth2/v3/authorize"
	// Tesla moved token calls to this address in 2025. The old one is unreliable.
	tokenURL = "https://fleet-auth.prd.vn.cloud.tesla.com/oauth2/v3/token"
	// RevokeURL is where an owner withdraws the app's access.
	RevokeURL = "https://auth.tesla.com/user/revoke/consent"
	scopes    = "openid offline_access vehicle_device_data vehicle_cmds vehicle_charging_cmds"
)

type OAuth struct {
	ClientID, ClientSecret, RedirectURL string
	TokenURL                            string // replaced in tests
	Client                              *http.Client
}

type Tokens struct {
	Access, Refresh string
	Expires         time.Time
}

func (o *OAuth) AuthorizeURL(state string) string {
	return authorizeURL + "?" + url.Values{
		"response_type": {"code"}, "client_id": {o.ClientID}, "redirect_uri": {o.RedirectURL},
		"scope": {scopes}, "state": {state}, "prompt_missing_scopes": {"true"}, "show_keypair_step": {"true"},
	}.Encode()
}

func (o *OAuth) Exchange(ctx context.Context, code string) (Tokens, error) {
	return o.token(ctx, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {o.ClientID}, "client_secret": {o.ClientSecret},
		"code": {code}, "redirect_uri": {o.RedirectURL}, "audience": {"https://" + DefaultHost},
	})
}

// Refresh trades a refresh token for new tokens. The old refresh token stops
// working, so the caller must save the result before using it.
func (o *OAuth) Refresh(ctx context.Context, refresh string) (Tokens, error) {
	return o.token(ctx, url.Values{
		"grant_type": {"refresh_token"}, "client_id": {o.ClientID}, "refresh_token": {refresh},
	})
}

func (o *OAuth) token(ctx context.Context, form url.Values) (Tokens, error) {
	u := o.TokenURL
	if u == "" {
		u = tokenURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
	if err != nil {
		return Tokens{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	c := o.Client
	if c == nil {
		c = &http.Client{Timeout: 15 * time.Second}
	}
	res, err := c.Do(req)
	if err != nil {
		return Tokens{}, err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	var t struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Expires int    `json:"expires_in"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(b, &t)
	if res.StatusCode == http.StatusUnauthorized || t.Error == "login_required" || t.Error == "invalid_grant" {
		return Tokens{}, ErrSignIn
	}
	if res.StatusCode != http.StatusOK {
		return Tokens{}, fmt.Errorf("Tesla sign in returned %d (%s)", res.StatusCode, t.Error)
	}
	if t.Access == "" || t.Refresh == "" || t.Expires <= 0 {
		return Tokens{}, errors.New("Tesla sign in returned no tokens")
	}
	return Tokens{t.Access, t.Refresh, time.Now().Add(time.Duration(t.Expires) * time.Second)}, nil
}
