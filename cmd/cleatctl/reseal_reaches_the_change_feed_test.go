package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4553, slice 1b. workflow_changes.state holds the sealed state a run published, so a key rotation that leaves it behind leaves the retired key readable from the feed.
// reseal-payloads enumerates its tables explicitly (sensitiveTableSpecs), and the feed's copy is one of them now.
//
// The feed must not be enabled in the shared database (every other test's writes would emit), so this runs in a scratch database (testutil.ScratchDatabase, which applies the shipped
// migrations; engine.BootstrapScratchDB is declared in a _test.go file of package engine and cannot be imported here).

func ringOf(t *testing.T, current []byte, previous ...[]byte) *engine.PayloadEncryption {
	t.Helper()
	var prev []engine.VersionedKey
	for i, k := range previous {
		prev = append(prev, engine.VersionedKey{Version: i + 1, Key: k})
	}
	ring, err := engine.NewKeyRing(engine.VersionedKey{Version: len(previous) + 1, Key: current}, prev...)
	if err != nil {
		t.Fatalf("NewKeyRing: %v", err)
	}
	enc, err := engine.NewPayloadEncryptionWithRing(ring)
	if err != nil {
		t.Fatalf("NewPayloadEncryptionWithRing: %v", err)
	}
	return enc
}

func rawKey(t *testing.T) []byte {
	t.Helper()
	k, err := base64.StdEncoding.DecodeString(resealKey(t))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// opensTo reports whether the sealed jsonb text opens under enc to the given plaintext JSON object. Nothing is printed.
func opensTo(enc *engine.PayloadEncryption, tenant, sealedJSON string, want map[string]string) bool {
	plain, err := enc.DecryptJSON(tenant, []byte(sealedJSON))
	if err != nil {
		return false
	}
	var got map[string]string
	if json.Unmarshal(plain, &got) != nil || len(got) != len(want) {
		return false
	}
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

func TestResealPayloadsReachesTheChangeFeedCopy(t *testing.T) {
	db := testutil.ScratchDatabase(t, testutil.DialectPostgres, "reseal_feed")
	ctx := context.Background()
	const tenant = "00000000-0000-0000-0000-000000000000"
	k1, k2 := rawKey(t), rawKey(t)

	var schema string
	// Not current_schema(): the CI role is named cleat and migrations create a schema of that name, so "$user" resolves to
	// an EMPTY schema there while the tables live where the migrations built them. Ask where the feed's meta table is.
	if err := db.QueryRow(`SELECT n.nspname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relname = 'change_feed_meta' AND c.relkind = 'r'`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`SELECT admin.change_feed_enable($1)`, schema); err != nil {
		t.Fatalf("enable the feed: %v", err)
	}
	encOld := ringOf(t, k1)
	store := engine.NewPostgresStore(db).WithEncryption(encOld, true)
	if err := store.DeployWorkflowDef(ctx, &engine.WorkflowDef{Name: "reseal-feed-def", Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1}); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	secret := map[string]string{"k": "sentinel-4553-" + time.Now().Format("150405.000000000")}
	publish := func(id string) {
		t.Helper()
		if _, _, err := store.StartNewRun(ctx, id, "reseal-feed-def", 1, json.RawMessage(`{}`), "", tenant, 0); err != nil {
			t.Fatalf("start %s: %v", id, err)
		}
		var wf *engine.WorkflowInstance
		for i := 0; i < 20; i++ {
			w, err := store.ClaimWorkflow(ctx, "w-reseal")
			if err != nil {
				t.Fatalf("claim: %v", err)
			}
			if w != nil && w.ID == id {
				wf = w
				break
			}
		}
		if wf == nil {
			t.Fatalf("PRECONDITION FAILED: %s was not claimable", id)
		}
		if err := store.PublishQueryState(ctx, id, "w-reseal", wf.Generation, secret); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}
	live, gone := "reseal-feed-live", "reseal-feed-gone"
	publish(live)
	publish(gone)
	// A tombstone: complete and delete the second run, so the feed holds a row with state NULL.
	gen := int64(0)
	if err := db.QueryRow(`SELECT generation FROM workflow_leases WHERE id = $1`, gone).Scan(&gen); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteWorkflow(ctx, gone, "w-reseal", gen, `{}`, secret); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if _, err := store.DeleteCompletedWorkflows(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("delete: %v", err)
	}
	var tombstones int
	if err := db.QueryRow(`SELECT count(*) FROM workflow_changes WHERE run_id = $1 AND kind = 'deleted' AND state IS NULL`, gone).Scan(&tombstones); err != nil || tombstones != 1 {
		t.Fatalf("PRECONDITION FAILED: %d tombstone(s) for the deleted run (err %v), want 1", tombstones, err)
	}

	feedState := func() string {
		t.Helper()
		var st string
		if err := db.QueryRow(`SELECT state::text FROM workflow_changes WHERE run_id = $1 AND kind = 'changed' AND state IS NOT NULL ORDER BY xid, seq LIMIT 1`, live).Scan(&st); err != nil {
			t.Fatalf("reading the feed's state for %s: %v", live, err)
		}
		return st
	}
	encNewOnly := ringOf(t, k2)
	before := feedState()
	if !opensTo(encOld, tenant, before, secret) {
		t.Fatal("PRECONDITION FAILED: the feed's state does not open under the old key")
	}
	if opensTo(encNewOnly, tenant, before, secret) {
		t.Fatal("PRECONDITION FAILED (known-positive): the feed's state already opens under the new key alone, so a reseal would prove nothing")
	}
	var rowsBefore int
	_ = db.QueryRow(`SELECT count(*) FROM workflow_changes WHERE run_id = $1`, live).Scan(&rowsBefore)

	_, _, err := resealSensitiveTables(ctx, db, ringOf(t, k2, k1), false, io.Discard)
	if err != nil {
		t.Fatalf("reseal: %v", err)
	}
	after := feedState()
	if !opensTo(encNewOnly, tenant, after, secret) {
		t.Errorf("after the reseal the feed's state does not open under the new key alone (the retired key is still needed to read the feed)")
	}
	if strings.EqualFold(before, after) {
		t.Error("the feed's state is byte-identical after the reseal: it was not rewritten")
	}
	var rowsAfter int
	_ = db.QueryRow(`SELECT count(*) FROM workflow_changes WHERE run_id = $1`, live).Scan(&rowsAfter)
	t.Logf("MEASURED: the reseal of workflow_payloads (which rewrites query_state without a digest) added %d feed row(s) for the live run while the feed is on (expected 1, the redundant row design section 5 accepts)", rowsAfter-rowsBefore)
	if err := db.QueryRow(`SELECT count(*) FROM workflow_changes WHERE run_id = $1 AND kind = 'deleted' AND state IS NULL`, gone).Scan(&tombstones); err != nil || tombstones != 1 {
		t.Errorf("the tombstone is gone or changed after the reseal: %d (err %v)", tombstones, err)
	}
}

// TestResealMatchesAChangeFeedRowByItsPrimaryKey: the reseal's WHERE for workflow_changes must be answerable by workflow_changes_pkey. `"xid"::text = $1` is an expression over the
// column and no index serves it, so each resealed row would cost a sequential scan of the feed's largest table. enable_seqscan = off makes a small table discriminate: an expression
// cannot use the index at any cost setting, so the planner falls back to a Seq Scan anyway, while `"xid" = $1::xid8` takes the index.
func TestResealMatchesAChangeFeedRowByItsPrimaryKey(t *testing.T) {
	db := testutil.ScratchDatabase(t, testutil.DialectPostgres, "reseal_feed_plan")
	var spec tableSpec
	for _, s := range sensitiveTableSpecs {
		if s.name == "workflow_changes" {
			spec = s
		}
	}
	if spec.name == "" {
		t.Fatal("sensitiveTableSpecs has no workflow_changes spec")
	}
	var schema string
	// Not current_schema(): the CI role is named cleat and migrations create a schema of that name, so "$user" resolves to
	// an EMPTY schema there while the tables live where the migrations built them. Ask where the feed's meta table is.
	if err := db.QueryRow(`SELECT n.nspname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relname = 'change_feed_meta' AND c.relkind = 'r'`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	const tenant = "00000000-0000-0000-0000-000000000000"
	var xid, seq string
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`SELECT set_config('cleat.tenant_id', $1, true)`, tenant); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(`INSERT INTO workflow_changes (tenant_id, def_name, run_id, change_seq, kind, state) VALUES ($1, 'd', 'r', 1, 'changed', '"x"'::jsonb) RETURNING xid::text, seq::text`, tenant).Scan(&xid, &seq); err != nil {
		t.Fatalf("seed a feed row: %v", err)
	}
	if _, err := tx.Exec(`SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	where := spec.pkPredicate(0, 1) + " AND " + spec.pkPredicate(1, 2)
	update := `UPDATE ` + quoteIdent(spec.name) + ` SET "state" = '"y"'::jsonb WHERE ` + where
	var planJSON string
	if err := tx.QueryRow(`EXPLAIN (FORMAT JSON) `+update, xid, seq).Scan(&planJSON); err != nil {
		t.Fatalf("EXPLAIN: %v", err)
	}
	if !strings.Contains(planJSON, "workflow_changes_pkey") || strings.Contains(planJSON, "Seq Scan") {
		t.Errorf("the reseal's UPDATE of workflow_changes is not served by workflow_changes_pkey; plan: %s", planJSON)
	}
	res, err := tx.Exec(update, xid, seq)
	if err != nil {
		t.Fatalf("the UPDATE: %v", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Errorf("the UPDATE affected %d row(s), want exactly 1 (the text round trip of xid8 and bigint)", n)
	}
}

// TestEverySensitiveTableSpecNamesATypeForEachKeyOrNone: a spec with a mismatched pkTypes would index out of range at run time.
func TestEverySensitiveTableSpecNamesATypeForEachKeyOrNone(t *testing.T) {
	for _, s := range sensitiveTableSpecs {
		if n := len(s.pkTypes); n != 0 && n != len(s.pkCols) {
			t.Errorf("sensitiveTableSpecs entry %q has %d pkTypes for %d pkCols: both or neither", s.name, n, len(s.pkCols))
		}
	}
}
