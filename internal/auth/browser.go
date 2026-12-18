package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strconv"
	"time"

	"github.com/mondaycom/mcli/internal/errs"
	"github.com/mondaycom/mcli/internal/secrets"
)

// BrowserOptions configures the short-lived loopback login listener.
type BrowserOptions struct {
	Port      int
	NoBrowser bool
	Progress  io.Writer
	Open      func(string) error
}

// OpenBrowser invokes the platform browser without a shell or runtime dependency.
func OpenBrowser(target string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.CommandContext(ctx, "open", target)
	case "linux":
		cmd = exec.CommandContext(ctx, "xdg-open", target)
	default:
		return fmt.Errorf("browser launch unavailable")
	}
	return cmd.Run()
}

// Login performs authorization code + PKCE. It never persists credentials itself.
func (o OAuth) Login(ctx context.Context, c secrets.Credential, opts BrowserOptions) (secrets.Credential, error) {
	if opts.Port < 0 || opts.Port > 65535 {
		return c, errs.Usage("--callback-port must be between 0 and 65535")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(opts.Port)))
	if err != nil {
		return c, errs.Auth("cannot bind OAuth callback listener; choose another --callback-port")
	}
	defer func() { _ = listener.Close() }()
	redirect := "http://localhost:" + strconv.Itoa(listener.Addr().(*net.TCPAddr).Port) + "/oauth/callback"
	verifier := base64.RawURLEncoding.EncodeToString(randomBytes(32))
	challenge := sha256.Sum256([]byte(verifier))
	state := base64.RawURLEncoding.EncodeToString(randomBytes(32))
	target, err := url.Parse(o.AuthorizeURL)
	if err != nil {
		return c, errs.Internal("invalid authorization endpoint")
	}
	q := target.Query()
	q.Set("response_type", "code")
	q.Set("client_id", c.ClientID)
	q.Set("redirect_uri", redirect)
	q.Set("state", state)
	q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(challenge[:]))
	q.Set("code_challenge_method", "S256")
	target.RawQuery = q.Encode()
	type result struct {
		code string
		err  error
	}
	results := make(chan result, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /oauth/callback", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		if r.Host != "localhost:"+strconv.Itoa(listener.Addr().(*net.TCPAddr).Port) {
			http.Error(w, "Invalid callback host", http.StatusBadRequest)
			return
		}
		values := r.URL.Query()
		if len(values["state"]) != 1 || subtle.ConstantTimeCompare([]byte(values.Get("state")), []byte(state)) != 1 {
			http.Error(w, "Invalid OAuth state", http.StatusBadRequest)
			return
		}
		if values.Get("iss") != issuer {
			http.Error(w, "Invalid OAuth issuer", http.StatusBadRequest)
			return
		}
		var res result
		switch {
		case values.Get("error") != "":
			res.err = errs.Auth("OAuth authorization denied; run 'mcli auth login' to retry")
		case values.Get("status") != "success" || values.Get("code") == "" || len(values["code"]) != 1:
			http.Error(w, "Invalid OAuth callback", http.StatusBadRequest)
			return
		default:
			res.code = values.Get("code")
		}
		select {
		case results <- res:
			_, _ = io.WriteString(w, "Authorization received. Return to your terminal.")
		default:
			http.Error(w, "Callback already received", http.StatusConflict)
		}
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 5 * time.Second}
	defer func() { _ = server.Close() }()
	serveStopped := make(chan struct{})
	go func() { _ = server.Serve(listener); close(serveStopped) }()
	if opts.Progress == nil {
		opts.Progress = io.Discard
	}
	_, _ = fmt.Fprintf(opts.Progress, "Open this URL to authorize mcli:\n%s\nCallback: %s\n", target.String(), redirect)
	if !opts.NoBrowser {
		open := opts.Open
		if open == nil {
			open = OpenBrowser
		}
		if err = open(target.String()); err != nil {
			_, _ = fmt.Fprintln(opts.Progress, "Could not open browser; open the URL above manually.")
		}
	}
	select {
	case <-ctx.Done():
		return c, errs.Interrupted("OAuth login cancelled or timed out; check redirect registration and retry (use --callback-port for a fixed port)")
	case <-serveStopped:
		return c, errs.Auth("OAuth callback listener stopped")
	case res := <-results:
		if res.err != nil {
			return c, res.err
		}
		return o.Exchange(ctx, c, url.Values{"grant_type": {"authorization_code"}, "code": {res.code}, "redirect_uri": {redirect}, "code_verifier": {verifier}})
	}
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	// crypto/rand.Read always fills the slice or terminates on supported Go versions.
	_, _ = rand.Read(b)
	return b
}
