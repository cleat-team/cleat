package auditlog

import (
	"errors"
	"net/http"
	"time"

	"github.com/cleat-team/cleat/auth"
)

// handleExport handles GET /audit/export: the caller's tenant's audit log as JSON Lines.
//
//	from, to   RFC 3339, inclusive; a malformed value is a 400, not an ignored filter
//	cursor     resume after the record that carried it
//	format     "jsonl" (the only one, and the default)
//	stream     "access" (the default, and what an empty value means) or "domain"; one
//	           export is one chain
//
// Any authenticated caller of the tenant may call it, exactly as GET /audit/events (the
// owner's decision on cleat#2047: cleat has no roles yet, cleat#2169). There is no
// cross-tenant variant over HTTP; an operator uses `cleatctl audit export --all-tenants`.
func (p *Plugin) handleExport(w http.ResponseWriter, r *http.Request) {
	// ok, not tid != uuid.Nil: the seeded default tenant IS the zero UUID, and comparing
	// to it rejects that tenant's own valid API key on every route that does (cleat#2183).
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, http.StatusUnauthorized, "tenant required")
		return
	}
	q := r.URL.Query()
	if f := q.Get("format"); f != "" && f != "jsonl" {
		p.writeError(w, http.StatusBadRequest, `format must be "jsonl"`)
		return
	}
	opts := ExportOptions{Cursor: q.Get("cursor")}
	if s := q.Get("stream"); s != "" {
		stream, err := parseStream(s)
		if err != nil {
			p.writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		opts.Stream = stream
	}
	for name, dst := range map[string]**time.Time{"from": &opts.From, "to": &opts.To} {
		if s := q.Get(name); s != "" {
			t, err := time.Parse(time.RFC3339, s)
			if err != nil {
				p.writeError(w, http.StatusBadRequest, name+" must be an RFC 3339 timestamp")
				return
			}
			*dst = &t
		}
	}
	if opts.From != nil && opts.To != nil && opts.To.Before(*opts.From) {
		p.writeError(w, http.StatusBadRequest, "to is before from")
		return
	}

	started := false
	flusher, _ := w.(http.Flusher)
	lines := 0
	err := ExportTenant(r.Context(), p.db, p.dialect, tid, opts, func(line []byte) error {
		if !started {
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.WriteHeader(http.StatusOK)
			started = true
		}
		if _, err := w.Write(line); err != nil {
			return err
		}
		if lines++; flusher != nil && lines%200 == 0 {
			flusher.Flush()
		}
		return nil
	})
	switch {
	case err == nil:
		if flusher != nil {
			flusher.Flush()
		}
	case !started && errors.Is(err, ErrBadCursor):
		p.writeError(w, http.StatusBadRequest, "cursor is not one this export issued")
	case !started && errors.Is(err, errCursorOtherStream):
		p.writeError(w, http.StatusBadRequest, "cursor was issued for another stream: start again without a cursor")
	case !started && errors.Is(err, ErrExportGap):
		// The log changed under the export before it sent anything (a retention sweep, or a
		// missing row). Nothing was sent, so this can be an ordinary error the client retries.
		p.writeError(w, http.StatusConflict, "the audit log changed while the export was starting; repeat it")
	case !started:
		p.logger.Error("audit-log: export", "tenant", tid, "error", err)
		p.writeError(w, http.StatusInternalServerError, "failed to export audit events")
	default:
		// Records already went out with a 200. Ending the stream cleanly would leave a
		// consumer with something that looks like a complete export, so cut the
		// connection: the transport reports a truncated body, and there is no checkpoint
		// line either. (A client that went away lands here too, and needs no log.)
		if r.Context().Err() == nil {
			p.logger.Error("audit-log: export failed mid-stream", "tenant", tid, "records_sent", lines, "error", err)
		}
		panic(http.ErrAbortHandler)
	}
}

// handleVerify handles GET /audit/verify: recompute the caller's tenant's chains and report
// the first break. A break is a finding, not an HTTP error, so it is a 200 with ok false;
// a 500 means the check could not be made.
//
// With no stream= it checks both chains and answers {ok, chains:{access, domain}}. With
// stream=access|domain it checks that one and answers the old shape plus a `stream` field.
// Each chain is checked against its own retention window, so a domain chain that ages
// faster does not report a floor over rows that had not expired.
func (p *Plugin) handleVerify(w http.ResponseWriter, r *http.Request) {
	// ok, not tid != uuid.Nil: the seeded default tenant IS the zero UUID, and comparing
	// to it rejects that tenant's own valid API key on every route that does (cleat#2183).
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, http.StatusUnauthorized, "tenant required")
		return
	}
	q := r.URL.Query()
	if q.Get("stream") == "" {
		access, err := VerifyChainStream(r.Context(), p.db, p.dialect, tid, streamAccess,
			VerifyOptions{RetentionDays: p.retentionDaysFor(streamAccess)})
		if err != nil {
			p.logger.Error("audit-log: verify", "tenant", tid, "stream", streamAccess, "error", err)
			p.writeError(w, http.StatusInternalServerError, "failed to verify the audit chain")
			return
		}
		domain, err := VerifyChainStream(r.Context(), p.db, p.dialect, tid, streamDomain,
			VerifyOptions{RetentionDays: p.retentionDaysFor(streamDomain)})
		if err != nil {
			p.logger.Error("audit-log: verify", "tenant", tid, "stream", streamDomain, "error", err)
			p.writeError(w, http.StatusInternalServerError, "failed to verify the audit chain")
			return
		}
		p.writeJSON(w, http.StatusOK, struct {
			OK     bool                   `json:"ok"`
			Chains map[string]ChainReport `json:"chains"`
		}{OK: access.OK() && domain.OK(),
			Chains: map[string]ChainReport{streamAccess: access, streamDomain: domain}})
		return
	}
	stream, err := parseStream(q.Get("stream"))
	if err != nil {
		p.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rep, err := VerifyChainStream(r.Context(), p.db, p.dialect, tid, stream,
		VerifyOptions{RetentionDays: p.retentionDaysFor(stream)})
	if err != nil {
		p.logger.Error("audit-log: verify", "tenant", tid, "stream", stream, "error", err)
		p.writeError(w, http.StatusInternalServerError, "failed to verify the audit chain")
		return
	}
	p.writeJSON(w, http.StatusOK, struct {
		OK bool `json:"ok"`
		ChainReport
	}{OK: rep.OK(), ChainReport: rep})
}
