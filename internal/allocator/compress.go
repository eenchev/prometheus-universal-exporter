package allocator

import (
	"compress/gzip"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// The bundles, the snapshot and the service discovery answers are JSON of
// YAML and labels, which shrink to a fifth or less gzipped. A bundle holds
// the whole configuration and the member's share of the static targets, and
// is sent again to every replica whose share changes; a snapshot holds every
// target the discovery sources found, and is sent to each follower whenever
// it changes. Go's HTTP client, which the exporter and the peers use, asks
// for gzip and unpacks the answer itself, and so does Prometheus. So these
// answers are gzipped for a client that accepts gzip, once they are larger
// than minGzipBytes, below which gzip's header and the work outweigh what it
// saves. The level is gzip.BestSpeed, as the exporter's --web.gzip-level
// defaults to: an answer is compressed for each request, and the higher
// levels save a few percent more for several times the work.
const minGzipBytes = 1024

// gzipWriters pools the gzip writers: each holds several hundred kilobytes
// of tables, and one made for every answer would be most of what
// compressing it allocates.
var gzipWriters = sync.Pool{New: func() any {
	gz, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed)
	return gz
}}

// writeJSONTo writes v as JSON, as writeJSON does, gzipped when r accepts
// gzip and the answer is larger than minGzipBytes. Headers already set on w,
// such as an ETag, are kept.
func writeJSONTo(w http.ResponseWriter, r *http.Request, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	writeCompressed(w, r, append(body, '\n'))
}

// writeCompressed writes body, gzipped when r accepts gzip and body is larger
// than minGzipBytes. The headers already set on w are kept. The pages are
// written with it too: each carries the design's style and script, about
// 100 KB that shrink to a fifth.
func writeCompressed(w http.ResponseWriter, r *http.Request, body []byte) {
	h := w.Header()
	h.Add("Vary", "Accept-Encoding")
	if len(body) <= minGzipBytes || !acceptsGzip(r.Header.Get("Accept-Encoding")) {
		_, _ = w.Write(body)
		return
	}
	h.Set("Content-Encoding", "gzip")
	gz := gzipWriters.Get().(*gzip.Writer)
	defer gzipWriters.Put(gz)
	gz.Reset(w)
	_, _ = gz.Write(body)
	_ = gz.Close()
}

// acceptsGzip reports whether an Accept-Encoding header allows gzip, named
// or covered by *, with a quality above zero. A named gzip (or x-gzip)
// decides, whatever * says (RFC 9110), so "gzip;q=0, *" refuses it.
func acceptsGzip(header string) bool {
	named, wildcard := -1.0, -1.0
	for part := range strings.SplitSeq(header, ",") {
		coding, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		coding = strings.TrimSpace(coding)
		gzipped := strings.EqualFold(coding, "gzip") || strings.EqualFold(coding, "x-gzip")
		if !gzipped && coding != "*" {
			continue
		}
		quality := 1.0
		for param := range strings.SplitSeq(params, ";") {
			name, value, found := strings.Cut(strings.TrimSpace(param), "=")
			if found && strings.EqualFold(strings.TrimSpace(name), "q") {
				if q, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil {
					quality = q
				}
			}
		}
		if gzipped {
			named = max(named, quality)
		} else {
			wildcard = max(wildcard, quality)
		}
	}
	if named >= 0 {
		return named > 0
	}
	return wildcard > 0
}
