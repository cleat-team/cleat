package backendkit

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"reflect"
	"strconv"
	"testing"
)

// The worker declares its own wire models. Read those declarations directly so
// the fake worker fixtures cannot hide a field rename on either side.
func TestTenantLifecycleModelsMatchWorkerWire(t *testing.T) {
	worker := lifecycleWireTags(t, "../../cmd/cleat-worker/wire_core.go")
	plan := lifecycleWireTags(t, "../../internal/tenantdrop/plan.go")
	for _, tc := range []struct {
		model reflect.Type
		wire  map[string]bool
	}{
		{reflect.TypeFor[SuspendTenantReply](), worker["SuspendTenantReplyWire"]},
		{reflect.TypeFor[DropTenantReply](), worker["DropTenantReplyWire"]},
		{reflect.TypeFor[AuditChainHead](), worker["AuditChainWire"]},
		{reflect.TypeFor[AuditChain](), worker["DropAuditChainWire"]},
		{reflect.TypeFor[TenantDropPlan](), plan["Plan"]},
		{reflect.TypeFor[TenantDropRowCount](), plan["RowCount"]},
		{reflect.TypeFor[TenantDropRetainedTable](), plan["RetainedTable"]},
	} {
		t.Run(tc.model.Name(), func(t *testing.T) {
			client := make(map[string]bool)
			for i := 0; i < tc.model.NumField(); i++ {
				client[tc.model.Field(i).Tag.Get("json")] = true
			}
			if len(tc.wire) == 0 || !maps.Equal(client, tc.wire) {
				t.Errorf("client JSON tags = %v, worker tags = %v", client, tc.wire)
			}
		})
	}
}

func lifecycleWireTags(t *testing.T, path string) map[string]map[string]bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	tags := make(map[string]map[string]bool)
	ast.Inspect(file, func(node ast.Node) bool {
		spec, ok := node.(*ast.TypeSpec)
		if !ok {
			return true
		}
		structure, ok := spec.Type.(*ast.StructType)
		if !ok {
			return false
		}
		fields := make(map[string]bool)
		for _, field := range structure.Fields.List {
			if field.Tag == nil {
				for _, name := range field.Names {
					if name.IsExported() {
						fields[name.Name] = true
					}
				}
				continue
			}
			raw, err := strconv.Unquote(field.Tag.Value)
			if err != nil {
				t.Fatal(err)
			}
			fields[reflect.StructTag(raw).Get("json")] = true
		}
		tags[spec.Name.Name] = fields
		return false
	})
	return tags
}
