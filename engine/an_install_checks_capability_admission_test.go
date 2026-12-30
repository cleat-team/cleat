package engine

// cleat#5260: an install runs capability admission, in the store, inside the install's own
// transaction, before any definition row is written.
//
// These cases run inside TestAnInstallCopiesEveryColumnOfItsMembers' per-dialect body, so they
// share its rig (a store per tenant over the least-privileged login, an operator connection to
// seed and count through) and its skip budget: none of them adds a skip name. The deriver is a
// stub keyed on the member's bytes, because what is under test is the store's use of it (which
// bytes it is handed, what is refused, what is written), not the contract registry, which the
// worker supplies and whose own tests cover it.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
)

// capStub is a RequiredCapabilities function over the rig's members. Each member's bytes are
// distinct (libMember.wasm), so the bytes alone say which member the store handed over.
type capStub struct {
	ids        map[string][]string // member bytes -> the call ids it requires
	unmeasured map[string]string   // member bytes -> the reason its set cannot be judged
	fail       map[string]error    // member bytes -> a derivation failure
	seen       [][]byte
}

func (c *capStub) on(m libMember, ids ...string) { c.ids[string(m.wasm())] = ids }

func (c *capStub) derive(wasm []byte) ([]string, string, error) {
	c.seen = append(c.seen, append([]byte(nil), wasm...))
	if err := c.fail[string(wasm)]; err != nil {
		return nil, "", err
	}
	if r := c.unmeasured[string(wasm)]; r != "" {
		return nil, r, nil
	}
	return c.ids[string(wasm)], "", nil
}

func newCapStub() *capStub {
	return &capStub{ids: map[string][]string{}, unmeasured: map[string]string{}, fail: map[string]error{}}
}

func runAnInstallChecksCapabilityAdmission(
	t *testing.T, rig *libInstallRig,
	newLibrary func(*testing.T) string,
	bundle func(*testing.T, string, string, ...libMember),
	defRows func(*testing.T, string) map[string]map[string]string,
	installRow func(*testing.T, string, string) (map[string]string, bool),
	assertNothingWritten func(*testing.T, string, string),
) {
	t.Helper()
	ctx := context.Background()
	const tenant = "f2000000-0000-4000-8000-0000000035a0"
	const (
		served   = "call.cleat_t5260_served"
		unserved = "call.cleat_t5260_unserved_x"
		unservY  = "call.cleat_t5260_unserved_y"
	)
	member := func(name string, version, variant int) libMember {
		return libMember{name: name, version: version, exposure: "auth", variant: variant, deps: `{}`}
	}
	by := func(library string, m libMember) string {
		return fmt.Sprintf("member %q version %d of library %q", m.name, m.version, library)
	}
	capTable := rig.dialect.registeredCapabilitiesTable()
	forgetIDs := func() {
		_, _ = rig.admin.Exec(`DELETE FROM ` + capTable + ` WHERE capability_id LIKE 'call.cleat_t5260_%'`)
	}
	// The pool record: the one served id is recorded the way a worker's registration does, and the
	// unserved ones never are.
	seedRecord := func(t *testing.T) {
		t.Helper()
		forgetIDs()
		t.Cleanup(forgetIDs)
		if err := recordCapabilitiesOn(ctx, rig.admin, rig.dialect, []CapabilityRow{{ID: served, State: CapabilityServed}}); err != nil {
			t.Fatalf("%s: seed the capability record: %v", rig.name, err)
		}
	}
	overrideRows := func(t *testing.T) string {
		t.Helper()
		return rig.query(t, "", `SELECT `+rig.text("count(*)")+` AS n FROM admin.capability_admission_overrides`)[0]["n"]
	}
	install := func(stub *capStub, library, version string) (InstallLibraryResult, error) {
		req := InstallLibraryRequest{Library: library, BundleVersion: version, InstalledBy: "t"}
		if stub != nil {
			req.RequiredCapabilities = stub.derive
		}
		return rig.store(tenant).InstallLibraryBundle(ctx, req)
	}
	entries := func(e *UnmetLibraryCapabilitiesError) []string {
		var out []string
		for _, m := range e.Missing {
			out = append(out, m.ID+"<-"+m.RequiredBy+"|"+m.Code)
		}
		return out
	}

	t.Run("a core member needing a call no worker serves refuses the install and writes nothing (cleat#5260)", func(t *testing.T) {
		library := newLibrary(t)
		seedRecord(t)
		m := member("cap-core", 1, 1)
		rig.seedMember(t, library, m)
		bundle(t, library, "1.0.0", m)
		stub := newCapStub()
		stub.on(m, served, unserved)

		_, err := install(stub, library, "1.0.0")
		var unmet *UnmetLibraryCapabilitiesError
		if !errors.As(err, &unmet) || !errors.Is(err, ErrUnmetCapabilities) {
			t.Fatalf("%s: install = %v, want an *UnmetLibraryCapabilitiesError that is ErrUnmetCapabilities", rig.name, err)
		}
		want := []string{unserved + "<-" + by(library, m) + "|" + CapabilityCodeTierLacks}
		if got := entries(unmet); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: missing = %v, want exactly %v (the served id must not be listed)", rig.name, got, want)
		}
		if unmet.Library != library || unmet.BundleVersion != "1.0.0" {
			t.Errorf("%s: the error names %q @ %q", rig.name, unmet.Library, unmet.BundleVersion)
		}
		assertNothingWritten(t, tenant, library)
		if n := len(defRows(t, tenant)); n != 0 {
			t.Errorf("%s: a refused install left %d workflow_defs rows", rig.name, n)
		}

		// The refusal was the cause: once a worker has served the id, the same install lands.
		if err := recordCapabilitiesOn(ctx, rig.admin, rig.dialect, []CapabilityRow{{ID: unserved, State: CapabilityServed}}); err != nil {
			t.Fatal(err)
		}
		if _, err := install(stub, library, "1.0.0"); err != nil {
			t.Fatalf("%s: the same install after the id was served failed: %v", rig.name, err)
		}
		if n := len(defRows(t, tenant)); n != 1 {
			t.Errorf("%s: %d definitions after the install, want 1", rig.name, n)
		}
	})

	t.Run("an upgrade to a bundle that needs an unserved call is refused and leaves bundle 1 as it was (cleat#5260)", func(t *testing.T) {
		library := newLibrary(t)
		seedRecord(t)
		m1, m2 := member("cap-up-one", 1, 1), member("cap-up-two", 1, 2)
		rig.seedMember(t, library, m1)
		rig.seedMember(t, library, m2)
		bundle(t, library, "1.0.0", m1)
		bundle(t, library, "2.0.0", m1, m2)
		stub := newCapStub()
		stub.on(m1, served)
		stub.on(m2, unserved)

		if _, err := install(stub, library, "1.0.0"); err != nil {
			t.Fatalf("%s: install of bundle 1: %v", rig.name, err)
		}
		before := defRows(t, tenant)
		beforeRec, _ := installRow(t, tenant, library)

		_, err := install(stub, library, "2.0.0")
		if !errors.Is(err, ErrUnmetCapabilities) {
			t.Fatalf("%s: upgrade = %v, want ErrUnmetCapabilities", rig.name, err)
		}
		after := defRows(t, tenant)
		if len(after) != len(before) {
			t.Errorf("%s: %d definitions after a refused upgrade, was %d", rig.name, len(after), len(before))
		}
		for k, row := range before {
			for col, v := range row {
				if after[k][col] != v {
					t.Errorf("%s: %s column %s changed from %q to %q by a refused upgrade", rig.name, k, col, v, after[k][col])
				}
			}
		}
		if rec, _ := installRow(t, tenant, library); rec["bundle_version"] != "1.0.0" || rec["installed_at"] != beforeRec["installed_at"] {
			t.Errorf("%s: the install record moved after a refused upgrade: %v, was %v", rig.name, rec, beforeRec)
		}
	})

	t.Run("one answer names every missing call with every member that needs it (cleat#5260)", func(t *testing.T) {
		library := newLibrary(t)
		seedRecord(t)
		a, b, c := member("cap-a", 1, 1), member("cap-b", 1, 2), member("cap-c", 1, 3)
		for _, m := range []libMember{a, b, c} {
			rig.seedMember(t, library, m)
		}
		bundle(t, library, "1.0.0", a, b, c)
		stub := newCapStub()
		stub.on(a, served, unserved)
		stub.on(b, unservY)
		stub.on(c, unservY, served)

		_, err := install(stub, library, "1.0.0")
		var unmet *UnmetLibraryCapabilitiesError
		if !errors.As(err, &unmet) {
			t.Fatalf("%s: install = %v, want an *UnmetLibraryCapabilitiesError", rig.name, err)
		}
		tl := "|" + CapabilityCodeTierLacks
		want := []string{
			unserved + "<-" + by(library, a) + tl,
			unservY + "<-" + by(library, b) + tl,
			unservY + "<-" + by(library, c) + tl,
		}
		if got := entries(unmet); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: missing =\n%s\nwant\n%s", rig.name, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		assertNothingWritten(t, tenant, library)
	})

	t.Run("the deriver is handed each member's published bytes exactly, and an all-served bundle installs clean (cleat#5260)", func(t *testing.T) {
		library := newLibrary(t)
		seedRecord(t)
		a, b := member("cap-bytes-a", 1, 4), member("cap-bytes-b", 1, 9)
		rig.seedMember(t, library, a)
		rig.seedMember(t, library, b)
		bundle(t, library, "1.0.0", a, b)
		stub := newCapStub()
		stub.on(a, served)
		stub.on(b, served)

		res, err := install(stub, library, "1.0.0")
		if err != nil {
			t.Fatalf("%s: install: %v", rig.name, err)
		}
		var got []string
		for _, s := range stub.seen {
			got = append(got, string(s))
		}
		sort.Strings(got)
		want := []string{string(a.wasm()), string(b.wasm())}
		sort.Strings(want)
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%s: the deriver saw %d byte strings that are not the two published members' bytes", rig.name, len(stub.seen))
		}
		if res.CapabilityCheck != nil || len(res.UnmeasuredMembers) != 0 {
			t.Errorf("%s: a fully judged bundle carries %+v / %v", rig.name, res.CapabilityCheck, res.UnmeasuredMembers)
		}
		if n := len(defRows(t, tenant)); n != 2 {
			t.Errorf("%s: %d definitions, want 2", rig.name, n)
		}
	})

	t.Run("a member whose set cannot be judged is admitted with the unmeasured payload, and a core member beside it is still enforced (cleat#5260)", func(t *testing.T) {
		library := newLibrary(t)
		seedRecord(t)
		u, core := member("cap-unmeasured", 1, 5), member("cap-core-ok", 1, 6)
		rig.seedMember(t, library, u)
		rig.seedMember(t, library, core)
		bundle(t, library, "1.0.0", u, core)
		stub := newCapStub()
		stub.unmeasured[string(u.wasm())] = "stub: component import listing not implemented"
		stub.on(core, served)
		overridesBefore := overrideRows(t)

		res, err := install(stub, library, "1.0.0")
		if err != nil {
			t.Fatalf("%s: install: %v", rig.name, err)
		}
		if res.CapabilityCheck == nil || res.CapabilityCheck.Status != CapabilityCheckUnmeasured {
			t.Fatalf("%s: CapabilityCheck = %+v, want status unmeasured", rig.name, res.CapabilityCheck)
		}
		wantReason := fmt.Sprintf("member %q version 1: stub: component import listing not implemented", u.name)
		if res.CapabilityCheck.Reason != wantReason {
			t.Errorf("%s: reason = %q, want %q", rig.name, res.CapabilityCheck.Reason, wantReason)
		}
		if len(res.UnmeasuredMembers) != 1 || res.UnmeasuredMembers[0].Name != u.name {
			t.Errorf("%s: UnmeasuredMembers = %v, want the one unmeasured member", rig.name, res.UnmeasuredMembers)
		}
		if n := len(defRows(t, tenant)); n != 2 {
			t.Errorf("%s: %d definitions, want 2 (the unmeasured member is installed)", rig.name, n)
		}
		if got := overrideRows(t); got != overridesBefore {
			t.Errorf("%s: admission overrides went from %s to %s: an unmeasured member records nothing", rig.name, overridesBefore, got)
		}

		// The core member beside it is still enforced: take its served id away and the bundle is refused.
		stub.on(core, unserved)
		if _, err := install(stub, library, "1.0.0"); !errors.Is(err, ErrUnmetCapabilities) {
			t.Errorf("%s: a core member beside an unmeasured one was not enforced: %v", rig.name, err)
		}
	})

	t.Run("a deriver that fails refuses the install, names the member, and writes nothing (cleat#5260)", func(t *testing.T) {
		library := newLibrary(t)
		seedRecord(t)
		ok, bad := member("cap-fine", 1, 7), member("cap-underivable", 1, 8)
		rig.seedMember(t, library, ok)
		rig.seedMember(t, library, bad)
		bundle(t, library, "1.0.0", ok, bad)
		stub := newCapStub()
		stub.on(ok, served)
		stub.fail[string(bad.wasm())] = errors.New("the registry is gone")

		_, err := install(stub, library, "1.0.0")
		var noSet *LibraryMemberRequiredSetError
		if !errors.Is(err, ErrCapabilityRequiredSetUnavailable) || !errors.As(err, &noSet) {
			t.Fatalf("%s: install = %v, want a *LibraryMemberRequiredSetError", rig.name, err)
		}
		if noSet.Name != bad.name || noSet.Version != 1 {
			t.Errorf("%s: names member %q version %d, want %q version 1", rig.name, noSet.Name, noSet.Version, bad.name)
		}
		assertNothingWritten(t, tenant, library)
	})

	if rig.dialect == DialectPostgres {
		// Registered under the PostgreSQL arm only, with no t.Skip, so that no skip name appears on
		// SQL Server: the per-job skip budget for this test's SQL Server subtests holds as it was.
		// cmd/cleat-worker's app-login test measures the same refusal on both dialects.
		t.Run("a pool record the install cannot read refuses a bundle with something to check, and not one with nothing (cleat#5260)", func(t *testing.T) {
			library := newLibrary(t)
			seedRecord(t)
			core, comp := member("cap-needs-record", 1, 10), member("cap-component", 1, 11)
			rig.seedMember(t, library, core)
			rig.seedMember(t, library, comp)
			bundle(t, library, "1.0.0", core)
			bundle(t, library, "2.0.0", comp)
			stub := newCapStub()
			stub.on(core, served)
			stub.unmeasured[string(comp.wasm())] = "stub: not judged"

			grant := `GRANT SELECT, INSERT, UPDATE ON admin.registered_capabilities TO cleat_rls_test_role`
			if _, err := rig.admin.Exec(`REVOKE SELECT ON admin.registered_capabilities FROM cleat_rls_test_role`); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = rig.admin.Exec(grant) })

			_, err := install(stub, library, "1.0.0")
			if !errors.Is(err, ErrCapabilityRecordUnavailable) {
				t.Fatalf("%s: install with an unreadable record = %v, want ErrCapabilityRecordUnavailable", rig.name, err)
			}
			assertNothingWritten(t, tenant, library)
			if n := len(defRows(t, tenant)); n != 0 {
				t.Errorf("%s: %d definitions after a refused install", rig.name, n)
			}

			// Nothing to check reads nothing: an all-unmeasured bundle installs on the same revoked role.
			if _, err := install(stub, library, "2.0.0"); err != nil {
				t.Errorf("%s: an all-unmeasured bundle needed the record: %v", rig.name, err)
			}
		})
	}

	t.Run("a request with no deriver runs no admission (cleat#5260)", func(t *testing.T) {
		library := newLibrary(t)
		seedRecord(t)
		m := member("cap-nil-deriver", 1, 12)
		rig.seedMember(t, library, m)
		bundle(t, library, "1.0.0", m)
		res, err := install(nil, library, "1.0.0")
		if err != nil || res.CapabilityCheck != nil {
			t.Fatalf("%s: install = %+v, %v; want today's behaviour with no deriver", rig.name, res, err)
		}
	})

	t.Run("a member with an unmet plugin and a missing call is refused for the plugin first (cleat#5260)", func(t *testing.T) {
		library := newLibrary(t)
		seedRecord(t)
		const plugin = "unregistered-5260"
		rig.forgetPlugin(t, plugin)
		m := libMember{name: "cap-both", version: 1, exposure: "auth", variant: 13, deps: `{"` + plugin + `":"1.0.0"}`}
		rig.seedMember(t, library, m)
		bundle(t, library, "1.0.0", m)
		stub := newCapStub()
		stub.on(m, unserved)

		_, err := install(stub, library, "1.0.0")
		var plugins *UnmetPluginDepsError
		if !errors.As(err, &plugins) || errors.Is(err, ErrUnmetCapabilities) {
			t.Fatalf("%s: install = %v, want the plugin refusal and not the capability one (the refusal order is pinned)", rig.name, err)
		}
		if len(stub.seen) != 0 {
			t.Errorf("%s: the deriver ran %d times before the plugin refusal", rig.name, len(stub.seen))
		}
	})
}
