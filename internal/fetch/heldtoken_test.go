package fetch

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestAHeldTokenIsAskedForOnce asks for a token while another request asks:
// the second gives up at its own deadline, and one that waits long enough
// gets the first's token, which stays until it ends or is refused.
func TestAHeldTokenIsAskedForOnce(t *testing.T) {
	now := time.Now()
	t.Cleanup(secretNow.Set(func() time.Time { return now }))
	h := newHeldToken()
	asked, answer := make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	go func() {
		_, _, err := h.get(context.Background(), func() (string, time.Time, error) {
			close(asked)
			<-answer
			return "one", now.Add(time.Minute), nil
		})
		first <- err
	}()
	<-asked
	never := func() (string, time.Time, error) {
		t.Error("a second token was asked for")
		return "", time.Time{}, nil
	}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := h.get(gone, never); !errors.Is(err, context.Canceled) {
		t.Errorf("a request whose time is over waited on: %v", err)
	}
	close(answer)
	if token, kept, err := h.get(context.Background(), never); token != "one" || !kept || err != nil {
		t.Errorf("the token kept = %q, %v, %v", token, kept, err)
	}
	if err := <-first; err != nil {
		t.Error(err)
	}
	ask := func(token string) func() (string, time.Time, error) {
		return func() (string, time.Time, error) { return token, time.Time{}, nil }
	}
	now = now.Add(time.Minute)
	if token, kept, _ := h.get(context.Background(), ask("two")); token != "two" || kept {
		t.Errorf("after the first token ended = %q, kept %v", token, kept)
	}
	h.forget("one")
	now = now.Add(1000 * time.Hour)
	if token, kept, _ := h.get(context.Background(), never); token != "two" || !kept {
		t.Errorf("a token without an end = %q, kept %v", token, kept)
	}
	h.forget("two")
	if token, kept, _ := h.get(context.Background(), ask("three")); token != "three" || kept {
		t.Errorf("after the token was refused = %q, kept %v", token, kept)
	}
}
