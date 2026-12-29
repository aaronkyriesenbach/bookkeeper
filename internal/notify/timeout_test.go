package notify

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
)

func TestSendTimeoutIsNotDelivery(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		if _, err := io.Copy(io.Discard, request.Body); err != nil {
			t.Errorf("read request: %v", err)
		}
		<-release
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	client, err := NewClient(config.Apprise{URL: server.URL, Key: "bookkeeper", MaxBodyLength: 8000}, time.UTC)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if client.http.Timeout <= 0 {
		t.Fatalf("default timeout = %v, want positive", client.http.Timeout)
	}
	client.http.Timeout = 50 * time.Millisecond

	delivered, err := client.Send(context.Background(), Digest{Problems: []Problem{{ID: "p", Message: "broken"}}})

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want deadline exceeded", err)
	}
	if len(delivered) != 0 {
		t.Errorf("delivered = %q, want none", delivered)
	}
}
