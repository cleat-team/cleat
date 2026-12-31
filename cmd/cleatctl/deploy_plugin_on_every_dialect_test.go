package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4005: `cleatctl deploy plugin` was refused on MySQL and SQL Server because
// engine.PluginLoader's statements were PostgreSQL-shaped. This drives the COMMAND, deployPlugin, which
// is the path a user runs -- the dialect guard, then the loader the command builds from the dialect
// main resolved -- against a real database of each dialect, and reads the result back through a loader
// built the same way. It never constructs the loader the command uses, so a command that passed the
// wrong dialect to the factory fails here rather than only in production.
//
// The database comes from testutil.TestDB, so an arm skips when its dialect's DSN is unset and FAILS
// when the DSN is set and unreachable.
func TestDeployPluginOnEveryDialect(t *testing.T) {
	for _, tc := range []struct {
		td testutil.Dialect
		ct dialect
	}{
		{testutil.DialectPostgres, dialectPostgres},
		{testutil.DialectMySQL, dialectMySQL},
		{testutil.DialectMSSQL, dialectMSSQL},
	} {
		t.Run(string(tc.td), func(t *testing.T) {
			db := testutil.TestDB(t, tc.td)
			ctx := context.Background()

			// Set the way main does (main.go: currentDialect = engine.Dialect(d.name)), not from an
			// engine constant, so a drift between cleatctl's dialect names and the engine's fails here.
			old := currentDialect
			currentDialect = engine.Dialect(tc.ct.name)
			t.Cleanup(func() { currentDialect = old })

			d := engine.Dialect(tc.ct.name)
			name := fmt.Sprintf("cleatctl-4005-%s-%d", tc.td, time.Now().UnixNano())
			t.Cleanup(func() {
				q, args, err := tc.ct.rebindArgs("DELETE FROM plugin_defs WHERE name = $1", name)
				if err == nil {
					_, err = db.ExecContext(context.Background(), q, args...)
				}
				if err != nil {
					t.Errorf("cleanup of %s: %v", name, err)
				}
			})

			dir := t.TempDir()
			v1 := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
			v1Path := writeWASM(t, dir, v1)

			stdout, stderr := withExitPanicOutput(t, func() {
				deployPlugin(ctx, db, []string{name, "1.0.0", v1Path})
			})
			if stderr != "" || !strings.Contains(stdout, "Deployed plugin "+name+" v1.0.0") {
				t.Fatalf("deploy did not report success on %s.\nstdout: %s\nstderr: %s", tc.td, stdout, stderr)
			}

			// The same file again: versions are immutable, and an identical redeploy is a no-op.
			stdout, stderr = withExitPanicOutput(t, func() {
				deployPlugin(ctx, db, []string{name, "1.0.0", v1Path})
			})
			if stderr != "" || !strings.Contains(stdout, "Deployed plugin "+name+" v1.0.0") {
				t.Fatalf("an identical redeploy was not accepted on %s.\nstdout: %s\nstderr: %s", tc.td, stdout, stderr)
			}

			// Different bytes at the same version: refused, naming both checksums, and the command exits.
			v2 := append(append([]byte{}, v1...), 0x00)
			v2Path := writeWASM(t, t.TempDir(), v2)
			stdout, stderr = withExitPanicOutput(t, func() {
				deployPlugin(ctx, db, []string{name, "1.0.0", v2Path})
			})
			sum1, sum2 := sha256.Sum256(v1), sha256.Sum256(v2)
			for _, want := range []string{"refused", hex.EncodeToString(sum1[:]), hex.EncodeToString(sum2[:])} {
				if !strings.Contains(stderr, want) {
					t.Errorf("the refusal on %s does not contain %q.\nstdout: %s\nstderr: %s", tc.td, want, stdout, stderr)
				}
			}
			if strings.Contains(stdout, "Deployed plugin") {
				t.Errorf("the command reported a deploy of different bytes on %s: %s", tc.td, stdout)
			}

			// Read back through a loader built the way the command builds it: still the first bytes.
			loader, err := engine.NewPluginLoaderForDialect(db, nil, d)
			if err != nil {
				t.Fatalf("NewPluginLoaderForDialect(%s): %v", d, err)
			}
			ver, def, err := loader.ResolvePlugin(ctx, name, "")
			if err != nil {
				t.Fatalf("resolve what the command deployed: %v", err)
			}
			if ver != "1.0.0" || string(def.WASMBytes) != string(v1) {
				t.Errorf("resolved %s with %x, want 1.0.0 with %x", ver, def.WASMBytes, v1)
			}
		})
	}
}
