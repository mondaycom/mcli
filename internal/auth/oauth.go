package auth

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mondaycom/mcli/internal/errs"
	"github.com/mondaycom/mcli/internal/secrets"
)

const issuer = "https://auth.monday.com"

// OAuth contains provider endpoints and a bounded HTTP client. Override only in tests.
type OAuth struct {
	AuthorizeURL string
	TokenURL     string
	HTTP         *http.Client
}

// Monday returns the OAuth 2.1 provider configuration. No app identity is bundled.
func Monday() OAuth {
	return OAuth{AuthorizeURL: issuer + "/oauth2/authorize", TokenURL: issuer + "/oauth_ms/oauth/token", HTTP: &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Exchange exchanges a code or refresh token without automatic retries. Monday's
// codes and refresh tokens are single-use; an ambiguous failure needs user action.
func (o OAuth) Exchange(ctx context.Context, c secrets.Credential, form url.Values) (secrets.Credential, error) {
	form.Set("client_id", c.ClientID)
	form.Set("client_secret", c.ClientSecret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return c, errs.Auth("build OAuth token request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := o.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return c, errs.Interrupted("OAuth request cancelled")
		}
		return c, errs.Auth("OAuth token request failed; run 'mcli auth login' again")
	}
	defer func() { _ = resp.Body.Close() }()
	var result struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int64  `json:"expires_in"`
		Scope        string `json:"scope"`
		Error        string `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result) != nil {
		return c, errs.Auth("invalid OAuth response; run 'mcli auth login' again")
	}
	if resp.StatusCode != http.StatusOK || result.Error != "" {
		// Never echo provider error descriptions or response bodies: they can contain secrets.
		if result.Error == "invalid_grant" {
			return c, errs.Auth("OAuth authorization expired or revoked; run 'mcli auth login'")
		}
		return c, errs.Auth("OAuth token exchange rejected (HTTP %d); check app credentials and redirect registration, then run 'mcli auth login'", resp.StatusCode)
	}
	if result.AccessToken == "" || result.RefreshToken == "" || result.ExpiresIn <= 0 || result.ExpiresIn > int64((1<<63-1)/time.Second) || !strings.EqualFold(result.TokenType, "Bearer") {
		return c, errs.Auth("incomplete OAuth token response; run 'mcli auth login' again")
	}
	c.Version = 1
	c.Method = "oauth"
	c.AccessToken = result.AccessToken
	c.RefreshToken = result.RefreshToken
	c.ExpiresAt = time.Now().Add(time.Duration(result.ExpiresIn) * time.Second)
	if result.Scope != "" {
		c.Scope = result.Scope
	}
	return c, nil
}
