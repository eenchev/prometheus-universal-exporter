package fetch

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A panic in a trip is recovered where the trip's goroutine starts. A
// probe's flight and a static target's scrape answer it as a scrape that
// panicked and log it, and the exporter keeps serving. Goroutines the fetch
// starts itself are outside that recovery:
//   - the servers of an ntp scrape and the addresses of an icmp one, asked
//     at once;
//   - the reader of an ICMP socket;
//   - the ports of a tcp check;
//   - the requests of a kubernetes scrape and of a gcpmonitoring one, the
//     items of a chain's fan-out, and the brokers of a kafka scrape, asked
//     at once;
//   - the read of a file or a directory and the run of a command over SSH,
//     which a deadline may leave behind;
//   - a login and a gRPC reflection question, shared by the requests
//     waiting for them.
//
// A panic there, in code that reads a target's answer, would end the
// process, along with every other scrape, every token and every result
// served stale.
//
// Each such goroutine recovers its panic, logs it with its own stack, and
// hands it to the trip. GoroutinePanics keeps it for the goroutine that
// waits for the others, and raises it there. PanicToError turns it into
// the error of work whose goroutine hands over an error, and
// FetchCollector raises that on the trip's goroutine. Either way the trip
// panics where its recovery is, and is answered and counted as a panic.

// GoroutinePanic is the panic of a goroutine a trip started, as the value
// the trip panics with and as the error that carries it there.
type GoroutinePanic struct {
	text string
}

func (p *GoroutinePanic) Error() string {
	return "a goroutine of the scrape panicked: " + p.text
}

// RecoveredPanic logs a panic recovered by a goroutine of a trip, with the
// goroutine's stack, which the trip's own recovery no longer has. It
// returns the panic to be raised on the trip's goroutine. Its text is cut
// like any failure's, since a panic says whatever its code had at hand.
func RecoveredPanic(recovered any) *GoroutinePanic {
	// One raised here already, by a goroutine that waited for others, is
	// logged and is passed on as it is.
	if p, ok := recovered.(*GoroutinePanic); ok {
		return p
	}
	p := &GoroutinePanic{text: model.CutTo(fmt.Sprint(recovered), model.MaxFailureBytes, false)}
	slog.Default().Error("a goroutine of a scrape panicked", "panic", p.text, "stack", string(debug.Stack()))
	return p
}

// GoroutinePanics keeps the first panic of the goroutines a trip waits
// for. Its zero value is ready to use.
type GoroutinePanics struct {
	mu    sync.Mutex
	first *GoroutinePanic
}

// Keep recovers the panic of the goroutine it is deferred in, directly, and
// keeps it for raise.
func (k *GoroutinePanics) Keep() {
	if recovered := recover(); recovered != nil {
		k.Hold(recovered)
	}
}

// Hold keeps a panic a goroutine recovered itself, when it has more to do
// about it than keep does.
func (k *GoroutinePanics) Hold(recovered any) {
	p := RecoveredPanic(recovered)
	k.mu.Lock()
	if k.first == nil {
		k.first = p
	}
	k.mu.Unlock()
}

// Raise panics, on the goroutine that waited for the others, with the
// panic kept, if one was.
func (k *GoroutinePanics) Raise() {
	k.mu.Lock()
	p := k.first
	k.mu.Unlock()
	if p != nil {
		panic(p)
	}
}

// PanicToError is work's error, or work's panic as one, for a goroutine
// whose error is what it hands the trip.
func PanicToError(work func() error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = RecoveredPanic(recovered)
		}
	}()
	return work()
}

// raiseGoroutinePanic panics with the goroutine's panic err carries, if it
// carries one, however it was wrapped on its way.
func raiseGoroutinePanic(err error) {
	if p, ok := errors.AsType[*GoroutinePanic](err); ok {
		panic(p)
	}
}
