//go:build !select_request_types || request_type_sql

package exporter

import (
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A statement_file of an entry of request.statements is a file of the
// server's as one of the request itself is: the playground refuses it, the
// page withholds its path, and Edit a copy leaves it out, a comment in its
// place, the entry's name on the line of its dash wherever the file was
// written. The copy loads in the playground.
func TestAStatementsEntrysFileIsAFileOfTheServers(t *testing.T) {
	path := testutil.WriteFile(t, "jobs.sql", "SELECT 1 AS n")
	document := `name: db
request:
  type: sql
  driver: postgres
  username: metrics
  statements:
    - {statement_file: ` + path + `, name: a}
    - name: b
      statement: SELECT 2 AS n
transform: {type: jq}
metrics:
  - name: n
    expression: .b[0].n
`
	if _, err := config.ParseCollector([]byte(document), refusedOnDebugPage); err == nil || !strings.Contains(err.Error(), "sets request.statements[0].statement_file, which names a file on the server") {
		t.Errorf("the playground: %v", err)
	}
	file := testutil.WriteFile(t, "config.yaml", "collectors:\n  - "+strings.ReplaceAll(strings.TrimSpace(document), "\n", "\n    ")+"\n")
	cfg, err := config.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	shown, err := collectorYAML(&cfg.Collectors[0], nil)
	if err != nil || strings.Contains(shown, path) || !strings.Contains(shown, "statement_file: <redacted>") {
		t.Errorf("shown as %v:\n%s", err, shown)
	}
	text, note, err := copiedCollectorYAML(&cfg.Collectors[0], false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "    - name: a\n      # statement_file dropped: ") || !strings.Contains(note, "request.statements[0].statement_file") {
		t.Errorf("the copy, noted %q:\n%s", note, text)
	}
	if _, err := config.ParseCollector([]byte(text), refusedOnDebugPage); err != nil {
		t.Errorf("the copy does not load: %v", err)
	}
}
