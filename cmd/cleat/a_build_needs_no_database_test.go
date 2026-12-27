package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/wasm"
)

// cleat#4937. A build opens no database unless it is resolving a child through
// one, and then says so. Each case runs resolveBuildChildVersionsE in a temp
// directory with the opener swapped for a recorder, and no CLEAT_* variable.

type opener struct {
	calls int
	err   error
}

func (o *opener) install(t *testing.T) {
	openBuildDB = func(connStr string) (*sql.DB, error) {
		o.calls++
		if o.err != nil {
			return nil, o.err
		}
		return openPostgresDB(connStr) // sql.Open only: no connection is made
	}
}

func buildEnv(t *testing.T) string {
	t.Helper()
	clearCleatEnv(t)
	dir := t.TempDir()
	t.Chdir(dir)
	return dir
}

func writeLock(t *testing.T, entries map[string]int) {
	t.Helper()
	lf := &wasm.LockFile{Version: wasm.LockFileVersion, Policy: "stable", Entries: map[string]wasm.LockEntry{}}
	for n, v := range entries {
		lf.Entries[n] = wasm.LockEntry{Version: v}
	}
	if err := wasm.WriteLockFile(".", lf); err != nil {
		t.Fatal(err)
	}
}

func lockVersions(t *testing.T) map[string]int {
	t.Helper()
	lf, err := wasm.ReadLockFile(".")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for n, e := range lf.Entries {
		out[n] = e.Version
	}
	return out
}

func resolveE(t *testing.T, tgt cliTarget, children []string, channel string) (map[string]int, string, string, error) {
	t.Helper()
	set := map[string]bool{}
	for _, c := range children {
		set[c] = true
	}
	var so, se bytes.Buffer
	res, err := resolveBuildChildVersionsE(context.Background(), tgt, set, channel, false, &so, &se)
	return res, so.String(), se.String(), err
}

func TestABuildWithNoTargetOpensNoDatabase(t *testing.T) {
	buildEnv(t)
	o := &opener{}
	o.install(t)
	// (a) children, no target, no lock: a warning, nothing opened.
	res, _, se, err := resolveE(t, cliTarget{}, []string{"a"}, "latest")
	if err != nil || res != nil || o.calls != 0 || !strings.Contains(se, "no cleat.lock and no target") {
		t.Fatalf("res %v err %v calls %d stderr %q", res, err, o.calls, se)
	}
	// (b) frozen with no child and no lock.
	_, _, se, err = resolveE(t, cliTarget{}, nil, "frozen")
	if err != nil || o.calls != 0 || !strings.Contains(se, "--channel frozen found no child") {
		t.Fatalf("err %v calls %d stderr %q", err, o.calls, se)
	}
	// (a') the lock is read, which is what unsetting CLEAT_API leads to.
	writeLock(t, map[string]int{"pinned-child": 7})
	res, so, _, err := resolveE(t, cliTarget{}, []string{"pinned-child"}, "stable")
	if err != nil || res["pinned-child"] != 7 || o.calls != 0 || !strings.Contains(so, "Read cleat.lock") {
		t.Fatalf("res %v err %v calls %d", res, err, o.calls)
	}
}

func TestADatabaseBuildSaysWhichDatabaseAndNeverPrintsTheDSN(t *testing.T) {
	buildEnv(t)
	const dsn = "postgres://u:pw-MARKER-4937@127.0.0.1:1/x"
	buildDBConnStr = func() string { return dsn }
	tgt := cliTarget{Kind: targetDatabase, Source: "CLEAT_DATABASE_URL"}

	// (c) the opener's error contains the DSN: a known-positive for the redaction.
	o := &opener{err: fmt.Errorf("dial failed for %s", dsn)}
	o.install(t)
	_, so, se, err := resolveE(t, tgt, []string{"a"}, "stable")
	if err == nil || o.calls != 1 || !strings.Contains(err.Error(), "the database named by CLEAT_DATABASE_URL") {
		t.Fatalf("err %v calls %d", err, o.calls)
	}
	if !strings.Contains(se, "from the database named by CLEAT_DATABASE_URL") {
		t.Errorf("the notice must come before the read: %q", se)
	}
	for _, s := range []string{so, se, err.Error()} {
		if strings.Contains(s, "pw-MARKER-4937") {
			t.Fatalf("the password leaked: %q", s)
		}
	}

	// The same when the failure comes from the first store query, not from open.
	o = &opener{}
	o.install(t)
	_, _, se, err = resolveE(t, tgt, []string{"a"}, "stable")
	if err == nil || o.calls != 1 || strings.Contains(err.Error()+se, "pw-MARKER-4937") {
		t.Fatalf("err %v calls %d stderr %q", err, o.calls, se)
	}

	// (c') a provider that produced no connection string: nothing is opened.
	buildDBConnStr = func() string { return "" }
	o = &opener{}
	o.install(t)
	_, _, _, err = resolveE(t, cliTarget{Kind: targetDatabase, Source: "--db-credential-provider vault"}, []string{"a"}, "stable")
	if err == nil || o.calls != 0 || !strings.Contains(err.Error(), "--db-credential-provider vault selected the database but produced no connection string") {
		t.Fatalf("err %v calls %d", err, o.calls)
	}
	if _, serr := os.Stat("cleat.lock"); serr == nil {
		t.Error("nothing may be written on an error")
	}

	// (e) a database target with NO children never opens it, and reads the lock.
	buildDBConnStr = func() string { return dsn }
	writeLock(t, map[string]int{"x": 3})
	before, _ := os.ReadFile("cleat.lock")
	o = &opener{}
	o.install(t)
	res, _, _, err := resolveE(t, tgt, nil, "frozen")
	after, _ := os.ReadFile("cleat.lock")
	if err != nil || o.calls != 0 || res["x"] != 3 || !bytes.Equal(before, after) {
		t.Fatalf("res %v err %v calls %d", res, err, o.calls)
	}
}

func workerTarget(f *fakeWorker, source string) cliTarget {
	return cliTarget{Kind: targetWorker, Source: source, WorkerURL: f.URL}
}

func TestABuildResolvesChildrenOverAWorker(t *testing.T) {
	buildEnv(t)
	t.Setenv("CLEAT_API_KEY", "k")
	f := newFakeWorker(t, map[string]fakeReply{
		"GET /api/versions/by-name/a/tags": {200, `{"stable":2}`},
		"GET /api/versions/by-name/b/tags": {200, `{}`},
		"GET /api/versions/by-name/b":      {200, `[{"version":3,"disabled_at":"2026-01-01T00:00:00Z"},{"version":1}]`},
		"GET /api/versions/by-name/c":      {200, `[{"version":9}]`},
	})
	writeLock(t, map[string]int{"x": 5})
	res, so, se, err := resolveE(t, workerTarget(f, "--worker-url"), []string{"a", "b"}, "stable")
	if err != nil || res["a"] != 2 || res["b"] != 1 || res["x"] != 5 {
		t.Fatalf("res %v err %v", res, err)
	}
	if !strings.Contains(se, "from the worker at "+f.URL) || !strings.Contains(so, "Wrote cleat.lock") {
		t.Errorf("stdout %q stderr %q", so, se)
	}
	if got := lockVersions(t); got["a"] != 2 || got["b"] != 1 || got["x"] != 5 {
		t.Errorf("lock %v", got)
	}
	f.Hits = nil
	res, _, _, err = resolveE(t, workerTarget(f, "--worker-url"), []string{"c"}, "latest")
	if err != nil || res["c"] != 9 || len(f.Hits) != 1 || f.Hits[0] != "GET /api/versions/by-name/c" {
		t.Fatalf("res %v err %v hits %v", res, err, f.Hits)
	}
}

func TestABuildWithNoChildrenNeedsNoWorkerConfiguration(t *testing.T) {
	buildEnv(t)
	t.Setenv("CLEAT_TENANT_ID", "t")
	writeLock(t, map[string]int{"x": 1})
	f := newFakeWorker(t, nil)
	// No key, a bad URL and an ambient tenant: nothing is validated, nothing is asked.
	for _, tgt := range []cliTarget{workerTarget(f, "CLEAT_API"), {Kind: targetWorker, Source: "CLEAT_API", WorkerURL: "ftp://bad"}} {
		res, _, _, err := resolveE(t, tgt, nil, "stable")
		if err != nil || res["x"] != 1 || f.hits() != 0 {
			t.Fatalf("res %v err %v hits %d", res, err, f.hits())
		}
	}
}

// C3 (cleat#5030): the channel tags of an internal child are read from the
// tenant-scoped by-name route, so the build resolves the child and neither keeps a
// lock pin nor refuses. The old route answers 404 for it, and the fake still does:
// reaching it would send the build to a pin or a refusal.
func TestAnInternalChildOverAWorkerResolvesItsChannelTags(t *testing.T) {
	buildEnv(t)
	t.Setenv("CLEAT_API_KEY", "k")
	f := newFakeWorker(t, map[string]fakeReply{
		"GET /api/workflows/internal-child/tags":        {404, `{"error":"workflow definition not found"}`},
		"GET /api/versions/by-name/internal-child/tags": {200, `{"stable":4}`},
		"GET /api/versions/by-name/internal-child":      {200, `[{"version":4,"exposure":"internal"}]`},
		"GET /api/versions/by-name/latest-child":        {200, `[{"version":7,"exposure":"internal"},{"version":6,"disabled_at":"2026-01-01T00:00:00Z"}]`},
	})
	res, _, se, err := resolveE(t, workerTarget(f, "CLEAT_API"), []string{"internal-child"}, "stable")
	if err != nil || res["internal-child"] != 4 {
		t.Fatalf("res %v err %v", res, err)
	}
	if strings.Contains(se, "kept cleat.lock's pin") || strings.Contains(se, "#5030") {
		t.Errorf("an internal child needs no pin and no refusal: %q", se)
	}
	if _, serr := os.Stat("cleat.lock"); serr != nil {
		t.Errorf("the build resolved the child and must write the lock: %v", serr)
	}
	for _, h := range f.Hits {
		if strings.HasPrefix(h, "GET /api/workflows/") {
			t.Errorf("the exposure-gated route was used: %v", f.Hits)
		}
	}
	// --channel latest reads the listing, newest non-deprecated version.
	res, _, _, err = resolveE(t, workerTarget(f, "CLEAT_API"), []string{"latest-child"}, "latest")
	if err != nil || res["latest-child"] != 7 {
		t.Fatalf("res %v err %v", res, err)
	}
}

// C4: a 404 from the tags route is confirmed against the listing and never
// trusted. The worker answers it only for a name with no versions, so a 404 beside
// listed versions is a proxy's, and keeping the old pin would say nothing true.
func TestATags404IsConfirmedAgainstTheListing(t *testing.T) {
	buildEnv(t)
	t.Setenv("CLEAT_API_KEY", "k")
	tags := "GET /api/versions/by-name/pinned-child/tags"
	list := "GET /api/versions/by-name/pinned-child"

	t.Run("no versions listed is no versions deployed", func(t *testing.T) {
		f := newFakeWorker(t, map[string]fakeReply{
			tags: {404, `{"error":"workflow definition not found"}`},
			list: {200, `[]`},
		})
		writeLock(t, map[string]int{"pinned-child": 2})
		before, _ := os.ReadFile("cleat.lock")
		_, _, _, err := resolveE(t, workerTarget(f, "CLEAT_API"), []string{"pinned-child"}, "stable")
		if err == nil || !strings.Contains(err.Error(), "no non-deprecated versions deployed") {
			t.Fatalf("want the no-versions error: %v", err)
		}
		if after, _ := os.ReadFile("cleat.lock"); !bytes.Equal(before, after) {
			t.Error("the lock changed")
		}
	})
	t.Run("a listed version makes the 404 an error that keeps no pin", func(t *testing.T) {
		f := newFakeWorker(t, map[string]fakeReply{
			tags: {404, `{"error":"no route"}`},
			list: {200, `[{"version":4},{"version":3}]`},
		})
		writeLock(t, map[string]int{"pinned-child": 2})
		before, _ := os.ReadFile("cleat.lock")
		_, _, _, err := resolveE(t, workerTarget(f, "CLEAT_API"), []string{"pinned-child"}, "stable")
		if err == nil || !strings.Contains(err.Error(), "HTTP 404") || !strings.Contains(err.Error(), "lists 2 version(s)") {
			t.Fatalf("want an error naming the 404 and the listing: %v", err)
		}
		if after, _ := os.ReadFile("cleat.lock"); !bytes.Equal(before, after) {
			t.Error("the lock changed")
		}
	})
	t.Run("a worker that predates by-name is an error with the upgrade hint, not no-versions", func(t *testing.T) {
		// A numeric name reads as a version on the old route: tags is an unknown
		// action (404), and the listing is a malformed legacy path (400).
		f := newFakeWorker(t, map[string]fakeReply{
			"GET /api/versions/by-name/123/tags": {404, `{"error":"unknown action: tags"}`},
			"GET /api/versions/by-name/123":      {400, `{"error":"bad request"}`},
		})
		_, _, _, err := resolveE(t, workerTarget(f, "CLEAT_API"), []string{"123"}, "stable")
		if err == nil || !strings.Contains(err.Error(), "predate /api/versions/by-name") || strings.Contains(err.Error(), "no non-deprecated") {
			t.Fatalf("want the upgrade hint: %v", err)
		}
	})
}

func TestOnlyAConfirmed404KeepsNoPinAndNoOtherFailureDoes(t *testing.T) {
	buildEnv(t)
	t.Setenv("CLEAT_API_KEY", "k")
	for name, rep := range map[string]fakeReply{
		"500": {500, `{"error":"boom"}`}, "401": {401, `{"error":"no"}`}, "403": {403, `{}`}, "302": {302, ``},
		"not json": {200, `not json`}, "null": {200, `null`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeWorker(t, map[string]fakeReply{
				"GET /api/versions/by-name/pinned-child/tags": rep,
				"GET /api/versions/by-name/pinned-child":      {200, `[{"version":4}]`},
			})
			writeLock(t, map[string]int{"pinned-child": 2})
			before, _ := os.ReadFile("cleat.lock")
			_, _, _, err := resolveE(t, workerTarget(f, "CLEAT_API"), []string{"pinned-child"}, "stable")
			after, _ := os.ReadFile("cleat.lock")
			if err == nil {
				t.Fatal("must be an error: the pin is not kept on this failure")
			}
			// The tags request is the only one: no fallback follows a failure that
			// is not a confirmed-able 404.
			for _, h := range f.Hits {
				if h != "GET /api/versions/by-name/pinned-child/tags" {
					t.Errorf("no request other than the tags read may follow: %v", f.Hits)
				}
			}
			if !bytes.Equal(before, after) {
				t.Error("the lock changed")
			}
		})
	}
}

// C5: "stale" and a name containing "/" resolve like any other name; "." and ".."
// are refused (or keep their pin) without a request.
func TestStaleAndSlashChildrenResolveAndDotChildrenAreRefusedWithoutARequest(t *testing.T) {
	buildEnv(t)
	t.Setenv("CLEAT_API_KEY", "k")
	f := newFakeWorker(t, map[string]fakeReply{
		"GET /api/versions/by-name/stale/tags": {200, `{"stable":3}`},
		"GET /api/versions/by-name/x%2Fy/tags": {200, `{"stable":5}`},
	})
	res, _, _, err := resolveE(t, workerTarget(f, "--worker-url"), []string{"stale", "x/y"}, "stable")
	if err != nil || res["stale"] != 3 || res["x/y"] != 5 {
		t.Fatalf("res %v err %v hits %v", res, err, f.Hits)
	}

	g := newFakeWorker(t, nil)
	_, _, _, err = resolveE(t, workerTarget(g, "--worker-url"), []string{"."}, "stable")
	if err == nil || !strings.Contains(err.Error(), "'.' or '..'") || strings.Contains(err.Error(), "--channel latest") {
		t.Fatalf("err %v", err)
	}
	writeLock(t, map[string]int{".": 1})
	res, _, _, err = resolveE(t, workerTarget(g, "--worker-url"), []string{"."}, "stable")
	if err != nil || res["."] != 1 || g.hits() != 0 {
		t.Fatalf("res %v err %v hits %d", res, err, g.hits())
	}
}

func TestAnExplicitTenantIsRefusedOnAWorkerBuildWithChildren(t *testing.T) {
	buildEnv(t)
	t.Setenv("CLEAT_API_KEY", "k")
	explicitGlobalFlags["tenant"] = true
	f := newFakeWorker(t, nil)
	_, _, _, err := resolveE(t, workerTarget(f, "CLEAT_API"), []string{"a"}, "stable")
	if err == nil || !strings.Contains(err.Error(), "--tenant") || f.hits() != 0 {
		t.Fatalf("err %v hits %d", err, f.hits())
	}
	if _, _, _, err := resolveE(t, workerTarget(f, "CLEAT_API"), nil, "stable"); err != nil {
		t.Errorf("without children --tenant is not consulted: %v", err)
	}
}

func TestCurrentBuildTargetSelectsLazilyButNeverReselects(t *testing.T) {
	clearCleatEnv(t)
	t.Setenv("CLEAT_DATABASE_URL", "postgres://x")
	if got := currentBuildTarget(&bytes.Buffer{}); got.Kind != targetDatabase {
		t.Fatalf("got %+v", got)
	}
	buildTarget = &cliTarget{Kind: targetNone}
	if got := currentBuildTarget(&bytes.Buffer{}); got.Kind != targetNone {
		t.Fatalf("a set target must not be re-selected: %+v", got)
	}
}
