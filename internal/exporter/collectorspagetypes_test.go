package exporter

import (
	"errors"
	"html"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The collectors page asks for the target of a collector of every request
// type the build has as the type names it (fetch.RequestType.TargetHint):
// its label beside the field, and its forms in the field, "(optional)"
// after them when the target may be left out. A type that takes no target
// has a field that says to leave it out, and every other type names its
// target, rather than leaving the page's bare "Target".
func TestTheCollectorsPageAsksForTheTargetOfEveryType(t *testing.T) {
	cfg := &model.Config{}
	for name := range fetch.RequestTypes {
		cfg.Collectors = append(cfg.Collectors, model.Collector{Name: "c_" + name, Request: model.RequestConfig{Type: name}, Transform: model.TransformConfig{Type: "jq"}})
	}
	if len(cfg.Collectors) == 0 {
		t.Fatal("the build has no request type")
	}
	server := NewServer(config.NewManager(cfg, "", testutil.QuietLogger(t)), "python3", testutil.QuietLogger(t))
	for i := range cfg.Collectors {
		c := &cfg.Collectors[i]
		prompt := fetch.TargetPromptOf(c)
		label, hint, field := prompt.Label, prompt.Hint, " required"
		page := probeOnce(t, server, "/collectors?collector="+c.Name, nil).Body.String()
		switch {
		case prompt.None:
			if !strings.Contains(page, `<div id="target-part" hidden>`) || strings.Contains(page, `id="plain-target"`) {
				t.Errorf("the collectors page asks for a target of a %s collector, which takes none", c.Request.Type)
			}
			continue
		case label == "" || hint == "":
			t.Errorf("the %s request type does not name its target", c.Request.Type)
			continue
		case !errors.Is(fetch.CheckTarget(c, "", false), fetch.ErrMissingTarget):
			hint, field = hint+" (optional)", ""
		}
		for _, want := range []string{
			`<label for="target" id="target-label">` + html.EscapeString(label) + `</label>`,
			`<input id="target" type="text" spellcheck="false" placeholder="` + html.EscapeString(hint) + `" autocomplete="off">`,
			`<label for="plain-target">` + html.EscapeString(label) + `</label>`,
			`name="target" placeholder="` + html.EscapeString(hint) + `"` + field + `>`,
		} {
			if !strings.Contains(page, want) {
				t.Errorf("the collectors page does not ask for a %s collector's target as\n%s", c.Request.Type, want)
			}
		}
	}
}
