package engine

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"sort"
	"strings"
	"testing"
)

// cleat#5050 source guards. Each is a function over (file name, source) so the test can run it on a copy of the real file with one defect injected: a guard
// that has never reported a known-positive has not been shown able to.

func carryGuardFuncName(fd *ast.FuncDecl) string { return fd.Name.Name }

// carryGuardCallsIn lists the names of the functions or methods called anywhere in body.
func carryGuardCallsIn(body ast.Node) map[string]int {
	out := map[string]int{}
	ast.Inspect(body, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			switch f := c.Fun.(type) {
			case *ast.Ident:
				out[f.Name]++
			case *ast.SelectorExpr:
				out[f.Sel.Name]++
			}
		}
		return true
	})
	return out
}

// G1: every dialect's ContinueAsNew that appends events writes the successor's seed through the ONE builder, with the no-read marker; the marker is
// used nowhere else but ResetRun (cleat#1985), so it cannot spread to an append for a run that may already have rows. A reset uses it for the NEW run's copy of the
// prefix, in the transaction that inserted that run's row a few statements earlier, which is the one condition the marker is true under.
func continueAsNewSeedViolations(files map[string]string) []string {
	var v []string
	for name, src := range files {
		f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
		if err != nil {
			v = append(v, name+": does not parse: "+err.Error())
			continue
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			calls := carryGuardCallsIn(fd.Body)
			isCAN := (fd.Name.Name == "ContinueAsNew" || fd.Name.Name == "continueAsNewOnce") && fd.Recv != nil
			if isCAN && calls["appendEventsInTx"] > 0 {
				if calls["continueAsNewSeed"] == 0 {
					v = append(v, fmt.Sprintf("%s: %s appends events and never calls continueAsNewSeed: its successor would start unseeded", name, fd.Name.Name))
				}
				if calls["withRunCreatedInThisTx"] == 0 {
					v = append(v, fmt.Sprintf("%s: %s writes a seed without withRunCreatedInThisTx: the append would read event_history inside ContinueAsNew", name, fd.Name.Name))
				}
			}
			isReset := fd.Name.Name == "resetRunOnce" && fd.Recv != nil
			if !isCAN && !isReset && fd.Name.Name != "withRunCreatedInThisTx" && calls["withRunCreatedInThisTx"] > 0 {
				v = append(v, fmt.Sprintf("%s: %s uses withRunCreatedInThisTx outside a ContinueAsNew or a reset", name, fd.Name.Name))
			}
		}
	}
	sort.Strings(v)
	return v
}

func carryGuardEngineSources(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, f := range engineGoFiles(t) {
		if strings.Contains(f, "/") {
			continue // the engine package itself
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		out[f] = string(b)
	}
	return out
}

func TestEveryContinueAsNewWritesTheSeedThroughOneBuilder(t *testing.T) {
	src := carryGuardEngineSources(t)
	if v := continueAsNewSeedViolations(src); len(v) > 0 {
		t.Fatalf("%s", strings.Join(v, "\n"))
	}
	// The three dialects are all in the population: a guard that found none of them would pass for the wrong reason.
	n := 0
	for _, s := range src {
		n += strings.Count(s, "continueAsNewSeed(")
	}
	if n < 3 {
		t.Fatalf("only %d continueAsNewSeed call sites in the engine; the three dialects each need one", n)
	}
	// Known-positives, each a copy of the real file with one defect.
	for _, c := range []struct{ file, old, new, want string }{
		{"store_lifecycle.go", "seed := continueAsNewSeed(ctx, s.log(), currentRunID, newEvents)", "seed := []EventRecord(nil)", "never calls continueAsNewSeed"},
		{"mysql_lifecycle.go", "withRunCreatedInThisTx(ctx, newRunID)", "ctx", "without withRunCreatedInThisTx"},
		{"mssql_lifecycle.go", "continueAsNewSeed(ctx, s.log(), currentRunID, newEvents)", "[]EventRecord(nil)", "never calls continueAsNewSeed"},
		{"store_event_write.go", "func (s *PostgresStore) AppendEventHistory(ctx context.Context, workflowID string, rec EventRecord) error {", "func (s *PostgresStore) AppendEventHistory(ctx context.Context, workflowID string, rec EventRecord) error {\n\t_ = withRunCreatedInThisTx(ctx, workflowID)", "outside a ContinueAsNew"},
		// cleat#1985: the allowance for a reset is for resetRunOnce and nothing else in its file.
		{"run_reset_postgres.go", "func (s *PostgresStore) resetCompactedFirstStep(ctx context.Context, tx *sql.Tx, id string) int {", "func (s *PostgresStore) resetCompactedFirstStep(ctx context.Context, tx *sql.Tx, id string) int {\n\t_ = withRunCreatedInThisTx(ctx, id)", "outside a ContinueAsNew or a reset"},
	} {
		orig, ok := src[c.file]
		if !ok || !strings.Contains(orig, c.old) {
			t.Fatalf("known-positive for %s: the text it mutates is not there (%q)", c.file, c.old)
		}
		mut := map[string]string{c.file: strings.Replace(orig, c.old, c.new, 1)}
		if v := continueAsNewSeedViolations(mut); len(v) == 0 || !strings.Contains(strings.Join(v, "\n"), c.want) {
			t.Errorf("known-positive %s (%s): reported %v, want a report containing %q", c.file, c.new, v, c.want)
		}
	}
}

// G2: wait_deadline_carry.go decides and writes nothing: no record, no step, no write to a session's history or step counter.
var carryFileForbiddenCalls = map[string]bool{"recordEvent": true, "recordEventPersisted": true, "step": true, "Record": true, "ContinueAsNewAtEventCap": true, "PluginCall": true, "DurableAwaitSignals": true, "durableAwaitSignals": true}

func carryWritesViolations(name, src string) []string {
	f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
	if err != nil {
		return []string{"does not parse: " + err.Error()}
	}
	var v []string
	isSessionField := func(e ast.Expr) bool {
		if ix, ok := e.(*ast.IndexExpr); ok {
			e = ix.X
		}
		sel, ok := e.(*ast.SelectorExpr)
		return ok && (sel.Sel.Name == "history" || sel.Sel.Name == "stepCount")
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			var nm string
			switch fn := x.Fun.(type) {
			case *ast.SelectorExpr:
				nm = fn.Sel.Name
			case *ast.Ident:
				nm = fn.Name
				if nm == "append" && len(x.Args) > 0 && isSessionField(x.Args[0]) {
					v = append(v, "appends to a session's history")
				}
			}
			if carryFileForbiddenCalls[nm] {
				v = append(v, "calls "+nm)
			}
		case *ast.AssignStmt:
			for _, l := range x.Lhs {
				if isSessionField(l) {
					v = append(v, "assigns a session's history or stepCount")
				}
			}
		case *ast.IncDecStmt:
			if isSessionField(x.X) {
				v = append(v, "changes a session's stepCount")
			}
		}
		return true
	})
	sort.Strings(v)
	return v
}

func TestTheWaitDeadlineCarryWritesNoRecord(t *testing.T) {
	b, err := os.ReadFile("wait_deadline_carry.go")
	if err != nil {
		t.Fatalf("UNMEASURED: %v", err)
	}
	src := string(b)
	if v := carryWritesViolations("wait_deadline_carry.go", src); len(v) > 0 {
		t.Fatalf("wait_deadline_carry.go writes: %v", v)
	}
	for _, c := range []struct{ inject, want string }{
		{"func injected(s *execSession) { s.recordEvent(EventRecord{}) }", "calls recordEvent"},
		{"func injected(s *execSession) { s.stepCount++ }", "changes a session's stepCount"},
		{"func injected(s *execSession, r EventRecord) { s.history = append(s.history, r) }", "appends to a session's history"},
		{"func injected(s *execSession) { s.history[0] = EventRecord{} }", "assigns a session's history or stepCount"},
	} {
		if v := carryWritesViolations("copy.go", src+"\n"+c.inject+"\n"); !strings.Contains(strings.Join(v, ";"), c.want) {
			t.Errorf("known-positive %q: reported %v, want %q", c.inject, v, c.want)
		}
	}
}

// G3: every write to a session's history is a known site. A site is allowlisted with the reason it cannot write a seeded run's history[0] (step 0 belongs to the
// seed, which the store wrote in the transaction that created the run, and both executors consume before the guest runs). Counted per (file, function), so a
// second write inside an allowlisted function is reported, and a stale entry is too.
type historyWriteSite struct {
	file, function string
	sites          int
	reason         string
}

var knownHistoryWrites = []historyWriteSite{
	{"lifecycle.go", "recordEvent", 1, "appends at s.stepCount, which is >= 1 once skipOperatorAuditRows has consumed the seed"},
	{"callintent.go", "recordEventPersisted", 1, "the write-ahead intent appends at s.stepCount, which is >= 1 once the seed has been consumed"},
	{"children.go", "childWorkflowWithVersion", 1, "the child start appends at s.stepCount, which is >= 1 once the seed has been consumed"},
}

func historyWriteSites(name, src string) map[string]int {
	f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
	if err != nil {
		return map[string]int{"PARSE ERROR " + err.Error(): 1}
	}
	out := map[string]int{}
	isHistory := func(e ast.Expr) bool {
		if ix, ok := e.(*ast.IndexExpr); ok {
			e = ix.X
		}
		sel, ok := e.(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "history"
	}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if as, ok := n.(*ast.AssignStmt); ok {
				for _, l := range as.Lhs {
					if isHistory(l) {
						out[name+" "+carryGuardFuncName(fd)]++
					}
				}
			}
			return true
		})
	}
	return out
}

func historyWriteViolations(files map[string]string, known []historyWriteSite) []string {
	found := map[string]int{}
	for name, src := range files {
		for k, n := range historyWriteSites(name, src) {
			found[k] += n
		}
	}
	allowed := map[string]historyWriteSite{}
	for _, k := range known {
		allowed[k.file+" "+k.function] = k
	}
	var v []string
	for k, n := range found {
		a, ok := allowed[k]
		switch {
		case !ok:
			v = append(v, fmt.Sprintf("%s: %d write(s) to a session's history, not allowlisted: state why it cannot write a continued run's history[0] (cleat#5050), or route it through recordEvent", k, n))
		case a.sites != n:
			v = append(v, fmt.Sprintf("%s: %d write sites, allowlisted %d", k, n, a.sites))
		}
	}
	for k := range allowed {
		if _, ok := found[k]; !ok {
			v = append(v, fmt.Sprintf("%s: allowlisted but no longer writes a session's history (stale entry)", k))
		}
	}
	sort.Strings(v)
	return v
}

func TestEveryWriteToASessionsHistoryIsAKnownSite(t *testing.T) {
	src := carryGuardEngineSources(t)
	if v := historyWriteViolations(src, knownHistoryWrites); len(v) > 0 {
		t.Fatalf("%s", strings.Join(v, "\n"))
	}
	for _, k := range knownHistoryWrites {
		if k.reason == "" {
			t.Errorf("%s %s has no reason", k.file, k.function)
		}
	}
	// Known-positives.
	mut := func(file, old, new string) map[string]string {
		m := map[string]string{}
		for k, s := range src {
			m[k] = s
		}
		if !strings.Contains(m[file], old) {
			t.Fatalf("known-positive: %s does not contain %q", file, old)
		}
		m[file] = strings.Replace(m[file], old, new, 1)
		return m
	}
	// a second write inside an allowlisted function
	two := mut("lifecycle.go", "	s.history = append(s.history, rec)\n	s.stepCount++\n", "	s.history = append(s.history, rec)\n	s.history = append(s.history, rec)\n	s.stepCount++\n")
	if v := historyWriteViolations(two, knownHistoryWrites); !strings.Contains(strings.Join(v, "\n"), "recordEvent: 2 write sites, allowlisted 1") {
		t.Errorf("a second write inside recordEvent was not reported: %v", v)
	}
	// a write in a function that is not listed
	added := mut("children.go", "func (s *execSession) childWorkflowWithVersion(", "func (s *execSession) injectedWriter(rec EventRecord) { s.history = append(s.history, rec) }\n\nfunc (s *execSession) childWorkflowWithVersion(")
	if v := historyWriteViolations(added, knownHistoryWrites); !strings.Contains(strings.Join(v, "\n"), "injectedWriter") {
		t.Errorf("a write in an unlisted function was not reported: %v", v)
	}
	// an index write
	idx := mut("lifecycle.go", "func (s *execSession) recordEvent(rec EventRecord) eventPersistence {\n", "func (s *execSession) recordEvent(rec EventRecord) eventPersistence {\n	s.history[0] = rec\n")
	if v := historyWriteViolations(idx, knownHistoryWrites); !strings.Contains(strings.Join(v, "\n"), "recordEvent: 2 write sites") {
		t.Errorf("an index write was not reported: %v", v)
	}
	// a stale entry, and a count that is one too high
	if v := historyWriteViolations(src, append([]historyWriteSite{{"lifecycle.go", "noSuchFunction", 1, "x"}}, knownHistoryWrites...)); !strings.Contains(strings.Join(v, "\n"), "stale entry") {
		t.Errorf("a stale entry was not reported: %v", v)
	}
	high := append([]historyWriteSite{}, knownHistoryWrites...)
	high[0].sites = 2
	if v := historyWriteViolations(src, high); !strings.Contains(strings.Join(v, "\n"), "allowlisted 2") {
		t.Errorf("a count one too high was not reported: %v", v)
	}
}
