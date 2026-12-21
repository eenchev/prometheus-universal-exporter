package exporter

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The Target Allocator keeps no exporter Server, yet publishes the go_ and
// process_ series every Go program does and sends its own metrics over OTLP,
// as an exporter does (cmd/pue-allocator). These are the exporter's pieces it
// uses: the same series, rendered and sent by the same code.

// RuntimeMetrics are the go_ and process_ series of this process, as the
// exporter's runtime group publishes them (runtimemetrics.go).
func RuntimeMetrics() []model.Metric {
	return append(goMetrics(), processMetrics()...)
}

// AppendMetricsText appends metrics in the Prometheus text format to b, as
// the exporter writes its own.
func AppendMetricsText(b []byte, metrics []model.Metric) []byte {
	return appendMetricSet(b, &model.MetricSet{Metrics: metrics})
}

// ExportOwnMetrics sends metrics, a process's own, to cfg's endpoint in one
// OTLP export: one resource, of otlp.service_name and its resource
// attributes, in as many requests as otlp.batch_max_size and
// otlp.batch_max_bytes allow. Each cumulative point starts at started, the
// process's start, as its counters do. Nothing is retried or queued: the next
// export sends every series again, so a failed one loses only the points of
// its moment. A failed request does not stop the others. It returns the
// points the endpoint took, and the first error.
func ExportOwnMetrics(ctx context.Context, cfg model.OTLPConfig, metrics []model.Metric, started time.Time) (int, error) {
	if len(metrics) == 0 {
		return 0, nil
	}
	now := strconv.FormatInt(time.Now().UnixNano(), 10)
	since := strconv.FormatInt(started.UnixNano(), 10)
	resource := otlpResourceSet{Identity: defaultResourceIdentity(cfg), Set: model.MetricSet{Metrics: metrics}}
	made, _ := otlpResourceMetricsOf(cfg, resource, now, func(model.Metric, string) string { return since }, nil)
	payload := otlpPayload{ResourceMetrics: []otlpResourceMetrics{made}}
	maxPoints, maxBytes := otlpBatchBounds(cfg)
	split, err := splitOTLP(payload, maxPoints, maxBytes)
	if err != nil {
		return 0, fmt.Errorf("encoding the export: %w", err)
	}
	timeout := time.Duration(cfg.Timeout)
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	points, first := 0, error(nil)
	for _, pieces := range split {
		part := otlpPayload{}
		for p, piece := range pieces {
			rm := &payload.ResourceMetrics[piece.resource]
			if p == 0 || pieces[p-1].resource != piece.resource {
				part.ResourceMetrics = append(part.ResourceMetrics, otlpResourceMetrics{Resource: rm.Resource, ScopeMetrics: []otlpScopeMetrics{{Scope: rm.ScopeMetrics[0].Scope}}})
			}
			scope := &part.ResourceMetrics[len(part.ResourceMetrics)-1].ScopeMetrics[0]
			scope.Metrics = append(scope.Metrics, otlpMetricPart(rm.ScopeMetrics[0].Metrics[piece.metric], piece.from, piece.to))
		}
		taken, err := postOwnMetrics(ctx, cfg, part, timeout)
		points += taken
		if err != nil && first == nil {
			first = err
		}
	}
	return points, first
}

// postOwnMetrics sends one request of ExportOwnMetrics: the points the
// endpoint took, and why not all.
func postOwnMetrics(ctx context.Context, cfg model.OTLPConfig, part otlpPayload, timeout time.Duration) (int, error) {
	raw, err := json.Marshal(part)
	if err != nil {
		return 0, fmt.Errorf("encoding the export: %w", err)
	}
	body, err := compressOTLP(raw, cfg.Compression)
	if err != nil {
		return 0, fmt.Errorf("encoding the export: %w", err)
	}
	resp, err := postOTLP(ctx, cfg, cfg.TLS, body, timeout)
	if err != nil {
		return 0, err
	}
	answer, err := otlpAnswerOf(resp, otlpSignalMetrics)
	if err != nil {
		return 0, err
	}
	points := otlpPayloadPoints(part)
	if r := int(answer.partial.rejected); r > 0 {
		return max(points-r, 0), fmt.Errorf("the OTLP endpoint rejected %d of the points: %s", r, answer.partial.message)
	}
	return points, nil
}
