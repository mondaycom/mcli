package cli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mondaycom/mcli/internal/auth"
	"github.com/mondaycom/mcli/internal/config"
	"github.com/mondaycom/mcli/internal/secrets"
	"github.com/spf13/cobra"
)

func setupAuthTest(t *testing.T) string {
	t.Helper()
	old := globals
	globals = GlobalFlags{JSON: true, Config: filepath.Join(t.TempDir(), "config.yaml")}
	t.Cleanup(func() { globals = old })
	t.Setenv("MONDAY_API_TOKEN", "")
	t.Setenv("MCLI_PASSPHRASE", "test-only-passphrase")
	return resolveConfigDir()
}
func runAuthTestCommand(cmd *cobra.Command, input string, args ...string) (string, string, error) {
	var out, progress bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&progress)
	cmd.SetIn(strings.NewReader(input))
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), progress.String(), err
}

func TestOAuthLoginLifecycle(t *testing.T) {
	dir := setupAuthTest(t)
	var exchanges, opens atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		exchanges.Add(1)
		_ = r.ParseForm()
		if r.Form.Get("client_id") != "user-app" || r.Form.Get("client_secret") != "stdin-secret" {
			t.Error("app credentials not passed")
		}
		_, _ = io.WriteString(w, `{"access_token":"access-value","refresh_token":"refresh-value","token_type":"Bearer","expires_in":3600}`)
	}))
	defer provider.Close()
	oldProvider, oldOpen := browserOAuth, openLoginBrowser
	browserOAuth = func() auth.OAuth { o := auth.Monday(); o.TokenURL = provider.URL; return o }
	openLoginBrowser = func(target string) error {
		opens.Add(1)
		u, _ := url.Parse(target)
		q := u.Query()
		resp, err := http.Get(q.Get("redirect_uri") + "?" + url.Values{"state": {q.Get("state")}, "iss": {"https://auth.monday.com"}, "status": {"success"}, "code": {"test-code"}}.Encode())
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}
	t.Cleanup(func() { browserOAuth = oldProvider; openLoginBrowser = oldOpen })
	out, progress, err := runAuthTestCommand(newAuthLoginCmd(), "stdin-secret\r\n", "--client-id", "user-app", "--secret-stdin", "--store", "file")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"method":"oauth"`) || !strings.Contains(progress, "Callback: http://localhost:") {
		t.Fatal("missing login result")
	}
	for _, secret := range []string{"stdin-secret", "access-value", "refresh-value"} {
		if strings.Contains(out+progress, secret) {
			t.Fatal("secret in login output")
		}
		for _, name := range []string{"config.yaml", "credentials.age"} {
			data, readErr := os.ReadFile(filepath.Join(dir, name))
			if readErr != nil {
				t.Fatal(readErr)
			}
			if bytes.Contains(data, []byte(secret)) {
				t.Fatal("plaintext credential on disk")
			}
		}
	}
	_, _, err = runAuthTestCommand(newAuthLoginCmd(), "")
	if err != nil || opens.Load() != 2 || exchanges.Load() != 2 {
		t.Fatalf("stored app reuse failed: %v", err)
	}
	out, _, err = runAuthTestCommand(newAuthStatusCmd(), "")
	if err != nil || !strings.Contains(out, `"expires_at"`) || strings.Contains(out, "access-value") {
		t.Fatal("status missing metadata or leaked secret")
	}
	_, _, err = runAuthTestCommand(newAuthLoginCmd(), "", "--client-id", "different-app")
	if err == nil || opens.Load() != 2 {
		t.Fatal("reused old secret for a different client ID")
	}
	// A failed authorization must preserve the old complete credential.
	st, _ := secrets.Open(config.BackendFile, dir)
	before, err := st.Get()
	if err != nil {
		t.Fatal(err)
	}
	openLoginBrowser = func(target string) error {
		u, _ := url.Parse(target)
		q := u.Query()
		resp, requestErr := http.Get(q.Get("redirect_uri") + "?" + url.Values{"state": {q.Get("state")}, "iss": {"https://auth.monday.com"}, "error": {"access_denied"}}.Encode())
		if requestErr == nil {
			_ = resp.Body.Close()
		}
		return requestErr
	}
	_, _, err = runAuthTestCommand(newAuthLoginCmd(), "replacement-secret", "--secret-stdin")
	if err == nil {
		t.Fatal("denial accepted")
	}
	after, err := st.Get()
	if err != nil || after != before {
		t.Fatal("failed login replaced credential")
	}
	_, _, err = runAuthTestCommand(newAuthLogoutCmd(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.Get(); !isMissingCredential(err) {
		t.Fatal("logout retained credential")
	}
}

func TestLoginInputValidationAndLegacyToken(t *testing.T) {
	dir := setupAuthTest(t)
	for _, tc := range []struct {
		input string
		args  []string
	}{
		{"", []string{"--client-id", "app", "--secret-stdin", "--store", "file"}},
		{strings.Repeat("x", 65537), []string{"--client-id", "app", "--secret-stdin", "--store", "file"}},
		{"", []string{"--callback-port", "-1"}},
		{"", []string{"--token", "test", "--client-id", "app"}},
	} {
		_, _, err := runAuthTestCommand(newAuthLoginCmd(), tc.input, tc.args...)
		if err == nil {
			t.Fatal("invalid input accepted")
		}
	}
	globals.NoInput = true
	_, _, err := runAuthTestCommand(newAuthLoginCmd(), "")
	if err == nil {
		t.Fatal("--no-input launched login")
	}
	globals.NoInput = false
	st, _ := secrets.Open(config.BackendFile, dir)
	if err = st.Put("legacy-token"); err != nil {
		t.Fatal(err)
	}
	if err = config.Save(resolveConfigPath(), config.Config{SecretStore: config.BackendFile}); err != nil {
		t.Fatal(err)
	}
	c, err := secrets.ReadCredential(st)
	if err != nil || c.Header() != "legacy-token" {
		t.Fatal("legacy token unreadable")
	}
	_, _, err = runAuthTestCommand(newAuthLoginCmd(), "", "--token", "replacement-token")
	if err != nil {
		t.Fatal(err)
	}
	c, err = secrets.ReadCredential(st)
	if err != nil || c.Header() != "replacement-token" {
		t.Fatal("API token login broken")
	}
}

func TestCredentialOverridesBypassStore(t *testing.T) {
	setupAuthTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "override" {
			t.Error("override not used")
		}
	}))
	defer server.Close()
	for _, flag := range []bool{false, true} {
		globals.Token = ""
		t.Setenv("MONDAY_API_TOKEN", "override")
		if flag {
			globals.Token = "override"
			t.Setenv("MONDAY_API_TOKEN", "ignored")
		}
		// Even an invalid store backend must not be consulted for explicit overrides.
		client, err := authenticatedHTTPClient(config.Config{SecretStore: "invalid"})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Get(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
}

func TestOAuthRuntimePaths(t *testing.T) {
	dir := setupAuthTest(t)
	var calls atomic.Int32
	var expected atomic.Value
	expected.Store("Bearer runtime-token")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != expected.Load().(string) {
			t.Error("OAuth header missing")
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "__schema") {
			_, _ = io.WriteString(w, minimalIntrospectionJSONForCLI())
			return
		}
		_, _ = io.WriteString(w, `{"data":{"me":{"id":"1","name":"Test","email":"test@example.com","account":{"id":"2","name":"Org"},"teams":[]}}}`)
	}))
	defer server.Close()
	st, _ := secrets.Open(config.BackendFile, dir)
	if err := secrets.WriteCredential(st, secrets.Credential{Method: "oauth", ClientID: "app", ClientSecret: "secret", AccessToken: "runtime-token", RefreshToken: "refresh", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{SecretStore: config.BackendFile, APIURL: server.URL}
	if err := config.Save(resolveConfigPath(), cfg); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runAuthTestCommand(newMeCmd(), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := execQuery(t, `{ me { id } }`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runSchemaCmd(t, dir, "schema", "refresh"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatalf("runtime requests %d", calls.Load())
	}
	// Long-lived clients must reread stored credentials rather than pinning a token.
	client, err := authenticatedHTTPClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := secrets.ReadCredential(st)
	c.AccessToken = "rotated-runtime-token"
	expected.Store("Bearer rotated-runtime-token")
	if err = secrets.WriteCredential(st, c); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, server.URL, strings.NewReader(`{}`))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}
