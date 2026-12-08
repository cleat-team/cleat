package engine

import (
	"reflect"
	"strings"
	"testing"
)

// TestSecretRefNamesAgreesWithSecretRef pins the one property the secrets
// allowlist depends on: the names it collects are exactly the names the
// substitution would resolve. The expectation is DERIVED from secretRef in the
// test rather than written out, so the two cannot drift apart silently -- the
// failure mode this guards is a second spelling of the grammar.
//
// Mutant (run by hand, see the PR): replace secretRef.FindAllStringSubmatchIndex
// in SecretRefNames with a locally compiled copy of the pattern that says `+`
// instead of `{1,128}`. The 129-character row goes red; every shorter row stays
// green, which is why the boundary row is here.
func TestSecretRefNamesAgreesWithSecretRef(t *testing.T) {
	long128 := strings.Repeat("a", 128)
	long129 := strings.Repeat("a", 129)
	for _, tc := range []struct {
		name  string
		input string
	}{
		{"none", `{"a":1}`},
		{"one", `${secret:token_a}`},
		{"two", `{"a":"${secret:token_a}","b":"${secret:token_b}"}`},
		{"same name twice", `${secret:token_a} and ${secret:token_a}`},
		{"unclosed", `${secret:token`},
		{"no name", `${secret:}`},
		{"space in name", `${secret:tok en}`},
		{"quote in name", `${secret:to"ken}`},
		{"bare word secret", `${secret}`},
		{"128 chars", "${secret:" + long128 + "}"},
		{"129 chars", "${secret:" + long129 + "}"},
		{"dotted and dashed", "${secret:a.b-c_d}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The grammar's own answer, de-duplicated in first-appearance
			// order. Derived here so a change to secretRef cannot leave the
			// implementation's expectation behind.
			var want []string
			seen := map[string]bool{}
			for _, m := range secretRef.FindAllStringSubmatch(tc.input, -1) {
				if !seen[m[1]] {
					seen[m[1]] = true
					want = append(want, m[1])
				}
			}
			got := SecretRefNames(tc.input)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("SecretRefNames(%q) = %q, want %q", tc.input, got, want)
			}
			// A malformed reference contributes nothing; assert that
			// directly as well, because the derived expectation would also be
			// empty if both sides had stopped matching altogether.
			for _, name := range got {
				if strings.ContainsAny(name, " \t\"") {
					t.Errorf("SecretRefNames(%q) collected %q, which is not a name the grammar can match", tc.input, name)
				}
				if len(name) > 128 {
					t.Errorf("SecretRefNames(%q) collected a %d-character name; the grammar caps it at 128", tc.input, len(name))
				}
			}
		})
	}

	// The boundary rows again, stated as absolutes rather than as agreement, so
	// the two readings can disagree.
	if got := SecretRefNames("${secret:" + long129 + "}"); len(got) != 0 {
		t.Errorf("a 129-character name was collected: %q", got)
	}
	if got := SecretRefNames("${secret:" + long128 + "}"); len(got) != 1 {
		t.Errorf("a 128-character name collected %q, want exactly it", got)
	}
}
