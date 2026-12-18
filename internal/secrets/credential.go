package secrets

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/mondaycom/mcli/internal/config"
	"github.com/mondaycom/mcli/internal/errs"
)

// Credential is the encrypted payload. Non-JSON payloads remain legacy API tokens.
// OAuth credentials must never be written to ordinary configuration files.
type Credential struct {
	Version      int       `json:"version"`
	Method       string    `json:"method"`
	ClientID     string    `json:"client_id,omitempty"`
	ClientSecret string    `json:"client_secret,omitempty"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitzero"`
	Scope        string    `json:"scope,omitempty"`
}

// ReadCredential reads both the versioned format and existing raw API tokens.
func ReadCredential(s Store) (Credential, error) {
	raw, err := s.Get()
	if err != nil {
		return Credential{}, err
	}
	if raw == "" {
		return Credential{}, errs.Auth("empty stored credential; run 'mcli auth login'")
	}
	if !strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		return Credential{Version: 1, Method: "api_token", AccessToken: string(raw)}, nil
	}
	var c Credential
	if json.Unmarshal([]byte(raw), &c) != nil || c.Version != 1 || (c.Method != "oauth" && c.Method != "api_token") || c.AccessToken == "" {
		return Credential{}, errs.Auth("invalid stored credential; run 'mcli auth login'")
	}
	return c, nil
}

// WriteCredential stores a complete credential record in a single backend write.
func WriteCredential(s Store, c Credential) error {
	c.Version = 1
	data, err := json.Marshal(c)
	if err != nil {
		return errs.Internal("encode credential")
	}
	return s.Put(config.APIToken(data))
}

// Header returns the Authorization header appropriate to this credential.
func (c Credential) Header() config.APIToken {
	if c.Method == "oauth" {
		return config.APIToken("Bearer " + c.AccessToken)
	}
	return config.APIToken(c.AccessToken)
}
