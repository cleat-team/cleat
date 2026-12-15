package main

import (
	"strings"
	"testing"
)

// A long fraction can mask an exponent that float conversion truncates, so the
// refusal must come from the exact decimal magnitude, not from ParseFloat.
func TestStorableJSONShapeRefusesAMagnitudeAFloatConversionLoses(t *testing.T) {
	z := func(n int) string { return strings.Repeat("0", n) }
	refused := `{"m":0.` + z(30000) + `1` + z(169999) + `e200000}`
	control := `{"m":0.` + z(30000) + `1` + z(100) + `e30100}`
	for _, c := range []struct {
		name, doc string
		wantErr   bool
	}{{"refused", refused, true}, {"control", control, false}} {
		err := storableJSONShape([]byte(c.doc))
		if (err != nil) != c.wantErr {
			t.Errorf("%s: err = %v, wantErr %v", c.name, err, c.wantErr)
		} else if err != nil && !strings.Contains(err.Error(), "digits before the decimal point") {
			t.Errorf("%s: refused for another reason: %v", c.name, err)
		}
	}
}
