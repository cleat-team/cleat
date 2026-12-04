package main

import (
	"strings"
	"testing"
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
	if got := serviceDeclsSummary(hashFixture()); got != "a(open),b(open),c(open)" {
		t.Errorf("summary = %q", got)
	}
	if got := serviceDeclsSummary(nil); got != "" {
		t.Errorf("empty summary = %q", got)
	}
}
