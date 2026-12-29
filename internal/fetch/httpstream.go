//go:build !select_request_types || request_type_http

package fetch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// request.stream reads an answer that may never end, such as server-sent
// events or a watch API: the body is read until enough messages have come,
// or the window has passed, or the server ends it, whichever is first. The
// request is then ended and what came is the answer.
//
//	request:
//	  stream:
//	    messages: 20   # stop after this many; no bound when left out
//	    window: 3s     # stop after this long; 5s when left out
//
// A message is an event in a text/event-stream answer, and otherwise a line
// that is not blank. The answer holds whole messages alone: one that was
// still arriving when reading stopped is left out. It is still a pull: no
// connection outlives the scrape.

// StreamConfig is request.stream.
type StreamConfig struct {
	Messages int            `yaml:"messages,omitempty"`
	Window   model.Duration `yaml:"window,omitempty"`
}

const (
	streamMaxMessages   = 10000
	streamDefaultWindow = 5 * time.Second
	streamReadSize      = 16 << 10
)

// errStreamStopped ends the request of a stream that was read long enough.
var errStreamStopped = errors.New("the stream was read for its window")

// validateStream checks request.stream and fills in its window. It runs
// once the method, the pagination and the chain are known.
func validateStream(c *model.Collector) error {
	own := httpRequest(c)
	s := own.Stream
	if s == nil {
		return nil
	}
	at := fmt.Sprintf("collector %q request.stream", c.Name)
	switch {
	case s.Messages < 0 || s.Messages > streamMaxMessages:
		return fmt.Errorf("%s.messages %d is not 1 to %d", at, s.Messages, streamMaxMessages)
	case s.Window < 0:
		return fmt.Errorf("%s.window must not be negative", at)
	case own.Method == http.MethodHead:
		return fmt.Errorf("%s reads a body, which the answer to method HEAD does not have", at)
	case own.Pagination != nil:
		return fmt.Errorf("%s does not go with request.pagination, whose pages end", at)
	case len(own.Then) > 0:
		return fmt.Errorf("%s does not go with request.then", at)
	case c.Decoder.Type == model.DecoderNone:
		return fmt.Errorf("%s reads a body, which decoder.type none does not", at)
	}
	filled := *s
	if filled.Window == 0 {
		filled.Window = model.Duration(streamDefaultWindow)
	}
	own.Stream = &filled
	c.Request.Own = own
	return nil
}

func init() {
	readsHTTPStream = func(c *model.Collector) bool { return httpRequest(c).Stream != nil }
	readHTTPStream = readStreamAnswer
}

// readStreamAnswer reads the body of resp as c's request.stream asks, and
// notes in the timeline how much came and what ended it.
func readStreamAnswer(ctx context.Context, stop context.CancelCauseFunc, c *model.Collector, resp *http.Response, limit int64) (body []byte, readErr, closeErr, err error) {
	body, messages, ended, readErr := readStream(ctx, stop, resp, *httpRequest(c).Stream, limit)
	closeErr = resp.Body.Close()
	switch {
	case errors.Is(readErr, model.ErrLimitExceeded):
		return nil, nil, nil, readErr
	case readErr != nil:
		return nil, readErr, closeErr, nil
	case ended:
		traceOutcomeNote(ctx, fmt.Sprintf(", %d message%s read, stream ended by the server", messages, model.Plural(messages)))
		return body, nil, closeErr, nil
	}
	// Closing a body whose request was ended says only that it was.
	traceOutcomeNote(ctx, fmt.Sprintf(", %d message%s read, stream still open", messages, model.Plural(messages)))
	return body, nil, nil, nil
}

// readStream reads the body of resp, the answer to a request made with ctx,
// which stop ends. ended reports that the server ended the body itself.
func readStream(ctx context.Context, stop context.CancelCauseFunc, resp *http.Response, s StreamConfig, limit int64) (body []byte, messages int, ended bool, err error) {
	// The window ends before the request's deadline does, with time left to
	// decode and transform what came.
	window := time.Duration(s.Window)
	if deadline, ok := ctx.Deadline(); ok {
		window = min(window, time.Until(deadline)*9/10)
	}
	short := window < time.Duration(s.Window)
	// Closing the body would wait for the read it is to end, so the
	// request's context is cancelled.
	timer := time.AfterFunc(window, func() { stop(errStreamStopped) })
	defer timer.Stop()
	scan := streamScanner{events: isEventStream(resp.Header)}
	chunk := make([]byte, streamReadSize)
	for {
		n, readErr := resp.Body.Read(chunk)
		body = append(body, chunk[:n]...)
		scan.scan(body, s.Messages)
		counted := s.Messages > 0 && scan.messages >= s.Messages
		switch {
		// Once the messages asked for have come, they alone are the answer:
		// what the same read brought after them is dropped, and not held to
		// the limit, or it would depend on how the network cut the stream.
		case counted && int64(scan.whole) <= limit:
			stop(errStreamStopped)
			return body[:scan.whole], scan.messages, false, nil
		case counted || int64(len(body)) > limit:
			return nil, 0, false, model.MarkError(fmt.Errorf("the stream's messages are larger than the response limit %d; lower request.stream.messages or request.stream.window, or raise limits.max_response_bytes", limit), model.ErrLimitExceeded)
		case readErr == io.EOF:
			return body, scan.messages, true, nil
		case readErr != nil && errors.Is(context.Cause(ctx), errStreamStopped):
			if short {
				CutShort(ctx)
			}
			return body[:scan.whole], scan.messages, false, nil
		case readErr != nil:
			return nil, 0, false, readErr
		}
	}
}

// isEventStream reports whether an answer's headers say it is server-sent
// events.
func isEventStream(h http.Header) bool {
	ct, _, _ := strings.Cut(h.Get("Content-Type"), ";")
	return strings.EqualFold(strings.TrimSpace(ct), "text/event-stream")
}

// streamScanner finds the whole messages of a body as it grows.
type streamScanner struct {
	events bool
	// line is where the first line not yet scanned starts, and seen how far
	// it was searched for its end.
	line, seen int
	// data is whether the event being read has a data field, without which
	// it is no event: a comment, sent to keep the connection open.
	data bool
	// messages is how many whole messages there are, which end at whole.
	messages, whole int
}

// scan goes on over body, until most messages were found when most is not 0.
func (s *streamScanner) scan(body []byte, most int) {
	for most == 0 || s.messages < most {
		i := s.end(body[s.seen:])
		if i < 0 {
			s.seen = len(body)
			return
		}
		end := s.seen + i
		line := bytes.TrimRight(body[s.line:end], "\r")
		s.line, s.seen = end+1, end+1
		found := false
		switch {
		case !s.events:
			found = len(bytes.TrimSpace(line)) > 0
		case len(line) == 0:
			// The line feed of a CRLF comes here as an empty line too,
			// but only after a carriage return ended a line of its own.
			if end > 0 && body[end] == '\n' && body[end-1] == '\r' {
				continue
			}
			found, s.data = s.data, false
		default:
			name, _, _ := bytes.Cut(line, []byte(":"))
			s.data = s.data || string(bytes.TrimPrefix(name, []byte("\xef\xbb\xbf"))) == "data"
		}
		if found {
			s.messages++
			s.whole = end + 1
		}
	}
}

// end is where the first line of b ends, -1 for nowhere yet. A line of
// server-sent events may end with a carriage return alone.
func (s *streamScanner) end(b []byte) int {
	if s.events {
		return bytes.IndexAny(b, "\r\n")
	}
	return bytes.IndexByte(b, '\n')
}
