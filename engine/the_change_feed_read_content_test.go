package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4553, slice 2. What a page CONTAINS: the consumer rule on change_seq, the sealed state opened by the one opener, a row that will not open, the page's two cuts, and tenant isolation.

func TestAnInvertedPairOnOneRunConvergesToTheLaterChange(t *testing.T) {
	timed(t)
	ctx := context.Background()
	store, db, schema := newFeedStore(t, "cleat_feed_read_inversion", false)
	enableFeed(t, db, schema)
	r := newClaimedRun(t, ctx, store, "inv")
	cur := feedLatest(t, store)

	t1 := holdXid(t, db) // T1 takes the LOWER xid, and writes the run after T2 has committed
	t2, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer t2.Rollback()
	publishRaw(t, t2, r.ID, "second-by-xid-first-by-commit")
	if err := t2.Commit(); err != nil {
		t.Fatal(err)
	}
	publishRaw(t, t1.tx, r.ID, "first-by-xid-last-by-commit")
	if err := t1.tx.Commit(); err != nil {
		t.Fatal(err)
	}

	xids := rowXids(t, db, r.ID)
	rows := feedRows(t, db, r.ID)
	if len(rows) != 3 || xids[1] != t1.xid {
		t.Fatalf("PRECONDITION: the run has %d rows with xids %v; want 3 with T1 (%d) second", len(rows), xids, t1.xid)
	}
	if !rows[1].StateVersion.Valid || rows[1].StateVersion != rows[2].StateVersion {
		t.Fatalf("PRECONDITION: the raw writes changed query_state_version (rows carry %v and %v), so state_version cannot tell them apart", rows[1].StateVersion, rows[2].StateVersion)
	}
	page, _, _ := readWhen(t, store, cur, 100, func(b, _ uint64) bool { return b > xids[2] }, "the bound passing the run's last row")
	var mine []ChangeFeedRow
	for _, row := range page.Rows {
		if row.RunID == r.ID {
			mine = append(mine, row)
		}
	}
	if len(mine) != 2 || mine[0].ChangeSeq < mine[1].ChangeSeq {
		t.Fatalf("the feed's order for the run: change_seq %v, want the later change FIRST (an inversion)", changeSeqs(mine))
	}
	// A page cut at one row must cut in xid order too: the first row is the one with the lower xid (the later change).
	one := readFeed(t, store, ChangeFeedRead{DefName: feedDefName, After: &cur, Limit: 1})
	if len(one.Rows) != 1 || one.Rows[0].ChangeSeq != mine[0].ChangeSeq {
		t.Errorf("a page of one row returned %v, want the lower-xid row (change_seq %d) first", changeSeqs(one.Rows), mine[0].ChangeSeq)
	}
	c := newConsumer()
	for _, row := range mine {
		c.apply(row)
	}
	if got := c.proj[r.ID]; got.ChangeSeq != mine[0].ChangeSeq || got.State["v"] != "first-by-xid-last-by-commit" {
		t.Errorf("the consumer ended at %+v, want the later change (change_seq %d)", got, mine[0].ChangeSeq)
	}
	// The known-positive for the rule: keyed on state_version alone (apply when >= stored), the same rows end on the EARLIER change.
	var naive consumed
	for i, row := range mine {
		if i == 0 || *row.StateVersion >= *naive.StateVersion {
			naive = consumedOf(row)
		}
	}
	if naive.ChangeSeq == mine[0].ChangeSeq {
		t.Errorf("the state_version-only rule also ended on the later change: the fixture does not separate the two rules")
	}
}

func changeSeqs(rows []ChangeFeedRow) []int64 {
	var out []int64
	for _, r := range rows {
		out = append(out, r.ChangeSeq)
	}
	return out
}

func TestTheConsumerRuleOnChangeSeq(t *testing.T) {
	timed(t)
	ctx := context.Background()
	store, db, schema := newFeedStore(t, "cleat_feed_read_consumerrule", false)
	enableFeed(t, db, schema)
	r := newClaimedRun(t, ctx, store, "rule")
	cur := feedLatest(t, store)
	if err := store.PublishQueryState(ctx, r.ID, "w-feed", r.Gen, map[string]string{"k": "v1"}); err != nil {
		t.Fatal(err)
	}
	if err := store.FailWorkflow(ctx, r.ID, "w-feed", r.Gen, "boom", "ERR", "op", map[string]string{"k": "v1"}); err != nil {
		t.Fatalf("PRECONDITION: fail the run: %v", err)
	}
	xids := rowXids(t, db, r.ID)
	page, _, _ := readWhen(t, store, cur, 100, func(b, _ uint64) bool { return b > xids[len(xids)-1] }, "the bound passing the run's last row")
	var mine []ChangeFeedRow
	for _, row := range page.Rows {
		if row.RunID == r.ID {
			mine = append(mine, row)
		}
	}

	t.Run("a status-only change moves change_seq and not state_version", func(t *testing.T) {
		if len(mine) < 2 {
			t.Fatalf("PRECONDITION: %d rows for the run, want a state change then a status change", len(mine))
		}
		last, prev := mine[len(mine)-1], mine[len(mine)-2]
		if last.Status == nil || *last.Status != "failed" {
			t.Fatalf("PRECONDITION: the last row's status is %v, want failed", last.Status)
		}
		if last.ChangeSeq <= prev.ChangeSeq {
			t.Errorf("change_seq did not move: %d then %d", prev.ChangeSeq, last.ChangeSeq)
		}
		if prev.StateVersion == nil || last.StateVersion == nil || *prev.StateVersion != *last.StateVersion {
			t.Errorf("state_version moved on a status-only change: %v then %v", prev.StateVersion, last.StateVersion)
		}
	})

	t.Run("a deletion is applied unconditionally and carries no state", func(t *testing.T) {
		c := newConsumer()
		for _, row := range mine {
			c.apply(row)
		}
		if _, ok := c.proj[r.ID]; !ok {
			t.Fatalf("PRECONDITION: the run is not in the projection before its deletion")
		}
		cur2 := feedLatest(t, store)
		if _, err := db.Exec(`DELETE FROM workflow_instances WHERE id = $1`, r.ID); err != nil {
			t.Fatalf("delete the run: %v", err)
		}
		xs := rowXids(t, db, r.ID)
		pg, _, _ := readWhen(t, store, cur2, 100, func(b, _ uint64) bool { return b > xs[len(xs)-1] }, "the bound passing the tombstone")
		var tomb *ChangeFeedRow
		for i := range pg.Rows {
			if pg.Rows[i].RunID == r.ID {
				tomb = &pg.Rows[i]
			}
		}
		if tomb == nil || tomb.Kind != "deleted" {
			t.Fatalf("no tombstone for the run: %+v", pg.Rows)
		}
		if tomb.State != nil || tomb.Unreadable {
			t.Errorf("a tombstone has State %#v (unreadable=%v), want nil: an opened NULL would read as {}", tomb.State, tomb.Unreadable)
		}
		c.apply(*tomb)
		if _, ok := c.proj[r.ID]; ok {
			t.Errorf("the deletion did not remove the run")
		}
		// An older change delivered after the tombstone must not bring the run back.
		c.apply(mine[len(mine)-1])
		if _, ok := c.proj[r.ID]; ok {
			t.Errorf("a change older than the tombstone resurrected the run")
		}
		// A `created` row clears the record and is applied.
		created := mine[0] // the page began after the run was created, so this stands in for its created row
		created.Kind = "created"
		c.apply(created)
		if _, ok := c.proj[r.ID]; !ok {
			t.Errorf("a created row after a tombstone was dropped")
		}
	})

	t.Run("a run that published nothing opens to {} as /query reads it", func(t *testing.T) {
		r2 := newClaimedRun(t, ctx, store, "nothing")
		x := rowXids(t, db, r2.ID)
		pg, _, _ := readWhen(t, store, cur, 1000, func(b, _ uint64) bool { return b > x[len(x)-1] }, "the bound passing the new run's row")
		for _, row := range pg.Rows {
			if row.RunID == r2.ID && row.Kind == "created" {
				want, err := store.ListQueryState(ctx, r2.ID)
				if err != nil {
					t.Fatal(err)
				}
				if row.State == nil || !reflect.DeepEqual(row.State, map[string]string{}) || !reflect.DeepEqual(row.State, want) {
					t.Errorf("created row State = %#v, ListQueryState = %#v, want both {}", row.State, want)
				}
				return
			}
		}
		t.Errorf("no created row for the new run on the page")
	})
}

func TestASealedFeedRowOpensToWhatTheQueryReadReturns(t *testing.T) {
	timed(t)
	ctx := context.Background()
	store, db, schema := newFeedStore(t, "cleat_feed_read_sealed", true)
	enableFeed(t, db, schema)
	r := newClaimedRun(t, ctx, store, "seal")
	cur := feedLatest(t, store)
	buf := make([]byte, 12)
	rand.Read(buf)
	sentinel := "SENTINEL-" + base64.RawURLEncoding.EncodeToString(buf)
	if err := store.PublishQueryState(ctx, r.ID, "w-feed", r.Gen, map[string]string{"probe": sentinel}); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := db.QueryRow(`SELECT state::text FROM workflow_changes WHERE run_id = $1 AND kind = 'changed' ORDER BY xid DESC, seq DESC LIMIT 1`, r.ID).Scan(&raw); err != nil {
		t.Fatalf("PRECONDITION: read the stored feed row: %v", err)
	}
	if strings.Contains(raw, sentinel) {
		t.Fatalf("PRECONDITION: the stored feed row holds the sentinel in the clear: the store is not sealing")
	}
	x := rowXids(t, db, r.ID)
	page, _, _ := readWhen(t, store, cur, 100, func(b, _ uint64) bool { return b > x[len(x)-1] }, "the bound passing the run's last row")
	want, err := store.ListQueryState(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	for _, row := range page.Rows {
		if row.RunID == r.ID {
			got = row.State
		}
	}
	if got["probe"] != sentinel || !reflect.DeepEqual(got, want) {
		t.Errorf("the feed row's state does not equal ListQueryState (or lacks the sentinel): equal=%v", reflect.DeepEqual(got, want))
	}
}

func TestAFeedRowThatWillNotOpenIsDeliveredMarkedAndTheNextRowIsReachable(t *testing.T) {
	timed(t)
	ctx := context.Background()
	store1, db, schema := newFeedStore(t, "cleat_feed_read_unreadable", true)
	enableFeed(t, db, schema)
	enc2, err := NewPayloadEncryption(validKey(t))
	if err != nil {
		t.Fatal(err)
	}
	store2 := NewPostgresStore(db).WithEncryption(enc2, true) // a different key
	var logs bytes.Buffer
	reader := store1.WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))

	u := newClaimedRun(t, ctx, store2, "u")
	v := newClaimedRun(t, ctx, store1, "v")
	cur := feedLatest(t, reader)
	const sentinelU = "SENTINEL-U-do-not-log"
	if err := store2.PublishQueryState(ctx, u.ID, "w-feed", u.Gen, map[string]string{"s": sentinelU}); err != nil {
		t.Fatal(err)
	}
	if err := store1.PublishQueryState(ctx, v.ID, "w-feed", v.Gen, map[string]string{"s": "readable"}); err != nil {
		t.Fatal(err)
	}
	xu, xv := rowXids(t, db, u.ID), rowXids(t, db, v.ID)
	page, _, _ := readWhen(t, reader, cur, 100, func(b, _ uint64) bool { return b > xv[len(xv)-1] && b > xu[len(xu)-1] }, "the bound passing both runs")
	var gotU, gotV *ChangeFeedRow
	for i := range page.Rows {
		switch page.Rows[i].RunID {
		case u.ID:
			if page.Rows[i].Kind == "changed" {
				gotU = &page.Rows[i]
			}
		case v.ID:
			if page.Rows[i].Kind == "changed" {
				gotV = &page.Rows[i]
			}
		}
	}
	if gotU == nil || gotV == nil {
		t.Fatalf("a row is missing from the page: U=%v V=%v", gotU != nil, gotV != nil)
	}
	if !gotU.Unreadable || gotU.State != nil || gotU.ChangeSeq == 0 || gotU.Kind != "changed" || gotU.Status == nil {
		t.Errorf("U's row = %+v, want Unreadable with no state but its change_seq, kind and status", *gotU)
	}
	if gotV.Unreadable || gotV.State["s"] != "readable" {
		t.Errorf("V's row on the same page = %+v, want readable", *gotV)
	}
	again := readFeed(t, reader, ChangeFeedRead{DefName: feedDefName, After: &page.Next, Limit: 100})
	if pageHas(again, u.ID) {
		t.Errorf("U's row was delivered again from next")
	}
	if strings.Contains(logs.String(), sentinelU) {
		t.Errorf("the captured log contains U's sentinel")
	}
}

func TestATenantReadsOnlyItsOwnFeed(t *testing.T) {
	timed(t)
	ctx := context.Background()
	_, db, schema := newFeedStore(t, "cleat_feed_read_tenants", false)
	enableFeed(t, db, schema)
	base := feedLatest(t, NewPostgresStore(db)) // a position before either tenant's rows
	tenantA, _, runA := newTenantWithRole(t, ctx, db, "a")
	tenantB, _, runB := newTenantWithRole(t, ctx, db, "b")
	if _, err := db.Exec(`UPDATE workflow_payloads SET query_state = '{"owner":"a"}'::jsonb WHERE id = $1`, runA); err != nil {
		t.Fatal(err)
	}
	const def = "feed-iso-def"
	read := func(name string, mk func(tenant string) *PostgresStore) {
		t.Run(name, func(t *testing.T) {
			xs := rowXids(t, db, runA)
			wait := func(b, _ uint64) bool { return b > xs[len(xs)-1] }
			pa, _, _ := readWhenDef(t, mk(tenantA), def, base, 100, wait, "the bound passing tenant A's rows")
			var seen int
			for _, row := range pa.Rows {
				if row.RunID == runA {
					seen++
				}
			}
			if seen == 0 {
				t.Fatalf("PRECONDITION: tenant A reads none of its own rows (the fixture is broken)")
			}
			pb, _, _ := readWhenDef(t, mk(tenantB), def, base, 100, wait, "the bound passing tenant A's rows, read as B")
			var ownB int
			for _, row := range pb.Rows {
				switch row.RunID {
				case runA:
					t.Errorf("tenant B read tenant A's run %s", runA)
				case runB:
					ownB++
				}
			}
			if ownB == 0 {
				t.Errorf("tenant B reads none of its own rows of %s: the refusal above could be a broken fixture", def)
			}
		})
	}
	read("the store names the tenant (superuser pool, which bypasses row-level security)", func(tenant string) *PostgresStore {
		return NewPostgresStore(db).WithTenant(tenant)
	})
	rlsDB := testutil.OpenPostgresRLSTestDB(t, db)
	t.Cleanup(func() { rlsDB.Close() })
	read("row-level security alone (a non-superuser pool)", func(tenant string) *PostgresStore {
		return NewPostgresStore(rlsDB).WithTenant(tenant)
	})
}

func TestAFeedPageIsCutAtTheStateBudgetWhileScanning(t *testing.T) {
	timed(t)
	ctx := context.Background()
	store, db, schema := newFeedStore(t, "cleat_feed_read_budget", false)
	enableFeed(t, db, schema)
	var runs []feedRun
	for i := 0; i < 5; i++ {
		runs = append(runs, newClaimedRun(t, ctx, store, fmt.Sprintf("bud%d", i)))
	}
	cur := feedLatest(t, store)
	big := strings.Repeat("x", 1024)
	for _, r := range runs {
		if err := store.PublishQueryState(ctx, r.ID, "w-feed", r.Gen, map[string]string{"k": big}); err != nil {
			t.Fatal(err)
		}
	}
	size := len("k") + len(big)
	lastX := rowXids(t, db, runs[4].ID)
	wait := func(b, _ uint64) bool { return b > lastX[len(lastX)-1] }
	readWhen(t, store, cur, 100, wait, "the bound passing the last run's row") // wait for the bound

	var opened int
	req := ChangeFeedRead{DefName: feedDefName, After: &cur, Limit: 100, MaxStateBytes: size * 3 / 2,
		afterPage: func(_, _ uint64, o int) { opened = o }}
	page, err := store.ReadChanges(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) != 1 || opened != 2 {
		t.Fatalf("rows=%d opened=%d, want 1 and 2 (the row that crossed the budget is opened, then the scan stops)", len(page.Rows), opened)
	}
	if page.Next.Pos != page.Rows[0].Pos {
		t.Errorf("next = %+v, want the last returned row's position %+v", page.Next.Pos, page.Rows[0].Pos)
	}
	again := readFeed(t, store, ChangeFeedRead{DefName: feedDefName, After: &page.Next, Limit: 100, MaxStateBytes: size * 3 / 2})
	if len(again.Rows) != 1 || again.Rows[0].RunID != runs[1].ID {
		t.Errorf("the next read returned %v, want run 2 (index 1)", pageRunIDs(again))
	}
	tiny := readFeed(t, store, ChangeFeedRead{DefName: feedDefName, After: &cur, Limit: 100, MaxStateBytes: size / 2})
	if len(tiny.Rows) != 1 {
		t.Errorf("a budget below one row returned %d rows, want still 1", len(tiny.Rows))
	}
}

func TestAPageCutByLimitResumesAtItsLastRow(t *testing.T) {
	timed(t)
	ctx := context.Background()
	store, db, schema := newFeedStore(t, "cleat_feed_read_limit", false)
	enableFeed(t, db, schema)
	cur := feedLatest(t, store)
	var ids []string
	for i := 0; i < 3; i++ {
		ids = append(ids, newClaimedRun(t, ctx, store, fmt.Sprintf("lim%d", i)).ID)
	}
	x := rowXids(t, db, ids[2])
	page, bound, _ := readWhen(t, store, cur, 2, func(b, _ uint64) bool { return b > x[len(x)-1] }, "the bound passing the last run's row")
	if len(page.Rows) != 2 || page.Next.Pos != page.Rows[1].Pos {
		t.Fatalf("rows=%d next=%+v, want 2 rows and next == row 2's position %+v (bound=%d)", len(page.Rows), page.Next.Pos, page.Rows[len(page.Rows)-1].Pos, bound)
	}
	rest := readFeed(t, store, ChangeFeedRead{DefName: feedDefName, After: &page.Next, Limit: 2})
	if len(rest.Rows) != 1 || rest.Rows[0].RunID != ids[2] {
		t.Errorf("the next read returned %v, want exactly the third run", pageRunIDs(rest))
	}
}

var errFeedRowsBroken = errors.New("planted: the result set died")

// failingRows passes through the first `ok` rows and then stops with a planted error, the way database/sql reports a dead connection.
type failingRows struct {
	feedRowSource
	ok, seen  int
	scanFails int // when > 0, the Scan of that (1-based) row fails
	scanned   int
	dead      bool
}

func (f *failingRows) Next() bool {
	if f.seen >= f.ok {
		f.dead = true
		return false
	}
	f.seen++
	return f.feedRowSource.Next()
}
func (f *failingRows) Scan(dest ...any) error {
	f.scanned++
	if f.scanFails > 0 && f.scanned == f.scanFails {
		return errFeedRowsBroken
	}
	return f.feedRowSource.Scan(dest...)
}
func (f *failingRows) Err() error {
	if f.dead {
		return errFeedRowsBroken
	}
	return f.feedRowSource.Err()
}

func TestAResultSetThatFailsMidReadReturnsAnErrorAndNoCursor(t *testing.T) {
	timed(t)
	ctx := context.Background()
	store, db, schema := newFeedStore(t, "cleat_feed_read_midfail", false)
	enableFeed(t, db, schema)
	cur := feedLatest(t, store)
	var ids []string
	for i := 0; i < 3; i++ {
		ids = append(ids, newClaimedRun(t, ctx, store, fmt.Sprintf("mf%d", i)).ID)
	}
	x := rowXids(t, db, ids[2])
	readWhen(t, store, cur, 100, func(b, _ uint64) bool { return b > x[len(x)-1] }, "the bound passing the last run's row")

	for _, tc := range []struct {
		name string
		mk   func(feedRowSource) feedRowSource
	}{
		{"the result set ends in an error", func(s feedRowSource) feedRowSource { return &failingRows{feedRowSource: s, ok: 1} }},
		{"a row will not scan", func(s feedRowSource) feedRowSource { return &failingRows{feedRowSource: s, ok: 100, scanFails: 2} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			page, err := store.ReadChanges(ctx, ChangeFeedRead{DefName: feedDefName, After: &cur, Limit: 100, wrapRows: tc.mk,
				afterPage: func(_, _ uint64, _ int) { called = true }})
			if !errors.Is(err, errFeedRowsBroken) {
				t.Fatalf("err = %v, want the planted error", err)
			}
			if len(page.Rows) != 0 || page.Next != (ChangeFeedCursor{}) {
				t.Errorf("page = %+v, want the zero page: a failed read must hand out no rows and no cursor", page)
			}
			if called {
				t.Errorf("afterPage was called on a failed read")
			}
		})
	}
	all := readFeed(t, store, ChangeFeedRead{DefName: feedDefName, After: &cur, Limit: 100})
	if len(all.Rows) < 3 {
		t.Errorf("an unwrapped read from the held cursor returned %d rows, want all 3 (nothing was consumed)", len(all.Rows))
	}
}
