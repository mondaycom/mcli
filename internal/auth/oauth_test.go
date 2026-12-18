package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mondaycom/mcli/internal/config"
	"github.com/mondaycom/mcli/internal/errs"
	"github.com/mondaycom/mcli/internal/secrets"
)

func appCredential() secrets.Credential {
	return secrets.Credential{Version: 1, Method: "oauth", ClientID: "test-app", ClientSecret: "test-secret", AccessToken: "old", RefreshToken: "old-refresh", ExpiresAt: time.Now().Add(time.Hour)}
}
func tokenResponse(w http.ResponseWriter) {
	_, _ = io.WriteString(w, `{"access_token":"new","refresh_token":"new-refresh","token_type":"Bearer","expires_in":3600,"scope":"me:read"}`)
}

func TestBrowserPKCEAndCallbackValidation(t *testing.T) {
	for _, fixed := range []bool{false, true} {
		t.Run(fmt.Sprint("fixed=", fixed), func(t *testing.T) {
			port := 0
			if fixed {
				l, err := net.Listen("tcp4", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				port = l.Addr().(*net.TCPAddr).Port
				_ = l.Close()
			}
			var redirect, challenge string
			var calls atomic.Int32
			token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if err := r.ParseForm(); err != nil {
					t.Error(err)
				}
				if r.Form.Get("redirect_uri") != redirect || r.Form.Get("code") != "test-code" || r.Form.Get("client_id") != "test-app" || r.Form.Get("client_secret") != "test-secret" {
					t.Error("incorrect token exchange")
				}
				hash := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
				if base64.RawURLEncoding.EncodeToString(hash[:]) != challenge {
					t.Error("PKCE verifier mismatch")
				}
				tokenResponse(w)
			}))
			defer token.Close()
			provider := Monday()
			provider.TokenURL = token.URL
			result, err := provider.Login(t.Context(), appCredential(), BrowserOptions{Port: port, Open: func(target string) error {
				u, _ := url.Parse(target)
				q := u.Query()
				redirect = q.Get("redirect_uri")
				challenge = q.Get("code_challenge")
				if q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" || q.Get("state") == "" {
					t.Error("missing authorization parameters")
				}
				callback, _ := url.Parse(redirect)
				if callback.Hostname() != "localhost" || callback.Port() == "0" {
					t.Error("redirect must use assigned loopback port")
				}
				if fixed && callback.Port() != strconv.Itoa(port) {
					t.Error("fixed port ignored")
				}
				request := func(state, iss string, want int) {
					values := url.Values{"state": {state}, "iss": {iss}, "status": {"success"}, "code": {"test-code"}}
					resp, requestErr := http.Get(redirect + "?" + values.Encode())
					if requestErr != nil {
						t.Error(requestErr)
						return
					}
					_ = resp.Body.Close()
					if resp.StatusCode != want {
						t.Errorf("callback status %d, want %d", resp.StatusCode, want)
					}
				}
				request("wrong", issuer, 400)
				request(q.Get("state"), "https://attacker.example", 400)
				request(q.Get("state"), issuer, 200)
				return nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			if result.AccessToken != "new" || result.RefreshToken != "new-refresh" || result.Scope != "me:read" || calls.Load() != 1 {
				t.Fatal("incorrect OAuth result")
			}
			if result.ExpiresAt.Before(time.Now().Add(59 * time.Minute)) {
				t.Fatal("expiry not recorded")
			}
			conn, dialErr := net.DialTimeout("tcp", strings.TrimPrefix(redirect, "http://")[:strings.Index(strings.TrimPrefix(redirect, "http://"), "/")], 100*time.Millisecond)
			if dialErr == nil {
				_ = conn.Close()
				t.Fatal("callback listener still running")
			}
		})
	}
}

func TestBrowserDenialAndCancellation(t *testing.T) {
	t.Run("denied", func(t *testing.T) {
		_, err := Monday().Login(t.Context(), appCredential(), BrowserOptions{Open: func(target string) error {
			u, _ := url.Parse(target)
			q := u.Query()
			resp, err := http.Get(q.Get("redirect_uri") + "?" + url.Values{"state": {q.Get("state")}, "iss": {issuer}, "error": {"access_denied"}}.Encode())
			if err != nil {
				return err
			}
			_ = resp.Body.Close()
			return nil
		}})
		if errs.ToExitCode(err) != 3 {
			t.Fatalf("expected AUTH, got %v", err)
		}
	})
	t.Run("no-browser-timeout", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_, err := Monday().Login(ctx, appCredential(), BrowserOptions{NoBrowser: true, Open: func(string) error { t.Error("opened browser"); return nil }})
		if errs.ToExitCode(err) != 130 {
			t.Fatalf("expected interruption, got %v", err)
		}
	})
	t.Run("browser-failure-manual-url", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var output strings.Builder
		_, err := Monday().Login(ctx, appCredential(), BrowserOptions{Progress: &output, Open: func(string) error { cancel(); return fmt.Errorf("launch failed") }})
		if err == nil || !strings.Contains(output.String(), "open the URL above manually") {
			t.Fatal("missing manual fallback")
		}
	})
}

type memoryStore struct {
	mu        sync.Mutex
	raw       config.APIToken
	failWrite bool
}

func (s *memoryStore) Available() error { return nil }
func (s *memoryStore) Get() (config.APIToken, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.raw == "" {
		return "", errs.NotFound("missing")
	}
	return s.raw, nil
}
func (s *memoryStore) Put(v config.APIToken) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failWrite {
		return fmt.Errorf("storage unavailable")
	}
	s.raw = v
	return nil
}
func (s *memoryStore) Delete() error { s.mu.Lock(); defer s.mu.Unlock(); s.raw = ""; return nil }

func TestConcurrentRefreshAndRejectedToken(t *testing.T) {
	var calls atomic.Int32
	token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = r.ParseForm()
		if r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != "old-refresh" {
			t.Error("reused rotated refresh token")
		}
		tokenResponse(w)
	}))
	defer token.Close()
	store := &memoryStore{}
	c := appCredential()
	c.ExpiresAt = time.Now().Add(-time.Minute)
	if err := secrets.WriteCredential(store, c); err != nil {
		t.Fatal(err)
	}
	provider := Monday()
	provider.TokenURL = token.URL
	source := Source{Store: store, Backend: config.BackendFile, Dir: t.TempDir(), OAuth: provider}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			header, err := source.Token(t.Context(), "Bearer old")
			if err != nil || header != "Bearer new" {
				t.Errorf("refresh: %v", err)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("refreshes %d, want 1", calls.Load())
	}
	c, err := secrets.ReadCredential(store)
	if err != nil || c.RefreshToken != "new-refresh" {
		t.Fatal("rotation not persisted")
	}
}

func TestRefreshFailureDoesNotReturnNewToken(t *testing.T) {
	for _, scenario := range []string{"invalid_grant", "write_failure", "malformed", "ambiguous"} {
		t.Run(scenario, func(t *testing.T) {
			var calls atomic.Int32
			token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				switch scenario {
				case "invalid_grant":
					w.WriteHeader(400)
					_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"test-secret old-refresh"}`)
				case "malformed":
					_, _ = io.WriteString(w, `{"access_token":"new"}`)
				case "ambiguous":
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = conn.Close()
				default:
					tokenResponse(w)
				}
			}))
			defer token.Close()
			store := &memoryStore{}
			c := appCredential()
			c.ExpiresAt = time.Now()
			if err := secrets.WriteCredential(store, c); err != nil {
				t.Fatal(err)
			}
			store.failWrite = scenario == "write_failure"
			provider := Monday()
			provider.TokenURL = token.URL
			source := Source{Store: store, Backend: config.BackendFile, Dir: t.TempDir(), OAuth: provider}
			header, err := source.Token(t.Context(), "")
			if err == nil || header != "" || calls.Load() != 1 {
				t.Fatal("failure returned a token or retried")
			}
			if strings.Contains(err.Error(), "test-secret") || strings.Contains(err.Error(), "old-refresh") {
				t.Fatal("secret in error")
			}
			c, _ = secrets.ReadCredential(store)
			if c.AccessToken != "old" {
				t.Fatal("old credential replaced on failure")
			}
		})
	}
}
