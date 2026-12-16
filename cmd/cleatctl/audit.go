package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/plugins/auditlog"
	"github.com/google/uuid"
)

// ---------------------------------------------------------------------------
// audit verify (cleat#2047)
// ---------------------------------------------------------------------------
//
// Recomputes a tenant's audit-log hash chain and reports the first place it fails to
// verify. It reads and never writes.
//
// WHAT A CLEAN RESULT MEANS is stated in docs/reference/audit-log.md and is narrower
// than "the log is intact": rows were not edited or removed by anyone who did not also
// rewrite the chain head and the recorded floor, and nothing outside the database
// anchors that. It does not say every request was recorded.
//
// Exit status is three-valued, and the two non-zero values must not be the same:
//
//	0  every chain verified
//	1  a chain did not verify -- a FINDING; the output names the first break
//	2  the check could not establish what it was measuring (bad usage, the audit
//	   tables are absent, a query failed) -- a failure of the check, NOT a finding
//	   about the log
//
// A run that could not read a tenant exits 2 even if other tenants verified, because
// its answer is incomplete; the tenants it did read are still printed.
//
// The audit tables are control-plane on every dialect (the plugin's migrations run
// against the base database, as tenant_api_keys does), so this uses the --db
// connection directly rather than a per-tenant database on MySQL.
//
// DBA-only, like drop-tenant and revoke-api-key: --all-tenants crosses tenants, and
// cleat's HTTP auth has no notion of a platform operator to gate that on. A tenant
// verifies its own chain over HTTP (GET /audit/verify).

const auditUsage = `Usage: cleatctl audit verify (--tenant <uuid> | --all-tenants) [--json] [--stream access|domain] [--retention-days N] [--domain-retention-days N]
       cleatctl audit export (--tenant <uuid> | --all-tenants) [--stream access|domain] [--from <rfc3339>] [--to <rfc3339>] [--out <file>]
       cleatctl audit expect [--file schema=path ...] [--accept-unchained-loss]

Recomputes a tenant's audit-log hash chains and reports the first place one does not
verify. Reads only.

A tenant has TWO chains, access and domain. With no --stream, both are verified and each
chain is reported and counted on its own, so N tenants give 2N chains in the denominator;
--stream picks one. Each chain is checked against its OWN retention, and the flag for a
chain is --retention-days for access and --domain-retention-days for domain.

audit export writes every row exactly as it was stored and hashed. It is NOT redacted,
because a redacted export cannot be verified against the chain. A row a workflow
recorded (record_event) carries whatever event_type and details that workflow supplied,
in path and metadata (details are sealed under --encrypt-sensitive-payloads; no shipped
tool decrypts a sealed row's export offline, and GET /audit/events is the reader that
opens it); a row recorded for an HTTP request carries no payload or body.
Treat the output file as sensitive, like a secret.

Flags:
  --tenant <uuid>   Verify one tenant's chains.
  --all-tenants     Verify every tenant that has a chain, including one whose head
                    row is missing.
  --json            Print the reports as a JSON array.
  --stream access|domain
                    Verify one chain. With none, both are verified.
  --retention-days N
                    The audit-log plugin's retention_days for the ACCESS chain. With it, a
                    floor that covers rows too young to have expired is reported
                    (floor_unexpired). Without it that is not checked, and a floor moved
                    forward by hand passes.
  --domain-retention-days N
                    The same for the DOMAIN chain (the plugin's domain_retention_days).
                    Separate, because the two chains expire on different schedules and one
                    flag cannot describe both.

Exit status:
  0  every chain verified
  1  a chain did not verify (a finding; the first break is named)
  2  the check could not be completed (usage, missing tables, a failed query).
     This is a failure of the check, not a finding about the log.

A clean result means the rows were not edited or removed by anyone who did not also
rewrite the chain head; it does not mean every request was recorded. See
docs/reference/audit-log.md.
`

// The two audit streams a tenant can have, spelled here because the plugin's constants are
// unexported and plugins/auditlog is another slice's. The values are what its `stream`
// column holds.
const (
	auditStreamAccess = "access"
	auditStreamDomain = "domain"
)

// auditStreamChoice turns the --stream flag into the list of chains to act on: empty means
// both, in the fixed order access then domain; a named stream means itself; anything else is
// a usage error. `verify` and `export` share it, so one bad value is refused the same way by
// both.
func auditStreamChoice(v string) ([]string, error) {
	switch v {
	case "":
		return []string{auditStreamAccess, auditStreamDomain}, nil
	case auditStreamAccess, auditStreamDomain:
		return []string{v}, nil
	default:
		return nil, fmt.Errorf("--stream %q is not a chain: use access or domain, or leave it off for both", v)
	}
}

// auditVerifyChain is auditlog.VerifyChainStream, held in a variable so a test can make one
// tenant's chain unreadable: the run's status when only SOME chains could be read is a rule
// of this command, and nothing else can produce that state on demand.
var auditVerifyChain = auditlog.VerifyChainStream

func runAudit(ctx context.Context, db *sql.DB, d dialect, args []string) {
	switch {
	case len(args) >= 1 && args[0] == "verify":
		runAuditVerify(ctx, db, d, args[1:])
	case len(args) >= 1 && args[0] == "export":
		runAuditExport(ctx, db, d, args[1:])
	default:
		fmt.Fprint(os.Stderr, auditUsage)
		osExit(2)
	}
}

func runAuditVerify(ctx context.Context, db *sql.DB, d dialect, args []string) {
	fs := flag.NewFlagSet("audit verify", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { fmt.Fprint(os.Stderr, auditUsage) }
	tenantFlag := fs.String("tenant", "", "verify one tenant's chain")
	all := fs.Bool("all-tenants", false, "verify every tenant that has a chain")
	asJSON := fs.Bool("json", false, "print the reports as JSON")
	streamFlag := fs.String("stream", "", "verify one chain: access or domain; with none, both")
	retentionDays := fs.Int("retention-days", 0, "the audit-log plugin's retention_days for the access chain")
	domainRetentionDays := fs.Int("domain-retention-days", 0, "the audit-log plugin's domain_retention_days for the domain chain")
	if err := fs.Parse(args); err != nil {
		osExit(2)
		return
	}
	if (*tenantFlag == "") == !*all {
		fmt.Fprint(os.Stderr, "error: exactly one of --tenant and --all-tenants is required\n\n"+auditUsage)
		osExit(2)
		return
	}
	streams, err := auditStreamChoice(*streamFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n\n%s", err, auditUsage)
		osExit(2)
		return
	}
	// Each chain is verified against its own retention: one flag cannot describe both, because
	// the plugin configures them separately. 0 means "not checked", exactly as --retention-days
	// has always meant; cleatctl cannot read the plugin's config, so defaulting one to the other
	// would claim a value the operator never gave.
	retentionFor := func(stream string) int {
		if stream == auditStreamDomain {
			return *domainRetentionDays
		}
		return *retentionDays
	}
	// A retention flag describes one stream; with --stream picking only the other one it has no
	// effect at all. Say so, so an operator who passed both does not read the flag as having
	// been applied to a chain that was not checked against it.
	if len(streams) == 1 && streams[0] == auditStreamAccess && *domainRetentionDays > 0 {
		fmt.Fprint(os.Stderr, "NOTE: --domain-retention-days was given but --stream access checks only the access chain, so it had no effect\n")
	}
	if len(streams) == 1 && streams[0] == auditStreamDomain && *retentionDays > 0 {
		fmt.Fprint(os.Stderr, "NOTE: --retention-days was given but --stream domain checks only the domain chain, so it had no effect\n")
	}

	pdb := &engine.SQLDBAdapter{DB: db, Dialect: d.query}
	var tenants []uuid.UUID
	if *all {
		var err error
		tenants, err = auditlog.ChainedTenants(ctx, pdb, d.query)
		if err != nil {
			fmt.Fprintf(os.Stderr, "UNMEASURED: %v\n"+
				"  This is a failure of the check, not a finding about the log. Is the audit-log plugin\n"+
				"  enabled, and its migrations applied to this database?\n", err)
			osExit(2)
			return
		}
	} else {
		id, err := uuid.Parse(*tenantFlag)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: --tenant %q is not a UUID\n", *tenantFlag)
			osExit(2)
			return
		}
		tenants = []uuid.UUID{id}
	}

	var (
		reports                []auditlog.ChainReport
		unchecked              []string
		ok, broken, unmeasured int
	)
	// Counters count CHAINS, not tenants: with no --stream each tenant contributes two, and the
	// denominator says so, so "all clean" cannot be read off a run that looked at half of them.
	for _, t := range tenants {
		for _, stream := range streams {
			rep, err := auditVerifyChain(ctx, pdb, d.query, t, stream, auditlog.VerifyOptions{RetentionDays: retentionFor(stream)})
			if err != nil {
				// An error on one chain does not abandon the other: the tenant's other chain is
				// still a fact the operator can use, and the run is already 2.
				unmeasured++
				fmt.Fprintf(os.Stderr, "UNMEASURED tenant %s stream %s: %v\n", t, stream, err)
				continue
			}
			reports = append(reports, rep)
			if rep.FloorSeq > 0 && !rep.FloorAgeChecked {
				unchecked = append(unchecked, fmt.Sprintf("%s (stream %s, floor at seq %d)", t, stream, rep.FloorSeq))
			}
			if rep.OK() {
				ok++
			} else {
				broken++
			}
		}
	}

	if *asJSON {
		if reports == nil {
			reports = []auditlog.ChainReport{}
		}
		out, _ := json.MarshalIndent(reports, "", "  ")
		fmt.Println(string(out))
	} else {
		for _, rep := range reports {
			printChainReport(rep)
		}
	}
	// One line, not one per tenant. Said out loud so that a check that was not made does not
	// read as one that passed; --json carries the same fact as floor_age_checked.
	if len(unchecked) > 0 {
		shown := unchecked
		if len(shown) > 5 {
			shown = append(append([]string{}, unchecked[:5]...), fmt.Sprintf("and %d more", len(unchecked)-5))
		}
		fmt.Fprintf(os.Stderr, "NOTE: %d chain(s) have a retention floor and the flag for that stream was not given "+
			"(--retention-days for access, --domain-retention-days for domain), so the age of the floor was not checked: %s\n",
			len(unchecked), strings.Join(shown, ", "))
	}
	// The denominator is stated beside the verdict, so "all clean" cannot be read off a
	// run that looked at nothing. It counts chains: N tenants over both streams is 2N.
	fmt.Fprintf(os.Stderr, "verified %d of %d tenant chain(s): %d ok, %d broken, %d unmeasured\n",
		ok+broken, len(tenants)*len(streams), ok, broken, unmeasured)

	switch {
	case unmeasured > 0:
		fmt.Fprint(os.Stderr, "UNMEASURED: the run could not read every chain. That is a failure of the check, not a finding about the log.\n")
		osExit(2)
	case broken > 0:
		osExit(1)
	}
}

func printChainReport(rep auditlog.ChainReport) {
	tail := ""
	if rep.Unchained > 0 {
		tail = fmt.Sprintf(" (%d row(s) predate the chain and are not covered by it)", rep.Unchained)
	}
	if rep.OK() {
		// HeadSeq is zero in two states: no head row at all (HeadHash empty), which is every
		// tenant's domain chain until a later slice writes a domain row; and a head row created
		// before any chained row, whose hash is the genesis value. Both have nothing to verify,
		// and "seq 1..0" is not a range worth printing.
		if rep.HeadSeq == 0 {
			what := "no chain"
			if rep.HeadHash != "" {
				what = "no chained rows"
			}
			fmt.Printf("OK      tenant %s stream %s  %s%s\n", rep.TenantID, rep.Stream, what, tail)
			return
		}
		fmt.Printf("OK      tenant %s stream %s  %d row(s) verified, seq %d..%d%s\n",
			rep.TenantID, rep.Stream, rep.Checked, rep.FloorSeq+1, rep.HeadSeq, tail)
		return
	}
	fmt.Printf("BROKEN  tenant %s stream %s  %s at seq %d: %s%s\n",
		rep.TenantID, rep.Stream, rep.Break.Kind, rep.Break.Seq, rep.Break.Detail, tail)
}
