package exporter

import (
	"context"
	"encoding/hex"
	"log/slog"
)

// With --log.trace-id, each line logged during a probe or a static target
// scrape says which: its last attribute on stderr is trace_id, the trace id
// of the probe or the scrape. It is what tells the lines of one probe from
// those of the probes that ran beside it.
//
// The id is that of the trace otlp.traces records (traceLink). With the trace
// export off there is no such trace, and the id is the caller's, from its
// traceparent, or one made for the log alone. A line is written before its
// trace is decided, so on stderr the id says nothing of whether the trace is
// exported.
//
// The id is written by the handler, beneath the tee of the log export, so an
// OTLP log record has no trace_id attribute: its own traceId field says it,
// and only of a trace that was exported (linkedRecord).

// logTraceIDKey is the attribute the id is written as.
const logTraceIDKey = "trace_id"

type logTraceIDContextKey struct{}

// SetLogTraceID has each line logged during a probe or a scrape carry its
// trace id (--log.trace-id).
func (s *Server) SetLogTraceID(on bool) { s.logTraceID = on }

// traceIDForLog is the id the lines of a probe or a scrape carry: that of
// link, its trace, or with none the caller's, or a new one. It is "" without
// --log.trace-id.
func (s *Server) traceIDForLog(link *traceLink, parent traceParent) string {
	if !s.logTraceID {
		return ""
	}
	if link == nil {
		link = newTraceLink(parent)
	}
	return hex.EncodeToString(link.traceID[:])
}

// withLogTraceID returns a context whose lines on stderr carry id; ctx as it
// is when id is "".
func withLogTraceID(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, logTraceIDContextKey{}, id)
}

// traceIDHandler writes the trace id of the context a line is logged with
// (withLogTraceID) as the line's last attribute. A line logged with none is
// written as it is. fixed, when set, is the id of every line: a debug run's
// log is of that run alone.
type traceIDHandler struct {
	slog.Handler
	fixed string
}

func (h traceIDHandler) Handle(ctx context.Context, r slog.Record) error {
	id := h.fixed
	if id == "" && ctx != nil {
		id, _ = ctx.Value(logTraceIDContextKey{}).(string)
	}
	if id != "" {
		// The log export's tee encodes the record it was given, without the
		// attribute.
		r = r.Clone()
		r.AddAttrs(slog.String(logTraceIDKey, id))
	}
	return h.Handler.Handle(ctx, r)
}

func (h traceIDHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

func (h traceIDHandler) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}
