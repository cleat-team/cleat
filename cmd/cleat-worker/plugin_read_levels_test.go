package main

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/plugin"
)

func TestTheWorkerSetsReadAuditLevelsOnThePluginEnvironment(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found, helper, tenantStore := false, false, false
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		typ, ok := lit.Type.(*ast.SelectorExpr)
		if !ok || typ.Sel.Name != "Environment" {
			return true
		}
		pkg, ok := typ.X.(*ast.Ident)
		if !ok || pkg.Name != "plugin" {
			return true
		}
		found = true
		for _, el := range lit.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := kv.Key.(*ast.Ident)
			if !ok || key.Name != "ReadAuditLevels" {
				continue
			}
			fn, ok := kv.Value.(*ast.FuncLit)
			if !ok {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "readAuditLevelsFromStore" {
					helper = true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "OpenStore" || len(call.Args) != 2 {
					return true
				}
				receiver, ok := sel.X.(*ast.Ident)
				if !ok || receiver.Name != "factory" {
					return true
				}
				arg, ok := call.Args[1].(*ast.CallExpr)
				if !ok || len(arg.Args) != 0 {
					return true
				}
				str, ok := arg.Fun.(*ast.SelectorExpr)
				if !ok || str.Sel.Name != "String" {
					return true
				}
				id, ok := str.X.(*ast.Ident)
				tenantStore = ok && id.Name == "tenantID"
				return true
			})
		}
		return true
	})
	if !found {
		t.Fatal("no plugin.Environment literal: this test measures nothing")
	}
	if !helper {
		t.Error("ReadAuditLevels must call readAuditLevelsFromStore; otherwise the floor is inert")
	}
	if !tenantStore {
		t.Error("ReadAuditLevels must open factory.OpenStore(ctx, tenantID.String()); a wrong-tenant store can under-log")
	}
}

type readPolicyOnlyStore struct {
	engine.WorkflowStore
	policyCalls int
	policy      engine.TenantPolicy
	policyErr   error
}

func (s *readPolicyOnlyStore) GetTenantPolicy(context.Context) (engine.TenantPolicy, error) {
	s.policyCalls++
	return s.policy, s.policyErr
}

type readPolicyAndBoundsStore struct {
	readPolicyOnlyStore
	bounds      engine.TenantPolicyBounds
	boundsErr   error
	boundsCalls int
}

func (s *readPolicyAndBoundsStore) GetTenantPolicyBounds(context.Context) (engine.TenantPolicyBounds, error) {
	s.boundsCalls++
	return s.bounds, s.boundsErr
}

func TestTheReadAuditLevelsReaderAsksForTheBoundsBeforeThePolicy(t *testing.T) {
	ctx := context.Background()
	t.Run("both_values", func(t *testing.T) {
		s := &readPolicyAndBoundsStore{readPolicyOnlyStore: readPolicyOnlyStore{policy: engine.TenantPolicy{ReadLogging: engine.ReadLoggingAll}}, bounds: engine.TenantPolicyBounds{ReadFloor: engine.ReadLoggingWritesOnly}}
		got, err := readAuditLevelsFromStore(ctx, s)
		want := plugin.AuditReadLevels{Tenant: plugin.AuditReadAll, Floor: plugin.AuditReadWritesOnly}
		if err != nil || got != want || s.policyCalls != 1 || s.boundsCalls != 1 {
			t.Fatalf("read = %v, %v, calls policy=%d bounds=%d; want %v and one each", got, err, s.policyCalls, s.boundsCalls, want)
		}
	})
	t.Run("no_bounds_reader", func(t *testing.T) {
		s := &readPolicyOnlyStore{}
		if _, err := readAuditLevelsFromStore(ctx, s); err == nil {
			t.Fatal("store without bounds reader accepted")
		}
		if s.policyCalls != 0 {
			t.Fatalf("policy queried %d times before discovering absent bounds reader", s.policyCalls)
		}
	})
	sentinel := errors.New("read failed")
	for _, leg := range []string{"floor", "tenant"} {
		t.Run(leg+"_error", func(t *testing.T) {
			s := &readPolicyAndBoundsStore{}
			wantCalls := 1
			if leg == "floor" {
				s.boundsErr = sentinel
				wantCalls = 0
			} else {
				s.policyErr = sentinel
			}
			if _, err := readAuditLevelsFromStore(ctx, s); !errors.Is(err, sentinel) {
				t.Fatalf("error = %v, want sentinel", err)
			}
			if s.policyCalls != wantCalls {
				t.Fatalf("policy calls = %d, want %d", s.policyCalls, wantCalls)
			}
		})
	}
}
