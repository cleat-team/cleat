package auditlog

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// hdrEventsNextCursor is the response header that carries the next page's cursor, named as
// cmd/cleat-worker/workflow_list_cursor.go names its own.
const hdrEventsNextCursor = "X-Next-Cursor"

// errReadEvents marks a failure while reading rows (a scan, or an error that ended the row
// loop), as distinct from a statement that could not be run.
var errReadEvents = errors.New("audit events: read rows")

var (
	errEventsCursorMalformed   = errors.New("cursor is not one GET /audit/events issued: pass the X-Next-Cursor of the previous page unchanged")
	errEventsCursorOtherTenant = errors.New("cursor was issued to another tenant: start again without a cursor")
)

// eventsCursor is a position in the answer of GET /audit/events. phase "" is the head;
// "c" resumes the chained rows after seq; "u" resumes the unchained rows after (micros, id).
type eventsCursor struct {
	phase  string
	seq    int64
	micros int64
	id     string
}

// encodeEventsCursor uses the export's form (base64 of colon-separated c:<seq> or
// u:<micros>:<id>, export.go encodeCursor) with the tenant appended as the last field. The
// tenant is a consistency check, so that a cursor kept from one tenant is refused for another
// with a reason; it is not a credential, and the query is scoped by tenant regardless.
func encodeEventsCursor(tenant uuid.UUID, seq *int64, micros int64, id string) string {
	var raw string
	if seq != nil {
		raw = "c:" + strconv.FormatInt(*seq, 10) + ":" + tenant.String()
	} else {
		raw = "u:" + strconv.FormatInt(micros, 10) + ":" + id + ":" + tenant.String()
	}
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// parseEventsCursor returns the position a cursor names; the empty string is the head.
func parseEventsCursor(s string, tenant uuid.UUID) (eventsCursor, error) {
	if s == "" {
		return eventsCursor{}, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return eventsCursor{}, errEventsCursorMalformed
	}
	parts := strings.Split(string(b), ":")
	var c eventsCursor
	var owner string
	switch {
	case len(parts) == 3 && parts[0] == "c":
		seq, perr := strconv.ParseInt(parts[1], 10, 64)
		if perr != nil || seq < 0 {
			return eventsCursor{}, errEventsCursorMalformed
		}
		c, owner = eventsCursor{phase: "c", seq: seq}, parts[2]
	case len(parts) == 4 && parts[0] == "u":
		m, perr := strconv.ParseInt(parts[1], 10, 64)
		if _, uerr := uuid.Parse(parts[2]); perr != nil || uerr != nil {
			return eventsCursor{}, errEventsCursorMalformed
		}
		c, owner = eventsCursor{phase: "u", micros: m, id: parts[2]}, parts[3]
	default:
		return eventsCursor{}, errEventsCursorMalformed
	}
	t, err := uuid.Parse(owner)
	if err != nil {
		return eventsCursor{}, errEventsCursorMalformed
	}
	if t != tenant {
		return eventsCursor{}, fmt.Errorf("%w", errEventsCursorOtherTenant)
	}
	return c, nil
}
