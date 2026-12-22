package fetch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A panic of a goroutine a trip started does not end the process: it is
// kept and raised on the goroutine that waited, or handed over as the
// goroutine's error and raised from it however the error was wrapped, so
// that the trip panics where its recovery is. The first of several is the
// one raised, one raised already is passed on as it is, and work that
// panics nowhere raises nothing.
func TestAGoroutinesPanicIsTheTripsOwn(t *testing.T) {
	var panicked GoroutinePanics
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			defer panicked.Keep()
			if i > 0 {
				panic(fmt.Sprintf("reading reply %d", i))
			}
		})
	}
	wg.Wait()
	p, ok := testutil.Caught(panicked.Raise).(*GoroutinePanic)
	if !ok || !strings.HasPrefix(p.Error(), "a goroutine of the scrape panicked: reading reply ") {
		t.Fatalf("raised %v", p)
	}
	var none GoroutinePanics
	if recovered := testutil.Caught(none.Raise); recovered != nil {
		t.Errorf("nothing panicked, and %v was raised", recovered)
	}

	short := []int{1}
	err := PanicToError(func() error { _ = short[len(short)+2]; return nil })
	if err == nil || !strings.Contains(err.Error(), "index out of range") {
		t.Fatalf("a panic as an error: %v", err)
	}
	wrapped := fmt.Errorf("listing /srv: %w", errors.Join(errors.New("another"), err))
	if recovered, _ := testutil.Caught(func() { raiseGoroutinePanic(wrapped) }).(error); !errors.Is(recovered, err) {
		t.Errorf("raised %v from the wrapped error, want the panic it carries", recovered)
	}
	if recovered := testutil.Caught(func() { raiseGoroutinePanic(errors.New("connection refused")) }); recovered != nil {
		t.Errorf("an error that carries no panic raised %v", recovered)
	}
	if again := PanicToError(func() error { panic(err) }); !errors.Is(again, err) || !errors.Is(err, again) {
		t.Errorf("a panic raised already became %v", again)
	}
	if err := PanicToError(func() error { return context.Canceled }); !errors.Is(err, context.Canceled) {
		t.Errorf("work's own error became %v", err)
	}
}
