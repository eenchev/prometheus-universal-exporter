package main

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocator"
	"github.com/eenchev/prometheus-universal-exporter/internal/decode"
	"github.com/eenchev/prometheus-universal-exporter/internal/exporter"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// appendRuntimeMetrics is the allocator's runtime group: the go_ and
// process_ series, as an exporter publishes them.
func appendRuntimeMetrics(b []byte) []byte {
	return exporter.AppendMetricsText(b, exporter.RuntimeMetrics())
}

// otlpExport sends the allocator's /metrics over OTLP every interval of the
// self-metrics file's otlp block, and counts how that goes.
type otlpExport struct {
	cfg     model.OTLPConfig
	started time.Time
	logger  *slog.Logger
	gather  func() ([]byte, error)
	send    func(ctx context.Context, cfg model.OTLPConfig, metrics []model.Metric, started time.Time) (int, error)

	mu     sync.Mutex
	status allocator.OTLPExportStatus
	failed bool
}

func newOTLPExport(cfg model.OTLPConfig, alloc *allocator.Allocator, logger *slog.Logger) *otlpExport {
	return &otlpExport{cfg: cfg, started: time.Now(), logger: logger, send: exporter.ExportOwnMetrics,
		gather: func() ([]byte, error) {
			var b bytes.Buffer
			err := alloc.WriteMetrics(&b)
			return b.Bytes(), err
		}}
}

// Status is the export's counts, for the otlp group and the status page.
func (e *otlpExport) Status() allocator.OTLPExportStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status
}

// run exports every interval until ctx ends, then once more, within the
// timeout, so the last numbers reach the collector.
func (e *otlpExport) run(ctx context.Context) {
	ticker := time.NewTicker(time.Duration(e.cfg.Interval))
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			last, cancel := context.WithTimeout(context.Background(), time.Duration(e.cfg.Timeout))
			e.once(last)
			cancel()
			return
		case <-ticker.C:
			e.once(ctx)
		}
	}
}

// once makes one export. A failure is logged once until an export succeeds
// again, as the exporter's are.
func (e *otlpExport) once(ctx context.Context) {
	text, err := e.gather()
	var metrics []model.Metric
	if err == nil {
		metrics, err = decode.ParseExposition(text)
	}
	points := 0
	if err == nil {
		points, err = e.send(ctx, e.cfg, metrics, e.started)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	e.status.LastAttempt = now
	e.status.Points += uint64(max(points, 0)) //nolint:gosec // G115: points is never negative
	if err != nil {
		e.status.Failures++
		e.status.LastError = fetch.RedactText(err.Error())
		if !e.failed {
			e.failed = true
			e.logger.Warn("the OTLP export of the allocator's own metrics failed; it is tried again every interval", "endpoint", fetch.RedactURLString(e.cfg.Endpoint, fetch.DropQuery), "error", e.status.LastError)
		}
		return
	}
	e.status.Successes++
	e.status.LastSuccess, e.status.LastError = now, ""
	if e.failed {
		e.failed = false
		e.logger.Info("the OTLP export of the allocator's own metrics succeeds again", "endpoint", fetch.RedactURLString(e.cfg.Endpoint, fetch.DropQuery))
	}
}
