package auth

import (
	"context"
	"net/url"
	"time"

	"github.com/mondaycom/mcli/internal/config"
	"github.com/mondaycom/mcli/internal/errs"
	"github.com/mondaycom/mcli/internal/secrets"
)

// Source loads current credentials for every request, including in long-lived daemons.
// Rejected is the Authorization header that received a 401, or empty for a normal request.
type Source struct {
	Store   secrets.Store
	Backend config.SecretBackend
	Dir     string
	OAuth   OAuth
}

// Token refreshes OAuth credentials when needed, preserving legacy API tokens.
func (s Source) Token(ctx context.Context, rejected config.APIToken) (config.APIToken, error) {
	unlock, err := Lock(ctx, s.Backend, s.Dir)
	if err != nil {
		return "", err
	}
	defer unlock()
	c, err := secrets.ReadCredential(s.Store)
	if err != nil {
		return "", err
	}
	if c.Method != "oauth" {
		return c.Header(), nil
	}
	// Another process may have already refreshed the rejected credential.
	force := rejected != "" && rejected == c.Header()
	if !force && time.Until(c.ExpiresAt) > 60*time.Second {
		return c.Header(), nil
	}
	c, err = s.OAuth.Exchange(ctx, c, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.RefreshToken}})
	if err != nil {
		return "", err
	}
	if err = secrets.WriteCredential(s.Store, c); err != nil {
		return "", errs.Auth("could not save rotated OAuth credentials; check secret storage and run 'mcli auth login' again")
	}
	return c.Header(), nil
}
