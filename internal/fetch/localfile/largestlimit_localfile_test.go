package localfile

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The largest limit that can be written, as someone writes "no limit", reads
// a file whole: the one byte read past
// the limit does not wrap round to a read of nothing.
func TestTheLargestResponseLimitReadsAFile(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "up.prom"), []byte("up 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*model.Collector){
		"limits.max_response_bytes": func(c *model.Collector) { c.Limits.MaxResponseBytes = math.MaxInt64 },
	} {
		c := testutil.FileCollector("files", root, "up.prom")
		edit(&c)
		if err := fetch.ValidateRequest(&c); err != nil {
			t.Fatal(err)
		}
		resp, err := fetch.FetchCollector(context.Background(), "", &c, fetch.RequestOverrides{}, nil)
		if err != nil || string(resp.Body) != "up 1\n" {
			t.Errorf("%s: resp=%+v err=%v, want the file whole", name, resp, err)
		}
	}
}
