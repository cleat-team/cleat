package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

func okHandler(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func TestAPathTemplateIsCheckedAtBoot(t *testing.T) {
	for _, tc := range []struct{ name, tmpl, wants string }{
		{"no_placeholder", "/x", "exactly one {operation}"},
		{"two_placeholders", "/{operation}/{operation}", "exactly one {operation}"},
		{"no_leading_slash", "v1/{operation}", `must start with "/"`},
		{"question_mark", "/{operation}?a=1", "may not contain"},
		{"hash", "/{operation}#f", "may not contain"},
		{"percent", "/%2F{operation}", "may not contain"},
		{"backslash", `/a\{operation}`, "may not contain"},
		{"stray_brace", "/{x/{operation}", "brace outside"},
		{"dotdot_segment", "/../{operation}", "segment"},
		{"dot_segment", "/./{operation}", "segment"},
		{"inner_dotdot_segment", "/a/../{operation}", "segment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validatePathTemplate("svc", tc.tmpl)
			if err == nil || !strings.Contains(err.Error(), tc.wants) {
				t.Fatalf("validatePathTemplate(%q) = %v, want an error containing %q", tc.tmpl, err, tc.wants)
			}
		})
	}
	for _, ok := range []string{"/{operation}", "/v1/{operation}", "/v1/..x/{operation}"} {
		if err := validatePathTemplate("svc", ok); err != nil {
			t.Errorf("known-positive %q was refused: %v", ok, err)
		}
	}
	for _, tc := range []struct {
		name  string
		ops   []string
		wants string
	}{
		{"dot", []string{"."}, "dot-segment"},
		{"dotdot", []string{".."}, "dot-segment"},
		{"slash", []string{"a/b"}, "may contain only"},
		{"empty_entry", []string{""}, "may contain only"},
		{"duplicate", []string{"A", "A"}, "listed twice"},
		{"empty_list", nil, "names no operations"},
	} {
		t.Run("operations_"+tc.name, func(t *testing.T) {
			if _, err := validateOperationsList("svc", tc.ops); err == nil || !strings.Contains(err.Error(), tc.wants) {
				t.Fatalf("validateOperationsList(%q) = %v, want %q", tc.ops, err, tc.wants)
			}
		})
	}
	got, err := validateOperationsList("svc", []string{"get.by-key_2", "GetCoverage"})
	if err != nil || len(got) != 2 || got[0] != "GetCoverage" {
		t.Errorf("known-positive operations list: %v, %v", got, err)
	}
}

func templateCaller(base string) *dbServiceCaller {
	return &dbServiceCaller{
		serviceEndpoints: map[string]serviceDecl{
			// loopback: true because this is a FILE-shaped declaration (not
			// legacy), and cleat#4515 S2b makes a file entry exempt for the
			// loopback class only when it says so. The egress test seam is gone
			// deliberately: these known-positives run through the production
			// guard, so they also re-prove that a file entry with loopback: true
			// is reachable.
			"priorauth": {base: base, grants: serviceGrantsOpen, pathTemplate: "/{operation}", operations: []string{"GetCoverage"}, loopback: true},
		},
		idempotencyKeyOps: map[string]bool{"priorauth.GetCoverage": true, "priorauth.admin": true},
	}
}

func TestATemplateServiceCallReachesOnlyItsDeclaredOperations(t *testing.T) {
	srv := newCountingServer(t, okHandler)
	c := templateCaller(srv.URL)

	if _, err := c.Call(context.Background(), "priorauth", "GetCoverage", `{}`); err != nil {
		t.Fatalf("known-positive: a declared operation was refused: %v", err)
	}
	if srv.count() != 1 || srv.lastURI() != "/GetCoverage" {
		t.Fatalf("known-positive: count %d, uri %q, want 1 at /GetCoverage", srv.count(), srv.lastURI())
	}

	_, err := c.Call(context.Background(), "priorauth", "admin", `{}`)
	if err == nil || !strings.Contains(err.Error(), `"admin"`) || !strings.Contains(err.Error(), `"priorauth"`) {
		t.Fatalf("an undeclared operation: err = %v, want one naming admin and priorauth", err)
	}
	var ce *engine.CleatError
	if !errors.As(err, &ce) || ce.Code != engine.ErrPermanent {
		t.Errorf("the refusal is not permanent: %v", err)
	}
	if srv.count() != 1 {
		t.Fatalf("an undeclared operation reached the server: count %d, want 1 (the known-positive only)", srv.count())
	}

	// The allowlist comes before secret resolution: the error is the refusal,
	// not a missing secret, and no secret was substituted into a refused request.
	c.secrets = nilDBSecretStore(t)
	_, err = c.Call(tenantCtx(), "priorauth", "admin", `{"k":"${secret:missing}"}`)
	if err == nil || !strings.Contains(err.Error(), "does not declare operation") {
		t.Fatalf("admin with a missing secret: err = %v, want the operations refusal and not the secret one", err)
	}
	if srv.count() != 1 {
		t.Fatalf("count moved to %d", srv.count())
	}
}

func TestAReplayOutsideOperationsIsRefusedBeforeDialling(t *testing.T) {
	srv := newCountingServer(t, okHandler)
	c := templateCaller(srv.URL)

	if _, outcome, err := c.ReplayUnderOriginalKey(context.Background(), "priorauth", "GetCoverage", `{}`, "k1"); outcome != engine.IdempotencyReplayResolved || err != nil {
		t.Fatalf("known-positive replay: outcome %v, err %v", outcome, err)
	}
	if srv.count() != 1 || srv.lastURI() != "/GetCoverage" {
		t.Fatalf("known-positive replay: count %d, uri %q", srv.count(), srv.lastURI())
	}
	_, outcome, err := c.ReplayUnderOriginalKey(context.Background(), "priorauth", "admin", `{}`, "k2")
	if outcome != engine.IdempotencyReplayCannotSay || err == nil || !strings.Contains(err.Error(), `"admin"`) {
		t.Fatalf("undeclared replay: outcome %v, err %v, want CannotSay with an error naming admin", outcome, err)
	}
	if srv.count() != 1 {
		t.Fatalf("an undeclared replay reached the server: count %d, want 1", srv.count())
	}
}

func TestAResolveCallOutsideOperationsIsRefusedBeforeDialling(t *testing.T) {
	srv := newCountingServer(t, okHandler)
	// Built directly, bypassing boot validation: ResolveCall does not trust it ran.
	c := &dbServiceCaller{
		serviceEndpoints: map[string]serviceDecl{
			// loopback: true -- a file-shaped declaration reaches loopback only
			// when it says so (cleat#4515 S2b); the production guard runs.
			"priorauth": {base: srv.URL, grants: serviceGrantsOpen, pathTemplate: "/{operation}", operations: []string{"GetCoverage"}, loopback: true},
		},
		ambiguityLookup: map[string]ambiguityLookupEntry{
			"priorauth.GetCoverage": {Service: "priorauth", Operation: "GetCoverage", LookupOperation: "ByKey"},
		},
	}
	_, outcome, err := c.ResolveCall(context.Background(), "priorauth", "GetCoverage", "k")
	if outcome != engine.AmbiguityCannotSay || err == nil || !strings.Contains(err.Error(), `"ByKey"`) {
		t.Fatalf("outcome %v, err %v, want CannotSay with an error naming ByKey", outcome, err)
	}
	if srv.count() != 0 {
		t.Fatalf("an unlisted lookup operation reached the server: count %d, want 0", srv.count())
	}
	// Known-positive: list it too, and the lookup arrives.
	d := c.serviceEndpoints["priorauth"]
	d.operations = []string{"ByKey", "GetCoverage"}
	c.serviceEndpoints["priorauth"] = d
	if _, outcome, err := c.ResolveCall(context.Background(), "priorauth", "GetCoverage", "k"); outcome != engine.AmbiguityResolved || err != nil {
		t.Fatalf("known-positive: outcome %v, err %v", outcome, err)
	}
	if srv.count() != 1 || srv.lastURI() != "/ByKey" {
		t.Fatalf("known-positive: count %d, uri %q, want 1 at /ByKey", srv.count(), srv.lastURI())
	}
}

func TestAllThreeCallersBuildTheSameURL(t *testing.T) {
	srv := newCountingServer(t, okHandler)
	// tmpl is a FILE-shaped declaration, so it needs loopback: true to reach the
	// loopback httptest server; dflt stays LEGACY, which is this test's own pin
	// of the compatibility exception -- a flag entry is still exempt by name.
	tmpl := serviceDecl{base: srv.URL + "/api", grants: serviceGrantsOpen, pathTemplate: "/{operation}", operations: []string{"GetCoverage", "GetCoverageByKey"}, loopback: true}
	dflt := serviceDecl{base: srv.URL, grants: serviceGrantsOpen, legacy: true}
	c := &dbServiceCaller{
		serviceEndpoints: map[string]serviceDecl{"priorauth": tmpl, "billing": dflt},
		ambiguityLookup: map[string]ambiguityLookupEntry{
			"priorauth.GetCoverage": {Service: "priorauth", Operation: "GetCoverage", LookupOperation: "GetCoverageByKey"},
			"billing.charge":        {Service: "billing", Operation: "charge", LookupOperation: "get_by-key.v2"},
			"billing.refund":        {Service: "billing", Operation: "refund", LookupOperation: "get:by@key"},
		},
		idempotencyKeyOps: map[string]bool{"priorauth.GetCoverage": true, "billing.charge": true},
	}
	ctx := context.Background()
	check := func(name, want string, run func() error) {
		t.Helper()
		before := srv.count()
		if err := run(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if srv.count() != before+1 || srv.lastURI() != want {
			t.Errorf("%s: count %d->%d, uri %q, want %q", name, before, srv.count(), srv.lastURI(), want)
		}
	}
	check("template call", "/api/GetCoverage", func() error { _, err := c.Call(ctx, "priorauth", "GetCoverage", `{}`); return err })
	check("template replay", "/api/GetCoverage", func() error {
		_, _, err := c.ReplayUnderOriginalKey(ctx, "priorauth", "GetCoverage", `{}`, "k")
		return err
	})
	check("template resolve", "/api/GetCoverageByKey", func() error { _, _, err := c.ResolveCall(ctx, "priorauth", "GetCoverage", "k"); return err })
	check("default call", "/call/billing/charge", func() error { _, err := c.Call(ctx, "billing", "charge", `{}`); return err })
	check("default replay", "/call/billing/charge", func() error {
		_, _, err := c.ReplayUnderOriginalKey(ctx, "billing", "charge", `{}`, "k")
		return err
	})
	// Byte-identical to the raw interpolation the base branch used, for an admitted value.
	check("default resolve", "/call/billing/get_by-key.v2", func() error { _, _, err := c.ResolveCall(ctx, "billing", "charge", "k"); return err })
	check("default resolve with : and @", "/call/billing/get:by@key", func() error { _, _, err := c.ResolveCall(ctx, "billing", "refund", "k"); return err })
}

func TestALookupOperationWhosePathWouldChangeIsRefusedAtBoot(t *testing.T) {
	for _, flag := range []string{
		"billing.charge=billing.get/by-key", "billing.charge=billing.get?x", "billing.charge=billing.get;x",
		"billing.charge=billing.get%2Fx", "billing.charge=billing.get x", "billing.charge=billing.get#x",
		"billing.charge=billing.", // an empty lookup is refused by parseAmbiguityLookup itself
		"billing.charge=billing..", "billing.charge=billing...",
	} {
		lookups, err := parseAmbiguityLookup(flag)
		if err != nil {
			continue // refused earlier, by the released parser
		}
		err = validateLookupOperationEscaping(lookups)
		if err == nil || !strings.Contains(err.Error(), "different path") {
			t.Errorf("%q: err = %v, want a refusal naming the changed path", flag, err)
		}
	}
	// ".." is reachable through the flag: Cut at the first dot leaves lookup op "..".
	if l, err := parseAmbiguityLookup("billing.charge=billing..."); err != nil || l["billing.charge"].LookupOperation != ".." {
		t.Fatalf("PRECONDITION: billing... must parse to lookup operation \"..\": %v %v", l, err)
	}
	for _, ok := range []string{"billing.charge=billing.get_by-key.v2", "billing.charge=billing.get:by@key", "billing.charge=billing.get~v2"} {
		lookups, err := parseAmbiguityLookup(ok)
		if err != nil {
			t.Fatal(err)
		}
		if err := validateLookupOperationEscaping(lookups); err != nil {
			t.Errorf("known-positive %q was refused: %v", ok, err)
		}
	}
}

func TestTheFlagsMustNameOnlyDeclaredOperations(t *testing.T) {
	decls := map[string]serviceDecl{
		"priorauth": {base: "http://h", grants: serviceGrantsOpen, pathTemplate: "/{operation}", operations: []string{"GetCoverage", "ByKey"}},
		"billing":   {base: "http://b", grants: serviceGrantsOpen, legacy: true},
	}
	good, _ := parseAmbiguityLookup("priorauth.GetCoverage=priorauth.ByKey")
	if err := validateServiceFlagsAgainstDecls(decls, good, map[string]bool{"priorauth.GetCoverage": true}); err != nil {
		t.Fatalf("known-positive: %v", err)
	}
	badLookup, _ := parseAmbiguityLookup("priorauth.GetCoverage=priorauth.Missing")
	if err := validateServiceFlagsAgainstDecls(decls, badLookup, nil); err == nil ||
		!strings.Contains(err.Error(), "--ambiguity-lookup") || !strings.Contains(err.Error(), `"priorauth"`) || !strings.Contains(err.Error(), `"Missing"`) {
		t.Errorf("a lookup outside operations: err = %v", err)
	}
	if err := validateServiceFlagsAgainstDecls(decls, nil, map[string]bool{"priorauth.admin": true}); err == nil ||
		!strings.Contains(err.Error(), "--idempotency-key-ops") || !strings.Contains(err.Error(), `"admin"`) {
		t.Errorf("an idempotency op outside operations: err = %v", err)
	}
	// A service with no operations list is never checked; both maps empty is a no-op.
	otherLookup, _ := parseAmbiguityLookup("billing.charge=billing.anything")
	if err := validateServiceFlagsAgainstDecls(decls, otherLookup, map[string]bool{"billing.x": true}); err != nil {
		t.Errorf("a service without operations was checked: %v", err)
	}
	if err := validateServiceFlagsAgainstDecls(nil, nil, nil); err != nil {
		t.Errorf("empty inputs: %v", err)
	}
}

// TestMainChecksTheServiceFlagsAgainstTheDeclarations: main() reaches its boot
// region only after connecting to a database, so the check's PLACEMENT is read
// from main.go's syntax tree with the scan the stock-flags test uses: a call
// that is one of main's own top-level statements, not inside an if.
func TestMainChecksTheServiceFlagsAgainstTheDeclarations(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !callsOnTheLeg(t, string(src), "validateServiceFlagsAgainstDecls")["validateServiceFlagsAgainstDecls"] {
		t.Error("main() does not call validateServiceFlagsAgainstDecls from one of its own top-level statements")
	}
	// Negative control: the same call inside an `if len(...) > 0` block is not found.
	const inIf = "package main\nfunc main() {\nif len(os.Args) > 1 { _ = validateServiceFlagsAgainstDecls() }\n}\n"
	if callsOnTheLeg(t, inIf, "validateServiceFlagsAgainstDecls")["validateServiceFlagsAgainstDecls"] {
		t.Error("the scan reads a call inside an if as unconditional")
	}
}

// TestAServicesFileEntryIsCalledThroughTheProductionGuard is the loader -> caller
// join. cleat#4515 S2b's narrowing HAS arrived: a file entry reaches an
// exemptible range only when the entry says so (loopback / private), while the
// non-exemptible floor still refuses whatever it says.
func TestAServicesFileEntryIsCalledThroughTheProductionGuard(t *testing.T) {
	srv := newCountingServer(t, okHandler)
	srv2 := newCountingServer(t, okHandler)
	file := `{"services":{
	  "priorauth":{"url":"` + srv.URL + `","grants":"open","path_template":"/{operation}","operations":["GetCoverage"],"loopback":true},
	  "metadata":{"url":"http://169.254.169.254","grants":"open","private":true,"loopback":true}}}`
	fileDecls, err := loadServicesFile(writeServicesFile(t, file))
	if err != nil {
		t.Fatal(err)
	}
	flagDecls, err := parseServiceEndpoints("billing=" + srv2.URL)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := mergeServiceDecls(flagDecls, fileDecls)
	if err != nil {
		t.Fatal(err)
	}
	c := &dbServiceCaller{serviceEndpoints: merged} // no egress field: the production guard
	// A bare caller has no client timeout of its own, so a guard-removing mutant
	// would dial 169.254.169.254 until the package timeout.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := c.Call(ctx, "priorauth", "GetCoverage", `{}`); err != nil {
		t.Fatalf("a file entry on loopback was refused: %v", err)
	}
	if srv.count() != 1 || srv.lastURI() != "/GetCoverage" {
		t.Errorf("file entry: count %d, uri %q, want 1 at /GetCoverage", srv.count(), srv.lastURI())
	}
	if _, err := c.Call(ctx, "billing", "charge", `{}`); err != nil {
		t.Fatalf("the merged flag entry was refused: %v", err)
	}
	if srv2.count() != 1 || srv2.lastURI() != "/call/billing/charge" {
		t.Errorf("flag entry: count %d, uri %q", srv2.count(), srv2.lastURI())
	}
	_, err = c.Call(ctx, "metadata", "x", `{}`)
	if err == nil || !strings.Contains(err.Error(), "cannot be exempted") {
		t.Fatalf("a file entry on 169.254.169.254: err = %v, want the guard's \"cannot be exempted\" text (the host was named and overruled)", err)
	}
}
