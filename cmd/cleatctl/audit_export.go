package main

import (
	"bufio"
	"context"
	"database/sql"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/plugins/auditlog"
	"github.com/google/uuid"
)

// ---------------------------------------------------------------------------
// audit export (cleat#2047)
// ---------------------------------------------------------------------------
//
// Writes a tenant's audit log as JSON Lines, in the same format GET /audit/export
// serves: one `event` record per row, then a `checkpoint` record. --all-tenants is the
// operator variant, and it exists only here: the owner decided there is no cross-tenant
// HTTP endpoint, so an operator uses the database credential they already hold.
//
// A tenant has TWO chains, access and domain. With no --stream this writes BOTH, one
// export per chain, so a tenant's records end with TWO checkpoint lines, each carrying its
// `stream`. That differs from GET /audit/export, which is still one chain per call: the
// route is the plugin's rule and stays, and the CLI's default is the difference.
//
// Each chain's records end with its own checkpoint line, so a file that covers several
// tenants is several complete exports one after another, and a tenant whose export
// stopped early is the one missing a checkpoint FOR EITHER STREAM.
//
// The offline verifier (plugins/auditlog/testdata/audit_chain_reference.py verify-export)
// reads ONE chain per file and requires exactly one checkpoint, so a file for that workflow
// is written with --stream access or --stream domain, not with the default.
//
// --cursor resumes ONE chain of ONE tenant and therefore needs --stream: the cursor
// carries its stream, but the CLI cannot read it back out of the cursor (parseCursor is the
// plugin's and unexported), so the caller says which chain.
//
// Exit status: 0 the export completed; 2 it could not be completed (bad usage, the
// audit tables are absent, a query failed part-way). A part-way failure is reported on
// stderr with the tenant, the stream and the count written, and the output for that chain
// has no checkpoint line. There is no exit status 1: an export makes no finding.

// auditExportTenant is auditlog.ExportTenant, held in a variable so a test can make one
// chain's export fail on demand: the "a tenant whose export stopped early" rule needs a
// stream that fails after another one succeeded, and nothing else can produce that state.
var auditExportTenant = auditlog.ExportTenant

func runAuditExport(ctx context.Context, db *sql.DB, d dialect, args []string) {
	fs := flag.NewFlagSet("audit export", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { fmt.Fprint(os.Stderr, auditUsage) }
	tenantFlag := fs.String("tenant", "", "export one tenant")
	all := fs.Bool("all-tenants", false, "export every tenant that has audit rows")
	streamFlag := fs.String("stream", "", "export one chain: access or domain; with none, both")
	fromFlag := fs.String("from", "", "earliest timestamp, RFC 3339, inclusive")
	toFlag := fs.String("to", "", "latest timestamp, RFC 3339, inclusive")
	cursor := fs.String("cursor", "", "resume a single chain's export after this cursor; needs --stream")
	out := fs.String("out", "", "write to this file instead of standard output")
	if err := fs.Parse(args); err != nil {
		osExit(2)
		return
	}
	usage := func(msg string) {
		fmt.Fprintf(os.Stderr, "error: %s\n\n%s", msg, auditUsage)
		osExit(2)
	}
	if (*tenantFlag == "") == !*all {
		usage("exactly one of --tenant and --all-tenants is required")
		return
	}
	streams, err := auditStreamChoice(*streamFlag)
	if err != nil {
		usage(err.Error())
		return
	}
	if *cursor != "" && *all {
		usage("--cursor resumes one tenant's export and cannot be used with --all-tenants")
		return
	}
	if *cursor != "" && len(streams) > 1 {
		usage("--cursor resumes one chain and needs --stream access|domain (the cursor carries its stream, and the export cannot read it back)")
		return
	}
	opts := auditlog.ExportOptions{Cursor: *cursor}
	for name, v := range map[string]struct {
		s   string
		dst **time.Time
	}{"from": {*fromFlag, &opts.From}, "to": {*toFlag, &opts.To}} {
		if v.s == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, v.s)
		if err != nil {
			usage(fmt.Sprintf("--%s %q is not an RFC 3339 timestamp", name, v.s))
			return
		}
		*v.dst = &t
	}
	if opts.From != nil && opts.To != nil && opts.To.Before(*opts.From) {
		usage("--to is before --from")
		return
	}

	pdb := &engine.SQLDBAdapter{DB: db, Dialect: d.query}
	var tenants []uuid.UUID
	if *all {
		var err error
		if tenants, err = auditlog.TenantsWithAuditRows(ctx, pdb, d.query); err != nil {
			fmt.Fprintf(os.Stderr, "UNMEASURED: %v\n  This is a failure of the check, not a finding about the log. Is the audit-log plugin\n  enabled, and its migrations applied to this database?\n", err)
			osExit(2)
			return
		}
	} else {
		id, err := uuid.Parse(*tenantFlag)
		if err != nil {
			usage(fmt.Sprintf("--tenant %q is not a UUID", *tenantFlag))
			return
		}
		tenants = []uuid.UUID{id}
	}

	var w io.Writer = os.Stdout
	if *out != "" {
		f, err := os.Create(*out)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			osExit(2)
			return
		}
		defer f.Close()
		w = f
	}
	bw := bufio.NewWriter(w)

	done, failed := 0, 0
	for _, t := range tenants {
		// One export per chain, in the fixed order access then domain. Each chain ends with its
		// own checkpoint, so a chain that failed is the one with no checkpoint for its stream.
		// On the first failure the tenant's remaining chains are SKIPPED, so a TRUNCATED chain is
		// never followed by the tenant's other, complete chain; an earlier chain may still have
		// completed, and its checkpoint does not vouch for the next one. The operator resumes the
		// failed chain explicitly.
		tenantFailed := false
		for _, stream := range streams {
			sopts := opts
			sopts.Stream = stream
			var records int64
			err := auditExportTenant(ctx, pdb, d.query, t, sopts, func(line []byte) error {
				records++
				_, err := bw.Write(line)
				return err
			})
			if err != nil {
				failed++
				tenantFailed = true
				fmt.Fprintf(os.Stderr, "INCOMPLETE tenant %s stream %s: %v\n  %d record(s) were written and there is no checkpoint line for this chain. "+
					"Resume it with --tenant %s --stream %s --cursor <the cursor of the last event written>.\n", t, stream, err, records, t, stream)
				break
			}
		}
		if !tenantFailed {
			done++
		}
	}
	if err := bw.Flush(); err != nil {
		fmt.Fprintf(os.Stderr, "error: writing the export: %v\n", err)
		osExit(2)
		return
	}
	fmt.Fprintf(os.Stderr, "exported %d of %d tenant(s), %d incomplete\n", done, len(tenants), failed)
	if failed > 0 {
		osExit(2)
	}
}
