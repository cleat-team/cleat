package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/plugin"
)

// cleat#1157: a plugin declares its dialect scope by omitting UpMySQL/UpMSSQL,
// the migration runner reads that declaration correctly, records the version as
// done, logs one line -- and then nothing acts on it. The plugin initialises
// normally and every query fails against tables that were never created.
//
// THIS GUARD MAKES THE DECLARATION CONSULTED, at build time, for the set that
// actually ships. It does not change what happens at runtime for a plugin that
// is missing an arm by accident.
//
// Until cleat#3890 exactly one plugin with migrations declared a restriction --
// pgvector -- and it was deliberately NOT linked, so the defect was latent and
// the cheapest honest response was to fail loudly the moment it stopped being.
// pgvector is linked now. What lets it be, and what this guard accepts in place
// of a dialect arm, is a PROOF rather than a sentence: the migration says
// DialectSpecific, and pluginRefusesDialect then shows, per missing dialect,
// that a fresh instance of the plugin issues no statement from Init and refuses
// every host function it registers. A plugin that only wrote the sentence still
// trips the guard.
//
// A dialect-restricted plugin that does neither -- supply the arm, or make
// itself refuse the dialect -- turns that silent runtime failure into this test
// failing by name.
func TestEveryLinkedPluginSupportsEveryDialectTheWorkerRunsOn(t *testing.T) {
	loaded, err := plugin.Discover()
	if err != nil {
		t.Fatalf("discovering registered plugins: %v", err)
	}

	// A floor on the INPUT, not the answer. If Discover returns nothing -- a
	// registry that did not populate, an import block that moved -- every
	// assertion below passes vacuously and this test reports a clean bill of
	// health for a set it never examined.
	if len(loaded) < 10 {
		t.Fatalf("only %d plugins registered; the import block in main.go is the "+
			"source of this set, so this guard is reporting on nothing (17 linked "+
			"on 2026-09-11)", len(loaded))
	}

	type gap struct {
		plugin  string
		version int
		missing string
		proof   string // why the DialectSpecific exemption did not apply, when it was tried
	}
	var gaps []gap

	withMigrations := 0
	for _, lp := range loaded {
		// HasMigrations is optional: a plugin with no tables declares no dialect
		// scope and is not this test's subject. Counted so the floor below can
		// tell "no plugin has migrations" -- which would make every assertion
		// vacuous -- from "none of them has a gap".
		p, ok := lp.Plugin.(plugin.HasMigrations)
		if !ok {
			continue
		}
		withMigrations++

		name := lp.Plugin.Info().Name
		for _, m := range p.Migrations() {
			// A policy-only migration has no DDL on ANY dialect, so there is
			// no dialect arm to be missing and nothing for the skip path to
			// leave uncreated -- the tables it scopes were created by an
			// earlier version that this guard still checks. cleat#1277.
			//
			// Narrow on purpose: it requires TenantScoped to be non-empty, so
			// a migration that is empty by ACCIDENT still trips the guard.
			// This is the case the comment below already described as out of
			// subject; only the implementation did not say so.
			// SweepTables is exempt for the same reason and by the same rule:
			// the runtime emits its GRANT, and only on PostgreSQL, because
			// only PostgreSQL switches to cleat_sweep (cleat#1490). A
			// declaration-only migration has no dialect arm to supply, so
			// demanding one would ask an author to write SQL that must not
			// exist.
			//
			// Still narrow, for the reason the TenantScoped clause is: it
			// requires the declaration to be NON-EMPTY, so a migration that is
			// empty by accident trips the guard rather than slipping through
			// this exemption.
			if m.Up == "" && (len(m.TenantScoped) > 0 || len(m.SweepTables) > 0) {
				continue
			}

			// A DELIBERATELY dialect-specific migration is exempt, and says so
			// in the declaration rather than by the shape of its omission.
			//
			// The comment below has always said a migration with no Up at all
			// is "not this test's subject" -- and the code did not implement
			// that, so the first such migration (cleat#1622, converting
			// MySQL's JSON columns to LONGTEXT, which the other two dialects
			// neither need nor want) tripped a guard whose own prose exempted
			// it. The same comment/implementation gap the TenantScoped clause
			// above records fixing.
			//
			// Narrow for the same reason that one is: it requires BOTH no Up
			// AND a stated reason, so an arm missing by accident still trips.
			if m.Up == "" && strings.TrimSpace(m.DialectSpecific) != "" {
				continue
			}

			// Up is the PostgreSQL arm and the fallback; a migration with no Up
			// at all is a different defect and not this test's subject.
			//
			// A migration with an Up, no arm for a dialect AND a DialectSpecific
			// reason is exempt for that dialect only when the plugin PROVES it
			// refuses it (cleat#3890): the stated reason alone is a sentence,
			// and the runner records the version done on that dialect without
			// running it, so the plugin must be the one that does nothing there.
			missing := func(arm string, d plugin.Dialect) {
				if strings.TrimSpace(m.DialectSpecific) == "" {
					gaps = append(gaps, gap{name, m.Version, arm, ""})
					return
				}
				if why := pluginRefusesDialect(name, d); why != "" {
					gaps = append(gaps, gap{name, m.Version, arm, why})
				}
			}
			if m.UpMySQL == "" {
				missing("UpMySQL", plugin.DialectMySQL)
			}
			if m.UpMSSQL == "" {
				missing("UpMSSQL", plugin.DialectMSSQL)
			}
		}
	}

	if withMigrations < 10 {
		t.Fatalf("only %d of %d linked plugins implement HasMigrations; this guard "+
			"examines migrations, so that is a population it cannot report on "+
			"(18 on 2026-09-11)", withMigrations, len(loaded))
	}

	for _, g := range gaps {
		proof := "  The migration carries no DialectSpecific reason."
		if g.proof != "" {
			proof = "  The migration says DialectSpecific, but the plugin did not prove it refuses the dialect: " + g.proof
		}
		t.Errorf("plugin %q migration v%d has no %s, so on that dialect the "+
			"migration is SKIPPED, the version is recorded as done, and the plugin "+
			"initialises anyway against tables that were never created (cleat#1157).\n\n"+
			"%s\n"+
			"  Either supply the dialect arm, or set DialectSpecific and make the plugin "+
			"refuse the dialect: Init issues no statement and every host function "+
			"errors naming the dialect (pgvector is the worked example).",
			g.plugin, g.version, g.missing, proof)
	}
}

// countingDB is a PluginDB that fails the test's premise if anything reaches
// it: it counts every statement and answers none.
type countingDB struct{ statements int }

var errCounted = fmt.Errorf("countingDB: a statement reached the database")

func (c *countingDB) Begin(context.Context) (plugin.PluginTx, error) {
	c.statements++
	return nil, errCounted
}
func (c *countingDB) Exec(context.Context, string, ...any) (int64, error) {
	c.statements++
	return 0, errCounted
}
func (c *countingDB) Query(context.Context, string, ...any) (plugin.Rows, error) {
	c.statements++
	return nil, errCounted
}
func (c *countingDB) QueryRow(context.Context, string, ...any) plugin.RowScanner {
	c.statements++
	return countedRow{}
}
func (c *countingDB) Ping(context.Context) error { c.statements++; return errCounted }

type countedRow struct{}

func (countedRow) Scan(...any) error { return errCounted }

// funcCollector gathers the host functions a plugin registers.
type funcCollector struct {
	names []string
	fns   []plugin.PluginFunc
}

func (f *funcCollector) Register(o plugin.FuncOptions, fn plugin.PluginFunc) error {
	f.names = append(f.names, o.Name)
	f.fns = append(f.fns, fn)
	return nil
}

// pluginRefusesDialect returns "" when a FRESH instance of the named plugin does
// nothing on dialect d, and otherwise the reason it was not shown to:
//   - Init, given a database handle that counts statements, returns nil and
//     issues none;
//   - every host function it registers, called with a tenant context, returns an
//     error that names the dialect and issues none.
//
// A fresh instance (plugin.Discover builds one per call) so a refusal recorded
// by an earlier test cannot stand in for this one.
func pluginRefusesDialect(name string, d plugin.Dialect) string {
	loaded, err := plugin.Discover()
	if err != nil {
		return "discovering plugins: " + err.Error()
	}
	var p plugin.Plugin
	for _, lp := range loaded {
		if lp.Plugin.Info().Name == name {
			p = lp.Plugin
		}
	}
	if p == nil {
		return "no plugin of that name is registered"
	}

	db := &countingDB{}
	// No Config: a refusal that depended on one would not be a refusal.
	if err := p.Init(context.Background(), &plugin.Environment{Dialect: d, DB: db}); err != nil {
		return fmt.Sprintf("Init on %s returned an error (%v); the worker must still boot", d, err)
	}
	if db.statements != 0 {
		return fmt.Sprintf("Init on %s issued %d statement(s)", d, db.statements)
	}

	hf, ok := p.(plugin.HasHostFunctions)
	if !ok {
		// No host functions: nothing to refuse, and Init already did nothing.
		return ""
	}
	var fc funcCollector
	if err := hf.RegisterHostFunctions(&fc); err != nil {
		return "RegisterHostFunctions: " + err.Error()
	}
	if len(fc.fns) == 0 {
		return "the plugin registers no host functions, so there is nothing to show refusing"
	}
	ctx := plugin.WithCallContext(context.Background(), &plugin.CallContext{TenantID: "00000000-0000-0000-0000-000000000001", WorkflowID: "w"})
	for i, fn := range fc.fns {
		_, err := fn(ctx, `{"collection":"c","id":"x","external_id":"x","items":[{"external_id":"x"}]}`)
		if err == nil || !strings.Contains(err.Error(), string(d)) {
			return fmt.Sprintf("%s on %s returned %v, want an error naming %q", fc.names[i], d, err, d)
		}
	}
	if db.statements != 0 {
		return fmt.Sprintf("a host function on %s issued %d statement(s)", d, db.statements)
	}
	return ""
}
