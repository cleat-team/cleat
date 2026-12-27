package schedulecoverage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func ev(typ string, fields map[string]string) Event {
	e := Event{Type: typ, EventID: uuid.NewString()}
	for k, v := range fields {
		switch k {
		case "lineage":
			e.Lineage = v
		case "deployment":
			e.Deployment = v
		case "incarnation":
			e.Incarnation = v
		case "generation":
			e.Generation = v
		case "kind":
			e.Kind = v
		}
	}
	return e
}

func issued(l, inc, gen uuid.UUID) Event {
	return ev(EventGenerationIssued, map[string]string{"lineage": l.String(), "deployment": uuid.NewString(), "incarnation": inc.String(), "generation": gen.String()})
}

func writeJournal(t *testing.T, events ...Event) string {
	t.Helper()
	dir := t.TempDir()
	l, err := OpenFileLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range events {
		if err := l.Append(e); err != nil {
			t.Fatalf("event %d (%s): %v", i+1, e.Type, err)
		}
	}
	l.Close()
	return dir
}

func TestALifecycleJournalRefusesAReissuedId(t *testing.T) {
	l, inc, gen := uuid.New(), uuid.New(), uuid.New()
	first := issued(l, inc, gen)
	revoked := ev(EventGenerationRevoked, map[string]string{"lineage": l.String(), "generation": gen.String()})
	// Append refuses a second use of either id, in either role, even after the generation
	// that held them was revoked and whichever lineage asks.
	one := uuid.New()
	for name, second := range map[string]Event{
		"incarnation again":            issued(l, inc, uuid.New()),
		"generation again":             issued(l, uuid.New(), gen),
		"incarnation as a generation":  issued(l, uuid.New(), inc),
		"generation as an incarnation": issued(l, gen, uuid.New()),
		"one id for both roles":        issued(l, one, one),
		"another lineage, same ids":    issued(uuid.New(), inc, gen),
	} {
		t.Run(name, func(t *testing.T) {
			jl, err := OpenFileLedger(writeJournal(t, first, revoked))
			if err != nil {
				t.Fatal(err)
			}
			defer jl.Close()
			if err := jl.Append(second); err == nil {
				t.Fatal("Append accepted a reissued id")
			}
		})
	}
	// Open refuses a journal that holds the reuse, naming the line.
	dir := rawJournalOf(t, []Event{first, revoked, issued(l, inc, uuid.New())})
	_, err := OpenFileLedger(dir)
	if err == nil || !strings.Contains(err.Error(), "line 3") || !strings.Contains(err.Error(), "reuses") {
		t.Fatalf("got %v", err)
	}
}

func TestALifecycleJournalRefusesAnImpossibleTransition(t *testing.T) {
	l, other := uuid.New(), uuid.New()
	inc, gen := uuid.New(), uuid.New()
	is := issued(l, inc, gen)
	f := func(typ string, kv ...string) Event {
		m := map[string]string{"lineage": l.String()}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return ev(typ, m)
	}
	activated := f(EventGenerationActivated, "generation", gen.String())
	revoking := f(EventGenerationRevoking, "generation", gen.String())
	revoked := f(EventGenerationRevoked, "generation", gen.String())
	prepared := f(EventRecoveryPrepared, "kind", RecoveryRestore)
	for name, events := range map[string][]Event{
		"activated without issued":                         {activated},
		"activated twice":                                  {is, activated, activated},
		"revoking a revoked generation":                    {is, revoked, revoking},
		"revoked twice":                                    {is, revoked, revoked},
		"activating a revoked generation":                  {is, revoked, activated},
		"another lineage's generation":                     {is, ev(EventGenerationActivated, map[string]string{"lineage": other.String(), "generation": gen.String()})},
		"a second generation while one is open":            {is, issued(l, uuid.New(), uuid.New())},
		"prepared with a generation open":                  {is, activated, prepared},
		"prepared controller":                              {f(EventRecoveryPrepared, "kind", RecoveryController)},
		"prepared with an unknown kind":                    {f(EventRecoveryPrepared, "kind", "teleport")},
		"prepared for a second kind":                       {prepared, f(EventRecoveryPrepared, "kind", RecoveryFailover)},
		"reconciled with nothing pending":                  {f(EventLineageReconciled, "kind", RecoveryRestore)},
		"reconciled for the wrong kind":                    {prepared, f(EventLineageReconciled, "kind", RecoveryFailover)},
		"reconciled controller while a restore is pending": {prepared, f(EventLineageReconciled, "kind", RecoveryController)},
		"issued while a restore is pending":                {prepared, is},
		"fence without an incarnation":                     {f(EventFenceEstablished, "kind", RecoveryRestore)},
	} {
		t.Run(name, func(t *testing.T) {
			// Both gates: Append refuses the last event, and a journal that holds it refuses to open.
			dir := writeJournal(t, events[:len(events)-1]...)
			jl, err := OpenFileLedger(dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := jl.Append(events[len(events)-1]); err == nil {
				t.Fatal("Append accepted an impossible event")
			}
			jl.Close()
			raw := rawJournalOf(t, events)
			if _, err := OpenFileLedger(raw); err == nil {
				t.Fatal("Open accepted an impossible journal")
			}
		})
	}
	// The same events in a possible order are accepted.
	good := []Event{is, activated, revoking, revoked, prepared,
		f(EventFenceEstablished, "kind", RecoveryRestore, "incarnation", uuid.NewString()),
		f(EventLineageReconciled, "kind", RecoveryRestore), f(EventLineageReconciled, "kind", RecoveryController)}
	if _, err := OpenFileLedger(writeJournal(t, good...)); err != nil {
		t.Fatal(err)
	}
}

func rawJournalOf(t *testing.T, events []Event) string {
	t.Helper()
	dir := t.TempDir()
	var b []byte
	for _, e := range events {
		line, _ := jsonLine(e)
		b = append(b, line...)
	}
	if err := os.WriteFile(filepath.Join(dir, LedgerFileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestATask3JournalStillOpens(t *testing.T) {
	event, lineage := uuid.NewString(), uuid.NewString()
	dir := t.TempDir()
	lines := `{"type":"enrolled","at":"2026-12-20T10:00:00Z","key":"` + uuid.NewString() + `/shards","event_id":"` + event + `","request":{"enrollment_id":"` + uuid.NewString() +
		`","kind":"shards","worker_id":"w","hostname":"h","engine_aliases":["s"],"sharded":true},"targets":[{"aliases":["s"],"lineage":"` + lineage + `"}],"evidence":{"is_sharded":true,"is_split":false,"affected_engine_lineage_ids":"[\"` + lineage + `\"]","destination_ids":"[\"` + uuid.NewString() + `\"]"}}
{"type":"mark_committed","at":"2026-12-20T10:00:01Z","key":"k","event_id":"` + event + `","lineage":"` + lineage + `"}
`
	if err := os.WriteFile(filepath.Join(dir, LedgerFileName), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := OpenFileLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	h := l.History(uuid.MustParse(lineage))
	if _, ok := h.Marks[uuid.MustParse(event)]; !ok || len(h.Marks) != 1 || len(h.Generations) != 0 || h.Pending != "" {
		t.Fatalf("%+v", h)
	}
}

// snapLedger records, before every Append, the journal's bytes and the databases' state:
// exactly the state a crash during that Append would leave behind (the event is fsynced
// before the action it authorizes, so the action has not happened).
type snapLedger struct {
	*FileLedger
	f    *lcFixture
	snap []tornPoint
}

type tornPoint struct {
	before []byte
	after  []byte
	typ    string
	dbs    map[uuid.UUID]dbSnapshot
}

func (s *snapLedger) Append(e Event) error {
	p := tornPoint{before: journalLines(s.f.t, s.f.dir), typ: e.Type, dbs: map[uuid.UUID]dbSnapshot{}}
	for id, d := range s.f.db {
		p.dbs[id] = d.snapshot()
	}
	if err := s.FileLedger.Append(e); err != nil {
		return err
	}
	p.after = journalLines(s.f.t, s.f.dir)
	s.snap = append(s.snap, p)
	return nil
}

func TestDeletingATornLifecycleTailIsSafe(t *testing.T) {
	f := newLC(t)
	sl := &snapLedger{FileLedger: f.ledger, f: f}
	f.build(sl)
	f.recoverController(f.A)
	f.activate(f.A)
	if err := f.ctl.BeginRevoke(f.ctx(), f.A); err != nil {
		t.Fatal(err)
	}
	if err := f.ctl.FinishRevoke(f.ctx(), f.ctx(), f.A); err != nil {
		t.Fatal(err)
	}
	if err := f.ctl.PrepareRecovery(f.ctx(), f.A, RecoveryRestore); err != nil {
		t.Fatal(err)
	}
	if err := f.ctl.Recover(f.ctx(), f.A, RecoveryRestore); err != nil {
		t.Fatal(err)
	}
	f.activate(f.A)
	seen := map[string]bool{}
	for _, p := range sl.snap {
		seen[p.typ] = true
	}
	for _, typ := range []string{EventGenerationIssued, EventGenerationActivated, EventGenerationRevoking, EventGenerationRevoked,
		EventRecoveryPrepared, EventFenceEstablished, EventLineageReconciled} {
		if !seen[typ] {
			t.Fatalf("the scenario never wrote %s", typ)
		}
	}
	for i, p := range sl.snap {
		torn := append([]byte(nil), p.before...)
		torn = append(torn, p.after[len(p.before):len(p.before)+(len(p.after)-len(p.before))/2]...)
		g := newLCIDs(t, f.deployment, f.A, f.B, f.C)
		for id, snap := range p.dbs {
			g.db[id].restore(snap)
		}
		if err := os.WriteFile(filepath.Join(g.dir, LedgerFileName), torn, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenFileLedger(g.dir); err == nil || !strings.Contains(err.Error(), "incomplete") {
			t.Fatalf("event %d (%s): a torn tail must refuse to open: %v", i+1, p.typ, err)
		}
		// The documented repair: delete the final line.
		if err := os.WriteFile(filepath.Join(g.dir, LedgerFileName), p.before, 0o600); err != nil {
			t.Fatal(err)
		}
		g.ledger = nil
		g.open()
		kind := RecoveryController
		if pend := g.ledger.History(g.A).Pending; pend != "" {
			kind = pend
		}
		if err := g.ctl.Recover(g.ctx(), g.A, kind); err != nil {
			t.Fatalf("after a torn %s (event %d): Recover(%s): %v", p.typ, i+1, kind, err)
		}
		if _, err := g.ctl.Activate(g.ctx(), g.A); err != nil {
			t.Fatalf("after a torn %s (event %d): Activate: %v", p.typ, i+1, err)
		}
	}
}

// jsonLine renders an event as one journal line, as Append would write it.
func jsonLine(e Event) ([]byte, error) {
	b, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}
