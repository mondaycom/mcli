package cli

import (
	"net/http"
	"os"

	gqlclient "github.com/Khan/genqlient/graphql"
	apigraphql "github.com/mondaycom/mcli/internal/api/graphql"
	"github.com/mondaycom/mcli/internal/auth"
	"github.com/mondaycom/mcli/internal/config"
	"github.com/mondaycom/mcli/internal/errs"
	"github.com/mondaycom/mcli/internal/httpx"
	"github.com/mondaycom/mcli/internal/secrets"
)

// authenticatedHTTPClient is shared by typed, raw, schema, and daemon requests.
func authenticatedHTTPClient(cfg config.Config) (*http.Client, error) {
	token := globals.Token
	if token == "" {
		token = os.Getenv("MONDAY_API_TOKEN")
	}
	if token != "" {
		return httpx.NewClient(config.APIToken(token), version, config.ResolveAPIVersion(cfg), config.ResolveRoutingKey(cfg)), nil
	}
	if cfg.SecretStore == "" {
		return nil, errs.Auth("no credential: run 'mcli auth login' or provide --token / MONDAY_API_TOKEN")
	}
	st, err := secrets.Open(cfg.SecretStore, resolveConfigDir())
	if err != nil {
		return nil, err
	}
	source := auth.Source{Store: st, Backend: cfg.SecretStore, Dir: resolveConfigDir(), OAuth: browserOAuth()}
	// Check availability without refreshing; request contexts govern all network work.
	if _, err = secrets.ReadCredential(st); err != nil {
		return nil, err
	}
	client := httpx.NewClient("", version, config.ResolveAPIVersion(cfg), config.ResolveRoutingKey(cfg))
	client.Transport.(*httpx.RetryTransport).Source = source.Token
	return client, nil
}

func newGQLClient() (gqlclient.Client, error) {
	cfg, err := config.Load(resolveConfigPath())
	if err != nil {
		return nil, errs.Internal("load config: %v", err)
	}
	client, err := authenticatedHTTPClient(cfg)
	if err != nil {
		return nil, err
	}
	c := apigraphql.New("", version, apigraphql.WithEndpoint(config.ResolveEndpoint(cfg)), apigraphql.WithHTTPClient(client))
	return c.GQL(), nil
}

// resolveAPIToken retains compatibility for internal callers needing a header.
func resolveAPIToken(cfg config.Config) (config.APIToken, error) {
	if globals.Token != "" || os.Getenv("MONDAY_API_TOKEN") != "" {
		return config.ResolveToken(cfg, globals.Token, nil)
	}
	if cfg.SecretStore == "" {
		return config.ResolveToken(cfg, "", nil)
	}
	st, err := secrets.Open(cfg.SecretStore, resolveConfigDir())
	if err != nil {
		return "", err
	}
	credential, err := secrets.ReadCredential(st)
	if err != nil {
		return "", err
	}
	return credential.Header(), nil
}
