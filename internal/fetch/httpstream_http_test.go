//go:build !select_request_types || request_type_http

package fetch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// An answer that never ends is read until enough messages have come or the
// window has passed, and holds the whole messages alone.
func TestStreamReadsAnAnswerThatNeverEnds(t *testing.T) {
	for _, test := range []struct {
		name, contentType, sent, want string
		stream                        StreamConfig
		timeout                       time.Duration
	}{
		{"events to the count", "text/event-stream", ": hi\n\ndata: 1\n\ndata: 2\n\ndata: 3\n\n", ": hi\n\ndata: 1\n\ndata: 2\n\n", StreamConfig{Messages: 2}, 20 * time.Second},
		{"events to the window", "text/event-stream; charset=utf-8", "data: 1\r\n\r\ndata: 2\r\n\r\ndata: 3\r\n", "data: 1\r\n\r\ndata: 2\r\n\r", StreamConfig{Window: model.Duration(200 * time.Millisecond)}, 20 * time.Second},
		{"lines to the window", "application/json", "{\"a\":1}\n\n{\"a\":2}\n{\"a\":", "{\"a\":1}\n\n{\"a\":2}\n", StreamConfig{Window: model.Duration(200 * time.Millisecond)}, 20 * time.Second},
		{"the scrape's time before the window", "application/json", "{\"a\":1}\n", "{\"a\":1}\n", StreamConfig{Window: model.Duration(time.Minute)}, time.Second},
		{"nothing sent", "text/event-stream", "", "", StreamConfig{Window: model.Duration(100 * time.Millisecond)}, 20 * time.Second},
	} {
		for _, http2 := range []bool{false, true} {
			t.Run(test.name+map[bool]string{false: " HTTP/1.1", true: " HTTP/2"}[http2], func(t *testing.T) {
				gone := make(chan struct{})
				server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", test.contentType)
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, test.sent)
					w.(http.Flusher).Flush()
					<-r.Context().Done()
					close(gone)
				}))
				server.EnableHTTP2 = http2
				if http2 {
					server.StartTLS()
				} else {
					server.Start()
				}
				defer server.Close()
				stream := test.stream
				c := &model.Collector{Name: "watch"}
				c.Request.Type = RequestTypeHTTP
				c.Request.Own = HTTPConfig{Stream: &stream}
				if http2 {
					c.Request.EnableHTTP2 = http2
					c.Request.TLS = model.TLSConfig{InsecureSkipVerify: true}
				}
				if err := (httpRequester{}).Validate(c); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), test.timeout)
				defer cancel()
				r, err := FetchOverHTTP(ctx, server.URL, c, RequestOverrides{})
				if err != nil {
					t.Fatal(err)
				}
				if string(r.Body) != test.want {
					t.Errorf("body %q, want %q", r.Body, test.want)
				}
				if ctx.Err() != nil {
					t.Error("no time was left to decode the answer")
				}
				select {
				case <-gone:
				case <-time.After(5 * time.Second):
					t.Error("the request outlived the scrape")
				}
			})
		}
	}
}

// A message cut anywhere between reads is found all the same.
func TestStreamScannerInPieces(t *testing.T) {
	const body = "\xef\xbb\xbfdata: a\r\ndata: b\r\n\r\n: ping\r\n\r\nid: 1\r\rdata\n\nevent: x\ndata: c\n\ndata: cut"
	for size := 1; size <= len(body); size++ {
		s := streamScanner{events: true}
		for end := size; ; end += size {
			s.scan([]byte(body[:min(end, len(body))]), 0)
			if end >= len(body) {
				break
			}
		}
		if s.messages != 3 || s.whole != strings.Index(body, "data: cut") {
			t.Fatalf("in pieces of %d: %d messages in %d bytes", size, s.messages, s.whole)
		}
	}
}

// streamed makes one request with stream to a server that handler answers.
func streamed(t *testing.T, stream StreamConfig, limit int64, handler http.HandlerFunc) (*HTTPResponse, error) {
	t.Helper()
	server := httptest.NewServer(handler)
	defer server.Close()
	c := &model.Collector{Name: "watch"}
	c.Request.Type = RequestTypeHTTP
	c.Request.Own = HTTPConfig{Stream: &stream}
	c.Limits.MaxResponseBytes = model.ByteSize(limit)
	if err := (httpRequester{}).Validate(c); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	return FetchOverHTTP(ctx, server.URL, c, RequestOverrides{})
}

// An answer the server ends is kept as it came, its last line without an end
// among it, and one of a status the collector does not accept is read whole.
func TestStreamKeepsAnAnswerThatEnds(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusInternalServerError} {
		r, err := streamed(t, StreamConfig{Messages: 2 + status/500}, 0, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "{}\n[]")
		})
		if err != nil || string(r.Body) != "{}\n[]" || r.StatusCode != status {
			t.Errorf("%d: %+v, %v", status, r, err)
		}
	}
	r, err := streamed(t, StreamConfig{Messages: 1}, 0, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "one\ntwo\n")
	})
	if err != nil || string(r.Body) != "one\ntwo\n" {
		t.Errorf("an error's body was cut: %+v, %v", r, err)
	}
}

// Messages past the response limit fail the request, naming the keys to
// change, and a connection that breaks fails it too.
func TestStreamFailures(t *testing.T) {
	_, err := streamed(t, StreamConfig{}, 1024, func(w http.ResponseWriter, r *http.Request) {
		for r.Context().Err() == nil {
			if _, err := io.WriteString(w, "0123456789\n"); err != nil {
				return
			}
		}
	})
	if !errors.Is(err, model.ErrLimitExceeded) || !strings.Contains(err.Error(), "lower request.stream.messages or request.stream.window") {
		t.Errorf("past the limit: %v", err)
	}
	_, err = streamed(t, StreamConfig{}, 0, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "1\n")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
	if err == nil || !strings.Contains(err.Error(), "reading response") {
		t.Errorf("a broken connection: %v", err)
	}
}

// A message larger than the response limit fails the request when the read
// that crosses the limit also completes the messages asked for. Only what
// follows them is not held to it.
func TestStreamHoldsTheLastMessageToTheLimit(t *testing.T) {
	const limit = 1024
	small, large := "data: 1\n\n", "data: "+strings.Repeat("x", limit+limit/2)+"\n\n"
	for _, test := range []struct {
		name, sent, want string
		messages         int
	}{
		{"one message past the limit", large, "", 1},
		{"messages past it together", strings.Repeat("data: "+strings.Repeat("x", limit/2)+"\n\n", 2), "", 2},
		{"more than was asked for", small + large, small, 1},
	} {
		check := func(t *testing.T, body []byte, err error) {
			t.Helper()
			if test.want == "" {
				if !errors.Is(err, model.ErrLimitExceeded) || !strings.Contains(err.Error(), "lower request.stream.messages") {
					t.Errorf("%d bytes and error %v, want the limit's", len(body), err)
				}
				return
			}
			if err != nil || string(body) != test.want {
				t.Errorf("%q, %v, want %q", body, err, test.want)
			}
		}
		t.Run(test.name+" in one read", func(t *testing.T) {
			ctx, stop := context.WithCancelCause(t.Context())
			defer stop(nil)
			resp := &http.Response{Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(test.sent))}
			body, _, _, err := readStream(ctx, stop, resp, StreamConfig{Messages: test.messages, Window: model.Duration(time.Minute)}, limit)
			check(t, body, err)
		})
		for _, http2 := range []bool{false, true} {
			t.Run(test.name+map[bool]string{false: " HTTP/1.1", true: " HTTP/2"}[http2], func(t *testing.T) {
				server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, test.sent)
					w.(http.Flusher).Flush()
					<-r.Context().Done()
				}))
				server.EnableHTTP2 = http2
				server.StartTLS()
				defer server.Close()
				c := &model.Collector{Name: "watch"}
				c.Request.Type = RequestTypeHTTP
				c.Request.EnableHTTP2 = http2
				c.Request.TLS = model.TLSConfig{InsecureSkipVerify: true}
				c.Request.Own = HTTPConfig{Stream: &StreamConfig{Messages: test.messages}}
				c.Limits.MaxResponseBytes = limit
				if err := (httpRequester{}).Validate(c); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				r, err := FetchOverHTTP(ctx, server.URL, c, RequestOverrides{})
				var body []byte
				if r != nil {
					body = r.Body
				}
				check(t, body, err)
			})
		}
	}
}

// What request.stream does not go with is refused at load.
func TestStreamIsRefused(t *testing.T) {
	for want, change := range map[string]func(*model.Collector, *HTTPConfig){
		"stream.messages 10001 is not 1 to 10000": func(_ *model.Collector, own *HTTPConfig) { own.Stream.Messages = 10001 },
		"stream.window must not be negative":      func(_ *model.Collector, own *HTTPConfig) { own.Stream.Window = -1 },
		"method HEAD":                             func(_ *model.Collector, own *HTTPConfig) { own.Method = "head" },
		"decoder.type none":                       func(c *model.Collector, _ *HTTPConfig) { c.Decoder.Type = model.DecoderNone },
		"request.pagination": func(c *model.Collector, own *HTTPConfig) {
			c.Decoder.Type = "json"
			own.Pagination = &model.PaginationConfig{Type: model.PaginationLink, Items: "."}
		},
		"request.then": func(_ *model.Collector, own *HTTPConfig) {
			own.Then = []model.ChainStep{{Name: "second", Path: "/b"}}
		},
	} {
		c := &model.Collector{Name: "watch"}
		c.Request.Type = RequestTypeHTTP
		own := HTTPConfig{Stream: &StreamConfig{}}
		change(c, &own)
		c.Request.Own = own
		if err := (httpRequester{}).Validate(c); err == nil || !strings.Contains(err.Error(), "request.stream") || !strings.Contains(err.Error(), want) {
			t.Errorf("want an error of request.stream holding %q, got %v", want, err)
		}
	}
}
