package httpx

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mondaycom/mcli/internal/config"
)

func TestOAuthRefreshReplayOnce(t *testing.T) {
	for _, rejectNew := range []bool{false, true} {
		t.Run(map[bool]string{false: "accepted", true: "rejected"}[rejectNew], func(t *testing.T) {
			var requests, refreshes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				body, _ := io.ReadAll(r.Body)
				if string(body) != "mutation body" {
					t.Error("body changed on replay")
				}
				if r.Header.Get("Authorization") == "Bearer old" || rejectNew {
					w.WriteHeader(401)
					return
				}
				if r.Header.Get("Authorization") != "Bearer new" {
					t.Error("wrong auth header")
				}
			}))
			defer server.Close()
			client := NewClient("", "test", "2026-07", "")
			client.Transport.(*RetryTransport).Source = func(_ context.Context, rejected config.APIToken) (config.APIToken, error) {
				if rejected != "" {
					refreshes.Add(1)
					return "Bearer new", nil
				}
				return "Bearer old", nil
			}
			resp, err := client.Post(server.URL, "application/json", strings.NewReader("mutation body"))
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if requests.Load() != 2 || refreshes.Load() != 1 {
				t.Fatal("unbounded retry or missing replay")
			}
		})
	}
}

func TestAPIToken401NotReplayed(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(401) }))
	defer server.Close()
	client := NewClient("legacy-token", "test", "2026-07", "")
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if requests.Load() != 1 {
		t.Fatal("retried API token")
	}
}
