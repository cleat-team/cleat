package main

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	sc "github.com/cleat-team/cleat/internal/schedulecoverage"
	"github.com/cleat-team/cleat/migration"
)

// coverageShard is one engine database a registry-aware boot serves from: the name the
// shards file gives it (its controller alias), its runtime pool, and a runner on the
// connection that can read its migration ledger.
type coverageShard struct {
	name   string
	db     *sql.DB
	runner *migration.Runner
}

// coverageEnroller is the part of schedulecoverage.Client the gate uses.
type coverageEnroller interface {
	EnrollUntilCommitted(ctx context.Context, req sc.EnrollRequest, timeout time.Duration,
		logf func(msg string, args ...any)) (sc.EnrollResponse, error)
}

type coverageStartupInput struct {
	// Shards is every shard in shards-file order, shard 0 included; empty when unsharded.
	Shards []coverageShard
	// DB and Dialect are the unsharded engine database (the runtime pool) and its dialect.
	DB      *sql.DB
	Dialect string

	Split       bool
	EngineAlias string // unsharded split only
	PluginAlias string

	EnrollmentID string // one per boot, reused across both kinds and every retry
	WorkerID     string
	Hostname     string
	Client       coverageEnroller
	Timeout      time.Duration

	Info func(msg string, args ...any)
	Warn func(msg string, args ...any)
}

// runCoverageStartup is the registry-aware gate. It runs before the worker registers,
// starts its scheduler or opens any listener, and returns an error for the caller to
// exit on: there is no log-and-continue. In order:
//
//  1. the coverage evidence tables are readable by the runtime role, and on EVERY shard
//     (a secondary whose shard 0 is current included) no core migration is pending;
//  2. a sharded boot enrolls its shard set and waits for every mark;
//  3. a split boot enrolls its plugin target (the engine databases it names are marked
//     first) and waits for every mark;
//  4. the worker reads the mark back from each of its own databases, as its runtime role.
func runCoverageStartup(ctx context.Context, in coverageStartupInput) error {
	sharded := len(in.Shards) > 0
	if sharded {
		// The shards file only requires a name to be non-empty. Two shards under one
		// alias cannot be told apart by the controller or by the read-back.
		seen := map[string]bool{}
		for _, s := range in.Shards {
			if seen[s.name] {
				return fmt.Errorf("shard name %q appears twice in the shards file: a registry-aware worker needs one controller alias per shard", s.name)
			}
			seen[s.name] = true
		}
		for i, s := range in.Shards {
			// Shard 0's schema-ahead warning is the ordinary startup path's (verifySchema
			// has already logged it), so it is not repeated here.
			warn := in.Warn
			if i == 0 {
				warn = nil
			}
			if err := checkCoverageShard(ctx, s, in.Dialect, warn); err != nil {
				return err
			}
		}
	} else if err := sc.ProbeEvidenceReadable(ctx, in.DB, in.Dialect); err != nil {
		return fmt.Errorf("coverage evidence schema: %w", err)
	}

	dbs := map[string]*sql.DB{}
	var aliases []string
	if sharded {
		for _, s := range in.Shards {
			dbs[s.name] = s.db
			aliases = append(aliases, s.name)
		}
	} else if in.Split {
		dbs[in.EngineAlias] = in.DB
		aliases = []string{in.EngineAlias}
	}

	logf := func(msg string, args ...any) {
		if in.Warn != nil {
			in.Warn(msg, args...)
		}
	}
	enroll := func(req sc.EnrollRequest) error {
		req.EnrollmentID, req.WorkerID, req.Hostname = in.EnrollmentID, in.WorkerID, in.Hostname
		req.EngineAliases, req.Sharded = aliases, sharded
		resp, err := in.Client.EnrollUntilCommitted(ctx, req, in.Timeout, logf)
		if err != nil {
			return fmt.Errorf("enrollment (%s): %w", req.Kind, err)
		}
		eventID, err := uuid.Parse(resp.EventID)
		if err != nil {
			return fmt.Errorf("enrollment (%s): the controller returned no valid event id", req.Kind)
		}
		// The controller's registry is never sent to the worker, so this read-back is the
		// only thing tying an alias to the database this worker actually opened.
		lineages := make([]string, 0, len(resp.Marks))
		for _, m := range resp.Marks {
			db, ok := dbs[m.Alias]
			if !ok {
				return fmt.Errorf("enrollment (%s): the controller answered for an alias this worker did not name", req.Kind)
			}
			lineage, perr := uuid.Parse(m.LineageID)
			if perr != nil {
				return fmt.Errorf("enrollment (%s): shard %s: the controller's lineage id is not a UUID", req.Kind, m.Alias)
			}
			present, err := sc.MarkPresent(ctx, db, in.Dialect, lineage, eventID)
			if err != nil {
				return fmt.Errorf("enrollment (%s): shard %s: %w", req.Kind, m.Alias, err)
			}
			if !present {
				return fmt.Errorf("enrollment (%s): shard %s: the controller reported a mark this database does not show", req.Kind, m.Alias)
			}
			lineages = append(lineages, m.LineageID)
		}
		if in.Info != nil {
			in.Info("schedule coverage enrollment committed", "kind", req.Kind, "event_id", resp.EventID, "marks", len(resp.Marks), "lineage_ids", lineages)
		}
		return nil
	}

	if sharded {
		if err := enroll(sc.EnrollRequest{Kind: sc.KindShards}); err != nil {
			return err
		}
	}
	if in.Split {
		if err := enroll(sc.EnrollRequest{Kind: sc.KindPlugin, PluginAlias: in.PluginAlias}); err != nil {
			return err
		}
	}
	return nil
}

// checkCoverageShard refuses one shard that has a core migration pending, cannot be
// verified, or cannot read the coverage evidence tables as the runtime role. Messages
// name the shard and carry SQLSTATE or migration names only.
func checkCoverageShard(ctx context.Context, s coverageShard, dialect string, warn func(string, ...any)) error {
	st, err := s.runner.Verify(ctx)
	if err != nil {
		return fmt.Errorf("shard %s: could not establish whether the schema is current: %w", s.name, err)
	}
	if st.Behind() {
		return fmt.Errorf("shard %s: %d core migration(s) pending: %s; run --migrate-only against this shard before starting a registry-aware worker",
			s.name, len(st.Pending), strings.Join(st.Pending, ", "))
	}
	if len(st.Ahead) > 0 && warn != nil {
		warn("the shard's schema is AHEAD of this worker: it has migrations applied that this binary does not ship (expected during a rolling upgrade)",
			"shard", s.name, "this_binary_latest_migration", st.LatestShipped, "database_latest_migration", st.LatestApplied, "applied_but_not_shipped", st.Ahead)
	}
	if err := sc.ProbeEvidenceReadable(ctx, s.db, dialect); err != nil {
		return fmt.Errorf("shard %s: coverage evidence schema: %w", s.name, err)
	}
	return nil
}

// coverageDialect names the mark routine's dialect for a --driver value. Shards are
// always PostgreSQL, so a sharded worker is PostgreSQL whatever --driver says; without
// this, --driver=mssql with a shards file (which the base does not refuse) would run the
// SQL Server read-back against PostgreSQL shards and refuse with a misleading SQLSTATE.
func coverageDialect(driver string, sharded bool) string {
	if driver == "mssql" && !sharded {
		return sc.DialectSQLServer
	}
	return sc.DialectPostgres
}
