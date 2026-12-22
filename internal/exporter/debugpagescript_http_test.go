//go:build !select_request_types || request_type_http

package exporter

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The Collectors page's script is JavaScript Node can parse, in every form the
// page takes: at edit and at full, opened on the playground or on a
// configured collector, and with the OTLP tab; and so is the collectors
// page's, which shares its parameter rows. The other tests read the
// script as text; a slip such as a name declared twice would leave the
// page doing nothing, which only parsing it shows.
func TestTheDebugPagesScriptParses(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed: the Collectors page's script is parsed by Node")
	}
	plain := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	withOTLP := otlpDebugServer(t, "http://127.0.0.1:1/v1/metrics", func(c *model.OTLPConfig) {
		c.Logs.Enabled, c.Traces.Enabled = true, true
	})
	scripts := regexp.MustCompile(`(?s)<script>(.*?)</script>`)
	dir := t.TempDir()
	pages := map[string]string{
		"edit":       getPage(t, plain, "/collectors?playground=1"),
		"configured": getPage(t, plain, "/collectors?collector=rooms"),
		"otlp":       getPage(t, withOTLP, "/collectors?collector=rooms"),
		"collectors": getPage(t, plain, "/collectors"),
	}
	plain.SetDebug(DebugFull)
	pages["full"] = getPage(t, plain, "/collectors?collector=rooms")
	for name, page := range pages {
		found := scripts.FindAllStringSubmatch(page, -1)
		if len(found) == 0 {
			t.Fatalf("%s: the page has no script", name)
		}
		for i, m := range found {
			file := filepath.Join(dir, name+string(rune('a'+i))+".js")
			if err := os.WriteFile(file, []byte(m[1]), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(node, "--check", file).CombinedOutput(); err != nil {
				t.Errorf("%s: script %d does not parse: %v\n%s", name, i, err, out)
			}
		}
	}
}
