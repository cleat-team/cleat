package plugin_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestPluginAPIDoesNotGrowNewRawSQLHandles guards direct database/sql type
// references in exported declarations in plugin and pluginapi. PluginDB,
// PluginTx and Environment.DB provide scoped access. The baseline may shrink
// as existing declarations migrate to those interfaces.
func TestPluginAPIDoesNotGrowNewRawSQLHandles(t *testing.T) {
	root := repoRoot(t)
	findings := make(map[string]bool)
	parsed := 0
	for _, rel := range trackedGoFiles(t, root) {
		if !strings.HasPrefix(rel, "plugin/") && !strings.HasPrefix(rel, "pluginapi/") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, rel), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		parsed++
		for _, key := range rawSQLDecls(file) {
			findings[key] = true
		}
	}
	if parsed < 20 {
		t.Fatalf("raw SQL API check scanned only %d Go files", parsed)
	}

	data, err := os.ReadFile(filepath.Join(root, "scripts/plugin-raw-sql-baseline.txt"))
	if err != nil {
		t.Fatal(err)
	}
	baseline := make(map[string]bool)
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if baseline[line] {
			t.Errorf("duplicate raw SQL baseline entry %q", line)
		}
		baseline[line] = true
		if !findings[line] {
			t.Errorf("%s: baseline entry no longer reported; remove it from the shrink-only baseline", line)
		}
	}
	var added []string
	for key := range findings {
		if !baseline[key] {
			added = append(added, key)
		}
	}
	slices.Sort(added)
	for _, key := range added {
		t.Errorf("%s: new exported declaration exposes raw sql.DB or sql.Tx; use the scoped plugin.PluginDB or plugin.PluginTx", key)
	}
	t.Logf("parsed %d Go files; found %d raw SQL declarations and %d baseline entries", parsed, len(findings), len(baseline))
}

func rawSQLDecls(file *ast.File) []string {
	var sqlName string
	for _, spec := range file.Imports {
		if spec.Path.Value == `"database/sql"` || spec.Path.Value == "`database/sql`" {
			sqlName = "sql"
			if spec.Name != nil {
				sqlName = spec.Name.Name
			}
			break
		}
	}
	if sqlName == "" || sqlName == "_" {
		return nil
	}

	namesHandle := func(node ast.Node) bool {
		found := false
		ast.Inspect(node, func(n ast.Node) bool {
			if found {
				return false
			}
			switch n := n.(type) {
			case *ast.SelectorExpr:
				id, ok := n.X.(*ast.Ident)
				found = ok && id.Name == sqlName && id.Obj == nil && (n.Sel.Name == "DB" || n.Sel.Name == "Tx")
				return false
			case *ast.Ident:
				found = sqlName == "." && n.Obj == nil && (n.Name == "DB" || n.Name == "Tx")
			}
			return !found
		})
		return found
	}

	var keys []string
	add := func(kind, name string) {
		keys = append(keys, file.Name.Name+"/"+kind+" "+name)
	}
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			if !decl.Name.IsExported() || !namesHandle(decl.Type) {
				continue
			}
			if decl.Recv == nil {
				add("func", decl.Name.Name)
			} else if name := sqlDeclTypeName(decl.Recv.List[0].Type); ast.IsExported(name) {
				add("method", name+"."+decl.Name.Name)
			}
		case *ast.GenDecl:
			if decl.Tok != token.TYPE {
				continue
			}
			for _, spec := range decl.Specs {
				spec := spec.(*ast.TypeSpec)
				if !spec.Name.IsExported() {
					continue
				}
				hasRawConstraint := spec.TypeParams != nil && namesHandle(spec.TypeParams)
				var fields *ast.FieldList
				kind := "field"
				switch typ := spec.Type.(type) {
				case *ast.StructType:
					fields = typ.Fields
				case *ast.InterfaceType:
					fields, kind = typ.Methods, "method"
				default:
					if hasRawConstraint || namesHandle(typ) {
						add("type", spec.Name.Name)
					}
					continue
				}
				if hasRawConstraint {
					add("type", spec.Name.Name)
				}
				for _, field := range fields.List {
					if !namesHandle(field.Type) {
						continue
					}
					if len(field.Names) == 0 {
						name := sqlDeclTypeName(field.Type)
						if ast.IsExported(name) {
							add(kind, spec.Name.Name+"."+name)
						}
					}
					for _, name := range field.Names {
						if name.IsExported() {
							add(kind, spec.Name.Name+"."+name.Name)
						}
					}
				}
			}
		}
	}
	return keys
}

func sqlDeclTypeName(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.Ident:
		return expr.Name
	case *ast.SelectorExpr:
		return expr.Sel.Name
	case *ast.StarExpr:
		return sqlDeclTypeName(expr.X)
	case *ast.IndexExpr:
		return sqlDeclTypeName(expr.X)
	case *ast.IndexListExpr:
		return sqlDeclTypeName(expr.X)
	}
	return ""
}

func TestPluginAPIDoesNotGrowScanner(t *testing.T) {
	for _, tc := range []struct {
		decl, want string
	}{
		{"func Open() (*dbsql.DB, error)", "func Open"},
		{"func open(db *dbsql.DB)", ""},
		{"func Exported(db []*dbsql.DB)", "func Exported"},
		{"type R[T any] struct{}; func (*R[T]) Open(tx *dbsql.Tx)", "method R.Open"},
		{"type R struct{}; func (R) open(tx *dbsql.Tx)", ""},
		{"type r struct{}; func (r) Open(tx *dbsql.Tx)", ""},
		{"type R struct { DB *dbsql.DB; tx *dbsql.Tx }", "field R.DB"},
		{"type R struct { *dbsql.DB }", "field R.DB"},
		{"type r struct { DB *dbsql.DB }", ""},
		{"type A = dbsql.DB", "type A"},
		{"type R interface { Open() *dbsql.DB; hidden(*dbsql.Tx) }", "method R.Open"},
		{"type R[T interface{ ~[]*dbsql.DB }] struct{}", "type R"},
	} {
		t.Run(tc.decl, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "fixture.go", "package fixture; import dbsql \"database/sql\"; "+tc.decl, 0)
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			if tc.want != "" {
				want = []string{"fixture/" + tc.want}
			}
			if got := rawSQLDecls(file); !slices.Equal(got, want) {
				t.Errorf("got %v, want %v", got, want)
			}
		})
	}
}
