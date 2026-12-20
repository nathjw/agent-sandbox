// Package oauth owns host-side OAuth sessions. Provider credentials stay on
// the host; gateways receive short-lived access tokens.
package oauth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const RefreshMargin = 5 * time.Minute

var ErrReauthRequired = errors.New("OAuth login requires browser authorization")

// Provider describes gateway targets, verification and optional PKCE endpoints.
type Provider struct {
	Name, DisplayName, ClientID, AuthorizeURL, TokenURL, ProfileURL string
	Scopes, Hosts                                                   []string
}

func Claude() Provider {
	return Provider{
		Name: "claude", DisplayName: "Claude", ClientID: "9d1c250a-e61b-44d9-88ed-5944d1962f5e",
		AuthorizeURL: "https://claude.com/cai/oauth/authorize",
		TokenURL:     "https://platform.claude.com/v1/oauth/token",
		ProfileURL:   "https://api.anthropic.com/api/oauth/profile",
		Scopes:       []string{"user:profile", "user:inference", "user:sessions:claude_code", "user:mcp_servers", "user:file_upload"},
		Hosts:        []string{"api.anthropic.com", "mcp-proxy.anthropic.com"},
	}
}

func Providers() []Provider { return []Provider{Claude(), Codex()} }

func Lookup(name string) (Provider, error) {
	for _, p := range Providers() {
		if p.Name == name {
			return p, nil
		}
	}
	return Provider{}, fmt.Errorf("unknown OAuth provider %q (available: claude, codex)", name)
}

// Token is an encrypted session, including rotation and account metadata.
type Token struct {
	CodexAuth             json.RawMessage `json:"codexAuth,omitempty"`
	AccessToken           string          `json:"accessToken"`
	RefreshToken          string          `json:"refreshToken"`
	ExpiresAt             int64           `json:"expiresAt"`
	RefreshTokenExpiresAt int64           `json:"refreshTokenExpiresAt,omitempty"`
	Scopes                []string        `json:"scopes"`
	SubscriptionType      string          `json:"subscriptionType,omitempty"`
	RateLimitTier         string          `json:"rateLimitTier,omitempty"`
	AccountUUID           string          `json:"accountUuid,omitempty"`
	OrganizationUUID      string          `json:"organizationUuid,omitempty"`
}

func (t Token) ValidFor(d time.Duration) bool {
	return t.AccessToken != "" && time.UnixMilli(t.ExpiresAt).After(time.Now().Add(d))
}

func randomString() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

type Authorization struct{ URL, State, Verifier, RedirectURI string }

func (p Provider) Begin(redirect string) (Authorization, error) {
	verifier, err := randomString()
	if err != nil {
		return Authorization{}, err
	}
	state, err := randomString()
	if err != nil {
		return Authorization{}, err
	}
	sum := sha256.Sum256([]byte(verifier))
	u, err := url.Parse(p.AuthorizeURL)
	if err != nil {
		return Authorization{}, err
	}
	q := u.Query()
	for k, v := range map[string]string{"client_id": p.ClientID, "response_type": "code", "redirect_uri": redirect, "scope": strings.Join(p.Scopes, " "), "code_challenge": base64.RawURLEncoding.EncodeToString(sum[:]), "code_challenge_method": "S256", "state": state, "code": "true"} {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return Authorization{URL: u.String(), State: state, Verifier: verifier, RedirectURI: redirect}, nil
}

func httpClient() *http.Client {
	return &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (p Provider) Exchange(ctx context.Context, a Authorization, code string) (Token, error) {
	return p.requestToken(ctx, map[string]string{"grant_type": "authorization_code", "client_id": p.ClientID, "code": code, "redirect_uri": a.RedirectURI, "code_verifier": a.Verifier, "state": a.State}, Token{})
}

func (p Provider) Refresh(ctx context.Context, old Token) (Token, error) {
	if old.RefreshToken == "" || old.RefreshTokenExpiresAt > 0 && !time.UnixMilli(old.RefreshTokenExpiresAt).After(time.Now()) {
		return Token{}, ErrReauthRequired
	}
	return p.requestToken(ctx, map[string]string{"grant_type": "refresh_token", "client_id": p.ClientID, "refresh_token": old.RefreshToken, "scope": strings.Join(old.Scopes, " ")}, old)
}

func (p Provider) requestToken(ctx context.Context, payload map[string]string, old Token) (Token, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return Token{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.TokenURL, bytes.NewReader(body))
	if err != nil {
		return Token{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := httpClient().Do(req)
	if err != nil {
		return Token{}, fmt.Errorf("%s OAuth token request failed", p.Name)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		var failure struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&failure)
		if failure.Error == "invalid_grant" || res.StatusCode == http.StatusUnauthorized {
			return Token{}, ErrReauthRequired
		}
		return Token{}, fmt.Errorf("%s OAuth token endpoint returns HTTP %d; credentials are retained", p.Name, res.StatusCode)
	}
	var data struct {
		Access         string `json:"access_token"`
		Refresh        string `json:"refresh_token"`
		Type           string `json:"token_type"`
		Expires        int64  `json:"expires_in"`
		RefreshExpires int64  `json:"refresh_token_expires_in"`
		Scope          string `json:"scope"`
		Account        struct {
			UUID string `json:"uuid"`
		} `json:"account"`
		Organization struct {
			UUID string `json:"uuid"`
		} `json:"organization"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&data); err != nil {
		return Token{}, fmt.Errorf("%s OAuth token response is invalid", p.Name)
	}
	if data.Access == "" || data.Expires <= 0 || data.Expires > 365*24*3600 || strings.ContainsAny(data.Access, "\r\n\x00") || data.Type != "" && !strings.EqualFold(data.Type, "bearer") {
		return Token{}, fmt.Errorf("%s OAuth token response is incomplete", p.Name)
	}
	next := old
	next.AccessToken = data.Access
	next.ExpiresAt = time.Now().Add(time.Duration(data.Expires) * time.Second).UnixMilli()
	if data.Refresh != "" {
		next.RefreshToken = data.Refresh
	}
	if data.Scope != "" {
		next.Scopes = strings.Fields(data.Scope)
	}
	if len(next.Scopes) == 0 {
		next.Scopes = append([]string(nil), p.Scopes...)
	}
	if data.RefreshExpires > 0 && data.RefreshExpires <= 365*24*3600 {
		expires := time.Now().Add(time.Duration(data.RefreshExpires) * time.Second).UnixMilli()
		if next.RefreshTokenExpiresAt == 0 || expires < next.RefreshTokenExpiresAt {
			next.RefreshTokenExpiresAt = expires
		}
	}
	if data.Account.UUID != "" {
		next.AccountUUID = data.Account.UUID
	}
	if data.Organization.UUID != "" {
		next.OrganizationUUID = data.Organization.UUID
	}
	return next, nil
}
