package kvstore

// put's refusals run on the plugin's own arithmetic, BEFORE any statement
// (design rows 5, 5c and the tenant rule). The fake driver refuses Begin, so a
// refusal that ran after Begin would surface the fake's error instead of the
// plugin's -- which is exactly what the mutant "move the key-length check after
// Begin" turns red.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

func TestAPutRefusesBeforeAnyStatement(t *testing.T) {
	tid := uuid.New()
	bigValue := json.RawMessage(`"` + strings.Repeat("a", 33_000) + `"`)

	cases := []struct {
		name string
		ctx  context.Context
		in   PutInput
		want string
	}{
		{"no call context at all", context.Background(), PutInput{Key: "k", Value: json.RawMessage(`1`)}, "kvstore: put: no tenant context"},
		{"empty tenant", ccCtx(""), PutInput{Key: "k", Value: json.RawMessage(`1`)}, "kvstore: put: no tenant context"},
		{"a tenant that is not a UUID", ccCtx("not-a-uuid"), PutInput{Key: "k", Value: json.RawMessage(`1`)}, "is not a UUID"},
		{"an empty key", hostCtx(tid), PutInput{Key: "", Value: json.RawMessage(`1`)}, "kvstore: put: invalid_input: key is required"},
		{"a 256-byte key", hostCtx(tid), PutInput{Key: strings.Repeat("k", 256), Value: json.RawMessage(`1`)}, "kvstore: put: too_long: key is 256 bytes (255 max)"},
		{"an absent value", hostCtx(tid), PutInput{Key: "k"}, "kvstore: put: invalid_input: value is required"},
		{"a request over 32 KiB", hostCtx(tid), PutInput{Key: "k", Value: bigValue}, "kvstore: put: too_large: re-marshalled request is"},
		{"expected_version 0", hostCtx(tid), PutInput{Key: "k", Value: json.RawMessage(`1`), ExpectedVersion: intPtr(0)}, "kvstore: put: invalid_input: expected_version must be >= 1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, conn := newHostTestPlugin(t)
			_, err := p.put(tc.ctx, tc.in)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
			if n := conn.queryCount(); n != 0 {
				t.Fatalf("%d statement(s) reached the database; the refusal must run first", n)
			}
		})
	}

	// The other side of each boundary: these are ACCEPTED by the pre-statement
	// checks and reach Begin, where the fake refuses. That refusal is the
	// evidence they got past the checks -- and, for the null value, it pins the
	// nil-vs-explicit-null distinction that refuses an absent value above.
	accepted := []struct {
		name string
		in   PutInput
	}{
		{"a 255-byte key", PutInput{Key: strings.Repeat("k", 255), Value: json.RawMessage(`1`)}},
		{"an explicit JSON null value", PutInput{Key: "k", Value: json.RawMessage(`null`)}},
		{"expected_version 1", PutInput{Key: "k", Value: json.RawMessage(`1`), ExpectedVersion: intPtr(1)}},
	}
	for _, tc := range accepted {
		t.Run(tc.name+" reaches Begin", func(t *testing.T) {
			p, _ := newHostTestPlugin(t)
			_, err := p.put(hostCtx(tid), tc.in)
			if err == nil || !strings.Contains(err.Error(), "unexpected Begin call") {
				t.Fatalf("error = %v, want the fake driver's Begin refusal (the checks must NOT refuse this)", err)
			}
			if strings.Contains(err.Error(), "invalid_input") || strings.Contains(err.Error(), "too_long") ||
				strings.Contains(err.Error(), "too_large") {
				t.Fatalf("error = %v, want no pre-statement refusal for this case", err)
			}
		})
	}
}

// ccCtx is a call context with the given TenantID string and nothing else --
// the shape a malformed or absent tenant arrives in.
func ccCtx(tenant string) context.Context {
	return plugin.WithCallContext(context.Background(), &plugin.CallContext{TenantID: tenant})
}

func intPtr(v int) *int { return &v }
