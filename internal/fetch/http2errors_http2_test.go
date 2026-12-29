//go:build !select_request_types || request_type_http

package fetch

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// The shapes http2errors.go recognises the HTTP/2 client's errors by are those of
// the Go the tests run with: a target that resets a stream, and one that
// says GOAWAY and closes the connection, give errors whose stream is found.
// (The connection error is asked of a real client by
// TestAHealthyRequestIsAnsweredWhenTheRequestThatClosedItsHTTP2ConnectionIsRetriedToo.)
// When this fails after an update of Go, its errors have changed: http2errors.go
// is the one place to follow them.
func TestTheHTTP2ErrorsOfThisGoAreRecognised(t *testing.T) {
	failure := func(server *httptest.Server) error {
		t.Helper()
		transports.reset()
		t.Cleanup(transports.reset)
		c := httpCollector(t, func(c *model.Collector) {
			c.Request.AllowedSchemes = []string{"https"}
			c.Request.TLS.InsecureSkipVerify = true
			c.Request.EnableHTTP2 = true
		})
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		none := 0
		_, err := FetchCollector(ctx, server.URL+"/", c, RequestOverrides{Retry: &model.TargetRetryConfig{Attempts: &none}}, nil)
		if err == nil {
			t.Fatal("the request was answered")
		}
		return err
	}
	found := func(err error, number func(error) (string, bool)) string {
		stream := ""
		redact.WalkErrors(err, func(e error) {
			if id, ok := number(e); ok {
				stream = id
			}
		})
		return stream
	}

	resets := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("demo_value 1\n"))
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}))
	resets.EnableHTTP2 = true
	resets.Config.ErrorLog = log.New(io.Discard, "", 0)
	resets.StartTLS()
	defer resets.Close()
	if err := failure(resets); found(err, http2StreamID) != "1" {
		t.Errorf("the stream of %v (%T) is not found", err, err)
	}

	leaves := httptest.NewUnstartedServer(nil)
	leaves.TLS = &tls.Config{NextProtos: []string{"h2"}, MinVersion: tls.VersionTLS12}
	leaves.Config.ErrorLog = log.New(io.Discard, "", 0)
	leaves.Config.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){"h2": func(_ *http.Server, conn *tls.Conn, _ http.Handler) {
		goAwayAfterARequest(conn)
	}}
	leaves.StartTLS()
	defer leaves.Close()
	if err := failure(leaves); found(err, http2LastStreamID) != "1" {
		t.Errorf("the last stream of %v (%T) is not found", err, err)
	}
}

// goAwayAfterARequest is an HTTP/2 server that reads the first request of a
// connection, answers GOAWAY, naming its stream as the last one, and leaves.
func goAwayAfterARequest(conn *tls.Conn) {
	defer func() { _ = conn.Close() }()
	const settings, headers, goAway = 4, 1, 7
	preface := make([]byte, len("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"))
	if _, err := io.ReadFull(conn, preface); err != nil {
		return
	}
	_, _ = conn.Write([]byte{0, 0, 0, settings, 0, 0, 0, 0, 0})
	for {
		// A frame: the length of its payload in 3 bytes, its type, its
		// flags, and its stream in 4 bytes.
		head := make([]byte, 9)
		if _, err := io.ReadFull(conn, head); err != nil {
			return
		}
		length := int64(binary.BigEndian.Uint32(append([]byte{0}, head[:3]...)))
		if _, err := io.CopyN(io.Discard, conn, length); err != nil {
			return
		}
		if head[3] == headers {
			frame := append([]byte{0, 0, 8, goAway, 0, 0, 0, 0, 0}, head[5:9]...)
			_, _ = conn.Write(append(frame, 0, 0, 0, 0))
			return
		}
	}
}
