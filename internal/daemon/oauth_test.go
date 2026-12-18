package daemon

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/mondaycom/mcli/internal/config"
	"github.com/mondaycom/mcli/internal/httpx"
)

func TestWebhookRequestsUseSharedAuthClient(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		want := "Bearer first"
		if n > 1 {
			want = "Bearer rotated"
		}
		if r.Header.Get("Authorization") != want {
			t.Error("daemon pinned stale credential")
		}
		_, _ = io.WriteString(w, `{"data":{"create_webhook":{"id":"42"},"delete_webhook":{"id":"42"}}}`)
	}))
	defer server.Close()
	client := httpx.NewClient("", "test", "2026-07", "")
	var reads atomic.Int32
	client.Transport.(*httpx.RetryTransport).Source = func(context.Context, config.APIToken) (config.APIToken, error) {
		if reads.Add(1) == 1 {
			return "Bearer first", nil
		}
		return "Bearer rotated", nil
	}
	d := New(Config{HTTPClient: client, APIEndpoint: server.URL})
	if _, err := d.createMondayWebhook(t.Context(), "1", "create_item", "https://example.com/hook"); err != nil {
		t.Fatal(err)
	}
	if err := d.deleteMondayWebhook(t.Context(), "42"); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 2 {
		t.Fatal("missing webhook operations")
	}
}
