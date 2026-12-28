// Command cleatctl is a CLI tool for managing Cleat workflow versions,
// deployments, and operational tasks. It communicates with PostgreSQL
// directly (or via the cleat-worker HTTP API for certain operations).
//
// Usage:
//
//	cleatctl [--db <postgres-dsn>] <command> [<args>]
//
// For database-backed commands, --db must name a PostgreSQL role that row-level security does not apply to
// (a superuser, or one with BYPASSRLS). It is deliberately not the role
// cleat-worker takes: the worker refuses to start on a connection that
// bypasses RLS, and cleatctl needs one. See cleat#1184.
//
// Commands:
//
//	versions list [<name>]          — list workflow versions
//	versions deprecate <name> <v>   — mark a version deprecated
//	versions restore <name> <v>     — mark a version active
//	versions purge <name> <v>       — permanently delete a version
//	versions active [<name>]        — show active instance counts by version
//	versions gc [--dry-run] [--min-versions=N] [--max-age=DURATION]
//	                                — run garbage collection on deprecated versions
//	deploy workflow <name> <wasm>    — deploy a new workflow WASM binary
//	deploy plugin <name> <wasm>      — deploy a plugin WASM binary
//	provision-tenant [flags]        — provision a tenant and save its provisional key over HTTP
//	confirm-tenant [flags]          — confirm a saved provisional key over HTTP
//	resume-drained <tenant-id> --incarnation <n> — back out a drained suspend over HTTP (cleat#3552)
//	drop-tenant <tenant-id>          — permanently delete a tenant and all its data
//	suspend-tenant <tenant-id>       — stop new work for a tenant, reversibly
//	resume-tenant <tenant-id>        — undo suspend-tenant
//	set-tenant-trial <tenant-id> --days N — schedule a tenant for trial-expiry suspension
//	allow-public-exposure <tenant-id> — opt a tenant into deploying 'public' workflows (cleat#1986)
//	revoke-public-exposure <tenant-id> — undo allow-public-exposure
//	revoke-api-key [flags]           — revoke a cleat API key (credential rotation)
//	operator-key create|list|revoke  — mint or revoke an operator credential for /api/admin/*
//	oauth-allow <list|add|remove>    — manage a tenant's OAuth identity allowlist
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"io"
	"log"
	"os"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/plugin"
)

// osExit is replaced in tests to intercept os.Exit calls.
var osExit = os.Exit

// defaultTenantID is the tenant every cleatctl subcommand that does not take a
// tenant argument operates on.
//
// Named rather than repeated because it is now read twice and the two readings
// must agree: the store is opened for this tenant, and check-db locates this
// tenant's per-tenant database (cleat#1956). A second spelling of the literal
// is a second thing to get wrong.
//
// It is also the limit of what those subcommands can see on MySQL, where a
// tenant's tables are in a database of their own -- stated here because the
// hardcoding is easy to read as "tenant-agnostic" when it means the opposite.
const defaultTenantID = "00000000-0000-0000-0000-000000000000"

func main() {
	dsn := flag.String("db", "",
		"database DSN for a role that is a superuser or has BYPASSRLS "+
			"-- NOT the cleat_app role cleat-worker requires (default: $CLEAT_DB_URL). "+
			"PostgreSQL, MySQL and SQL Server are recognised from the DSN's shape")
	driver := flag.String("driver", "",
		"postgres, mysql or mssql. Inferred from --db when unset")
	flag.Parse()
	args := flag.Args()
	if len(args) > 0 {
		cmd := args[0]
		switch cmd {
		case "audit":
			if len(args) > 1 && args[1] == "expect" {
				if code := runAuditExpect(args[2:], os.Stdout, os.Stderr); code != 0 {
					osExit(code)
				}
				return
			}
		case "provision-tenant":
			if code := runProvisionTenant(plugin.WithNewTrace(context.Background()), args[1:], os.Stdout, os.Stderr); code != 0 {
				osExit(code)
			}
			return
		case "confirm-tenant":
			if code := runConfirmTenant(plugin.WithNewTrace(context.Background()), args[1:], os.Stdout, os.Stderr); code != 0 {
				osExit(code)
			}
			return
		case "resume-drained":
			if code := runResumeDrained(plugin.WithNewTrace(context.Background()), args[1:], os.Stdout, os.Stderr); code != 0 {
				osExit(code)
			}
			return
		}
	}

	if *dsn == "" {
		*dsn = os.Getenv("CLEAT_DB_URL")
	}
	if *dsn == "" {
		fmt.Fprintln(os.Stderr, "error: the --db flag or CLEAT_DB_URL environment variable must be set to a database connection string")
		flag.Usage()
		osExit(1)
	}

	if len(args) < 1 {
		printUsage()
		osExit(1)
	}

	// The dialect is settled BEFORE the connection is opened, because the
	// driver name is part of opening it -- and before the subcommand runs,
	// because some subcommands are not ported and must refuse rather than
	// fail partway through (see requirePortedFor).
	d := detectDialect(*dsn)
	if *driver != "" {
		var derr error
		if d, derr = dialectByName(*driver); derr != nil {
			log.Fatalf("--driver: %v", derr)
		}
	}

	// Refused BEFORE the driver sees it (cleat#2962). Left to the driver, a
	// mysql:// DSN surfaces as whichever of two unrelated symptoms the shape
	// happens to produce, and neither names the scheme -- see rejectMySQLScheme.
	if err := rejectMySQLScheme(*dsn); err != nil {
		log.Fatalf("%v", err)
	}

	// cleat#3600: the deploy path reads the plugin-name registry through this connection and
	// needs the engine's name for the dialect, which is the same string.
	currentDialect = engine.Dialect(d.name)

	db, err := sql.Open(d.driver, *dsn)
	if err != nil {
		log.Fatalf("failed to connect to %s database: %v — check the --db flag or CLEAT_DB_URL environment variable", d.name, err)
	}
	defer db.Close()

	if err := db.Ping(); err != nil {
		log.Fatalf("failed to ping database: %v — check that the database is running and the connection string is correct", err)
	}

	ctx := context.Background()

	// cleat#3597: `library` is for the library PUBLISHER's login, which can write the library
	// schema and nothing else. It has no use for the store, and the tenant-scoped warning below
	// describes the operator's questions, which the publisher asks none of, so it is handed the
	// bare connection here, before both.
	cmd := args[0]
	switch cmd {
	case "library":
		requirePortedFor("library", d)
		runLibrary(ctx, db, engine.Dialect(d.name), args[1:])
		return
	}

	// Say once, up front, that this connection cannot answer the questions
	// cleatctl asks. Before the store is opened, so it is the first thing on
	// stderr rather than something to find after a wrong answer. cleat#1184.
	warnIfTenantScoped(ctx, db, d.name)

	factory, err := d.openStoreFactory(db, *dsn, "public")
	if err != nil {
		log.Fatalf("%v", err)
	}
	store, closer, err := factory.OpenStore(ctx, defaultTenantID)
	if err != nil {
		log.Fatalf("failed to open database store: %v — check that the database is accessible and the public schema exists", err)
	}
	defer closer.Close()

	// cleat#3766: replay and debug read a run through the store of the tenant that
	// owns it, which they learn from the run itself.
	tenantStoreOpener = func(ctx context.Context, tenantID string) (engine.WorkflowStore, io.Closer, error) {
		return factory.OpenStore(ctx, tenantID)
	}

	// Before the subcommand runs: some are not written for this dialect, and
	// the refusal has to precede the first statement rather than follow a
	// partial one.
	requirePortedFor(cmd, d)

	switch cmd {
	case "versions":
		runVersions(ctx, store, args[1:])
	case "deploy":
		runDeploy(ctx, store, db, args[1:])
	case "cost":
		runCost(args[1:])
	case "replay":
		runReplay(ctx, store, db, d, args[1:])
	case "debug":
		runDebug(ctx, store, db, d, args[1:])
	case "check-db":
		runCheckDB(ctx, db, d, *dsn, args[1:])
	case "drop-tenant":
		runDropTenant(ctx, db, d, args[1:])
	case "suspend-tenant":
		runSuspendTenant(ctx, db, d, args[1:], true)
	case "resume-tenant":
		runSuspendTenant(ctx, db, d, args[1:], false)
	case "set-tenant-trial":
		runSetTenantTrial(ctx, db, d, args[1:])
	case "allow-public-exposure":
		runPublicExposureGrant(ctx, db, d, args[1:], true)
	case "revoke-public-exposure":
		runPublicExposureGrant(ctx, db, d, args[1:], false)
	case "revoke-api-key":
		runRevokeAPIKey(ctx, db, args[1:])
	case "operator-key":
		runOperatorKey(ctx, db, d, args[1:])
	case "set-policy-bounds":
		runSetPolicyBounds(ctx, db, d, args[1:])
	case "set-tenant-setting":
		runSetTenantSetting(ctx, db, args[1:])
	case "quota":
		runQuota(ctx, db, d, args[1:])
	case "egress-allow":
		runEgressAllow(ctx, db, d, args[1:])
	case "service-grant":
		runServiceGrant(ctx, db, d, args[1:])
	case "oauth-allow":
		runOAuthAllow(ctx, db, d, args[1:])
	case "set-secret":
		runSetSecret(ctx, db, d, args[1:])
	case "retire-secret":
		runRetireSecret(ctx, db, d, args[1:])
	case "queue":
		runQueue(ctx, db, d, *dsn, args[1:])
	case "reseal-payloads":
		runResealPayloads(ctx, db, args[1:])
	case "change-feed":
		runChangeFeed(ctx, db, d, args[1:])
	case "audit":
		runAudit(ctx, db, d, args[1:])
	case "reseal-secrets":
		runResealSecrets(ctx, db, d, args[1:])
	case "set-deployment-secret":
		runSetDeploymentSecret(ctx, db, d, args[1:])
	case "retire-deployment-secret":
		runRetireDeploymentSecret(ctx, db, d, args[1:])
	case "reseal-deployment-secrets":
		runResealDeploymentSecrets(ctx, db, d, args[1:])
	case "slack":
		runSlack(ctx, db, d, args[1:])
	case "backup":
		runBackup(ctx, db, d, args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", cmd)
		printUsage()
		osExit(1)
	}
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `Usage: cleatctl [--db <postgres-dsn>] <command> [<args>]

Commands:
  versions list [<name>]          list workflow versions
  versions deprecate <name> <v>   mark a version deprecated
  versions restore <name> <v>     mark a version active
  versions purge <name> <v>       permanently delete a version
  versions active [<name>]        show active instance counts by version
  versions gc [--dry-run]         run garbage collection on deprecated versions
      [--min-versions=N] [--max-age=DURATION]
  deploy workflow <name> <wasm>   deploy a new workflow WASM binary
  provision-tenant [flags]      provision a tenant and save its provisional key over HTTP
  confirm-tenant [flags]        confirm a saved provisional key over HTTP
  resume-drained <tenant-id> --incarnation <n>  back out a drained suspend over HTTP
  library publish <library> <bundle-version> <member.wasm>...  publish a workflow library bundle (cleat#3597)
  library list [<library>]        list published library bundles
  deploy plugin <name> <wasm>     deploy a plugin WASM binary
  cost [flags]                    estimate monthly operational costs
  replay <id> --entry-point <n>   replay a workflow's event history for diagnostics
  check-db [--verbose]            verify database connectivity and schema health
  debug <id> [--entry-point <n>] [--watch]  step-through workflow event replay
  drop-tenant <tenant-id> [--dry-run] [--yes]  permanently delete a tenant and all its data
  suspend-tenant <tenant-id> [--yes]           stop new work for a tenant, reversibly
  resume-tenant <tenant-id>                    undo suspend-tenant
  set-tenant-trial <tenant-id> --days N        schedule a tenant for trial-expiry suspension
  allow-public-exposure <tenant-id> [--yes]    opt a tenant into deploying 'public' workflows (cleat#1986)
  revoke-public-exposure <tenant-id>           undo allow-public-exposure
  revoke-api-key [--key-id|--key-hash|--key-stdin|--list]  revoke an API key
  operator-key create --description <text> [--expires-in <dur>]  mint an operator key
  operator-key list                                list operator credentials, live and revoked
  operator-key revoke --key-id <uuid>              revoke one
  quota get  --tenant <uuid> [--resource <name>]  show a tenant's quota
  quota set  --tenant <uuid> [--resource <name>] [--limit-count N]
             [--window-seconds N] [--enforce=true|false]  create or update it
  quota list [--tenant <uuid>]  list quota rows, one tenant's or all
  egress-allow list <tenant>      show which hosts a tenant's workflows may fetch
  egress-allow add <tenant> <host>...     permit hosts (.example.com = subdomains)
  egress-allow remove <tenant> <host>...  revoke hosts
  service-grant list <tenant>     show which services declared grants: required a tenant may call
  service-grant add <tenant> <service>...  grant them (the worker must declare the name)
  service-grant remove <tenant> <service>...  revoke them
  oauth-allow list <tenant>       show which identities may sign in through a provider
  oauth-allow add <tenant> --provider <p> [--type email|subject] <identity>
                                  admit one, warning that the key it mints carries
                                  FULL TENANT ACCESS (PostgreSQL only)
  oauth-allow remove <tenant> --provider <p> [--type email|subject] <identity>
                                  revoke it AND the live keys that row minted
  queue list <tenant>             show a tenant's declared concurrency queues
  queue create <tenant> <name> --concurrency N  register one, admitting N at a time
  queue disable <tenant> <name>   retire it (its key reverts to a mutex, N=1)
  queue enable <tenant> <name>    put a retired queue back
  set-policy-bounds [--show] [bound flags]  write the operator bounds (see --help)
  change-feed set-retention <duration> [--schema=NAME]  set the change feed's retention (168h or 7d; PostgreSQL, MySQL and SQL Server)
  change-feed reset-epoch [--yes] [--schema=NAME]       new epoch, empties the feed, keeps the switch; every consumer resyncs
  reseal-payloads --encryption-key-file <path> [--dry-run]
                                  bind pre-cleat#1776 payload ciphertexts to their tenant
  audit expect [--file schema=path ...] [--accept-unchained-loss]
                                  print an audit expectation from kept exports offline
  audit verify (--tenant <id> | --all-tenants) [--json] [--stream access|domain] [--retention-days N] [--domain-retention-days N]
                                  recompute the audit-log hash chains (both by default); exit 1 on a break, 2 if unmeasured
  reseal-secrets [--dry-run]      re-encrypt tenant secrets under the current master key
  set-deployment-secret --name <name> [--from-file <path>]
                                  write one deployment-wide credential, encrypted
  retire-deployment-secret --name <name> [--dry-run]  stop a deployment secret resolving
  reseal-deployment-secrets [--dry-run]  re-encrypt deployment secrets under the current master key
  slack map-workspace --team <team_id> --tenant <uuid> [--reassign]
                                  map a Slack workspace to a tenant (operator-only)
  slack list-workspaces          list every Slack workspace -> tenant mapping
  slack unmap-workspace --team <team_id>  remove a mapping
  backup config-create --name <name> --cron "<expr>" [--retention-days N] [--disabled]
                                  create a scheduled backup config (operator-only, cleat#2247)
  backup config-list             list every backup config
  backup config-update (--id <uuid>|--name <n>) [--cron <e>] [--retention-days N] (--enabled|--disabled)
  backup config-delete (--id <uuid>|--name <n>)  delete a config (history rows are kept)
  backup run (--id <uuid>|--name <n>)  request an immediate backup (picked up within 60s)
  backup history [--id <uuid>|--name <n>] [--limit N]  list backup attempts, newest first

Environment:
  CLEAT_DB_URL   PostgreSQL DSN (alternative to --db)

Which database role:
  cleatctl asks cluster-wide questions, so --db must name a role that
  row-level security does not apply to: a superuser, or one with BYPASSRLS.
  On a connection RLS applies to, commands answer with a single tenant's
  rows and do not say so, and the raw-statement commands fail with
  "cleat.tenant_id is not set".

  This is NOT the role cleat-worker takes. cleat-worker refuses to start on
  a connection that bypasses RLS; cleatctl needs one. Two credentials, on
  purpose -- run cleatctl with the owner DSN you also pass to the worker's
  --migrate-db.

`)
}
