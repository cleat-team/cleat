//go:build cgo

package runner

import (
	"context"
	"log/slog"
	"strings"
)

// BracketPrefix is the message prefix of the runner's own step brackets for a nonce (section 5.4). A record that carries it is a carrier, not a
// log access.
func BracketPrefix(nonce string) string { return "cleat-hostcalls/" + nonce + "/" }

// LogHandler is the `log` boundary's one recorder (section 3.5). The runner builds the engine with engine.WithLogger over this handler. It appends an
// access for each record carrying `source=workflow`, the attribute DurableLog sets (engine/durablecalls.go), and leaves out records whose message
// carries the run's bracket prefix, so a bracket never counts as an access and `durable-log`'s own credits come only from a real dispatch.
//
// On replay DurableLog returns before it logs, so the handler sees no record at all: that is `durable-log`'s R.recorded, observed here and nowhere
// else. There is exactly one recorder for the boundary; nothing reads the raw trace to count log accesses.
type LogHandler struct {
	Log    *AccessLog
	Nonce  string
	attrs  []slog.Attr
	groups []string
}

// NewLogHandler records into log for the run with this nonce.
func NewLogHandler(log *AccessLog, nonce string) *LogHandler {
	return &LogHandler{Log: log, Nonce: nonce}
}

// Enabled implements slog.Handler: every level is recorded, so a warning-level line is an access too.
func (h *LogHandler) Enabled(context.Context, slog.Level) bool { return true }

// Handle implements slog.Handler.
func (h *LogHandler) Handle(_ context.Context, r slog.Record) error {
	if strings.HasPrefix(r.Message, BracketPrefix(h.Nonce)) {
		return nil
	}
	workflow := false
	check := func(a slog.Attr) {
		if a.Key == "source" && a.Value.String() == "workflow" {
			workflow = true
		}
	}
	for _, a := range h.attrs {
		check(a)
	}
	r.Attrs(func(a slog.Attr) bool { check(a); return true })
	if workflow && h.Log != nil {
		h.Log.Record("log", "write", r.Message)
	}
	return nil
}

// WithAttrs implements slog.Handler.
func (h *LogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := *h
	next.attrs = append(append([]slog.Attr(nil), h.attrs...), attrs...)
	return &next
}

// WithGroup implements slog.Handler.
func (h *LogHandler) WithGroup(name string) slog.Handler {
	next := *h
	next.groups = append(append([]string(nil), h.groups...), name)
	return &next
}
