package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Each export sends what /metrics serves, parsed, and counts how it went; a
// failure is logged once until an export succeeds again.
func TestTheOTLPExportCountsAndLogsOnce(t *testing.T) {
	var logs bytes.Buffer
	var sent []model.Metric
	fail := errors.New("connection refused")
	var next error
	e := &otlpExport{cfg: model.OTLPConfig{Endpoint: "http://collector:4318/v1/metrics?token=s3cret"}, started: time.Now(), logger: slog.New(slog.NewJSONHandler(&logs, nil)),
		gather: func() ([]byte, error) {
			return []byte("# TYPE pue_allocator_members gauge\npue_allocator_members 2\n# TYPE go_goroutines gauge\ngo_goroutines 9\n"), nil
		},
		send: func(_ context.Context, _ model.OTLPConfig, metrics []model.Metric, _ time.Time) (int, error) {
			sent = metrics
			if next != nil {
				return 0, next
			}
			return len(metrics), nil
		}}
	e.once(context.Background())
	if len(sent) != 2 || sent[0].Name != "pue_allocator_members" || sent[1].Value != 9 {
		t.Fatalf("the export sent %+v", sent)
	}
	next = fail
	e.once(context.Background())
	e.once(context.Background())
	next = nil
	e.once(context.Background())
	st := e.Status()
	if st.Successes != 2 || st.Failures != 2 || st.Points != 4 || st.LastError != "" || st.LastSuccess.IsZero() {
		t.Errorf("the status is %+v", st)
	}
	if n := strings.Count(logs.String(), "export of the allocator's own metrics failed"); n != 1 {
		t.Errorf("the failure is logged %d times, want once: %s", n, logs.String())
	}
	if !strings.Contains(logs.String(), "succeeds again") || strings.Contains(logs.String(), "s3cret") {
		t.Errorf("the logs are %s", logs.String())
	}
}
