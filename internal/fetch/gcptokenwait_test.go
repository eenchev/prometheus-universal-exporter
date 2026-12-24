package fetch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A request that waits for the token another one asks for waits no longer
// than its own deadline, and one that asks later takes the token that came.
func TestAWaitForAGoogleTokenEndsAtTheRequestsDeadline(t *testing.T) {
	asked, answer := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(asked) // a second request would close it twice, and fail
		<-answer
		_, _ = w.Write([]byte(`{"access_token": "one", "expires_in": 3600}`))
	}))
	t.Cleanup(server.Close)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	client, err := secretClient(model.TLSConfig{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	tokens := newGCPTokens("", GCPMonitoringReadScope, client)
	done := make(chan error, 1)
	go func() { _, _, err := tokens.Token(context.Background()); done <- err }()
	<-asked
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := tokens.Token(ctx); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "waiting for the access token") {
		t.Errorf("the wait ended with %v", err)
	}
	close(answer)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if token, kept, err := tokens.Token(context.Background()); token != "one" || !kept || err != nil {
		t.Errorf("then %q, %v, %v", token, kept, err)
	}
}
