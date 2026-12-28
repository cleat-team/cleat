package engine

// The gate IMPROVEMENT-PLAN 3.86 asks for: a tenant-scoped table may not be
// read or written by SQL Server SQL that does not say which tenant is asking.
//
// Why a gate and not a fifth audit. Five passes over this surface found five,
// five, twelve, six and two leaking statements -- each pass reading one file
// while scoping something else, and the last two (3.91) found by an early draft
// of this guard rather than by a person. That is not a method, and the sixth
// file would not be one either. This fails at authoring time instead, in every
// job, with no SQL Server required.
//
// Both allowlisted reasons that USED TO name a Go-level gate were checked
// against the code rather than assumed: claimWorkflowsAcrossTenantsOnce and
// GetDueSchedulesAcrossTenants both called requireCleatAdminMembership. #1926
// retired that mechanism in favor of unconditional per-tenant rotation, so no
// entry in this allowlist names a Go-level gate today -- see
// adminToolAcrossTenants below for what replaced it. An allowlist whose
// reasons are not true is worse than no allowlist, because it reads like
// it was checked.
//
// WHY IT IS NOT A SUBSTRING CHECK, which is the lesson that produced it.
// scripts/mssql-tenant-predicate-audit.py -- this guard's ancestor, deleted in
// the same change that added this file -- asked whether `tenant_id` appeared
// anywhere in the statement. DeliverSignal's MERGE satisfied that test while
// leaking: it named tenant_id in its INSERT column
// list, which scopes the row the call CREATES and says nothing about the row it
// MATCHES, and a MERGE is an UPDATE when matched. So a caller holding another
// tenant's workflow id overwrote that workflow's pending signal payload and the
// script counted the statement as already predicated. The check below asks
// WHERE the column appears: in a WHERE, an ON or a HAVING, or -- for an INSERT,
// which has no rows to leak -- in the column list it writes.
//
// THE ALLOWLIST SAYS WHY, AND THE REASONS ARE NOT INTERCHANGEABLE. Three
// distinct claims are in play and collapsing them is how this surface got into
// the state it was in:
//
//   - scopedByCaller: the id came from a row the engine had already read under
//     a predicate, and cmd/cleat-worker/setup.go:storeFor re-scopes the store
//     to each instance's own tenant before these run. Safe BY CONSTRUCTION.
//     This is NOT the same as "a UUID cannot be guessed", which is a claim
//     about what an attacker knows and was false for every statement whose id
//     arrives from an HTTP request -- those are fixed, not allowlisted.
//   - mustNotScope: adding the predicate would BREAK the statement. One entry,
//     and it needs to keep being one.
//   - deliberately cross-tenant (adminToolAcrossTenants, testDiagnosticAcrossTenants):
//     the statement's whole purpose is to see every tenant. #1926 retired the
//     Go-level cleat_admin gate this used to rest on; today it is justified by
//     the CONNECTION instead -- a BYPASSRLS DSN for cleatctl, or the sa
//     connection for test-only diagnostics.
//
// WHAT THIS DOES NOT CHECK, said out loud so nobody reads a pass as more than
// it is. An INSERT is exempted once it writes tenant_id, but an INSERT can
// still READ another tenant's row in a subquery -- StartChildWorkflow's
// `ISNULL((SELECT task_queue FROM workflow_instances WHERE id = @p4), ...)`
// does exactly that, and this guard is blind to it. It also cannot see SQL
// built by concatenation, and it reasons about text rather than about what the
// server does with it.
//
// THE GUARD DOES NOT RECURSE INTO SUBQUERIES, AND THAT IS A DOCUMENTED LIMIT,
// NOT AN OVERSIGHT (cleat#3289). filterWindows' own window runs from one
// WHERE/ON/HAVING to the next ORDER BY/GROUP BY/OPTION/WHEN with no notion of
// a subquery boundary in between, so a tenant_id comparison anywhere in that
// shared window -- the outer clause's own, or a nested subquery's -- reads as
// scoping everything inside it, including a tenant-scoped table the subquery
// touches and the outer clause does not. StartChildWorkflowAtomic's own
// `WHERE NOT EXISTS (SELECT 1 FROM event_history WHERE ... AND tenant_id =
// @p9)` and GetCompactionCandidates's two correlated subqueries against
// event_history are both missed this way on MSSQL.
//
// cleat#3289 built and measured a fix -- splitting each statement into its
// outer shell plus every nested subquery, checking each piece's own window
// independently -- and reverted it rather than ship it. Run for real against
// this package (the scan is shared between dialects via tenantStatementsFor),
// it surfaced 18 new failures on the MySQL guard alone, and spot-checking two
// showed why: a subquery that CORRELATES to an already-scoped outer alias
// (`ck.tenant_id = w.tenant_id` in CountRunnableWorkflows) or JOINS on a key
// that ties its rows back to one (GetCompactionCandidates' MySQL derived-table
// JOIN, which has no tenant_id at all) is exactly as safe as a direct
// parameter comparison, but only because the alias it reaches back to is
// itself already scoped -- and nothing about the text of the subquery alone
// can tell that apart from a genuine leak like StartChildWorkflow's
// ISNULL(...) above, which reaches back to nothing. Telling the two apart
// needs to track which aliases are transitively tenant-scoped through however
// many joins and parens separate them from the subquery in question -- real
// SQL semantics, not a text pattern, and this guard is text-based by design
// (the line above this one is why). Owner-approved on cleat#3289: leave the
// limit as a known, written-down gap rather than build the hand-maintained
// per-subquery allowlist that closing it properly would need.
//
// A stale entry fails the test too. An allowlisted function that no longer has
// an unscoped statement means somebody fixed it, and the entry must go rather
// than sit there granting permission nobody is using.

import (
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/parser"
	goscanner "go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const (
	scopedByCaller = "scoped by construction: the id comes from a row already read under a " +
		"predicate, and the store is re-scoped per instance by cmd/cleat-worker/setup.go:storeFor"
	mustNotScope = "MUST NOT be scoped: see the comment at the site"
	// Not a grant. An entry carrying this is a statement known to leak, kept
	// here only so the ratchet holds while it is fixed, and it must name where
	// it is tracked.
	openFinding = "OPEN FINDING, not a grant: IMPROVEMENT-PLAN 3.92"
	// cleatctl, and not by a cleat_admin membership check in Go -- that
	// mechanism was the WORKER's gate, never something cleatctl ran, and #1926
	// retired it entirely. Getting that distinction wrong would attach a
	// true-sounding reason to a mechanism that does not exist on this path.
	//
	// cleatctl's gate is the CONNECTION. cmd/cleatctl/main.go requires a DSN
	// naming a role that row-level security does not apply to -- a superuser or
	// one with BYPASSRLS -- and warnIfTenantScoped says so on stderr when the
	// connection cannot answer the questions cleatctl asks (cleat#1184). The
	// worker refuses to start on exactly such a role; the two tools take
	// opposite connections on purpose.
	//
	// So the id is an OPERATOR-SUPPLIED argument, not one read from a row, and
	// a tenant predicate would defeat the command: `cleatctl replay <id>` after
	// an incident is asked by someone who does not know which tenant the run
	// belongs to, and is the post-incident tool for finding out (cleat#1316).
	adminToolAcrossTenants = "deliberately cross-tenant: an operator-supplied id in cleatctl, " +
		"whose DSN must name a BYPASSRLS role (cleat#1184)"

	// engine/testutil, not production code, and reached only at test-failure
	// time (cleat#982's angle 4). statsDB there is the sa connection
	// MSSQLStatsDB returns -- see its doc comment: RLS does not apply to it,
	// so there is no per-tenant view to restrict to. Deliberately server-wide
	// because the report's whole purpose is to show which SESSION holds a
	// lock on workflow_instances, whatever tenant that session belongs to; a
	// tenant_id predicate here would hide the one case (another test's or
	// another session's lock) the section exists to catch.
	testDiagnosticAcrossTenants = "test-only diagnostic report on the sa connection MSSQLStatsDB " +
		"returns, run at failure time to show every lock on the table regardless of tenant " +
		"(cleat#982 angle 4)"
)

// tenantPredicateAllowlist is keyed by stmtKey -- "<file base>:<enclosing Go
// function>#<digest of the normalised SQL>" -- so a reason is attached to the
// statement it is true of, and a statement ADDED to a function inherits
// nothing. See stmtExemption for what that changed.
var tenantPredicateAllowlist = map[string]stmtExemption{
	// cmd/cleatctl, not engine. This guard scans ../cmd/ as well, and the entry
	// lives here because the mechanism does -- the digest is over the SQL, so
	// this exemption stops covering the statement the moment the statement
	// changes.
	//
	// RE-KEYED 2026-10-02 by cleat#2993, which wrapped this statement's tenant_id
	// projection in LOWER. The reason is remade rather than copied across: it is
	// still true of the NEW text, because the edit touched a projected column and
	// neither added nor removed a predicate. The digest moving is this mechanism
	// working as documented above -- an exemption is a claim about one
	// statement's text, and the text moved. The previous key was
	// "replay.go:loadWorkflowInstanceSQL#cd97aca08a1e".
	"replay.go:loadWorkflowInstanceSQL#2a0ad1292ad8": {
		SQL:    "select id, def_name, def_version, status, input, coalesce(result, ''), coalesc",
		Reason: adminToolAcrossTenants,
	},
	"mssql_deployment.go:TraceWorkflow#22bb6cd8c42c": {
		SQL:    "update workflow_instances set trace_id = @p2 where id = @p1",
		Reason: scopedByCaller,
	},
	"mssql_events.go:appendEventsInTxOpts#3d46f6cddc4e": {
		SQL:    "update workflow_instances set event_count = @p1 where id = @p2",
		Reason: scopedByCaller,
	},
	// cleat#2059 realigned event_history's primary key to (tenant_id,
	// workflow_id, step) and rewrote this MERGE's join predicate to compare
	// target.tenant_id directly against @p32 (the caller's already-bound
	// tenant parameter) instead of relying on workflow_id alone having
	// arrived from a tenant-scoped caller. The statement now restricts
	// itself to the caller's own tenant by construction, so the entry that
	// used to grant it an exception on that basis (digest #2f9f711af184,
	// previously #0b59a5d77eeb) no longer applies and has been removed
	// rather than left to grant an exception nothing is using.
	// cleat#2038: the swept ids come from deleteExpiredEventsOnce's own
	// OUTPUT-clause read, which is itself restricted by
	// msExpiredEventsWorkflows AND tenant_id = @p2 -- so an id in this list
	// cannot name another tenant's workflow. Same shape as
	// mssqlDeleteByWorkflowPrefix's id-list deletes, which read under the
	// same guarantee two functions over.
	//
	// cleat#2103: moved from deleteExpiredEventsOnce into its own function,
	// chunkedMarkHistorySwept, so the UPDATE can be chunked at mssqlIDChunk
	// the same way deleteByWorkflowIDs already chunks its deletes -- the
	// digest is unchanged (same SQL text up to the placeholder list, which
	// is not part of the literal this scans), only the enclosing function
	// name is.
	"mssql_schedules.go:chunkedMarkHistorySwept#dda05248e3b6": {
		SQL:    "update workflow_instances set history_swept_at = sysutcdatetime() where id in ",
		Reason: scopedByCaller,
	},
	"mssql_lifecycle.go:heartbeatOnce#06ee287986f2": {
		SQL:    "update workflow_instances set heartbeat_at = sysutcdatetime() where id = @p1 a",
		Reason: scopedByCaller,
	},
	// cleat#4167: the event-write failure counter's two statements are fenced on (id, assigned_to, generation) exactly as heartbeatOnce is, and are called on the
	// store the worker opened for the run's own tenant, so the caller scopes them for the same reason.
	"event_write_failure_counter.go:noteEventWriteFailureOnce#b9c3e50bf527": {
		SQL:    "declare @t table (n bigint); update workflow_instances set write_failure_suspe",
		Reason: scopedByCaller,
	},
	"event_write_failure_counter.go:ClearEventWriteFailures#bad8b595e394": {
		SQL:    "update workflow_instances set write_failure_suspends = 0 where id = @p1 and as",
		Reason: scopedByCaller,
	},
	// cleat#4857: the plugin_check release counter's two statements are fenced on (id, assigned_to, generation) exactly as releaseWorkflowOnce and
	// heartbeatOnce are, and are called on the store the worker opened for the run's own tenant, so the caller scopes them for the same reason.
	"plugin_check_release_counter.go:releaseForPluginCheckOnce#3b3765ec7b62": {
		SQL:    "update workflow_instances set status = case when pending_terminal_status is no",
		Reason: scopedByCaller,
	},
	"plugin_check_release_counter.go:ClearPluginCheckReleases#82ff045c5c7a": {
		SQL:    "update workflow_instances set plugin_check_releases = 0 where id = @p1 and ass",
		Reason: scopedByCaller,
	},
	// cleat#4946: the capability_check release counter's two statements have exactly the shape above -- fenced on (id, assigned_to,
	// generation) and called on the store the worker opened for the run's own tenant -- so the caller scopes them for the same reason.
	// They are a separate column from the plugin counter's, which is why they are separate literals with their own digests.
	"capability_check_release_counter.go:releaseForCapabilityCheckOnce#95f08f0d9d6f": {
		SQL:    "update workflow_instances set status = case when pending_terminal_status is no",
		Reason: scopedByCaller,
	},
	"capability_check_release_counter.go:ClearCapabilityCheckReleases#c60e2b7bf971": {
		SQL:    "update workflow_instances set capability_check_releases = 0 where id = @p1 and",
		Reason: scopedByCaller,
	},
	// cleat#2008: HeartbeatBatchFenced replaced BatchHeartbeat at the
	// worker's one heartbeat-loop call site, and carries the same exemption
	// for the same reason -- see the doc comment on HeartbeatBatchFenced in
	// mssql_lifecycle.go (mustNotScope points there rather than restating it
	// here, since it is the reasoning that must stay in sync with the code,
	// not this table).
	"mssql_lifecycle.go:HeartbeatBatchFenced#076206c1c525": {
		SQL:    "select id, generation from workflow_instances with (updlock, rowlock) where as",
		Reason: mustNotScope,
	},
	"mssql_lifecycle.go:HeartbeatBatchFenced#3121b9fa6664": {
		SQL:    "update workflow_instances set heartbeat_at = sysutcdatetime() where id in (sel",
		Reason: mustNotScope,
	},
	// THE FOUR TERMINAL-WRITE DIGESTS BELOW MOVED IN cleat#1118 AND THE REASON
	// DID NOT. That sweep added `completed_by = assigned_to` to every terminal
	// write's SET clause; it touches no WHERE, correlates no new table, and
	// changes nothing about where the id comes from, so scopedByCaller is as
	// true of the new text as of the old. Re-stated here rather than carried
	// over, because the key digests the statement and an exemption that
	// survived an edit unexamined is the failure stmtExemption exists to stop.
	//
	// Worth knowing if you are ever reviewing one of these: the SQL field is
	// truncated at 78 characters and the insertion lands after that cut, so
	// three of these four hints are byte-identical before and after. The diff
	// a reviewer can see is the digest alone -- which is the argument for
	// keying on it rather than on the readable prefix.
	"mssql_lifecycle.go:completeWorkflowOnce#71a396626605": {
		SQL: "update workflow_instances set status = 'done', result = @p3, completed_at = sy",
		// Digest moved from #c25028e11930 when cleat#4552 added a query_state_version assignment, a CASE over the old and the new query_state, to this UPDATE's SET list.
		// The WHERE clause (id, assigned_to, generation) is unchanged and nothing new is read from another table, so the reason is unchanged too: the caller's
		// claim names the row, and the new expression reads only this row's own columns.
		Reason: scopedByCaller,
	},
	"mssql_lifecycle.go:failWorkflowOnce#dd6c441684dc": {
		SQL: "update workflow_instances set status = 'failed', error_msg = @p3, error_code =",
		// Digest moved from #9f6051527077 when cleat#2520 changed query_state = @p6
		// to query_state = COALESCE(@p6, query_state) -- the WHERE clause (id,
		// assigned_to, generation) is unchanged, so the reason is unchanged too.
		// Digest moved from #adc152244274 when cleat#4552 added a query_state_version assignment, a CASE over the old and the new query_state, to this UPDATE's SET list.
		// The WHERE clause (id, assigned_to, generation) is unchanged and nothing new is read from another table, so the reason is unchanged too: the caller's
		// claim names the row, and the new expression reads only this row's own columns.
		Reason: scopedByCaller,
	},
	"mssql_lifecycle.go:moveToDeadLetterQueueOnce#97345f952b9c": {
		SQL: "update workflow_instances set status = 'dead_lettered', error_msg = @p3, error",
		// Digest moved from #6e62fa0d74d4 when cleat#2650 changed this UPDATE
		// to also write query_state = COALESCE(@p6, query_state) -- the WHERE
		// clause (id, assigned_to, generation) is unchanged, so the reason is
		// unchanged too. Same shape as failWorkflowOnce's re-key in cleat#2520.
		// Digest moved from #c618d5298130 when cleat#4552 added a query_state_version assignment, a CASE over the old and the new query_state, to this UPDATE's SET list.
		// The WHERE clause (id, assigned_to, generation) is unchanged and nothing new is read from another table, so the reason is unchanged too: the caller's
		// claim names the row, and the new expression reads only this row's own columns.
		Reason: scopedByCaller,
	},
	"mssql_lifecycle.go:releaseWorkflowOnce#2128999583d9": {
		SQL:    "update workflow_instances set status = case when pending_terminal_status is no",
		Reason: scopedByCaller,
	},
	"mssql_lifecycle.go:continueAsNewOnce#71a396626605": {
		SQL: "update workflow_instances set status = 'done', result = @p3, completed_at = sy",
		// Digest moved from #c25028e11930 when cleat#4552 added a query_state_version assignment, a CASE over the old and the new query_state, to this UPDATE's SET list.
		// The WHERE clause (id, assigned_to, generation) is unchanged and nothing new is read from another table, so the reason is unchanged too: the caller's
		// claim names the row, and the new expression reads only this row's own columns.
		Reason: scopedByCaller,
	},
	"mssql_lifecycle.go:CheckCancellation#38fdc18e0760": {
		SQL:    "select cancellation_requested, cancellation_reason from workflow_instances whe",
		Reason: scopedByCaller,
	},
	"mssql_operations.go:getEventCountOnce#5ded51260a20": {
		SQL:    "select event_count from workflow_instances where id = @p1",
		Reason: scopedByCaller,
	},
	"mssql_operations.go:updateStickyWorkerOnce#356de68709fc": {
		SQL:    "update workflow_instances set sticky_worker_id = @p2 where id = @p1",
		Reason: scopedByCaller,
	},
	"mssql_operations.go:clearStickyWorkerOnce#bbe04876e48a": {
		SQL:    "update workflow_instances set sticky_worker_id = null where id = @p1",
		Reason: scopedByCaller,
	},
	"mssql_schedules.go:LoadCompactionState#a8f6b0ea440d": {
		SQL:    "select cast(compaction_state as nvarchar(max)) from workflow_instances where i",
		Reason: scopedByCaller,
	},
	// The function name moved from GetChildResult to readChildOutcome (cleat#4069: GetChildResult now follows the chain around a one-run read); the SQL and so the digest did not, and the
	// reason is a claim about that SQL, which is unchanged.
	"mssql_signals_promises.go:readChildOutcome#18eaf4c5f15d": {
		SQL:    "select isnull(result, '{}'), status, error_msg from workflow_instances where ",
		Reason: scopedByCaller,
	},
	// DIGEST MOVED TWICE, IN cleat#1560 AND AGAIN HERE, AND THE REASON DID NOT
	// EITHER TIME -- the second move added 'cancelled' to the same NOT IN list.
	// The statement
	// gained 'terminated' in its NOT IN list -- it had been excluding three of the
	// four settled statuses, so a terminated child kept holding its parent's
	// child-workflow quota. That changes which ROWS the count includes and nothing
	// about which TENANT can reach them: no WHERE was added or removed, no table
	// correlated, and the id still comes from a row already read under a predicate.
	// Re-stated here rather than carried over, because the key digests the SQL and
	// an exemption that survived an edit unexamined is what stmtExemption exists to
	// stop.
	"mssql_signals_promises.go:GetChildCount#199ba83469ad": {
		SQL:    "select count(*) from workflow_instances where parent_workflow_id = @p1 and sta",
		Reason: scopedByCaller,
	},
	"store_admin.go:adminAppendAudit#64dbbbf6d7c3": {
		SQL:    "select event_type, operation from event_history where workflow_id = @p1 and st",
		Reason: scopedByCaller,
	},
	"mssql_row_disappearance.go:mssqlActiveLocksSection#42ab7b04581c": {
		SQL:    "select l.request_session_id, l.resource_type, l.request_mode, l.request_status",
		Reason: testDiagnosticAcrossTenants,
	},

	// WHAT THIS GUARD TURNED UP BEFORE IT LANDED. Note that only the first came
	// from the scan finding something nobody had looked at; the rest came from
	// writing down WHY each exemption was safe, and one of those turned out to
	// be safe after all:
	//
	//  - claimWorkflowsOnce and claimStickyWorkflowsOnce appeared here when this
	//    guard was first run and are NOT in this list, because 3.91 fixed them.
	//    Four hand audits and a substring script had passed over them.
	//  - enforceParentClosePolicy and childrenClosedByTerminate were about to be
	//    written down as scopedByCaller, and that reason was FALSE:
	//    preemptivelySettleOnce calls the cascade unconditionally after its
	//    commit, so once 3.86 scoped the terminate itself a cross-tenant
	//    terminate matched no parent and then failed another tenant's CHILDREN
	//    anyway. They are NOT in this list because 3.92 fixed them -- and this
	//    guard is what made that happen, by refusing to accept a name without a
	//    reason and then failing on the stale entries once the reason was gone.

	//  - adminAppendAudit was flagged only after the scan stopped being a glob
	//    over mssql_*.go -- it lives in store_admin.go, which the first version
	//    of this guard never opened. It is NOT a leak, and the difference is
	//    the reason this list demands a reason: every caller
	//    (adminForceResolve and the three re-replay paths) reaches it only
	//    after a tenant-scoped UPDATE reported RowsAffected > 0, so a foreign
	//    workflow id has already been refused with adminNotFound. Written down
	//    as scopedByCaller after checking all four call sites, not assumed --
	//    the first draft of this entry said openFinding.

	// cleat#3313: idempotency_keys became visible to mssqlSchemaTenantIDTables
	// (it has a tenant_id column but no security policy), surfacing this
	// statement for the first time. cmd/cleat-worker/setup.go's own doc comment
	// on expiredIdempotencyKeysSQL explains why it deliberately carries no
	// predicate: it deletes by expires_at, a column with no tenant-dependent
	// meaning, and runs on the raw *sql.DB pool rather than a tenant-scoped
	// connection -- a single server-wide sweep, by design. Its MySQL sibling
	// (same function, same file, `DELETE FROM idempotency_keys WHERE
	// expires_at < NOW(6)`) has the identical shape and is NOT currently
	// allowlisted on that dialect -- not because it is considered safe by a
	// matching entry, but because the MySQL guard's own file walk
	// (`filepath.Glob("*.go")` in engine/mysql_tenant_predicate_test.go) never
	// reaches cmd/cleat-worker/setup.go at all, unlike this guard's broader
	// goFilesCarryingSQL. A real, separate gap, filed rather than fixed here
	// (cleat#3318) -- this entry is about THIS statement being correct, not
	// about the MySQL guard's blind spot being acceptable. Adding
	// tenant_id = @pN here would require restructuring this into a per-tenant
	// loop the way PostgreSQL's sweepExpiredIdempotencyKeys had to, once
	// migration 083 put a policy on that dialect's table -- the comment above
	// says exactly that happened there and did not happen here.
	"setup.go:expiredIdempotencyKeysSQL#d58fbbe9d58e": {
		SQL:    "delete from idempotency_keys where expires_at < sysutcdatetime()",
		Reason: mustNotScope,
	},

	// cleat#3317. admin.tenant_api_keys is unlike every other table this
	// guard already scopes: those resolve a tenant's OWN data (which
	// workflow, which schedule) and a missing predicate leaks one tenant's
	// rows to another. This table is looked up FROM an API key hash to
	// DISCOVER which tenant is asking, before any tenant is known -- adding
	// tenant_id to the WHERE clause would require already holding the
	// answer the statement exists to produce. See each function's own doc
	// comment, which is the claim that must stay in sync with the code, not
	// this table.
	//
	// tenant_store.go:resolveAPIKeyStmt and mssql_deployment.go's
	// ResolveTenantFromAPIKey share one digest (7d4bb9b58ba1) because they
	// are the same statement, written independently: auth/tenant_store.go's
	// own comment on ResolveTenantFromAPIKey says "mirrors
	// auth.TenantStore.ResolveTenantFromAPIKey's expiry clause" -- the
	// MySQL side of this same pair (mysql_store.go:ResolveTenantFromAPIKey
	// / tenant_store.go's MySQL branch) was verified and allowlisted the
	// same way in cleat#3318/#3320.
	// Digest moved when cleat#3623 added key_id to the projection, so the middleware can record
	// WHICH key authenticated a request. Same statement, same reason (mustNotScope), text only. The
	// engine store's function is now ResolveAPIKey: ResolveTenantFromAPIKey answers through it.
	// Moved again when cleat#4514 added the four act_on_behalf grant columns to the projection; same statement,
	// same reason, text only. The function is now ResolveAPIKeyGrant, which ResolveAPIKey answers through.
	// Moved again when cleat#3552 S5e joined admin.tenants for the tenant row's incarnation. Same statement,
	// same reason (the tenant is still the unknown being resolved, and the new ON compares two columns, not a
	// column to a parameter), text only. This entry and the engine store's below no longer share a digest: the
	// engine store's statement does not join, and stays legacy by design.
	"tenant_store.go:resolveAPIKeyStmt#b192c325383d": {
		SQL:    "select lower(convert(nvarchar(36), k.tenant_id)), lower(convert(nvarchar(36), ",
		Reason: mustNotScope,
	},
	"mssql_deployment.go:ResolveAPIKeyGrant#e197638c4742": {
		SQL:    "select lower(convert(nvarchar(36), tenant_id)), lower(convert(nvarchar(36), ke",
		Reason: mustNotScope,
	},
	// apikeycount.go:liveAPIKeyCountQuery runs at worker startup, before any
	// request and therefore before any tenant is in scope, to decide
	// whether to auto-generate a startup API key (cleat#2352) -- see that
	// function's own doc comment. The count is read by nothing else and
	// exposes no tenant's row to another.
	"apikeycount.go:liveAPIKeyCountQuery#8235eadecc2f": {
		SQL:    "select count(*) from admin.tenant_api_keys where disabled_at is null and (expi",
		Reason: mustNotScope,
	},
}

func TestMSSQLTenantScopedTablesAreQueriedWithATenantPredicate(t *testing.T) {
	policyTables := mssqlTenantScopedTables(t)
	if len(policyTables) == 0 {
		t.Fatal("no tables bound to dbo.fn_tenant_filter found in migrations/mssql -- the " +
			"parse is broken and this guard would pass no matter what the store did")
	}
	schemaTables := mssqlSchemaTenantIDTables(t)
	if len(schemaTables) == 0 {
		t.Fatal("no tenant_id column declarations found in migrations/mssql -- the parse is " +
			"broken and this guard would pass no matter what the store did")
	}
	tables := map[string]bool{}
	for tbl := range policyTables {
		tables[tbl] = true
	}
	for tbl := range schemaTables {
		tables[tbl] = true
	}
	// Sanity anchors. If the parse silently stops finding these, everything
	// below becomes vacuous.
	for _, want := range []string{"workflow_instances", "workflow_defs", "workflow_schedules"} {
		if !tables[want] {
			t.Fatalf("%s is not among the parsed tenant-scoped tables %v -- the migration "+
				"parse is broken", want, sortedSet(tables))
		}
	}
	// cleat#3313's own anchors: these three have a tenant_id column but no
	// security policy, so they are present ONLY via mssqlSchemaTenantIDTables.
	// If this regresses silently, the union collapsed back to the
	// policy-only set and these three statements go uncovered again.
	for _, want := range []string{"idempotency_keys", "concurrency_keys", "workflow_update_requests"} {
		if !tables[want] {
			t.Fatalf("%s is not among the parsed tenant-scoped tables %v -- "+
				"mssqlSchemaTenantIDTables (cleat#3313) regressed", want, sortedSet(tables))
		}
		if policyTables[want] {
			t.Fatalf("%s is now bound to a security policy -- if migrations/mssql/ added one, "+
				"this anchor (and cleat#3313's premise) is stale and should be updated or removed, "+
				"not left asserting a gap that has closed", want)
		}
	}

	// cleat#3317: admin.tenant_api_keys, and ONLY that one admin-schema table.
	// mssqlSchemaTenantIDTables anchors its own scan at dbo. deliberately
	// (see its doc comment), because admin.tenants, admin.tenant_egress_allow
	// and admin.tenant_roles also carry a tenant_id column and widening the
	// anchor to admin.\* broadly would sweep all three into this guard
	// unaudited -- "ask whether the answer is a sweep or a mechanism" in
	// CLAUDE.md. Only tenant_api_keys has had its statements individually
	// verified (the three allowlist entries below), so only its name is
	// added, by hand, here -- not via a widened regex that would silently
	// admit the other three the next time this file is read.
	tables["tenant_api_keys"] = true

	used := map[string]bool{}
	var scanned int
	// The same walk TestMSSQLUUIDColumnsAreConvertedInProjections uses, and for
	// the same reason it stopped globbing mssql_*.go: SQL Server statements
	// live outside those files. A filename-shaped scan reported a clean tree
	// for engine/store_admin.go, engine/store_intent.go,
	// engine/store_admin_rereplay.go and plugin/migration.go -- four files
	// carrying @pN parameters -- and one of them was leaking (3.92). A guard
	// defined by where it looks rather than by what it looks for is a
	// confident green over the files it does not open.
	for _, path := range goFilesCarryingSQL(t) {
		scanned++
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		for _, st := range mssqlTenantStatements(resolvePackageStringConsts(t, string(blankGoComments(t, src, path))), path, tables) {
			// An offending literal outside any function has no name to exempt,
			// and inventing one is how this guard talked a reader into
			// exempting an unrelated function -- see blankGoComments. Say where
			// it is and offer no key.
			if st.fn == "" {
				t.Errorf("%s:%d names a tenant-scoped table with no tenant_id, at PACKAGE "+
					"LEVEL rather than inside a function:\n    %s\n\n"+
					"There is no function to allowlist. Move the statement into the "+
					"function that issues it, or scope it.", path, st.line, st.excerpt)
				continue
			}
			key, ex, ok := exemptionFor(tenantPredicateAllowlist, filepath.Base(path), st)
			if ok {
				used[key] = true
				// The readable half of the entry, checked rather than trusted.
				// An entry whose SQL: line describes a different statement
				// reads as authoritative and is not, which is the failure this
				// whole file is about one level up.
				if !strings.HasPrefix(st.norm, ex.SQL) {
					t.Errorf("%s:%d (%s): allowlist entry %q carries SQL: %q, which is not a "+
						"prefix of the statement it exempts:\n    %s\n\nFix the SQL: field. "+
						"It is there so the entry says what it covers.", path, st.line, st.fn, key, ex.SQL, st.excerpt)
				}
				continue
			}
			if st.isInsert {
				t.Errorf("%s:%d (%s) INSERTs into a tenant-scoped table without writing "+
					"tenant_id:\n    %s\n\nIf it genuinely must not, the key is %q.",
					path, st.line, st.fn, st.excerpt, key)
				continue
			}
			t.Errorf("%s:%d (%s) reads or writes a tenant-scoped table with no WHERE, ON or "+
				"HAVING clause comparing tenant_id TO A PARAMETER:\n    %s\n\n"+
				"Note what this does NOT say. The statement may well mention tenant_id -- a "+
				"join condition like `d.tenant_id = w.tenant_id` does, and correlates two "+
				"tables while restricting neither to a caller. Only a comparison against "+
				"@pN, ? or $N carries \"the tenant asking\". See tenantComparedToAParameter.\n\n"+
				"dbo.fn_tenant_filter is OFF for any dbo.cleat_admin connection, once "+
				"migrations/mssql/optional/cross_tenant_claim.sql has switched it to that form "+
				"(cleat_admin membership is granted today for cleatctl and cross-tenant test "+
				"teardown, not for the worker's own dispatch loop -- see "+
				"engine/testutil/mssql_admin.go), so on such a connection "+
				"this predicate is the whole of the isolation. If it genuinely does not need "+
				"one, add\n\n    %q: {\n        SQL:    %q,\n        Reason: <one of the constants at the top>,\n    },\n\n"+
				"to tenantPredicateAllowlist WITH THE REASON THAT IS ACTUALLY TRUE. The key "+
				"digests this statement's SQL, so an exemption covers THIS statement and not "+
				"whatever else the function grows -- see stmtExemption.",
				path, st.line, st.fn, st.excerpt, key, firstN(st.norm, 78))
		}
	}
	// A floor rather than an exact count: the set grows as the repo does. It
	// exists so a walk that silently stops matching fails loudly instead of
	// reporting a clean scan of nothing.
	if scanned < 20 {
		t.Fatalf("only %d files scanned; the walk is broken and this guard asserts nothing", scanned)
	}
	// A grant nobody uses is a grant that outlived its statement.
	for key := range tenantPredicateAllowlist {
		if !used[key] {
			t.Errorf("tenantPredicateAllowlist has an entry for %q but no statement in the "+
				"tree digests to it any more. Either the statement was scoped -- delete the "+
				"entry -- or its SQL was EDITED, in which case the reason is a claim about "+
				"SQL that no longer exists and has to be made again about the new text.", key)
		}
	}
}

// mssqlTenantScopedTables reads the shipped migrations for the tables actually
// bound to the security policy, rather than hardcoding a list that would go
// stale the next time one is added.
//
// THIS IS NOT THE WHOLE TENANT-SCOPED SET (cleat#3313). It is every table
// `dbo.fn_tenant_filter` covers, and three tables that carry a genuine
// tenant_id column have no such policy at all: idempotency_keys,
// concurrency_keys, workflow_update_requests (confirmed by grep against
// every CREATE SECURITY POLICY in migrations/mssql/003_procedures.sql). For
// those three a Go-level predicate is not defence in depth, it is the only
// layer -- and this function alone cannot see that they need one. See
// mssqlSchemaTenantIDTables, and the union of both at this function's call
// site.
func mssqlTenantScopedTables(t *testing.T) map[string]bool {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "migrations", "mssql", "*.sql"))
	if err != nil {
		t.Fatalf("glob migrations: %v", err)
	}
	bind := regexp.MustCompile(`(?i)ADD FILTER PREDICATE dbo\.fn_tenant_filter\(tenant_id\)\s+ON\s+dbo\.(\w+)`)
	out := map[string]bool{}
	for _, p := range paths {
		src, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		for _, m := range bind.FindAllStringSubmatch(string(src), -1) {
			out[strings.ToLower(m[1])] = true
		}
	}
	return out
}

// mssqlSchemaTenantIDTables reads the shipped migrations for every table that
// DECLARES a tenant_id column, independent of whether a security policy also
// covers it -- the schema-presence definition mysqlTenantScopedTables already
// uses for MySQL, which has no security-policy mechanism to derive from at
// all. Deriving from the schema rather than from a security mechanism is the
// weaker, more inclusive definition on purpose: a table that ought to carry
// tenant_id and does not is invisible to this guard exactly as it is to the
// database, but a table that DOES carry tenant_id and has no policy is
// exactly the gap cleat#3313 is about, and mssqlTenantScopedTables's own
// derivation cannot see it by construction (it reads policy bindings, and
// there is no binding to read).
//
// A CREATE TABLE body can nest parens (CONSTRAINT ... CHECK (...), DEFAULT
// (...)), so capturing "the whole body" with a regex risks matching the
// wrong closing paren -- the same "bounded read fabricates a literal" shape
// recorded elsewhere in this codebase. Avoided the way
// mssqlUUIDColumns (engine/mssql_uuid_projection_test.go) already avoids it
// for UNIQUEIDENTIFIER: find every CREATE/ALTER TABLE marker and every
// tenant_id column declaration independently, then attribute each
// declaration to the NEAREST PRECEDING marker by file position. No ALTER
// TABLE ... ADD tenant_id form exists in migrations/mssql today (checked:
// `grep -rn "ADD.*tenant_id" migrations/mssql/*.sql` finds only ADD
// CONSTRAINT and the security-policy ADD FILTER/BLOCK PREDICATE forms, never
// a column add) -- unlike MySQL's addCol case, every tenant_id column here
// is declared directly in its CREATE TABLE.
func mssqlSchemaTenantIDTables(t *testing.T) map[string]bool {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "migrations", "mssql", "*.sql"))
	if err != nil {
		t.Fatalf("glob migrations: %v", err)
	}
	// dbo. ONLY, matching mssqlTenantScopedTables's own schema scope exactly
	// (its bind regex is anchored ON\s+dbo\.). admin.* tables -- confirmed by
	// reading every CREATE TABLE in migrations/mssql/001_schema.sql, every
	// one explicitly schema-qualified -- are a different category: they
	// identify or administer tenants (admin.tenant_api_keys resolves a
	// caller's tenant FROM an API key, admin.tenants is the tenant registry
	// itself), so a statement against one is deliberately cross-tenant by
	// construction, not a gap of the kind cleat#3313 is about. Widening
	// this past dbo. surfaced exactly three such admin.tenant_api_keys call
	// sites (resolveAPIKeyStmt, liveAPIKeyCountQuery, ResolveTenantFromAPIKey)
	// -- a real, different finding, filed separately rather than adjudicated
	// here (cleat#3317): see "ask whether the answer is a sweep or a
	// mechanism" and "one PR, one thing" in CLAUDE.md.
	tableRe := regexp.MustCompile(`(?i)\b(?:CREATE\s+TABLE|ALTER\s+TABLE)\s+dbo\.\[?(\w+)\]?`)
	decl := regexp.MustCompile(`(?im)^\s*\[?tenant_id\]?\s+\w`)
	out := map[string]bool{}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		src := string(b)
		type mark struct {
			pos   int
			table string
		}
		var marks []mark
		for _, m := range tableRe.FindAllStringSubmatchIndex(src, -1) {
			marks = append(marks, mark{pos: m[0], table: strings.ToLower(src[m[2]:m[3]])})
		}
		for _, m := range decl.FindAllStringIndex(src, -1) {
			table := ""
			for _, mk := range marks {
				if mk.pos < m[0] {
					table = mk.table
				} else {
					break
				}
			}
			if table == "" {
				continue
			}
			out[table] = true
		}
	}
	return out
}

type tenantStatement struct {
	fn       string
	line     int
	isInsert bool
	excerpt  string
	// norm is the whole normalised statement -- comments stripped, whitespace
	// collapsed, lowercased. excerpt is norm truncated for a message and MUST
	// NOT be used as an identity: 11 of the 26 statements in allowlisted
	// functions exceed excerpt's 120 characters, so two of them sharing a
	// prefix would share a key. That is the defect this file is fixing, one
	// level down.
	norm string
}

// stmtExemption is one STATEMENT's exemption, not one function's.
//
// WHY THE KEY IS A DIGEST OF THE SQL. An exemption keyed by function cannot
// express a per-statement fact, and silently extends to whatever else that
// function grows. cleat#1032: deleteExpiredEventsOnce carried one
// scopedByCaller entry over two statements; the event delete really was scoped
// and the compaction-state clear never had been, on both dialects with no
// row-level security behind them. Nothing was wrong with how the entry was
// written -- the mechanism could not represent what it needed to say.
//
// Measured on this tree before the change, and this is the property that
// matters rather than the story: an unscoped
// `DELETE FROM event_history WHERE workflow_id = @p1` added to
// updateStickyWorkerOnce -- a function whose exemption covers an unrelated
// sticky-worker UPDATE -- left this guard reporting `ok`. The same statement in
// a function with no entry failed it. Only the enclosing function differed.
//
// Digesting the SQL also means EDITING a statement invalidates its exemption.
// A reason is a claim about particular SQL; change the SQL and the claim has to
// be made again.
type stmtExemption struct {
	// SQL is a prefix of the normalised statement, so the entry says what it
	// covers instead of being twelve hex characters. The guard checks it IS a
	// prefix -- a description nothing verifies is how this surface got here.
	SQL string
	// Reason is why this statement needs no tenant predicate. The constants
	// above are not interchangeable; see the header.
	Reason string
}

// stmtKey is "<file base>:<enclosing function>#<digest>". The function part is
// there for a reader and for the error message; the digest is the identity.
func stmtKey(file, fn, norm string) string {
	sum := sha256.Sum256([]byte(norm))
	return file + ":" + fn + "#" + hex.EncodeToString(sum[:])[:12]
}

// exemptionFor looks st up in allow. It returns the key it looked for, so a
// failure can print the line to paste rather than describing it.
func exemptionFor(allow map[string]stmtExemption, file string, st tenantStatement) (string, stmtExemption, bool) {
	key := stmtKey(file, st.fn, st.norm)
	e, ok := allow[key]
	return key, e, ok
}

// filterClauseEnd terminates a WHERE/ON/HAVING window. WHEN is in the list for
// MERGE, whose ON clause ends at WHEN MATCHED.
var filterClauseEnd = regexp.MustCompile(`(?i)\b(order\s+by|group\s+by|option\s*\(|when)\b`)

// mssqlTenantStatements returns every SQL literal in src that touches a
// tenant-scoped table without naming the tenant in a position that scopes it.
// mssqlTenantStatements is the SQL Server binding of tenantStatementsFor.
//
// The scan is dialect-agnostic -- only "is this statement this dialect's" and
// the table set differ -- so MySQL's guard shares it rather than copying it.
// Two copies of one rule is the shape of defect this file exists to catch, and
// a second copy would drift the first time either dialect learned something.
func mssqlTenantStatements(src, path string, tables map[string]bool) []tenantStatement {
	return tenantStatementsFor(src, path, tables, looksLikeMSSQL)
}

// sqlShapedLiteral is one Go string literal token found by goStringLiterals:
// its decoded content (escapes resolved for a double-quoted literal, raw text
// for a backtick one), the source byte offset of its opening delimiter -- for
// line/function attribution, exactly as sqlLiteralRe's match offsets were --
// and whether it was backtick-delimited.
type sqlShapedLiteral struct {
	text   string
	offset int
	raw    bool
}

// goStringLiterals returns every Go string literal token in src, both
// backtick (raw) and double-quoted (interpreted). cleat#3294: the scan used
// to find only backtick literals via sqlLiteralRe, a regex pairing backtick
// characters textually -- blind to a double-quoted Go string regardless of
// what builds or holds it (a literal passed directly to a Context call,
// built with fmt.Sprintf, or held in a package-level var/const/map). See the
// file header and mssql_schedules.go's mssqlDeleteEventHistoryTopPrefix
// comment for the measured blast radius.
//
// A SECOND regex for double-quoted spans, run directly over the raw source
// text, was tried and rejected: a backtick SQL literal in this file
// routinely contains a literal `"` of its own -- mssql_events.go's MERGE
// comment quotes `"d.tenant_id = w.tenant_id"` INSIDE a backtick-delimited
// SQL string, as a worked example of exactly the column-to-column-vs-
// parameter distinction this guard exists to enforce -- and a
// non-tokenizing regex cannot tell that embedded quote from the opening
// delimiter of an unrelated double-quoted literal elsewhere in the file.
// That is the same "bounded read fabricates a literal" failure CLAUDE.md
// records for backtick-pairing under a length bound (cmd/cleatctl/replay.go,
// where a rejected-for-length literal's closing backtick paired with an
// unrelated SELECT's opening one and the regex returned Go source as if it
// were a SQL string): here the bound is the absence of nesting-awareness
// rather than a length cap, and the fabrication risk is the same shape.
// go/scanner tokenizes the way the Go compiler does, so a quote character
// embedded in one literal's content can never be misread as the start or end
// of another.
func goStringLiterals(src []byte) []sqlShapedLiteral {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var sc goscanner.Scanner
	sc.Init(file, src, nil, 0)
	var out []sqlShapedLiteral
	for {
		pos, tok, lit := sc.Scan()
		if tok == token.EOF {
			break
		}
		if tok != token.STRING || len(lit) < 2 {
			continue
		}
		if lit[0] == '`' {
			out = append(out, sqlShapedLiteral{text: lit[1 : len(lit)-1], offset: file.Offset(pos), raw: true})
			continue
		}
		// An interpreted literal the scanner itself already lexed correctly;
		// strconv.Unquote resolves its escapes to the string Go would hold at
		// run time, rather than analysing the escaped source text. A literal
		// the scanner emitted but Unquote rejects would mean the two stdlib
		// packages disagree about what is valid Go -- say nothing rather than
		// guess, the same failure mode enclosingFunc's own doc comment chose
		// for unparseable input.
		if u, err := strconv.Unquote(lit); err == nil {
			out = append(out, sqlShapedLiteral{text: u, offset: file.Offset(pos), raw: false})
		}
	}
	return out
}

func tenantStatementsFor(src, path string, tables map[string]bool, isDialect func(string, string) bool) []tenantStatement {
	var out []tenantStatement
	for _, lit := range goStringLiterals([]byte(src)) {
		// Comments first, and not as tidiness: the claim queries carry a long
		// -- comment about UUID conversion that mentions tenant_id, which would
		// otherwise satisfy this guard for a statement that has no predicate at
		// all. The UUID guard next door records the mirror-image version of
		// this same mistake.
		sql := stripSQLComments(lit.text)
		flat := strings.ToLower(strings.Join(strings.Fields(sql), " "))
		if !regexp.MustCompile(`\b(select|insert|update|delete|merge)\b`).MatchString(flat) {
			continue
		}
		// A double-quoted literal is SQL-shaped far less reliably than a
		// backtick one: this codebase has orders of magnitude more
		// double-quoted Go strings than backtick SQL, and a DML verb alone
		// ("...select the correct tenant before retrying...") is prose, not a
		// statement. Requiring a FROM/INTO/SET too (cleat#3294's own suggested
		// filter) costs nothing on the backtick side -- every real
		// SELECT/INSERT/UPDATE/DELETE/MERGE in this codebase already has one
		// of the three -- so it is applied uniformly rather than only to the
		// literals that need it.
		if !regexp.MustCompile(`\b(from|into|set)\b`).MatchString(flat) {
			continue
		}
		if !isDialect(path, sql) {
			continue
		}
		var touches bool
		for tbl := range tables {
			if regexp.MustCompile(`\b` + regexp.QuoteMeta(tbl) + `\b`).MatchString(flat) {
				touches = true
				break
			}
		}
		if !touches {
			continue
		}

		isInsert := strings.HasPrefix(flat, "insert")
		scoped := false
		if isInsert {
			// An INSERT cannot leak a row it does not read. What it can do is
			// create one with no owner, so the requirement is that it WRITES
			// the column.
			scoped = strings.Contains(flat, "tenant_id")
		} else {
			for _, w := range filterWindows(flat) {
				if tenantComparedToAParameter.MatchString(w) {
					scoped = true
					break
				}
			}
		}
		if scoped {
			continue
		}
		out = append(out, tenantStatement{
			fn:       enclosingFunc(src, lit.offset),
			line:     strings.Count(src[:lit.offset], "\n") + 1,
			isInsert: isInsert,
			excerpt:  excerpt(flat),
			norm:     flat,
		})
	}
	return out
}

// tenantComparedToAParameter matches a tenant predicate that RESTRICTS, as
// opposed to one that merely mentions the column.
//
// This used to be strings.Contains(window, "tenant_id"), and that is not the
// same question. A join condition lives in an ON clause, so
//
//	LEFT JOIN workflow_defs d ON ... AND d.tenant_id = w.tenant_id
//
// satisfied the old check completely while restricting nothing: it CORRELATES
// two tables and says nothing about which tenant is asking. Adding exactly that
// line to GetCompactionCandidates in cleat#889 flipped this guard from failing
// to passing, and then -- worse -- made it demand the deletion of that
// function's scopedByCaller allowlist entry, on the grounds that the statement
// "has no unscoped statement any more". Deleting the entry would have removed a
// documented safety claim and replaced it with a predicate that predicates
// nothing.
//
// That is the file header's own MERGE lesson one form further in: there, a
// column LIST was mistaken for a WHERE; here, a join CONDITION is mistaken for a
// filter. Both put tenant_id somewhere structurally plausible and neither scopes
// a row.
//
// So the requirement is a comparison against a PARAMETER -- @pN, ?, or $N --
// which is the only form that can carry "the tenant the caller is asking as".
// A column-to-column comparison cannot, whatever it is named.
//
// @tenant IS ALSO A PARAMETER, and was invisible to this regex before
// cleat#3294 widened the extraction to see it at all:
// mssqlDeleteEventHistoryTopPrefix's own `tenant_id = @tenant` binds via
// sql.Named("tenant", s.tenantID) in deleteEventHistoryRowBoundedCommitting,
// a genuine bound parameter, just named rather than positional. Checked
// across the whole engine package (`grep -oP 'sql\.Named\("\w+"' engine/*.go`)
// for every OTHER name sql.Named produces before adding it: @tenant is the
// only one that is not @p<N>, so this stays the narrow, checked list the
// file's own looksLikeMySQL comment asks for ("the marker set stays narrow
// rather than greedy") rather than a blanket @\w+ that would also accept an
// interpolated identifier never bound as anything.
var tenantComparedToAParameter = regexp.MustCompile(
	`(?i)tenant_id\s*(?:=|<>|!=|\bin\b)\s*\(?\s*(?:@p\d+|@tenant\b|\$\d+|\?)` +
		`|(?:@p\d+|@tenant\b|\$\d+|\?)\s*(?:=|<>|!=)\s*[\w.]*tenant_id`)

// filterWindows returns the text of each WHERE, ON and HAVING clause.
func filterWindows(flat string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`\b(where|having|on)\b`).FindAllStringIndex(flat, -1) {
		tail := flat[m[1]:]
		if e := filterClauseEnd.FindStringIndex(tail); e != nil {
			tail = tail[:e[0]]
		}
		out = append(out, tail)
	}
	return out
}

var funcDeclRe = regexp.MustCompile(`(?m)^func (?:\([^)]*\) )?(\w+)`)

// enclosingFunc names the function whose BODY contains a byte offset, or "" when
// the offset is outside every function.
//
// It used to take the last `func` declaration before the offset, which is not
// the same question and answers it wrongly for anything at package level after
// the first function -- a `var` holding a SQL string gets the name of whatever
// happened to be declared above it. That fabricated name is what made this
// guard's advice actionable: the failure text offered "<file>:<that name>" as an
// allowlist key, and on the day it fired the name was `startNewRunOnce`, which
// really does write workflow_instances. See blankGoComments.
//
// Range check via go/ast rather than brace counting, because a brace counter
// gets a string containing "}" wrong, and being wrong here is how the previous
// version earned its entry.
func enclosingFunc(src string, pos int) string {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "src.go", src, 0)
	if err != nil {
		// Unparseable input: say nothing rather than guess a name. A caller
		// that gets "" reports the position and offers no key, which is the
		// safe failure for this function.
		return ""
	}
	base := fset.File(f.Pos()).Base()
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		lo, hi := int(fd.Body.Lbrace)-base, int(fd.Body.Rbrace)-base
		if pos >= lo && pos <= hi {
			return fd.Name.Name
		}
	}
	return ""
}

func excerpt(flat string) string {
	if len(flat) > 120 {
		return flat[:120] + " ..."
	}
	return flat
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// blankGoComments replaces every Go comment span with spaces, preserving byte
// offsets and newlines so line numbers and enclosingFunc still resolve.
//
// WHY THIS EXISTS. sqlLiteralRe matches every backtick-delimited span in the
// file and cannot tell a comment from code. On 2026-09-04 WS-2 was caught by
// this guard twice in five minutes (IMPROVEMENT-PLAN 3.114): once legitimately,
// and once because they
// wrote a comment EXPLAINING the first catch and quoted the offending SQL in
// backticks. The comment became an offending literal, and the guard failed on
// the explanation of why it had failed.
//
// That is worse than an ordinary false positive, and the reason is the message
// rather than the match. A literal outside any function was attributed to
// whichever func happened to precede it -- `startNewRunOnce`, eleven lines
// away and unrelated -- and the failure text then invited the reader to add
// `mssql_lifecycle.go:startNewRunOnce` to the allowlist "with a true reason".
// Following that advice would have silently exempted a function that really
// does write workflow_instances, for a failure it had nothing to do with. A
// guard that can talk someone into opening a tenant-isolation hole while they
// follow its own instructions is worse than no guard, because the instruction
// carries the guard's authority.
//
// go/parser rather than a regex over `//` and `/* */`, because a stripper built
// from those eats a backtick span containing "//" inside a SQL string -- which
// would delete real statements from the scan and turn a false positive into a
// false negative, the one direction a guard must never fail in.
func blankGoComments(t *testing.T, src []byte, path string) []byte {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		// A file this package cannot parse is a fact worth failing on: the scan
		// would otherwise silently fall back to reading comments as code.
		t.Fatalf("parsing %s to find its comments: %v", path, err)
	}
	out := append([]byte(nil), src...)
	base := fset.File(f.Pos()).Base()
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			lo, hi := int(c.Pos())-base, int(c.End())-base
			for i := lo; i < hi && i < len(out); i++ {
				if out[i] != '\n' {
					out[i] = ' '
				}
			}
		}
	}
	return out
}

// TestTheTenantPredicateScanIgnoresGoComments pins the fix for the defect
// blankGoComments describes: this guard failed on a COMMENT that quoted the SQL
// from a previous failure, and then named an unrelated function as the one to
// exempt.
//
// Four cases, and the third is the one that matters most. A comment stripper
// built from `//` and `/* */` regexes eats a backtick span containing "//"
// inside a SQL string -- which removes a REAL statement from the scan. That
// turns a loud false positive into a silent false negative, which is the only
// direction this guard must never fail in.
func TestTheTenantPredicateScanIgnoresGoComments(t *testing.T) {
	tables := map[string]bool{"workflow_instances": true}
	const path = "engine/mssql_synthetic.go"

	cases := []struct {
		name  string
		src   string
		want  int
		wantF string // expected attribution of the first finding
		why   string
	}{
		{
			name: "SQL quoted inside a line comment is not a statement",
			src: "package engine\n" +
				"// Explaining an earlier failure: the statement was\n" +
				"// `UPDATE workflow_instances SET status = 'x' WHERE id = @p1`\n" +
				"func f() { _ = 1 }\n",
			want: 0,
			why:  "the guard failed on the explanation of why it had failed",
		},
		{
			name: "SQL quoted inside a block comment is not a statement",
			src: "package engine\n" +
				"/* was: `UPDATE workflow_instances SET status = 'x' WHERE id = @p1` */\n" +
				"func f() { _ = 1 }\n",
			want: 0,
			why:  "block comments are the same hazard as line comments",
		},
		{
			name: "the identical text in code IS a statement",
			src: "package engine\n" +
				"func g() { _ = `UPDATE workflow_instances SET status = 'x' WHERE id = @p1` }\n",
			want:  1,
			wantF: "g",
			why: "if this does not fire, the stripper has eaten real code and the guard " +
				"has become a false negative",
		},
		{
			name: "a tenant_id join condition does NOT scope the statement",
			src: "package engine\n" +
				"func joinOnly() { _ = `SELECT w.id FROM workflow_instances w " +
				"LEFT JOIN workflow_defs d ON d.name = w.def_name AND d.tenant_id = w.tenant_id " +
				"WHERE w.status = @p1` }\n",
			want:  1,
			wantF: "joinOnly",
			why: "cleat#889: this is the exact shape that flipped the real guard from " +
				"failing to PASSING, and then made it demand the deletion of a " +
				"scopedByCaller allowlist entry. tenant_id is present, in an ON clause, " +
				"and correlates two tables while restricting neither to a caller",
		},
		{
			name: "the same statement WITH a parameter comparison is scoped",
			src: "package engine\n" +
				"func joinPlusFilter() { _ = `SELECT w.id FROM workflow_instances w " +
				"LEFT JOIN workflow_defs d ON d.name = w.def_name AND d.tenant_id = w.tenant_id " +
				"WHERE w.tenant_id = @p2 AND w.status = @p1` }\n",
			want: 0,
			why: "the control for the case above. Same join, same correlation, plus the " +
				"one clause that says which tenant is asking -- if this also fired, the " +
				"matcher would reject every legitimately scoped statement in the store",
		},
		{
			name: "a real literal containing // inside a SQL string is still scanned",
			src: "package engine\n" +
				"func h() { _ = `UPDATE workflow_instances SET url = 'https://x/y' WHERE id = @p1` }\n",
			want:  1,
			wantF: "h",
			why: "a regex stripper would treat // inside the string as a comment start and " +
				"delete the rest of the statement, silently",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := mssqlTenantStatements(
				string(blankGoComments(t, []byte(tc.src), path)), path, tables)
			if len(got) != tc.want {
				t.Fatalf("found %d statement(s), want %d.\n\n%s\n\nfound: %+v",
					len(got), tc.want, tc.why, got)
			}
			if tc.want > 0 && got[0].fn != tc.wantF {
				t.Errorf("attributed to %q, want %q", got[0].fn, tc.wantF)
			}
		})
	}
}

// TestAPackageLevelStatementIsNotAttributedToAFunction pins the other half:
// enclosingFunc returning "" rather than the name of whatever declaration
// happened to precede the literal.
//
// The fabricated name is what made the bad advice actionable -- the failure text
// offered "<file>:<unrelated func>" as an allowlist key, and that function
// really does write workflow_instances.
func TestAPackageLevelStatementIsNotAttributedToAFunction(t *testing.T) {
	const path = "engine/mssql_synthetic.go"
	src := "package engine\n" +
		"func unrelatedButEarlier() { _ = 1 }\n\n" +
		"var q = `UPDATE workflow_instances SET status = 'x' WHERE id = @p1`\n"

	got := mssqlTenantStatements(
		string(blankGoComments(t, []byte(src), path)), path,
		map[string]bool{"workflow_instances": true})
	if len(got) != 1 {
		t.Fatalf("found %d statements, want 1", len(got))
	}
	if got[0].fn != "" {
		t.Fatalf("attributed the package-level statement to %q.\n\n"+
			"There is no enclosing function. Naming the preceding declaration invites the "+
			"reader to allowlist it, and %q writes workflow_instances.", got[0].fn, got[0].fn)
	}
}

// firstN is the SQL: prefix a fresh allowlist entry should carry.
func firstN(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
