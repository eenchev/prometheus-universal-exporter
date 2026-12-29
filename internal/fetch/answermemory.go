package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
)

// The answers of the trips in progress are counted together, by about how
// much memory they take, and held to a bound taken from the memory the
// exporter may use (SetAnswerMemory). limits.max_response_bytes bounds one
// answer and --probe.max-concurrent the trips, but a trip may hold many
// answers: the pages of a pagination, and those of a fan-out's items, 16 at
// a time. Few trips of large answers could so take more memory than there
// is, which ended the exporter, and every scrape with it. At the bound, a
// trip that needs room waits for it within its deadline, and then fails
// saying so (AnswerMemoryError).
//
// Room is taken at three moments:
//
//   - for a request over HTTP before it is sent, requestBytes, until it is
//     answered (Request). A thousand chains that fan out have 16,000 requests
//     in progress, whose connections alone fill a small container.
//   - for the bytes of an answer, as they are read (Read). An answer that
//     waits stays on its connection, whose window then slows the target.
//     Requests and reading are held to half of the bound, as an answer may
//     come slowly and take its room for long, and what has come of it while it
//     waits takes memory of the system's.
//   - for what is made of it before it is decoded (Work): decodedBytes for
//     each byte. That part is over as fast as the CPU works, so it may take
//     the whole bound and goes before reading.
//
// A trip that keeps its answers decoded while it asks for more, as a
// pagination does, takes its room up to three quarters of the bound (Keep):
// it is closer to its end than one that begins.
//
// Trips that wait for each other's room could wait for ever. So the first in
// line, of the oldest trip and of its items the first, is let through over
// the bound when those that do not wait hold next to nothing, and waiting for
// them would not make room. One trip that needs more than the bound by
// itself is therefore answered as it was, alone, and its fan-out goes on an
// item at a time.
//
// The counts are estimates. What is not counted is small beside an answer
// (headers, idle connections) or bounded elsewhere (the response
// cache, the Python workers).

const (
	// decodedBytes is about how many bytes a byte of an answer takes once it
	// is decoded and transformed, beside the answer itself. Objects of short
	// fields take 4 to 8; of an answer of nothing but structure it is more.
	decodedBytes = 6
	// requestBytes is about what a request in progress takes: its goroutines,
	// its connection's buffers and itself.
	requestBytes = 32 << 10
	// firstAnswerRoom is the first room taken for an answer of unknown
	// length; it doubles as the answer comes.
	firstAnswerRoom = 8 << 10
	// answerMemoryDefault is the bound until SetAnswerMemory sets one.
	answerMemoryDefault = 1 << 30
)

// answerMemory counts what the answers of the trips in progress take.
type answerMemory struct {
	mu sync.Mutex
	// most is the bound, held what is taken, and running the part of held
	// that belongs to holds that do not wait.
	most, held, running int64
	// trips numbers the trips, in the order they came.
	trips uint64
	// waiting are those that wait, by what for, oldest trip first.
	waiting [answerLines][]*answerWait
	failed  uint64
}

// What room is waited for, in the order it is given.
const (
	answerWork = iota
	answerKeep
	answerRead
	answerLines
)

// answerWait is a hold's wait for bytes of room; granted is closed once it
// has them.
type answerWait struct {
	hold    *AnswerHold
	bytes   int64
	granted chan struct{}
}

var answers = answerMemory{most: answerMemoryDefault}

// SetAnswerMemory bounds what the answers of the trips in progress take to
// most bytes, until restore is called.
func SetAnswerMemory(most int64) (restore func()) {
	answers.mu.Lock()
	defer answers.mu.Unlock()
	before := answers.most
	answers.most = most
	answers.grantLocked()
	return func() { SetAnswerMemory(before) }
}

// AnswerMemoryCounts are about how many bytes the answers of the trips in
// progress take, the most they may, how many waits for room there are, and
// how many ended without.
func AnswerMemoryCounts() (held, most int64, waiting int, failed uint64) {
	answers.mu.Lock()
	defer answers.mu.Unlock()
	for _, line := range answers.waiting {
		waiting += len(line)
	}
	return answers.held, answers.most, waiting, answers.failed
}

// ErrAnswerMemory is what an AnswerMemoryError is.
var ErrAnswerMemory = errors.New("too much memory taken by answers")

// AnswerMemoryError is the failure of a trip that found no room for its
// answer in time. It says nothing of the target.
type AnswerMemoryError struct {
	most int64
	err  error
}

func (e *AnswerMemoryError) Error() string {
	return fmt.Sprintf("the answers of the scrapes in progress take about as much memory as the exporter gives them, %d bytes, and there was no room for this one in time: %v; give the exporter more memory, or scrape fewer targets with large answers at once", e.most, e.err)
}

func (e *AnswerMemoryError) Unwrap() error { return e.err }

// Is says the error is ErrAnswerMemory.
func (e *AnswerMemoryError) Is(target error) bool { return target == ErrAnswerMemory }

// AnswerHold is what the answers of a trip, or of a part of one, take. A nil
// hold counts nothing and never waits, as for a login's request or a test's.
type AnswerHold struct {
	// trip and part are the hold's place in line.
	trip, part uint64
	parent     *AnswerHold
	held       int64
	// waits and parts are the hold's waits and its open parts. While it has
	// either it does not run: it gives nothing back until they end.
	waits, parts int
	// keeps says the trip keeps answers decoded while it asks for more.
	keeps bool
}

type answerHoldKey struct{}

// HoldAnswers begins to count the answers of a trip, whose requests are made
// with the context returned. The hold is to be released when the trip ends.
func HoldAnswers(ctx context.Context) (context.Context, *AnswerHold) {
	answers.mu.Lock()
	answers.trips++
	h := &AnswerHold{trip: answers.trips}
	answers.mu.Unlock()
	return context.WithValue(ctx, answerHoldKey{}, h), h
}

// answerHoldOf is the hold the answers of ctx's requests are counted in.
func answerHoldOf(ctx context.Context) *AnswerHold {
	h, _ := ctx.Value(answerHoldKey{}).(*AnswerHold)
	return h
}

// HoldAnswerPart begins to count apart the answers of one of the requests a
// trip makes at once, number of them. The part is to be released once
// nothing of its answers is used any more.
func HoldAnswerPart(ctx context.Context, number int) (context.Context, *AnswerHold) {
	h := answerHoldOf(ctx)
	if h == nil {
		return ctx, nil
	}
	part := &AnswerHold{trip: h.trip, part: uint64(max(number, 0)) + 1, parent: h}
	answers.mu.Lock()
	answers.changeLocked(h, func() { h.parts++ })
	answers.mu.Unlock()
	return context.WithValue(ctx, answerHoldKey{}, part), part
}

// Request takes room for a request about to be sent, which done gives back.
func (h *AnswerHold) Request(ctx context.Context) (done func(), err error) {
	if err := h.Read(ctx, requestBytes); err != nil {
		return nil, err
	}
	return func() { h.Add(-requestBytes) }, nil
}

// Read takes room for bytes of an answer about to be read.
func (h *AnswerHold) Read(ctx context.Context, bytes int64) error {
	if h != nil && h.keeps {
		return h.take(ctx, bytes, answerKeep)
	}
	return h.take(ctx, bytes, answerRead)
}

// Keep takes room for what is made of an answer of size bytes that is decoded
// and kept while the trip asks for more, which then goes before the requests
// and answers of trips that keep none.
func (h *AnswerHold) Keep(ctx context.Context, size int) error {
	if h != nil {
		h.keeps = true
	}
	return h.take(ctx, int64(size)*decodedBytes, answerKeep)
}

// Work takes room for what is made of an answer of size bytes that is about
// to be decoded.
func (h *AnswerHold) Work(ctx context.Context, size int) error {
	return h.take(ctx, int64(size)*decodedBytes, answerWork)
}

// RoomToDecode is Work of ctx's trip, for a request type that decodes an
// answer itself.
func RoomToDecode(ctx context.Context, size int) error {
	return answerHoldOf(ctx).Work(ctx, size)
}

// Add counts bytes, negative ones when they are given back, without a wait.
func (h *AnswerHold) Add(bytes int64) {
	if h == nil || bytes == 0 {
		return
	}
	answers.mu.Lock()
	defer answers.mu.Unlock()
	answers.addLocked(h, bytes)
	if bytes < 0 {
		answers.grantLocked()
	}
}

// Settle has the hold count bytes, whatever it counted before.
func (h *AnswerHold) Settle(bytes int64) {
	if h == nil {
		return
	}
	answers.mu.Lock()
	defer answers.mu.Unlock()
	answers.addLocked(h, bytes-h.held)
	answers.grantLocked()
}

// Release gives back all the hold has, and ends it.
func (h *AnswerHold) Release() {
	if h == nil {
		return
	}
	answers.mu.Lock()
	defer answers.mu.Unlock()
	answers.addLocked(h, -h.held)
	if h.parent != nil {
		answers.changeLocked(h.parent, func() { h.parent.parts-- })
		h.parent = nil
	}
	answers.grantLocked()
}

// take takes bytes of room, waiting for them in line within ctx.
func (h *AnswerHold) take(ctx context.Context, bytes int64, what int) error {
	if h == nil || bytes <= 0 {
		return nil
	}
	b := &answers
	line := &b.waiting[what]
	b.mu.Lock()
	w := &answerWait{hold: h, bytes: bytes, granted: make(chan struct{})}
	at, _ := slices.BinarySearchFunc(*line, h, func(x *answerWait, h *AnswerHold) int {
		// After those of the same place, which came first.
		if x.hold.trip < h.trip || x.hold.trip == h.trip && x.hold.part <= h.part {
			return -1
		}
		return 1
	})
	*line = slices.Insert(*line, at, w)
	b.changeLocked(h, func() { h.waits++ })
	b.grantLocked()
	b.mu.Unlock()
	select {
	case <-w.granted:
		return nil
	case <-ctx.Done():
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	select {
	case <-w.granted:
		// Granted as the context ended: it goes on, and ends where it next
		// looks at the context, as it would have without a wait.
		return nil
	default:
	}
	*line = slices.DeleteFunc(*line, func(x *answerWait) bool { return x == w })
	b.changeLocked(h, func() { h.waits-- })
	b.failed++
	b.grantLocked()
	return &AnswerMemoryError{most: b.most, err: ctx.Err()}
}

// runs says whether the hold gives back what it has without another's doing.
func (h *AnswerHold) runs() bool { return h.waits == 0 && h.parts == 0 }

// changeLocked makes a change to h, keeping running in step.
func (b *answerMemory) changeLocked(h *AnswerHold, change func()) {
	if h.runs() {
		b.running -= h.held
	}
	change()
	if h.runs() {
		b.running += h.held
	}
}

func (b *answerMemory) addLocked(h *AnswerHold, bytes int64) {
	b.changeLocked(h, func() { h.held += bytes })
	b.held += bytes
}

// grantLocked lets through those first in line there is room for: decoding
// within the whole bound, keeping within three quarters of it and reading
// within half. Nothing is read while decoding waits, or reading could take
// the room each time.
func (b *answerMemory) grantLocked() {
	for what := range b.waiting {
		most := b.most / 4 * int64(4-what)
		for line := &b.waiting[what]; len(*line) > 0; {
			if !b.mayLocked((*line)[0], most) {
				return
			}
			b.letLocked(line)
		}
	}
}

// mayLocked says whether w may have its room within most: there is room, or
// so little is held by those that do not wait that there will be none.
func (b *answerMemory) mayLocked(w *answerWait, most int64) bool {
	return b.held+w.bytes <= most || b.running <= b.most/16
}

func (b *answerMemory) letLocked(line *[]*answerWait) {
	w := (*line)[0]
	(*line)[0] = nil
	*line = (*line)[1:]
	if len(*line) == 0 {
		*line = nil
	}
	b.changeLocked(w.hold, func() { w.hold.waits-- })
	b.addLocked(w.hold, w.bytes)
	close(w.granted)
}

// countedReader takes room for an answer of unknown length as it is read.
type countedReader struct {
	ctx  context.Context
	r    io.Reader
	hold *AnswerHold
	// most is the most that is read, read what was, and taken the room it has.
	most, read, taken int64
}

func (r *countedReader) Read(p []byte) (int, error) {
	if r.read >= r.taken && r.taken < r.most {
		more := min(max(r.taken, firstAnswerRoom), r.most-r.taken)
		if err := r.hold.Read(r.ctx, more); err != nil {
			return 0, err
		}
		r.taken += more
	}
	n, err := r.r.Read(p)
	r.read += int64(n)
	return n, err
}

// readCounted reads a body with read, which is given a reader of it, once
// there is room for it in ctx's hold: the length declared, or without one as
// the body comes. The hold then counts what was read.
func readCounted(ctx context.Context, body io.Reader, limit, declared int64, read func(io.Reader) ([]byte, error)) ([]byte, error) {
	hold := answerHoldOf(ctx)
	if hold == nil {
		return read(body)
	}
	counted := &countedReader{ctx: ctx, r: body, hold: hold, most: limit + 1}
	if declared > 0 {
		counted.taken = min(declared, limit, maxFirstBodyBuffer)
		if err := hold.Read(ctx, counted.taken); err != nil {
			return nil, err
		}
	}
	got, err := read(counted)
	hold.Add(int64(len(got)) - counted.taken)
	return got, err
}

// answerSize is about how many bytes a response holds, and the size of what
// of it is decoded at once.
func answerSize(r *HTTPResponse) (held int64, decoded int) {
	if r.Directory == nil {
		return int64(len(r.Body)), len(r.Body)
	}
	for _, file := range r.Directory.Files {
		if file.Response != nil {
			decoded = max(decoded, len(file.Response.Body))
		}
	}
	return r.Directory.Bytes, decoded
}

// HoldForDecoding has h count response, the trip's answer, in place of what
// the requests for it took, and takes the room to decode it.
func (h *AnswerHold) HoldForDecoding(ctx context.Context, response *HTTPResponse) error {
	held, decoded := answerSize(response)
	h.Settle(held)
	return h.Work(ctx, decoded)
}
