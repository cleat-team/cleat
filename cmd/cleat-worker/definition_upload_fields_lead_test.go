package main

import (
	"strings"
	"testing"
)

// MySQL's exponent limit is 308 plus the fraction digits its parser reads into the
// significand, not the digits written (cleat#4878 S2, review round 2). A long run of
// zeros is read in full, then 17 significant digits, then the rest are skipped.
func TestStorableJSONShapeBoundsTheExponentByTheFractionDigitsMySQLReads(t *testing.T) {
	z := func(n int) string { return strings.Repeat("0", n) }
	const reason = "plus its fraction digits"
	for _, c := range []struct {
		name, doc string
		reason    string // "" = accepted
	}{
		// 100000 zeros + 17 digits are read: limit 100325; 100101 are written: the old limit 100409.
		{"refused_long_fraction", `{"m":0.` + z(100000) + `1` + z(100) + `e100400}`, reason},
		{"control_long_fraction", `{"m":0.` + z(100000) + `1` + z(100) + `e100300}`, ""},
		// A zero is read as 100001 fraction digits here, so the limit is 308 + 100001.
		{"edge_at_limit", `{"m":0.` + z(100001) + `e100309}`, ""},
		{"edge_over_limit", `{"m":0.` + z(100001) + `e100310}`, reason},
		// The original arm-(i) example: its exponent is far above what MySQL reads.
		{"refused_r9", `{"m":0.` + z(30000) + `1` + z(169999) + `e200000}`, reason},
		{"control_r9_shape", `{"m":0.` + z(30000) + `1` + z(100) + `e30100}`, ""},
		// ParseFloat reads an exponent only to 5 digits and would underflow this one to 0; its
		// exact value is 1.7976931348623158e308, past the largest double.
		{"refused_float_misread", `{"m":0.` + z(100000) + `17976931348623158e100309}`, "range of a double"},
		{"control_float_misread", `{"m":0.` + z(100000) + `1797693134861e100309}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := storableJSONShape([]byte(c.doc))
			switch {
			case c.reason == "" && err != nil:
				t.Errorf("refused: %v", err)
			case c.reason != "" && (err == nil || !strings.Contains(err.Error(), c.reason)):
				t.Errorf("got %v, want a refusal naming %q", err, c.reason)
			}
		})
	}
	for _, c := range []struct {
		mant  string
		minus bool
		want  int64
	}{
		{"1", false, 0}, {"1.5", false, 1}, {"0.000", false, 3}, {"0.0001", false, 4},
		{"1.2345678901234567890", false, 17},
		{"0." + z(100000) + "1" + z(100), false, 100017},
		{"0." + z(30000) + "1" + z(169999), true, 30017},
		{"123456789012345678901234567890.5", false, 0}, // a big integer part is a double that has already used 17 significant digits
	} {
		if got := mysqlConsumedFraction(c.mant, c.minus); got != c.want {
			t.Errorf("mysqlConsumedFraction(%q, %v) = %d, want %d", c.mant[:min(len(c.mant), 30)], c.minus, got, c.want)
		}
	}
}
