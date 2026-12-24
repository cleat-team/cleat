//go:build cgo

package runner

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// TestShapeHoldsU64: `u64` and `epoch-ms` hold only for an unquoted JSON integer in [0, 2^64-1] (cleat#5255). The refused rows are the ones the
// old json.Number + Int64() check got wrong: it accepted `"123"` and `-1` and refused 18446744073709551615.
func TestShapeHoldsU64(t *testing.T) {
	rows := []struct {
		value string
		want  bool
	}{
		{`0`, true},
		{`123`, true},
		{`9223372036854775807`, true},
		{`18446744073709551615`, true},
		{`"1"`, false},
		{`"123"`, false},
		{`-1`, false},
		{`-0`, false},
		{`1.5`, false},
		{`1e3`, false},
		{`01`, false},
		{`null`, false},
		{`[1]`, false},
		{`""`, false},
		{``, false},
		{`18446744073709551616`, false},
	}
	for _, shape := range []string{"u64", "epoch-ms"} {
		for _, row := range rows {
			t.Run(shape+"/"+row.value, func(t *testing.T) {
				got := shapeHolds(shape, GuestOutcome{Value: json.RawMessage(row.value)})
				if got != row.want {
					t.Errorf("shapeHolds(%s, %q) = %v, want %v", shape, row.value, got, row.want)
				}
			})
		}
	}
}

// TestShapeHoldsUUID pins the rule this change left alone: a quoted lower-case uuid.
func TestShapeHoldsUUID(t *testing.T) {
	const id = "123e4567-e89b-12d3-a456-426614174000"
	rows := []struct {
		value string
		want  bool
	}{
		{`"` + id + `"`, true},
		{id, false},
		{`"` + strings.ToUpper(id) + `"`, false},
	}
	for _, row := range rows {
		if got := shapeHolds("uuid", GuestOutcome{Value: json.RawMessage(row.value)}); got != row.want {
			t.Errorf("shapeHolds(uuid, %q) = %v, want %v", row.value, got, row.want)
		}
	}
}

// TestCheckOutcomesRefusesAQuotedU64 runs the real outcome check on a synthetic observation: a quoted number is a `result` departure naming the
// shape; the unquoted control is none. checkOutcomes reads no Env field.
func TestCheckOutcomesRefusesAQuotedU64(t *testing.T) {
	c := guard.Case{Want: guard.Want{Outcomes: []guard.Outcome{{Kind: "ok", Shape: "u64"}}}}
	check := func(value string) []guard.Departure {
		primary := observation{outcomes: []GuestOutcome{{Path: "0", Kind: "ok", Value: json.RawMessage(value)}}}
		return (&Env{}).checkOutcomes(c, primary, primary, "fresh")
	}
	if got := check(`123`); len(got) != 0 {
		t.Errorf("an unquoted number departed: %+v", got)
	}
	got := check(`"123"`)
	if len(got) != 1 || got[0].Assertion != "result" || !strings.Contains(string(got[0].Observed), "is not of shape u64") {
		t.Errorf("a quoted number: %+v, want one result departure naming shape u64", got)
	}
}
