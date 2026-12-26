package engine

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestEveryQueryStateWriterTransactionIsPinned(t *testing.T) {
	_, _, writers := scanQueryStateWriters(t)
	sources := map[string]map[string]writerFunction{}
	seen := map[string]bool{}
	for _, writer := range writers {
		if writer.target != "workflow_payloads" {
			continue
		}
		if strings.HasPrefix(writer.file, "migrations/postgres/") {
			seen["finalize_workflow_status"] = true
			continue
		}
		if sources[writer.file] == nil {
			sources[writer.file] = readWriterFunctions(t, writer.file)
		}
		matched := false
		for name, fn := range sources[writer.file] {
			if writer.line >= fn.start && writer.line <= fn.end {
				seen[name] = true
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("cannot attribute PostgreSQL writer %s:%d", writer.file, writer.line)
		}
	}

	// The helper calls carry the transaction from their caller. The database
	// routine uses the receiver of the Go statement that invokes it.
	roots := map[string][]string{
		"publishQueryStateOnce":        {"publishQueryStateOnce"},
		"markFailureForDeferPhaseOnce": {"markFailureForDeferPhaseOnce"},
		"writeResultPayload":           {"continueAsNewOnce", "completeWorkflowOnce"},
		"writeErrorPayload":            {"failWorkflowOnce", "moveToDeadLetterQueueOnce"},
		"finalize_workflow_status":     {"finalizeWorkflowSegmentInner"},
	}
	for name := range seen {
		if _, ok := roots[name]; !ok {
			t.Errorf("unclassified PostgreSQL query-state writer %s", name)
		}
	}
	for writer, names := range roots {
		if !seen[writer] {
			t.Errorf("census did not find %s", writer)
		}
		var actual []string
		for _, functions := range sources {
			for name, fn := range functions {
				direct := len(names) == 1 && names[0] == writer && name == writer
				if direct || (len(names) > 0 && names[0] != writer && fn.writesThrough(writer)) {
					actual = append(actual, name)
					if !fn.pinned() {
						t.Errorf("%s uses an unpinned transaction for %s", name, writer)
					}
				}
			}
		}
		slices.Sort(actual)
		slices.Sort(names)
		if !slices.Equal(actual, names) {
			t.Errorf("query-state writer %s reaches %v, want %v", writer, actual, names)
		}
	}
}

type writerFunction struct {
	start, end int
	body       *ast.BlockStmt
}

func readWriterFunctions(t *testing.T, path string) map[string]writerFunction {
	t.Helper()
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, filepath.Join("..", path), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	result := map[string]writerFunction{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil {
			continue
		}
		ptr, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		receiver, ok := ptr.X.(*ast.Ident)
		if !ok || receiver.Name != "PostgresStore" {
			continue
		}
		result[fn.Name.Name] = writerFunction{positions.Position(fn.Pos()).Line, positions.Position(fn.End()).Line, fn.Body}
	}
	return result
}

func (fn writerFunction) writesThrough(writer string) bool {
	found := false
	ast.Inspect(fn.body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if sel.Sel.Name == writer {
			found = true
			return false
		}
		if writer == "finalize_workflow_status" {
			for _, arg := range call.Args {
				if lit, ok := arg.(*ast.BasicLit); ok && strings.Contains(lit.Value, "SELECT finalize_workflow_status(") {
					found = true
				}
			}
		}
		return true
	})
	return found
}

func (fn writerFunction) pinned() bool {
	for _, stmt := range fn.body.List {
		assign, ok := stmt.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) == 0 || len(assign.Rhs) != 1 {
			continue
		}
		variable, ok := assign.Lhs[0].(*ast.Ident)
		if !ok || variable.Name != "tx" {
			continue
		}
		call, ok := assign.Rhs[0].(*ast.CallExpr)
		if !ok {
			return false
		}
		method, ok := call.Fun.(*ast.SelectorExpr)
		return ok && method.Sel.Name == "beginReadCommittedTxWithRLS"
	}
	return false
}

var runDefinitionUpdate = regexp.MustCompile(`(?is)\bUPDATE\s+(?:\w+\.)?(workflow_instances|workflow_payloads)\s+(?:(?:AS\s+)?\w+\s+)?SET\b(.*?)(?:\bWHERE\b|\bRETURNING\b|$)`)
var definitionAssignment = regexp.MustCompile(`(?i)(?:^|,)\s*(?:\w+\.)?(def_version|def_name)\s*=`)

func runDefinitionAssignments(source string) []string {
	var found []string
	for _, statement := range sqlStatements(source) {
		for _, match := range runDefinitionUpdate.FindAllStringSubmatch(statement, -1) {
			if definitionAssignment.MatchString(match[2]) {
				found = append(found, qsExcerpt(match[0]))
			}
		}
	}
	return found
}

func TestProductionUpdatesNeverChangeARunsDefinition(t *testing.T) {
	if found := runDefinitionAssignments("UPDATE dbo.workflow_instances\n SET status = 'ready',\n def_version = 2\n WHERE id = @id"); len(found) != 1 {
		t.Fatalf("multiline run assignment escaped the scan: %v", found)
	}
	if found := runDefinitionAssignments("UPDATE workflow_changes SET def_name = $2 WHERE run_id = $1; UPDATE workflow_payloads SET query_state = $2 WHERE def_version = 1"); len(found) != 0 {
		t.Fatalf("derived change-feed row or predicate counted as an assignment: %v", found)
	}

	out, err := exec.Command("git", "-C", "..", "ls-files", "*.go", "migrations/**/*.sql").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range strings.Fields(string(out)) {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("..", path))
		if err != nil {
			t.Fatal(err)
		}
		source := string(raw)
		if strings.HasSuffix(path, ".go") {
			source = blankCommentLines(source)
			for _, lit := range backtickLits(source) {
				checkRunDefinitionAssignments(t, path, source[lit.start:lit.end])
			}
		} else {
			checkRunDefinitionAssignments(t, path, stripSQLComments(source))
		}
	}
}

func checkRunDefinitionAssignments(t *testing.T, path, source string) {
	t.Helper()
	for _, stmt := range runDefinitionAssignments(source) {
		t.Errorf("%s changes a run's definition: %s", path, stmt)
	}
}
