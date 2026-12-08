package engine

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/wasm"
)

// cleat#4545. The pure half of the deploy no-op: the predicate, the digest reader and
// the per-dialect statement. None of these needs a database; the wiring that uses them
// is exercised on every dialect by
// a_deploy_will_not_replace_bytes_under_an_open_run_test.go.

func TestSameSourceUnderOpenRuns(t *testing.T) {
	cases := []struct {
		name               string
		openRuns           int
		incoming, deployed string
		want               bool
	}{
		{"no open runs: the bytes are replaced, never a no-op", 0, "d1", "d1", false},
		{"incoming has no digest: refused as before", 1, "", "d1", false},
		{"deployed has no digest: refused as before", 1, "d1", "", false},
		{"neither has a digest: refused as before", 1, "", "", false},
		{"same non-empty digest under open runs: a no-op", 1, "d1", "d1", true},
		{"different digests: refused", 1, "d1", "d2", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := sameSourceUnderOpenRuns(c.openRuns, c.incoming, c.deployed); got != c.want {
				t.Errorf("sameSourceUnderOpenRuns(%d, %q, %q) = %v, want %v", c.openRuns, c.incoming, c.deployed, got, c.want)
			}
		})
	}
}

func TestSourceDigestOfReadsOnlyARealDigest(t *testing.T) {
	base := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}

	withDigest, err := wasm.WriteMetadata(base, &wasm.Metadata{
		WorkflowName: "d", WorkflowVersion: 1, ABIVersion: 1, MinCompatibleVersion: 1,
		SourceDigest: "digest-1",
	})
	if err != nil {
		t.Fatalf("WriteMetadata: %v", err)
	}
	if got := sourceDigestOf(withDigest); got != "digest-1" {
		t.Errorf("sourceDigestOf(readable metadata with a digest) = %q, want digest-1", got)
	}

	withoutDigest, err := wasm.WriteMetadata(base, &wasm.Metadata{
		WorkflowName: "d", WorkflowVersion: 1, ABIVersion: 1, MinCompatibleVersion: 1,
	})
	if err != nil {
		t.Fatalf("WriteMetadata (no digest): %v", err)
	}
	if got := sourceDigestOf(withoutDigest); got != "" {
		t.Errorf("sourceDigestOf(metadata without source_digest) = %q, want empty", got)
	}

	// Six bytes of junk is not a WASM binary at all; a panic here would take down the
	// deploy path for any artifact this host did not build.
	if got := sourceDigestOf([]byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x0a}); got != "" {
		t.Errorf("sourceDigestOf(junk) = %q, want empty", got)
	}

	// A later patch of another key (cleatctl's restamp does exactly this) must leave the
	// digest readable, because SetMetadataField preserves every key it was not given.
	patched, err := wasm.SetMetadataField(withDigest, "workflow_name", json.RawMessage(`"renamed"`))
	if err != nil {
		t.Fatalf("SetMetadataField: %v", err)
	}
	if got := sourceDigestOf(patched); got != "digest-1" {
		t.Errorf("sourceDigestOf(a section with another key patched) = %q, want digest-1", got)
	}
}

func TestDeployedDigestQueryUsesEachDialectsPlaceholders(t *testing.T) {
	cases := []struct {
		dialect Dialect
		want    []string
		forbid  []string
	}{
		{DialectPostgres, []string{"$1", "$2", "$3"}, []string{"?", "@p1"}},
		{DialectMySQL, []string{"?", "?", "?"}, []string{"$1", "@p1"}},
		{DialectMSSQL, []string{"@p1", "@p2", "@p3"}, []string{"$1", "?"}},
	}
	for _, c := range cases {
		t.Run(string(c.dialect), func(t *testing.T) {
			q := deployedDigestQuery(c.dialect)
			if !strings.Contains(q, "SELECT wasm_bytes FROM workflow_defs") {
				t.Fatalf("query = %q, want the stored bytes read", q)
			}
			// In ORDER: MySQL binds ? by appearance, so a reordered statement binds the
			// wrong values on one dialect and not the others.
			pos := -1
			for _, ph := range c.want {
				next := strings.Index(q[pos+1:], ph)
				if next < 0 {
					t.Fatalf("query %q does not carry %q in order", q, ph)
				}
				pos += 1 + next
			}
			for _, bad := range c.forbid {
				if strings.Contains(q, bad) {
					t.Errorf("query %q carries %q, which is another dialect's placeholder form", q, bad)
				}
			}
		})
	}
}
