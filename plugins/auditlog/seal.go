package auditlog

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cleat-team/cleat/auth"
	"github.com/google/uuid"
)

// sealedDetailsKey is the envelope's marker key. It is namespaced so that an
// application's own details cannot plausibly carry it, and record_event refuses
// any details object carrying it IN ANY LETTER CASE (errReservedDetailsKey),
// whatever the flag says, so every envelope in audit_events was written by
// sealRecordDetails.
const (
	sealedDetailsKey      = "cleat_sealed_details"
	sealedCTKey           = "ct"
	sealedEnvelopeVersion = "payload-v1"
)

// A sealed row's metadata is {"cleat_sealed_details":"payload-v1","ct":"<base64>"}:
// a JSON object of two strings, so the JSONB/JSON/NVARCHAR column, canonicalJSON,
// export and an offline verifier all keep working, and the chain hashes the
// ciphertext. There is deliberately NO struct with json tags for it:
// encoding/json matches struct tags case-insensitively, and the refusal and the
// parser must agree on what an envelope is (cleat#4550 plan review).

var (
	errSealUnavailable    = errors.New("audit-log: record_event: --encrypt-sensitive-payloads is on but no payload cipher is configured")
	errSealTenantMismatch = errors.New("audit-log: record_event: the call's tenant and the context's tenant differ; refusing to seal under the wrong tenant")
	errReservedDetailsKey = errors.New(`audit-log: record_event: details may not carry the reserved key "cleat_sealed_details" (in any letter case)`)
)

// sealRecordDetails seals details (a JSON object's text) under the plugin key
// ring and returns the envelope. It fails closed: it never falls back to
// plaintext.
func (p *Plugin) sealRecordDetails(ctx context.Context, tenantID uuid.UUID, details string) (string, error) {
	if p.payloads == nil {
		return "", errSealUnavailable
	}
	if ctxTenant, ok := auth.TenantIDFromContext(ctx); !ok || ctxTenant != tenantID {
		return "", errSealTenantMismatch
	}
	ct, err := p.payloads.Seal(ctx, []byte(details))
	if err != nil {
		return "", fmt.Errorf("seal: %w", err)
	}
	env, err := json.Marshal(map[string]string{
		sealedDetailsKey: sealedEnvelopeVersion,
		sealedCTKey:      base64.StdEncoding.EncodeToString(ct),
	})
	if err != nil {
		return "", fmt.Errorf("encode envelope: %w", err)
	}
	return string(env), nil
}

// parseSealedEnvelope decodes raw into map[string]json.RawMessage (exact-key,
// case-sensitive) and accepts ONLY: exactly two keys, spelled exactly
// "cleat_sealed_details" and "ct"; the marker a JSON string equal to
// sealedEnvelopeVersion; ct a non-empty JSON string that is valid
// base64.StdEncoding. Anything else is not an envelope.
func parseSealedEnvelope(raw []byte) (ct []byte, ok bool) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || len(m) != 2 {
		return nil, false
	}
	markerRaw, okM := m[sealedDetailsKey]
	ctRaw, okC := m[sealedCTKey]
	if !okM || !okC {
		return nil, false
	}
	var marker, ctB64 string
	if json.Unmarshal(markerRaw, &marker) != nil || marker != sealedEnvelopeVersion {
		return nil, false
	}
	if json.Unmarshal(ctRaw, &ctB64) != nil || ctB64 == "" {
		return nil, false
	}
	ct, err := base64.StdEncoding.DecodeString(ctB64)
	if err != nil || len(ct) == 0 {
		return nil, false
	}
	return ct, true
}

// openMetadata never fails the read, and returns no error.
//   - not an envelope: today's lenient read, unchanged -- valid JSON that is not
//     an object, or bytes that are not JSON at all (NVARCHAR can hold anything),
//     give obj == nil (`metadata: null`) and the row is still returned.
//   - an envelope, and p.payloads == nil, or Open fails, or the plaintext is not
//     a JSON object: obj is the envelope as a map, unopened is true.
//   - an envelope that opens: obj is the plaintext object, unopened is false.
//
// Open is attempted whenever an envelope is found, independent of
// p.sealDetailsOn, so rows sealed while the flag was on stay readable after it
// is turned off.
func (p *Plugin) openMetadata(ctx context.Context, raw []byte) (obj map[string]any, unopened bool) {
	ct, isEnv := parseSealedEnvelope(raw)
	if !isEnv {
		_ = json.Unmarshal(raw, &obj)
		return obj, false
	}
	var envelope map[string]any
	_ = json.Unmarshal(raw, &envelope)
	if p.payloads == nil {
		return envelope, true
	}
	plain, err := p.payloads.Open(ctx, ct)
	if err != nil {
		return envelope, true
	}
	var opened map[string]any
	if err := json.Unmarshal(plain, &opened); err != nil || opened == nil {
		return envelope, true
	}
	return opened, false
}
