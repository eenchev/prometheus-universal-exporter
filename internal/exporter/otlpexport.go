package exporter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// OTLPExportLoop exports everything pending every otlp.interval until ctx
// ends. It returns without a last export, which
// is FlushOTLP's to make once the HTTP server has finished its probes.
func (s *Server) OTLPExportLoop(ctx context.Context) {
	s.otlpEvery(ctx, func(cfg model.OTLPConfig) time.Duration {
		if interval := time.Duration(cfg.Interval); interval > 0 {
			return interval
		}
		return 30 * time.Second
	}, func(cfg model.OTLPConfig, interval time.Duration) {
		if !cfg.Enabled || cfg.Endpoint == "" {
			_ = s.drainOTLP()
			return
		}
		// Static targets are scraped on their own intervals
		// (StaticScrapeLoop). An export delivers what the probes and the
		// targets with export_via_otlp queued since the last one. It may
		// retry for up to an interval, so it never runs into the next one.
		s.exportOTLP(ctx, interval)
	})
}

// otlpEvery calls export with the otlp block in force and its interval (as
// intervalOf reads it), one interval after the last call ended, until ctx
// ends. The metrics, log records and spans export loops use it. The interval
// is that of the configuration in force now, not when the wait began. A
// reload, or the first bundle of an exporter in allocator mode, that puts
// another configuration in force wakes the wait. The wait then runs to one
// interval of the new configuration after the last export, and ends at once
// if that is already past. An exporter in allocator mode starts with no
// configuration, whose interval is the default. Otherwise it would make its
// first export that long after its bundle came.
func (s *Server) otlpEvery(ctx context.Context, intervalOf func(model.OTLPConfig) time.Duration, export func(model.OTLPConfig, time.Duration)) {
	last := time.Now()
	for {
		// Asked for before the configuration is read: one put in force
		// after the read wakes the wait.
		installed := s.installs.next()
		timer := time.NewTimer(time.Until(last.Add(intervalOf(s.manager.Get().OTLP))))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-installed:
			timer.Stop()
			continue
		case <-timer.C:
		}
		cfg := s.manager.Get().OTLP
		export(cfg, intervalOf(cfg))
		last = time.Now()
	}
}

// installSignal tells those waiting that a configuration was put in force:
// the channel next returns is closed at the next install.
type installSignal struct {
	mu sync.Mutex
	ch chan struct{}
}

// next is a channel closed when a configuration is next put in force.
func (i *installSignal) next() <-chan struct{} {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.ch == nil {
		i.ch = make(chan struct{})
	}
	return i.ch
}

// installed wakes those waiting on next.
func (i *installSignal) installed() {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.ch != nil {
		close(i.ch)
		i.ch = nil
	}
}

// FlushOTLP makes the last export at shutdown: the metrics probes queued since
// the last export, and a final self-metric snapshot, within otlp.timeout.
// Static targets are not scraped again. With otlp.traces, the spans waiting
// follow, and with otlp.logs, the log records waiting, in what is left of
// otlp.timeout (flushOTLPTraces, flushOTLPLogs).
func (s *Server) FlushOTLP() {
	cfg := s.manager.Get().OTLP
	if !cfg.Enabled || cfg.Endpoint == "" {
		return
	}
	s.logger.Info("sending the last OTLP export before exiting")
	start := time.Now()
	s.exportOTLPOnce(context.Background(), time.Duration(cfg.Timeout), true)
	// The trace export's last and the log export's are within the same
	// otlp.timeout, after the metrics', the log's last, so the lines the
	// others logged go with it.
	s.flushOTLPTraces(cfg, start.Add(time.Duration(cfg.Timeout)))
	s.flushOTLPLogs(cfg, start.Add(time.Duration(cfg.Timeout)))
}

// exportOTLP sends everything pending, with a self-metric snapshot, retrying
// within budget. It sends as many requests as otlp.batch_max_size and
// otlp.batch_max_bytes make of it, one after another. Metrics not delivered
// for a reason worth retrying (a network error, 429, 502, 503, 504, the
// budget running out, or shutdown cutting the export short) are queued again
// for the next export, with those of every request not yet sent, unless a
// newer value of the same series has been queued since. Self-metrics are not
// queued again, since the next export takes a new snapshot, and neither are
// the metrics of requests already delivered. Metrics of a request the
// endpoint refused outright are dropped and counted, since sending them
// again would be refused again. The export goes on with the next request.
func (s *Server) exportOTLP(ctx context.Context, budget time.Duration) {
	s.exportOTLPOnce(ctx, budget, false)
}

// exportOTLPOnce is exportOTLP, and also the last export at shutdown when
// last says so (FlushOTLP). There is no next export then, so the metrics a
// failure would queue again are dropped instead, counted in
// http_exporter_otlp_points_dropped_total and logged as dropped.
//
// It counts as one export in the self-metrics, however many requests it is
// sent in. Its duration is the whole export's, its retries are those of
// every request, and it is a success when the endpoint accepted every request.
func (s *Server) exportOTLPOnce(ctx context.Context, budget time.Duration, last bool) {
	cfg := s.manager.Get().OTLP
	pending := s.drainOTLP()
	if !cfg.Enabled || cfg.Endpoint == "" {
		return
	}
	// The copy keeps the self-metrics out of pending, which may be queued again.
	self := s.selfMetricSet()
	if !cfg.ExponentialHistograms {
		withoutExponential(&self)
	}
	resources := appendToResource(append([]otlpResourceSet(nil), pending...), defaultResourceIdentity(cfg), self)
	start := time.Now()
	deadline := start.Add(budget)
	requests, err := s.otlpRequestsOf(cfg, resources)
	// warned says an accepted request's partialSuccess was logged as a
	// failure, which the export does not end by logging as recovered.
	retries, ok, warned := 0, true, false
	export := otlpExport{started: start}
	// refusedErr is why the endpoint last refused a request, which fails
	// the export without stopping it, for the status page.
	var refusedErr error
	for k := 0; err == nil && k < len(requests.bodies); k++ {
		// A request after the first is only worth starting if it has time
		// to finish; the first is sent as an export of one request always
		// was.
		if k > 0 && time.Until(deadline) < otlpMinAttempt {
			err = fmt.Errorf("the export ran out of time after %d of its %d requests", k, len(requests.bodies))
			pending = requests.from(pending, k)
			break
		}
		var tries int
		var partial otlpPartialSuccess
		export.requests++
		export.points += requests.points[k]
		tries, partial, err = s.deliverOTLP(ctx, cfg, requests.bodies[k], deadline)
		retries += tries
		if err != nil && ctx.Err() != nil {
			// Shutting down: the last export sends these.
			s.requeueOTLP(requests.from(pending, k))
			return
		}
		if err == nil {
			warned = s.otlpAccepted(&export, partial, requests.points[k], tries) || warned
			continue
		}
		if refused, final := errors.AsType[*otlpRefusedError](err); final {
			ok, refusedErr, err = false, err, nil
			s.otlpRefused(refused, requests.of(pending, k), k, len(requests.bodies), tries)
			continue
		}
		// Worth retrying, and out of retries: this request and those after
		// it are what is left to deliver.
		pending = requests.from(pending, k)
	}
	export.duration, export.retries = time.Since(start), retries
	failure := err
	if failure == nil && !ok {
		failure = refusedErr
	}
	s.otlp.record(cfg.Endpoint, export, failure)
	if err == nil {
		if ok && !warned {
			s.failures.recovered(s.logger, otlpMetricsKey, "OTLP export recovered", "endpoint", redactedOTLPEndpoint(cfg.Endpoint))
		}
		return
	}
	if last {
		points := countPoints(pending)
		s.otlp.drop(points, otlpDropShutdown)
		s.logger.Warn("the last OTLP export before exiting failed; its data points are dropped", "error", err, "dropped_points", points, "retries", retries)
		return
	}
	s.requeueOTLP(pending)
	// An endpoint that is down fails every export the same way: the first
	// is logged in full, the repeats as the failure log says, and the
	// export that gets through as recovered.
	s.failures.failed(s.logger, slog.LevelWarn, otlpMetricsKey, "OTLP export failed; its data points are kept for the next export", "export", err, "retries", retries)
}

// otlpMetricsKey is the key the metrics export's failures are remembered
// under in the failure log: there is one metrics export.
var otlpMetricsKey = subjectKey{bytes: subjectBytes(metricExportSubject, "")}

// otlpAccepted notes a request the endpoint took. Where it took the
// request but not all of it, the rejected points would be rejected again,
// so they are dropped and counted like a refused request's: no more than
// the request's points, whatever the endpoint says. What the endpoint said
// is a repeated failure, as the log and trace exports' is, so an endpoint
// that says it of every export is not logged at every export. It says
// whether it logged one.
func (s *Server) otlpAccepted(export *otlpExport, partial otlpPartialSuccess, points, tries int) bool {
	partial.rejected = min(max(partial.rejected, 0), int64(points))
	s.otlp.accept(points - int(partial.rejected))
	switch {
	case partial.rejected > 0:
		export.rejected += partial.rejected
		s.otlp.drop(int(partial.rejected), otlpDropRejected)
		why := partial.message
		if why == "" {
			why = "the OTLP endpoint gave no reason"
		}
		s.failures.failed(s.logger, slog.LevelWarn, otlpMetricsKey, "OTLP endpoint accepted an export but rejected some of its data points; they are dropped", "partial_success", errors.New(why), "rejected_points", partial.rejected, "retries", tries)
	case partial.message != "":
		s.failures.failed(s.logger, slog.LevelWarn, otlpMetricsKey, "OTLP endpoint accepted an export with a warning", "partial_success", errors.New(partial.message))
	default:
		return false
	}
	return true
}

// otlpRefused drops the points of request k of an export of requests that
// the endpoint refused, after tries retries, and logs why.
func (s *Server) otlpRefused(refused *otlpRefusedError, points, k, requests, tries int) {
	s.otlp.drop(points, otlpDropRefused)
	attrs := []any{"status", refused.status, "dropped_points", points, "retries", tries}
	if requests > 1 {
		attrs = append(attrs, "request", k+1, "requests", requests)
	}
	if refused.body != "" {
		attrs = append(attrs, "response_body", refused.body)
	}
	// An endpoint that refuses one export refuses the next the same way: a
	// repeated failure, as the log and trace exports' refusals are.
	if refused.redirect {
		attrs = append(attrs, "location_host", refused.locationText())
		s.failures.failed(s.logger, slog.LevelWarn, otlpMetricsKey, "OTLP endpoint answered a redirect, which is not followed; its data points are dropped; set otlp.endpoint to the URL the export should go to", "refused", refused, attrs...)
		return
	}
	s.failures.failed(s.logger, slog.LevelWarn, otlpMetricsKey, "OTLP endpoint refused an export; its data points are dropped", "refused", refused, attrs...)
}

// requeueOTLP queues undelivered metrics again, except those whose series
// has had a newer value queued since they were drained. Each keeps the
// queue position it was drained with, older than anything queued since, so
// otlp.max_pending_points drops the oldest points first, however many
// exports in a row have failed.
func (s *Server) requeueOTLP(resources []otlpResourceSet) {
	// The keys are made before the lock is taken, as in queueOTLPResource.
	keys := make([][]string, len(resources))
	for r := range resources {
		metrics := resources[r].Set.Metrics
		keys[r] = make([]string, len(metrics))
		for i := range metrics {
			keys[r][i] = otlpPendingKey(&metrics[i])
		}
	}
	s.otlpMu.Lock()
	defer s.otlpMu.Unlock()
	for r, resource := range resources {
		batch := s.pendingBatchLocked(resource.Identity)
		for i, metric := range resource.Set.Metrics {
			key := keys[r][i]
			if _, newer := batch.metrics[key]; !newer {
				s.putPendingLocked(batch, key, pendingMetric{metric: metric, seq: resource.seqs[i]})
			}
		}
	}
	s.capPendingLocked(s.manager.Get().OTLP.MaxPendingPoints)
}
