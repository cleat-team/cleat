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
	// errEventsCursorOtherStream refuses a cursor on a read of the other chain. The two
	// chains number their rows independently, so continuing an access cursor on a domain
	// read would resume the wrong chain at a seq that means something else -- a wrong
	// answer rather than an error. A cursor issued before this upgrade carries no stream;
	// it reads as access, so it is refused here too when the read resolves to domain.
	errEventsCursorOtherStream = errors.New("cursor was issued for another stream: start again without a cursor")
)

// eventsCursor is a position in the answer of GET /audit/events. phase "" is the head;
// "c" resumes the chained rows after seq; "u" resumes the unchained rows after (micros, id).
// stream is the chain this position belongs to ("access" or "domain"), and legacy says the
// position is in the access chain's pre-split `workflow:record_event` rows, which a domain
// read returns as its last phases.
type eventsCursor struct {
	phase  string
	seq    int64
	micros int64
	id     string
	stream string
	legacy bool
}

// encodeEventsCursor uses the export's form (base64 of colon-separated c:<seq> or
// u:<micros>:<id>, export.go encodeCursor) with the tenant and the stream appended.
//
// The tenant is a consistency check, so that a cursor kept from one tenant is refused for
// another with a reason; it is not a credential, and the query is scoped by tenant
// regardless. The stream is what stops a cursor continuing the wrong chain: a legacy phase
// takes an `l` prefix so it cannot be mistaken for the same stream's own chained phase.
func encodeEventsCursor(tenant uuid.UUID, stream string, legacy bool, seq *int64, micros int64, id string) string {
	var raw string
	switch {
	case legacy && seq != nil:
		raw = "lc:" + strconv.FormatInt(*seq, 10) + ":" + tenant.String() + ":" + stream
	case legacy:
		raw = "lu:" + strconv.FormatInt(micros, 10) + ":" + id + ":" + tenant.String() + ":" + stream
	case seq != nil:
		raw = "c:" + strconv.FormatInt(*seq, 10) + ":" + tenant.String() + ":" + stream
	default:
		raw = "u:" + strconv.FormatInt(micros, 10) + ":" + id + ":" + tenant.String() + ":" + stream
	}
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// parseEventsCursor returns the position a cursor names; the empty string is the head.
//
// Every form below exists because a cursor can outlive the code that issued it. The 3-part
// `c:` and 4-part `u:` forms are the ones this endpoint issued before the chain had two
// streams; they carry no stream, and they read as access. The 4-part `c:` and 5-part `u:`
// forms carry the stream. The `lc:`/`lu:` forms are the legacy phases of a domain read, and
// a legacy cursor naming anything but domain is malformed: it can only have come from one.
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
		c, owner = eventsCursor{phase: "c", seq: seq, stream: streamAccess}, parts[2]
	case len(parts) == 4 && parts[0] == "c":
		seq, perr := strconv.ParseInt(parts[1], 10, 64)
		if perr != nil || seq < 0 {
			return eventsCursor{}, errEventsCursorMalformed
		}
		c, owner = eventsCursor{phase: "c", seq: seq, stream: parts[3]}, parts[2]
	case len(parts) == 4 && parts[0] == "u":
		m, perr := strconv.ParseInt(parts[1], 10, 64)
		if _, uerr := uuid.Parse(parts[2]); perr != nil || uerr != nil {
			return eventsCursor{}, errEventsCursorMalformed
		}
		c, owner = eventsCursor{phase: "u", micros: m, id: parts[2], stream: streamAccess}, parts[3]
	case len(parts) == 5 && parts[0] == "u":
		m, perr := strconv.ParseInt(parts[1], 10, 64)
		if _, uerr := uuid.Parse(parts[2]); perr != nil || uerr != nil {
			return eventsCursor{}, errEventsCursorMalformed
		}
		c, owner = eventsCursor{phase: "u", micros: m, id: parts[2], stream: parts[4]}, parts[3]
	case len(parts) == 4 && parts[0] == "lc":
		seq, perr := strconv.ParseInt(parts[1], 10, 64)
		if perr != nil || seq < 0 {
			return eventsCursor{}, errEventsCursorMalformed
		}
		c, owner = eventsCursor{phase: "c", seq: seq, stream: parts[3], legacy: true}, parts[2]
	case len(parts) == 5 && parts[0] == "lu":
		m, perr := strconv.ParseInt(parts[1], 10, 64)
		if _, uerr := uuid.Parse(parts[2]); perr != nil || uerr != nil {
			return eventsCursor{}, errEventsCursorMalformed
		}
		c, owner = eventsCursor{phase: "u", micros: m, id: parts[2], stream: parts[4], legacy: true}, parts[3]
	default:
		return eventsCursor{}, errEventsCursorMalformed
	}
	if c.stream != streamAccess && c.stream != streamDomain {
		return eventsCursor{}, errEventsCursorMalformed
	}
	if c.legacy && c.stream != streamDomain {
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
