package main

// cleat#4553, slice 2: GET /api/workflows/changes, the change feed's read route (PostgreSQL only, no `wait`).
// docs/reference/change-feed.md is the page a consumer reads; docs/design/change-feed.md is the specification.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
)

// changeFeedUnavailableMessage is the 501 body, in the form of librariesUnavailableMessage. It names both reasons a
// store has no feed.
const changeFeedUnavailableMessage = "this deployment's store cannot read the change feed (a sharded deployment cannot: serving many tenants on a sharded worker is not supported yet, cleat#3606; the change feed is built for PostgreSQL only, so MySQL and SQL Server have none)"

const changeFeedCursorVersion = 1

// changeFeedCursor is the wire form of a position: base64url of JSON. Opaque to a caller. It carries the feed's epoch
// and a hash of the tenant and definition it was issued for, so a cursor handed to another definition or tenant is
// refused rather than read as a position in a feed it is not a position in. The hash is a consistency check and not a
// credential: the read names the tenant in its own statement.
type changeFeedCursor struct {
	V int    `json:"v"`
	X string `json:"x"` // xid8, base 10
	S *int64 `json:"s"` // seq; 0 is valid (it is what `latest` and every non-full page issue), only absence is refused
	E string `json:"e"` // the epoch, as the engine reports it
	H string `json:"h"` // changeFeedCursorHash
}

var errChangeFeedCursorMalformed = errors.New("after is not a cursor this server issued: pass `latest`, or the next of the previous page unchanged")
var errChangeFeedCursorOther = errors.New("after was issued for a different definition or tenant: start again with after=latest")

func changeFeedCursorHash(tenant, defName string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("tenant=%q\ndef_name=%q", tenant, defName)))
	return hex.EncodeToString(sum[:])[:16]
}

func encodeChangeFeedCursor(c engine.ChangeFeedCursor, tenant, defName string) string {
	seq := c.Pos.Seq
	b, _ := json.Marshal(changeFeedCursor{
		V: changeFeedCursorVersion, X: strconv.FormatUint(c.Pos.XID, 10), S: &seq, E: c.Epoch,
		H: changeFeedCursorHash(tenant, defName),
	})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeChangeFeedCursor(raw, tenant, defName string) (engine.ChangeFeedCursor, error) {
	var c changeFeedCursor
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(b, &c) != nil || c.V != changeFeedCursorVersion || c.X == "" || c.S == nil || c.E == "" || c.H == "" {
		return engine.ChangeFeedCursor{}, errChangeFeedCursorMalformed
	}
	xid, err := strconv.ParseUint(c.X, 10, 64)
	if err != nil || *c.S < 0 {
		return engine.ChangeFeedCursor{}, errChangeFeedCursorMalformed
	}
	if c.H != changeFeedCursorHash(tenant, defName) {
		return engine.ChangeFeedCursor{}, errChangeFeedCursorOther
	}
	return engine.ChangeFeedCursor{Epoch: c.E, Pos: engine.ChangeFeedPosition{XID: xid, Seq: *c.S}}, nil
}

// changeFeedAuditDoc is what the audit log records for the route (design Q12). Never the cursor, never state.
type changeFeedAuditDoc struct {
	DefName string `json:"def_name"`
	Limit   int    `json:"limit"`
	After   string `json:"after"` // "latest" or "cursor"
}

type changeFeedWireRow struct {
	RunID           string            `json:"run_id"`
	ChangeSeq       int64             `json:"change_seq"`
	StateVersion    *int64            `json:"state_version"`
	Status          *string           `json:"status"`
	CreatedAt       *time.Time        `json:"created_at"`
	ChangedAt       time.Time         `json:"changed_at"`
	Kind            string            `json:"kind"`
	State           map[string]string `json:"state"`
	StateUnreadable bool              `json:"state_unreadable,omitempty"`
}

func (s *apiServer) writeChangeFeedError(w http.ResponseWriter, status int, msg, detail string) {
	s.writeJSON(w, status, map[string]string{"error": msg, "detail": detail})
}

// handleChangeFeed serves GET /api/workflows/changes?def_name=&after=&limit=.
func (s *apiServer) handleChangeFeed(w http.ResponseWriter, r *http.Request) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	defName := q.Get("def_name")
	if defName == "" {
		s.writeError(w, http.StatusBadRequest, "def_name is required")
		return
	}
	if _, has := q["wait"]; has {
		s.writeError(w, http.StatusBadRequest, "wait is not supported yet (cleat#4553)")
		return
	}
	limit := 100
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 {
		limit = v
	}
	if limit > 1000 {
		limit = 1000
	}
	tenant := s.tenantFor(r)
	rawAfter := q.Get("after")
	var after *engine.ChangeFeedCursor
	afterKind := "cursor"
	switch rawAfter {
	case "":
		s.writeError(w, http.StatusBadRequest, "after is required: pass after=latest to start (then read the list to resync), or the next of the previous page")
		return
	case "latest":
		afterKind = "latest"
	default:
		c, err := decodeChangeFeedCursor(rawAfter, tenant, defName)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		after = &c
	}
	// Noted before any refusal below, so a refused request still records what was asked. Never the cursor value.
	if doc, err := json.Marshal(changeFeedAuditDoc{DefName: defName, Limit: limit, After: afterKind}); err == nil {
		auth.NoteAuditMetadata(r.Context(), string(doc))
	}

	if s.refuseIfAbsentOrInternalDef(w, r, st, defName, fmt.Sprintf("no workflow named %q", defName)) {
		return
	}
	reader, ok := st.(engine.ChangeFeedReader)
	if !ok {
		s.writeError(w, http.StatusNotImplemented, changeFeedUnavailableMessage)
		return
	}
	page, err := reader.ReadChanges(r.Context(), engine.ChangeFeedRead{
		DefName: defName, After: after, Latest: afterKind == "latest", Limit: limit, MaxStateBytes: maxListedStateBytes,
	})
	switch {
	case errors.Is(err, engine.ErrChangeFeedDisabled):
		s.writeChangeFeedError(w, http.StatusConflict, "the change feed is switched off for this database", "change_feed_disabled")
		return
	case errors.Is(err, engine.ErrChangeFeedCursorExpired):
		s.writeChangeFeedError(w, http.StatusGone,
			"the cursor is no longer valid (the feed was reset or restored, the cursor is ahead of it, or it is older than the feed's retention): resync with after=latest, then read the list with include=state, then consume from the cursor `after=latest` returned",
			"change_feed_cursor_expired")
		return
	case err != nil:
		s.writeStoreError(w, r, err)
		return
	}

	redact := wantsRedaction(r)
	out := make([]changeFeedWireRow, 0, len(page.Rows))
	for _, row := range page.Rows {
		wr := changeFeedWireRow{
			RunID: row.RunID, ChangeSeq: row.ChangeSeq, StateVersion: row.StateVersion, Status: row.Status,
			CreatedAt: row.CreatedAt, ChangedAt: row.ChangedAt, Kind: row.Kind, StateUnreadable: row.Unreadable,
		}
		if row.State != nil {
			wr.State = row.State
			if redact {
				wr.State = make(map[string]string, len(row.State))
				for k, v := range row.State {
					wr.State[k] = engine.Redact(v)
				}
			}
		}
		out = append(out, wr)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"changes": out,
		"next":    encodeChangeFeedCursor(page.Next, tenant, defName),
	})
}
