//go:build !select_request_types || request_type_http

package allocator

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
)

// A bundle is gzipped for a client that accepts gzip, as the exporter's Go
// client does, and sent as it is to one that does not; both read the same
// bundle.
func TestABundleIsGzippedForAClientThatAcceptsIt(t *testing.T) {
	a, _ := settledAllocator(t, mustLoad(t, writeInputs(t, testConfig, staticTargets(50), "")), "r1", "r2")
	srv := httptest.NewServer(a.Handler(""))
	t.Cleanup(srv.Close)
	want := a.Bundle("r1")
	get := func(encoding string) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+allocapi.BundlePath+"?member=r1", nil)
		if encoding != "" {
			req.Header.Set("Accept-Encoding", encoding)
		}
		// Asking for an encoding itself, the client leaves the body as sent.
		resp, err := (&http.Transport{DisableCompression: true}).RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, body
	}
	resp, plain := get("")
	if resp.Header.Get("Content-Encoding") != "" || len(plain) <= minGzipBytes {
		t.Fatalf("without Accept-Encoding the bundle came %q, %d bytes", resp.Header.Get("Content-Encoding"), len(plain))
	}
	resp, packed := get("gzip, deflate")
	if resp.Header.Get("Content-Encoding") != "gzip" || resp.Header.Get("ETag") != `"`+want.Generation+`"` {
		t.Fatalf("with Accept-Encoding: gzip the bundle came %q, ETag %q", resp.Header.Get("Content-Encoding"), resp.Header.Get("ETag"))
	}
	if len(packed) >= len(plain)/2 {
		t.Errorf("the gzipped bundle is %d bytes, the plain one %d", len(packed), len(plain))
	}
	gz, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		t.Fatal(err)
	}
	unpacked, err := io.ReadAll(gz)
	if err != nil || string(unpacked) != string(plain) {
		t.Fatalf("the gzipped bundle unpacks to another body (%v)", err)
	}
	if resp, _ := get("gzip;q=0, *"); resp.Header.Get("Content-Encoding") != "" {
		t.Error("a client that refuses gzip was sent it")
	}

	// Go's client asks for gzip and unpacks it itself.
	r, err := http.Get(srv.URL + allocapi.BundlePath + "?member=r1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Body.Close() }()
	var b allocapi.Bundle
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || !r.Uncompressed || b.Generation != want.Generation {
		t.Errorf("Go's client read generation %q, uncompressed %v (%v), want %q", b.Generation, r.Uncompressed, err, want.Generation)
	}
}

// The pages are gzipped for a browser too, as each carries the design's
// style and script.
func TestThePagesAreGzippedForABrowser(t *testing.T) {
	a, _ := settledAllocator(t, mustLoad(t, writeInputs(t, testConfig, staticTargets(5), "")), "r1")
	handler := a.Handler("")
	for _, path := range []string{"/", "/?format=fragment&member=r1", EndpointsPath} {
		for _, encoding := range []string{"", "gzip"} {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			r.Header.Set("Accept-Encoding", encoding)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != encoding || w.Header().Get("Vary") != "Accept-Encoding" {
				t.Errorf("%s with Accept-Encoding %q: %d, Content-Encoding %q, Vary %q", path, encoding, w.Code, w.Header().Get("Content-Encoding"), w.Header().Get("Vary"))
			}
		}
	}
}

func TestAcceptsGzip(t *testing.T) {
	for header, want := range map[string]bool{
		"": false, "gzip": true, "GZIP": true, "x-gzip": true, "deflate": false, "*": true,
		"gzip;q=0": false, "gzip;q=0, *": false, "*;q=0, gzip": true, "deflate, gzip;q=0.5": true, "br, *;q=0": false,
	} {
		if got := acceptsGzip(header); got != want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", header, got, want)
		}
	}
}
