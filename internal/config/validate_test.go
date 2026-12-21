package config

import (
	"log/slog"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// Warnings are logged on every start and reload.
func TestWarningsAreLogged(t *testing.T) {
	out := testutil.CaptureLogs(t)
	LogNotices(slog.Default(), "config.yaml", &model.Config{
		Warnings: []string{"collector \"x\" sets no decoder.type"},
	})
	records := testutil.AssertJSONLines(t, out, 1)
	if records[0]["msg"] != "configuration warning" || records[0]["level"] != "WARN" || records[0]["warning"] != "collector \"x\" sets no decoder.type" || records[0]["file"] != "config.yaml" {
		t.Fatalf("warning record=%v", records[0])
	}
}
