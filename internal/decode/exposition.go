package decode

import "github.com/eenchev/prometheus-universal-exporter/internal/model"

// ParseExposition reads body, Prometheus text format 0.0.4, into metrics, as
// a collector's prometheus decoder does. The Target Allocator reads its own
// /metrics with it, to send the same series over OTLP (cmd/pue-allocator).
func ParseExposition(body []byte) ([]model.Metric, error) {
	metrics, _, err := parseExpositionReporting(body, promOptions{})
	return metrics, err
}
