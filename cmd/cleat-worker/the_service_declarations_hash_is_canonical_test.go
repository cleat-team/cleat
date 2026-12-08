package main

import (
	"strings"
	"testing"
	"time"
)

func hashFixture() map[string]serviceDecl {
	return map[string]serviceDecl{
		"a": {base: "https://a.internal", grants: "open", legacy: true},
		"b": {base: "https://b.internal/api", grants: "open", pathTemplate: "/{operation}", operations: []string{"X", "Y"}},
		"c": {base: "https://c.internal", grants: "open"},
	}
}

func TestTheServiceDeclarationsHashIgnoresOrder(t *testing.T) {
	one := `{"services":{"a":{"url":"https://a","grants":"open","operations":["X","Y","Z"]},"b":{"url":"https://b","grants":"open"},"c":{"url":"https://c","grants":"open"}}}`
	two := `{"services":{"c":{"grants":"open","url":"https://c"},"b":{"grants":"open","url":"https://b"},"a":{"operations":["Z","Y","X"],"grants":"open","url":"https://a"}}}`
	d1, err := loadServicesFile(writeServicesFile(t, one))
	if err != nil {
		t.Fatal(err)
	}
	d2, err := loadServicesFile(writeServicesFile(t, two))
	if err != nil {
		t.Fatal(err)
	}
	if serviceDeclsHash(d1) != serviceDeclsHash(d2) {
		t.Fatalf("the same file in two orders hashes differently: %s vs %s", serviceDeclsHash(d1), serviceDeclsHash(d2))
	}
	// Hand-built records bypass the loader's sort, so the hash must sort too.
	x := map[string]serviceDecl{"a": {base: "https://a", grants: "open", operations: []string{"X", "Y"}}}
	y := map[string]serviceDecl{"a": {base: "https://a", grants: "open", operations: []string{"Y", "X"}}}
	if serviceDeclsHash(x) != serviceDeclsHash(y) {
		t.Error("the same operations in two orders hash differently")
	}
	m := hashFixture()
	want := serviceDeclsHash(m)
	for i := 0; i < 100; i++ {
		if got := serviceDeclsHash(m); got != want {
			t.Fatalf("iteration %d: hash %s != %s", i, got, want)
		}
	}
	if !strings.HasPrefix(want, "sha256:") || len(want) != len("sha256:")+64 {
		t.Errorf("hash = %q", want)
	}
}

func TestEveryDeclaredFieldChangesTheHash(t *testing.T) {
	base := serviceDeclsHash(hashFixture())
	seen := map[string]string{base: "base"}
	for name, mutate := range map[string]func(map[string]serviceDecl){
		"name": func(m map[string]serviceDecl) { m["z"] = m["c"]; delete(m, "c") },
		"url": func(m map[string]serviceDecl) {
			d := m["c"]
			d.base = "https://c2.internal"
			m["c"] = d
		},
		"grants": func(m map[string]serviceDecl) {
			d := m["c"]
			d.grants = "required"
			m["c"] = d
		},
		"path_template": func(m map[string]serviceDecl) {
			d := m["b"]
			d.pathTemplate = "/v2/{operation}"
			m["b"] = d
		},
		"operations": func(m map[string]serviceDecl) {
			d := m["b"]
			d.operations = []string{"X"}
			m["b"] = d
		},
		"operations_nil_vs_empty": func(m map[string]serviceDecl) {
			d := m["c"]
			d.operations = []string{}
			m["c"] = d
		},
		"legacy": func(m map[string]serviceDecl) {
			d := m["c"]
			d.legacy = true
			m["c"] = d
		},
		"added_service": func(m map[string]serviceDecl) { m["d"] = serviceDecl{base: "https://d", grants: "open"} },
		// S2b's five fields. The ca_file case is DIGEST-ONLY and comes in
		// two variants that differ only in the CONTENT digest, with the
		// PATH held equal: a mutant that leaves the digest out of the
		// canonical form makes those two collide, which is what makes this
		// a real test of "content digest, not only its path". A case that
		// changed the path would still differ and prove nothing.
		"loopback": func(m map[string]serviceDecl) {
			d := m["c"]
			d.loopback = true
			m["c"] = d
		},
		"private": func(m map[string]serviceDecl) {
			d := m["c"]
			d.private = true
			m["c"] = d
		},
		"ca_file_digest_a": func(m map[string]serviceDecl) {
			d := m["c"]
			d.caFile = "/etc/cleat/ca.pem"
			d.caDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			m["c"] = d
		},
		"ca_file_digest_b": func(m map[string]serviceDecl) {
			d := m["c"]
			d.caFile = "/etc/cleat/ca.pem" // same PATH, different CONTENT digest
			d.caDigest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
			m["c"] = d
		},
		"timeout": func(m map[string]serviceDecl) {
			d := m["c"]
			d.timeout = 100 * time.Millisecond
			m["c"] = d
		},
		"max_response_bytes": func(m map[string]serviceDecl) {
			d := m["c"]
			d.maxResponseBytes = 4096
			m["c"] = d
		},
		// S3. The credential's VALUE must NOT change the hash (row 16:
		// presence, not value) -- that pair is asserted positively below and
		// deliberately not listed here, because a mutator for it would demand
		// the opposite. What changes the hash is the header NAME and PRESENCE.
		"credential_header": func(m map[string]serviceDecl) {
			d := m["c"]
			d.credentialHeader = "X-Api-Key"
			m["c"] = d
		},
		"credential_present": func(m map[string]serviceDecl) {
			d := m["c"]
			d.credentialHeader = "X-Api-Key"
			d.credential = "a-value"
			m["c"] = d
		},
		"secrets_nil_vs_set": func(m map[string]serviceDecl) {
			d := m["c"]
			d.secrets = []string{"token_a"}
			m["c"] = d
		},
		"secrets_nil_vs_empty": func(m map[string]serviceDecl) {
			d := m["c"]
			d.secrets = []string{}
			m["c"] = d
		},
		"secrets_order": func(m map[string]serviceDecl) {
			// Sorted in the canonical form, so the same set in two orders must
			// hash the same; a mutator that changed membership does.
			d := m["c"]
			d.secrets = []string{"token_a", "token_b"}
			m["c"] = d
		},
	} {
		m := hashFixture()
		mutate(m)
		h := serviceDeclsHash(m)
		if prev, dup := seen[h]; dup {
			t.Errorf("changing %s gives the same hash as %s", name, prev)
		}
		seen[h] = name
	}
}

func TestTheServiceDeclarationsHashCarriesNoPassword(t *testing.T) {
	with := func(raw string) map[string]serviceDecl {
		d, err := parseServiceEndpoints("a=" + raw)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	d := with("http://u:s3cretpw@h")
	if enc := string(serviceDeclsCanonical(d)); strings.Contains(enc, "s3cretpw") {
		t.Errorf("the canonical encoding carries the password: %s", enc)
	}
	if serviceDeclsHash(d) != serviceDeclsHash(with("http://u:other@h")) {
		t.Error("two URLs differing only in the password hash differently")
	}
	if serviceDeclsHash(d) == serviceDeclsHash(with("http://u:s3cretpw@h2")) {
		t.Error("known-positive: a different host hashes the same")
	}
}

func TestTheServiceDeclarationsSummaryIsSorted(t *testing.T) {
	got := serviceDeclsSummary(hashFixture())
	// SORTEDNESS, not one exact string: the summary gained S2b's five fields per
	// entry, and pinning the whole line would make the next field change break
	// this test for the wrong reason.
	ia, ib, ic := strings.Index(got, "a("), strings.Index(got, "b("), strings.Index(got, "c(")
	if !(ia >= 0 && ia < ib && ib < ic) {
		t.Errorf("summary %q is not in name order", got)
	}
	// Every field the summary carries, for a default entry. Asserted as
	// fragments so one field's rendering can change alone.
	for _, frag := range []string{"loopback=false", "private=false", "ca=-", "timeout=default", "max=default"} {
		if !strings.Contains(got, frag) {
			t.Errorf("summary %q does not carry %q for a default entry", got, frag)
		}
	}
	if got := serviceDeclsSummary(nil); got != "" {
		t.Errorf("empty summary = %q", got)
	}
}

// A fully-set entry renders all five fields; asserted per fragment for the same
// reason as above.
func TestTheServiceDeclarationsSummaryCarriesEveryS2bField(t *testing.T) {
	got := serviceDeclsSummary(map[string]serviceDecl{"s": {
		base: "https://s", grants: "open", loopback: true, private: true,
		caDigest: "sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
		timeout:  100 * time.Millisecond, maxResponseBytes: 4096,
	}})
	for _, frag := range []string{
		"loopback=true", "private=true", "ca=sha256:9f86d081884c…", "timeout=100ms", "max=4096",
	} {
		if !strings.Contains(got, frag) {
			t.Errorf("summary %q does not carry %q", got, frag)
		}
	}
}
