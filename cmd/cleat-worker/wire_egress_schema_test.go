package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/plugin"
)

func TestNonContractFieldsAreDocumented(t *testing.T) {
	type field struct{ structName, jsonName string }
	missing := map[field]bool{
		{"WorkflowInstanceWire", "assigned_to"}:             true,
		{"WorkflowInstanceWire", "completed_by"}:            true,
		{"WorkflowInstanceWire", "generation"}:              true,
		{"WorkflowInstanceWire", "next_wake_at"}:            true,
		{"WorkflowInstanceWire", "pending_terminal_status"}: true,
		{"WorkflowInstanceWire", "reclaim_count"}:           true,
		{"EventRecordWire", "created_at"}:                   true,
		{"EventRecordWire", "in_defer_phase"}:               true,
		{"EventRecordWire", "in_defer_segment"}:             true,
		{"WorkflowDefWire", "gc_eligible"}:                  true,
	}
	for _, file := range []string{"wire_types.go", "wire_core.go", "wire_workflows.go"} {
		for name, st := range parseWireStructs(t, file) {
			for _, f := range st.Fields.List {
				if !strings.Contains(f.Doc.Text(), "Non-contract:") {
					continue
				}
				jsonName := sourceWireJSONName(t, f)
				key := field{name, jsonName}
				if !missing[key] {
					t.Errorf("%s.%s has an unexpected Non-contract comment", name, jsonName)
				}
				delete(missing, key)
			}
		}
	}
	for key := range missing {
		t.Errorf("%s.%s is missing its Non-contract comment", key.structName, key.jsonName)
	}
}

func TestOpenAPIOmitsInterimContractMarkings(t *testing.T) {
	doc := marshalWireFixture(t, buildOpenAPIDocument(nil))
	if strings.Contains(doc, `"x-cleat-non-contract`) {
		t.Error("document still has an interim x-cleat-non-contract extension")
	}
}

func TestPluginDescriptorMatchesDiscovery(t *testing.T) {
	compareMirrorPair(t, "PluginInfoWire", reflect.TypeFor[PluginInfoWire](), reflect.TypeFor[plugin.PluginInfo]())
}

// backendkit has always exposed UpdatedAt on WorkflowDetail, but the run
// endpoint has never carried updated_at. Keep the existing client model field.
var backendkitKnownAbsent = map[string]string{"WorkflowDetail": "updated_at"}

func TestBackendkitModelsMatchDeveloperWireNames(t *testing.T) {
	const backendkit = "../../cleat/backendkit/"
	client := parseWireStructs(t, backendkit+"client.go")
	library := parseWireStructs(t, backendkit+"library.go")
	for _, tc := range []struct {
		name   string
		source *ast.StructType
		wire   reflect.Type
	}{
		{"WorkflowSummary", client["WorkflowSummary"], reflect.TypeFor[WorkflowInstanceWire]()},
		{"WorkflowDetail", client["WorkflowDetail"], reflect.TypeFor[WorkflowInstanceWire]()},
		{"HistoryEvent", client["HistoryEvent"], reflect.TypeFor[EventRecordWire]()},
		{"InstallLibraryResult", library["InstallLibraryResult"], reflect.TypeFor[InstallLibraryResultWire]()},
		{"InstalledLibraryMember", library["InstalledLibraryMember"], reflect.TypeFor[InstalledLibraryMemberWire]()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.source == nil {
				t.Fatalf("backendkit model %s is missing", tc.name)
			}
			wire := fieldTuples(tc.wire)
			knownAbsent := backendkitKnownAbsent[tc.name]
			var sawKnownAbsent bool
			for _, f := range tc.source.Fields.List {
				if len(f.Names) != 1 || !f.Names[0].IsExported() {
					t.Fatalf("expected a named exported field in %s", tc.name)
				}
				name := sourceWireJSONName(t, f)
				if name == "-" {
					continue
				}
				if _, ok := wire[name]; ok {
					continue
				}
				if name == knownAbsent {
					sawKnownAbsent = true
					continue
				}
				t.Errorf("backendkit %s decodes %q, missing from %s", tc.name, name, tc.wire.Name())
			}
			if knownAbsent != "" && !sawKnownAbsent {
				t.Errorf("remove stale known-absent entry for %s.%s", tc.name, knownAbsent)
			}
		})
	}
}

func parseWireStructs(t *testing.T, path string) map[string]*ast.StructType {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	structs := make(map[string]*ast.StructType)
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.TypeSpec)
		if ok {
			if st, ok := spec.Type.(*ast.StructType); ok {
				structs[spec.Name.Name] = st
			}
		}
		return true
	})
	return structs
}

func sourceWireJSONName(t *testing.T, field *ast.Field) string {
	t.Helper()
	if field.Tag != nil {
		tag, err := strconv.Unquote(field.Tag.Value)
		if err != nil {
			t.Fatal(err)
		}
		name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
		if name != "" {
			return name
		}
	}
	if len(field.Names) == 1 {
		return field.Names[0].Name
	}
	t.Fatal("expected a named field or explicit JSON tag")
	return ""
}
