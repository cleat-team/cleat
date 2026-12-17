package main

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The transport has already checked the floor and the tenant/operator policies
// when it hands the pinned address to this dialer.
func runChaosFetchWorker() int {
	listener, err := netip.ParseAddrPort(os.Getenv("CLEAT_CHAOS_FETCH_LISTENER"))
	if err != nil || !listener.Addr().Is4() || !listener.Addr().IsLoopback() || listener.Port() == 0 {
		fmt.Fprintln(os.Stderr, "chaos fetch worker requires a nonzero IPv4 loopback listener")
		return 2
	}
	pinned := netip.AddrPortFrom(netip.MustParseAddr("2001:db8::1"), listener.Port()).String()
	dialer := &net.Dialer{}
	startupFetchDial = func(ctx context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || address != pinned {
			return nil, fmt.Errorf("chaos fetch worker: unexpected dial %s %s", network, address)
		}
		return dialer.DialContext(ctx, "tcp4", listener.String())
	}
	main()
	return 42
}

func TestStartupFetchDialIsNil(t *testing.T) {
	if startupFetchDial != nil {
		t.Fatal("the ordinary worker startup dial must be nil")
	}

	// The declaration and the read in the Worker literal are the only
	// production references. Catch writes inside startup, which normal test
	// runs never execute.
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var references []token.Position
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == "startupFetchDial" {
				references = append(references, fset.Position(id.Pos()))
			}
			return true
		})
	}
	if len(references) != 2 {
		t.Fatalf("startupFetchDial should only be declared and read in production, got references %v", references)
	}
}
