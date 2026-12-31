package engine

import "testing"

// cleat#4062 note 2. The Java SDK's SimpleResultLayoutTest rebuilds packSimpleResult's layout (output length in
// bits 32-63, error code in bits 0-7) as its own copy of the formula, so a move in the engine would move the
// copy with it and leave that test green. These two literals are the ones the Java test pins as
// ENGINE_LEN51_OK and ENGINE_BARE_ERR: this test binds them to the function itself, so changing the layout
// here fails this test, and the person fixing it meets the Java constants named in the failure.
func TestPackSimpleResultLayoutIsPinned(t *testing.T) {
	for _, c := range []struct {
		name string
		got  int64
		want int64
	}{
		{"length 51, no error (Java ENGINE_LEN51_OK)", packSimpleResult(0, 51), 0x0000003300000000},
		{"a bare refusal, length 0 (Java ENGINE_BARE_ERR)", packSimpleResult(1), 1},
	} {
		if c.got != c.want {
			t.Errorf("%s: packSimpleResult gave %#x, want %#x; update the constants in crates/cleat-java SimpleResultLayoutTest.java with it", c.name, c.got, c.want)
		}
	}
}
