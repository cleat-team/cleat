package engine

import (
	"context"
	"encoding/json"
	"strings"
)

// Caller is the authenticated subject the edge resolved for a request (docs/design/attested-actor.md, row 4): key:<id>, operator:<id>, the OAuth session's subject, or workflow:<run id> for a
// run-to-run delivery. engine does not import auth; the handler converts the subject it read from the request context into a Caller.
type Caller struct {
	Subject string
}

// Document returns the TEXT of the JSON document recorded on the request row and copied, unchanged, onto the history event: {"sub":"<subject>"}.
//
// It returns "" when Subject is empty; every store writes "" as a NULL column and every reader returns it as "" (no caller).
//
// It also returns "" for a subject containing a NUL byte, and records no caller rather than failing the request. encoding/json writes a NUL as the six characters \u0000, so a text column could
// hold the document (READ, encoding/json's documented behaviour). The hazard is a reader that DECODES it: the NUL it gets back cannot be held by a PostgreSQL text or jsonb value (PostgreSQL's
// documented behaviour; UNMEASURED here).
//
// The subject is marshalled with encoding/json, so a `"` or `\` is escaped, and `<`, `>` and `&` are written as the six-character escapes \u003c, \u003e and \u0026 (each a backslash, a `u`
// and four hex digits; READ, encoding/json's documented behaviour). A store compares what it stored with this function's output, not with the subject. Invalid UTF-8 becomes U+FFFD (READ); a
// subject is not expected to carry any, which is UNMEASURED. The output is compact, valid JSON with exactly one key.
func (c Caller) Document() string {
	if c.Subject == "" || strings.ContainsRune(c.Subject, 0) {
		return ""
	}
	b, err := json.Marshal(struct {
		Sub string `json:"sub"`
	}{c.Subject})
	if err != nil { // unreachable for a string field; "" records no caller rather than a malformed one
		return ""
	}
	return string(b)
}

// CallerRecordingStore is implemented by a store that records the caller of an update or a signal at admission (design rows 2 and 3). It is asserted at the handler, as SignalIdempotencyStore is.
// A store without it behaves as today and records no caller. caller is an opaque JSON document's text (Caller.Document()); "" records no caller, and the row is then the same as the plain
// method's (a NULL column).
type CallerRecordingStore interface {
	// CreateUpdateRequestWithCaller is CreateUpdateRequest plus the caller, and it returns the request id the store made (for the audit join, design row 7).
	CreateUpdateRequestWithCaller(ctx context.Context, workflowID, updateName, payload, promiseID, caller string) (requestID string, err error)
	// DeliverSignalReceiptWithCaller is DeliverSignalReceipt plus the caller. The caller is written on the row actually inserted, so a forwarded signal carries it to the successor.
	DeliverSignalReceiptWithCaller(ctx context.Context, workflowID, signalName, payload, idempotencyKey, caller string) (SignalReceipt, error)
}
