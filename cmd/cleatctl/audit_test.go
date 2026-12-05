package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/auditlog"
	"github.com/google/uuid"
)

// runAuditCapturing runs `cleatctl audit <args>` and returns its exit status and both
// output streams. The status is 0 when osExit is never reached.
func runAuditCapturing(t *testing.T, db *sql.DB, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	stdout, stderr = withExitPanicOutput(t, func() {
		orig := osExit
		defer func() { osExit = orig }()
		osExit = func(c int) { code = c; panic("EXIT") }
		runAudit(context.Background(), db, dialectPostgres, args)
	})
	return code, stdout, stderr
}

// The three exit statuses are the point of this command's interface: 1 sends the
// operator to the log, 2 sends them to the check, and a check that measured nothing
// must not agree with a log that is fine.
func TestAuditVerifyExitStatusesAreDistinct(t *testing.T) {
	adminDSN := os.Getenv("CLEAT_TEST_POSTGRES")
	if adminDSN == "" {
		adminDSN = os.Getenv("CLEAT_TEST_DB")
	}
	if adminDSN == "" {
		t.Skip("neither CLEAT_TEST_POSTGRES nor CLEAT_TEST_DB is set, skipping")
	}
	ctx := context.Background()
	admin, err := sql.Open("postgres", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if err := admin.PingContext(ctx); err != nil {
		t.Fatalf("configured PostgreSQL is unreachable: %v", err)
	}
	scratch := "cleat_ctl2047_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+scratch); err != nil {
		t.Fatalf("create scratch database: %v", err)
	}
	defer func() { _, _ = admin.Exec("DROP DATABASE IF EXISTS " + scratch + " WITH (FORCE)") }()
	u, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + scratch
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	testutil.SetupFullSchema(t, db, testutil.DialectPostgres)

	// 1. THE AUDIT TABLES ARE ABSENT: the check cannot look, and must say so with
	// status 2 -- not 0, which would read as a clean log.
	code, _, stderr := runAuditCapturing(t, db, "verify", "--all-tenants")
	if code != 2 || !strings.Contains(stderr, "UNMEASURED") {
		t.Errorf("with no audit tables: exit %d, stderr %q; want exit 2 and UNMEASURED", code, stderr)
	}

	// The plugin's own migrations, then real rows written by its own recorder.
	pl := auditlog.New()
	if err := plugin.RunMigrations(ctx, db, plugin.DialectPostgres, nil,
		[]*plugin.LoadedPlugin{{Plugin: pl, Healthy: true}}, plugin.WithSchema("public")); err != nil {
		t.Fatalf("the plugin's migrations: %v", err)
	}
	pdb := &engine.SQLDBAdapter{DB: db, Dialect: plugin.DialectPostgres}
	if err := pl.Init(ctx, &plugin.Environment{DB: pdb, Dialect: plugin.DialectPostgres,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}); err != nil {
		t.Fatal(err)
	}
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = pl.(interface{ Run(context.Context) error }).Run(runCtx)
	}()
	defer func() { stop(); <-done }()
	mw := pl.(interface {
		Middleware(http.Handler) http.Handler
	}).Middleware(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	good, bad := uuid.New(), uuid.New()
	const n = 6
	for _, tenant := range []uuid.UUID{good, bad} {
		for i := 0; i < n; i++ {
			req := httptest.NewRequest("GET", fmt.Sprintf("/api/workflows/%d", i), nil)
			req = req.WithContext(auth.WithSubject(auth.WithTenantID(req.Context(), tenant), "someone"))
			mw.ServeHTTP(httptest.NewRecorder(), req)
		}
	}
	// Wait for the recorder to have written every row: a chain checked while it is
	// still being appended would be a measurement of the wait, not of the command.
	deadline := time.Now().Add(20 * time.Second)
	for {
		reps := 0
		for _, tenant := range []uuid.UUID{good, bad} {
			if r, err := auditlog.VerifyChain(ctx, pdb, plugin.DialectPostgres, tenant, auditlog.VerifyOptions{}); err == nil && r.Checked == n {
				reps++
			}
		}
		if reps == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("UNMEASURED: the recorder did not write both tenants' rows within 20s")
		}
		time.Sleep(200 * time.Millisecond)
	}

	// 2. AN UNTOUCHED CHAIN: exit 0, and the output says what was checked. The tenant has no
	// domain chain, and its report line says "no chain" rather than the empty range "seq 1..0".
	code, stdout, stderr := runAuditCapturing(t, db, "verify", "--tenant", good.String())
	if code != 0 || !strings.Contains(stdout, "OK") || !strings.Contains(stdout, fmt.Sprintf("%d row(s) verified", n)) {
		t.Errorf("an untouched chain: exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "stream domain  no chain") {
		t.Errorf("a tenant with no domain chain: want a `stream domain  no chain` line, not `seq 1..0`\nstdout: %s", stdout)
	}

	// 3. THE KNOWN POSITIVE: edit one row, and the command must say exit 1 and name it.
	if n, err := pdb.Exec(plugin.ForTenant(ctx, bad),
		`UPDATE audit_events SET path = '/edited' WHERE tenant_id = $1 AND seq = 3`, bad); err != nil || n != 1 {
		t.Fatalf("tampering changed %d rows (err %v); it must change exactly one, or the test tampers with nothing", n, err)
	}
	code, stdout, stderr = runAuditCapturing(t, db, "verify", "--tenant", bad.String())
	if code != 1 || !strings.Contains(stdout, "BROKEN") || !strings.Contains(stdout, "edited at seq 3") {
		t.Errorf("an edited row: exit %d\nstdout: %s\nstderr: %s\nwant exit 1 naming the break", code, stdout, stderr)
	}

	// 4. ALL TENANTS: one clean and one broken. The broken one decides the status; the
	// clean one is still printed; the denominator is stated.
	// Both chains per tenant: `good` and `bad` have no domain chain, so their domain reports are
	// OK with 0 checked, and the denominator is 2 tenants x 2 chains.
	code, stdout, stderr = runAuditCapturing(t, db, "verify", "--all-tenants")
	if code != 1 || !strings.Contains(stdout, "OK      tenant "+good.String()) ||
		!strings.Contains(stdout, "BROKEN  tenant "+bad.String()) ||
		!strings.Contains(stderr, "verified 4 of 4 tenant chain(s): 3 ok, 1 broken, 0 unmeasured") {
		t.Errorf("all tenants: exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}

	// 4b. A TENANT THE RUN CANNOT READ makes the whole answer incomplete: status 2 even
	// though another tenant is broken and a third is fine -- and the ones it did read
	// are still printed, so the operator loses nothing but the certainty. An error on one
	// chain does not abandon the tenant's other chain.
	realVerify := auditVerifyChain
	defer func() { auditVerifyChain = realVerify }()
	auditVerifyChain = func(ctx context.Context, db plugin.PluginDB, d plugin.Dialect, tenant uuid.UUID, stream string, o auditlog.VerifyOptions) (auditlog.ChainReport, error) {
		if tenant == good {
			return auditlog.ChainReport{}, fmt.Errorf("simulated read failure")
		}
		return realVerify(ctx, db, d, tenant, stream, o)
	}
	code, stdout, stderr = runAuditCapturing(t, db, "verify", "--all-tenants")
	if code != 2 || !strings.Contains(stderr, "UNMEASURED tenant "+good.String()) ||
		!strings.Contains(stdout, "BROKEN  tenant "+bad.String()) ||
		!strings.Contains(stderr, "verified 2 of 4 tenant chain(s): 1 ok, 1 broken, 2 unmeasured") {
		t.Errorf("one tenant unreadable: exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	auditVerifyChain = realVerify

	// 5. JSON is a parseable array carrying the same finding.
	code, stdout, _ = runAuditCapturing(t, db, "verify", "--tenant", bad.String(), "--json")
	if code != 1 || !strings.Contains(stdout, `"kind": "edited"`) {
		t.Errorf("--json: exit %d, stdout %s", code, stdout)
	}

	// 5b. EXPORT. One tenant to a file: six events and TWO checkpoints (one per chain), and the
	// access checkpoint names the head the events end at.
	outFile := filepath.Join(t.TempDir(), "good.jsonl")
	code, _, stderr = runAuditCapturing(t, db, "export", "--tenant", good.String(), "--out", outFile)
	body, rerr := os.ReadFile(outFile)
	if code != 0 || rerr != nil || strings.Count(string(body), `"type":"event"`) != n || strings.Count(string(body), `"type":"checkpoint"`) != 2 ||
		!strings.Contains(string(body), fmt.Sprintf(`"head_seq":%d`, n)) || !strings.Contains(stderr, "exported 1 of 1 tenant(s), 0 incomplete") {
		t.Errorf("export of one tenant: exit %d, err %v\nstderr: %s\nfile: %s", code, rerr, stderr, body)
	}
	// Every tenant: both chains, each ending in its own checkpoint, to stdout.
	code, stdout, stderr = runAuditCapturing(t, db, "export", "--all-tenants")
	if code != 0 || strings.Count(stdout, `"type":"checkpoint"`) != 4 || strings.Count(stdout, `"type":"event"`) != 2*n ||
		!strings.Contains(stderr, "exported 2 of 2 tenant(s)") {
		t.Errorf("export of all tenants: exit %d\nstderr: %s\nstdout has %d checkpoints, %d events", code, stderr,
			strings.Count(stdout, `"type":"checkpoint"`), strings.Count(stdout, `"type":"event"`))
	}
	// A cursor this export did not issue cannot be resumed from: the run says it is
	// incomplete and exits 2, and nothing is written for the tenant. --stream is required, because
	// --cursor resumes one chain.
	code, stdout, stderr = runAuditCapturing(t, db, "export", "--tenant", good.String(), "--stream", "access", "--cursor", "bm90LWEtY3Vyc29y")
	if code != 2 || !strings.Contains(stderr, "INCOMPLETE") || strings.Contains(stdout, `"type"`) {
		t.Errorf("export from a bad cursor: exit %d\nstderr: %s\nstdout: %s", code, stderr, stdout)
	}
	// A range that matches nothing is a complete, empty export: two checkpoints and no events.
	code, stdout, _ = runAuditCapturing(t, db, "export", "--tenant", good.String(), "--to", "2000-01-01T00:00:00Z")
	if code != 0 || strings.Contains(stdout, `"type":"event"`) || strings.Count(stdout, `"type":"checkpoint"`) != 2 {
		t.Errorf("an empty range: exit %d, stdout %s", code, stdout)
	}

	// 5c. A FLOOR. Move it over the first two of `good`'s rows, recording their true
	// timestamp (minutes old). Without --retention-days that verifies, and says out loud that
	// the floor was not checked; with it, the floor over unexpired rows is a finding.
	var h2 string
	var ts2 int64
	if err := pdb.QueryRow(plugin.ForTenant(ctx, good), `SELECT row_hash, (EXTRACT(EPOCH FROM timestamp) * 1000000)::bigint FROM audit_events WHERE tenant_id = $1 AND seq = 2`, good).Scan(&h2, &ts2); err != nil {
		t.Fatal(err)
	}
	if n, err := pdb.Exec(plugin.ForTenant(ctx, good), `DELETE FROM audit_events WHERE tenant_id = $1 AND seq <= 2`, good); err != nil || n != 2 {
		t.Fatalf("removed %d rows (err %v), want 2", n, err)
	}
	if n, err := pdb.Exec(plugin.ForTenant(ctx, good), `UPDATE audit_chain_heads SET floor_seq = 2, floor_hash = $1, floor_ts = $2 WHERE tenant_id = $3`, strings.TrimSpace(h2), ts2, good); err != nil || n != 1 {
		t.Fatalf("moved the floor on %d rows (err %v)", n, err)
	}
	code, stdout, stderr = runAuditCapturing(t, db, "verify", "--tenant", good.String())
	if code != 0 || !strings.Contains(stdout, "OK") || !strings.Contains(stderr, "NOTE: 1 chain(s) have a retention floor") || !strings.Contains(stderr, good.String()+" (stream access, floor at seq 2)") || !strings.Contains(stderr, "was not checked") {
		t.Errorf("a floor with no --retention-days: exit %d\nstdout: %s\nstderr: %s\nwant OK and a NOTE that the floor was not checked", code, stdout, stderr)
	}
	code, stdout, stderr = runAuditCapturing(t, db, "verify", "--tenant", good.String(), "--retention-days", "90")
	if code != 1 || !strings.Contains(stdout, "floor_unexpired") || strings.Contains(stderr, "NOTE") {
		t.Errorf("a floor over unexpired rows with --retention-days 90: exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}

	// 6. USAGE is status 2, never 0: no flags, both flags, a non-UUID, another verb.
	for _, args := range [][]string{
		{"verify"},
		{"verify", "--tenant", good.String(), "--all-tenants"},
		{"verify", "--tenant", "not-a-uuid"},
		{"export"},
		{"export", "--tenant", good.String(), "--all-tenants"},
		{"export", "--all-tenants", "--cursor", "x"},
		{"export", "--tenant", good.String(), "--from", "yesterday"},
		{"export", "--tenant", good.String(), "--from", "2026-09-24T00:00:00Z", "--to", "2026-09-23T00:00:00Z"},
		// A stream name that is not a chain. These two are the negative control for
		// auditStreamChoice, which both commands share: a helper that accepted anything would
		// pass every other case here, and these are what make it bite.
		{"verify", "--tenant", good.String(), "--stream", "events"},
		{"export", "--tenant", good.String(), "--stream", "events"},
		// --cursor resumes ONE chain, so it needs --stream.
		{"export", "--tenant", good.String(), "--cursor", "x"},
		{"frobnicate"},
		{},
	} {
		if code, _, _ := runAuditCapturing(t, db, args...); code != 2 {
			t.Errorf("audit %v: exit %d, want 2", args, code)
		}
	}

	// 7. BOTH CHAINS ARE COVERED BY THE COMMANDS THEMSELVES. The tenant is added AFTER the counts
	// above, so a third tenant does not change what they measure.
	dom := uuid.New()
	// A head that says "one row" with no row behind it is truncated_tail at seq 1: deterministic,
	// and it needs no valid row hash. The tenant context is REQUIRED: both tables have a policy and
	// an unmarked context raises P0001 from cleat.assert_tenant_set().
	if _, err := pdb.Exec(plugin.ForTenant(ctx, dom),
		`INSERT INTO audit_chain_heads (tenant_id, stream, seq, hash) VALUES ($1, 'domain', 1, repeat('a',64))`, dom); err != nil {
		t.Fatalf("seed the domain head: %v", err)
	}

	// (e) With no --stream, both chains are verified, and the broken DOMAIN chain decides the
	// status. The mutant is `streams := []string{auditStreamAccess}` in runAuditVerify: exit 0.
	code, stdout, stderr = runAuditCapturing(t, db, "verify", "--tenant", dom.String())
	if code != 1 || !strings.Contains(stdout, "BROKEN  tenant "+dom.String()+" stream domain") ||
		!strings.Contains(stderr, "verified 2 of 2 tenant chain(s)") {
		t.Errorf("a broken domain chain with no --stream: exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}

	// (f) Each chain is verified against ITS OWN retention flag. The mutant is retentionFor
	// returning *retentionDays for both: the domain call would see 90.
	type verifyCall struct {
		stream string
		days   int
	}
	var calls []verifyCall
	auditVerifyChain = func(ctx context.Context, db plugin.PluginDB, d plugin.Dialect, tenant uuid.UUID, stream string, o auditlog.VerifyOptions) (auditlog.ChainReport, error) {
		calls = append(calls, verifyCall{stream, o.RetentionDays})
		return auditlog.ChainReport{TenantID: tenant, Stream: stream}, nil
	}
	code, _, _ = runAuditCapturing(t, db, "verify", "--tenant", dom.String(), "--retention-days", "90", "--domain-retention-days", "30")
	auditVerifyChain = realVerify
	seen := map[string]int{}
	for _, c := range calls {
		seen[c.stream] = c.days
	}
	if code != 0 || len(calls) != 2 || seen[auditStreamAccess] != 90 || seen[auditStreamDomain] != 30 {
		t.Errorf("retention per chain: exit %d, calls %v; want access 90 and domain 30", code, calls)
	}

	// (g) An export with no --stream writes BOTH chains: the domain row is emitted and there are
	// two checkpoints, each naming its stream. The mutant is `streams := []string{auditStreamAccess}`
	// in runAuditExport: one checkpoint and no domain row.
	if _, err := pdb.Exec(plugin.ForTenant(ctx, dom),
		`INSERT INTO audit_events (tenant_id, method, path, status_code, duration_ms, metadata, seq, prev_hash, row_hash, stream)
		 VALUES ($1, 'GET', '/x', 200, 0, '{}', 1, repeat('0',64), repeat('a',64), 'domain')`, dom); err != nil {
		t.Fatalf("seed the domain event: %v", err)
	}
	code, stdout, stderr = runAuditCapturing(t, db, "export", "--tenant", dom.String())
	if code != 0 {
		t.Fatalf("export a tenant with both chains: exit %d\nstderr: %s", code, stderr)
	}
	var domainRows, checkpoints int
	var checkpointStreams []string
	for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		switch rec["type"] {
		case "event":
			// The event record has no stream field (exportEvent), so the domain row is identified by
			// its content and seq -- the only assertions this line can carry.
			if rec["path"] == "/x" {
				domainRows++
				if rec["seq"] != float64(1) {
					t.Errorf("the domain row's seq = %v; want 1", rec["seq"])
				}
			}
		case "checkpoint":
			checkpoints++
			s, _ := rec["stream"].(string)
			checkpointStreams = append(checkpointStreams, s)
		}
	}
	if domainRows != 1 {
		t.Errorf("the export emitted %d domain row(s); want 1", domainRows)
	}
	if checkpoints != 2 || len(checkpointStreams) != 2 || checkpointStreams[0] != auditStreamAccess || checkpointStreams[1] != auditStreamDomain {
		t.Errorf("checkpoints = %v; want [access domain]", checkpointStreams)
	}

	// (h) A chain that fails after another succeeded is reported INCOMPLETE and is not counted as
	// exported. The mutant is the old one-checkpoint rule: `break` out of the stream loop and
	// `done++` instead of failed++/INCOMPLETE, which exits 0 with "0 incomplete".
	realExport := auditExportTenant
	defer func() { auditExportTenant = realExport }()
	auditExportTenant = func(ctx context.Context, db plugin.PluginDB, d plugin.Dialect, tenant uuid.UUID, o auditlog.ExportOptions, emit func([]byte) error) error {
		if o.Stream == auditStreamDomain {
			return fmt.Errorf("simulated read failure")
		}
		return realExport(ctx, db, d, tenant, o, emit)
	}
	code, _, stderr = runAuditCapturing(t, db, "export", "--tenant", dom.String())
	auditExportTenant = realExport
	if code != 2 || !strings.Contains(stderr, "INCOMPLETE tenant "+dom.String()+" stream domain") ||
		!strings.Contains(stderr, "exported 0 of 1 tenant(s), 1 incomplete") {
		t.Errorf("an export cut after the first chain: exit %d\nstderr: %s", code, stderr)
	}

	// (i1) --cursor resumes one chain and therefore needs --stream: it is a usage error, not a
	// truncated run, and the two are told apart by the wording and by the absence of INCOMPLETE
	// (both exit 2). The mutant deletes the --cursor check: the run proceeds with both chains, the
	// domain one returns errCursorOtherStream, and stderr says INCOMPLETE instead of the usage text.
	code, _, stderr = runAuditCapturing(t, db, "export", "--tenant", bad.String(), "--cursor", "x")
	if code != 2 || !strings.Contains(stderr, "--cursor resumes one chain and needs --stream access|domain") || strings.Contains(stderr, "INCOMPLETE") {
		t.Errorf("--cursor without --stream: exit %d\nstderr: %s", code, stderr)
	}
	// (i2) Resuming the ACCESS chain of ONE tenant continues where the cursor left it. The mutant
	// drops opts.Cursor: the resumed export starts at seq 1 instead of after the second event.
	code, stdout, stderr = runAuditCapturing(t, db, "export", "--tenant", bad.String(), "--stream", "access")
	if code != 0 {
		t.Fatalf("export bad's access chain: exit %d\nstderr: %s", code, stderr)
	}
	var cursor string
	events := 0
	for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		if rec["type"] == "event" {
			events++
			if events == 2 {
				cursor, _ = rec["cursor"].(string)
			}
		}
	}
	if events != n || cursor == "" {
		t.Fatalf("UNMEASURED: the access export emitted %d event(s) and cursor %q; want %d and one", events, cursor, n)
	}
	code, stdout, stderr = runAuditCapturing(t, db, "export", "--tenant", bad.String(), "--stream", "access", "--cursor", cursor)
	if code != 0 {
		t.Fatalf("resume bad's access chain: exit %d\nstderr: %s", code, stderr)
	}
	lowest, resumes, cps := int64(1<<62), 0, 0
	for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		switch rec["type"] {
		case "event":
			resumes++
			if seq, ok := rec["seq"].(float64); ok && int64(seq) < lowest {
				lowest = int64(seq)
			}
		case "checkpoint":
			cps++
		}
	}
	if resumes == 0 || lowest != 3 || cps != 1 {
		t.Errorf("a resumed export: %d event(s), lowest seq %d, %d checkpoint(s); want some, 3, 1", resumes, lowest, cps)
	}
}
