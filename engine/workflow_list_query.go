package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// applyWorkflowFilters appends every WHERE clause a WorkflowFilter implies, and
// nothing else -- no ORDER BY, no LIMIT -- so that the listing and the count
// that accompanies it are guaranteed to select the same rows.
//
// # Why this is one function and not three
//
// PostgresStore.ListWorkflows, MySQLStore.ListWorkflows and
// MSSQLStore.ListWorkflows carried byte-identical filter logic, differing only
// in their preamble (PostgreSQL scopes by RLS and passes no tenant argument;
// the other two add one). Three copies of one rule is where divergence starts:
// this repository has already paid for that in the jobqueue reaper, whose
// PostgreSQL arm was repaired by copying a column name from an MSSQL arm that
// had never executed (cleat#1133, #1134, #1141).
//
// A new filter added to two arms out of three is not a visible failure. It is a
// listing that answers differently depending on which backend a tenant is on,
// and nothing fails.
//
// idColumn names the "id" column as this call's FROM clause can see it --
// "id" everywhere except PostgresStore's join form (cleat#3245 Phase 3 step 3
// piece F), which passes "l.id" because id is the join key and therefore
// ambiguous between workflow_leases and workflow_payloads. It is the only
// filtered or ordered column that is: every other column named below exists
// on exactly one side of that join.
func applyWorkflowFilters(qb *QueryBuilder, d Dialect, filter WorkflowFilter, idColumn string) {
	if filter.Status != "" {
		qb.AddCondition("status = %s", filter.Status)
	}
	if filter.DefName != "" {
		qb.AddCondition("def_name = %s", filter.DefName)
	}
	if len(filter.ExcludeDefNames) > 0 {
		// cleat#3009: the inverse of the DefName include above, rendered by the
		// SAME builder -- which is the whole point. A caller-side post-page
		// filter cannot do this, because it runs after offset and limit: the
		// count and the page would be computed over different rows. Here both
		// go through this function, so they cannot disagree.
		//
		// ONE PLACEHOLDER PER NAME, not an interpolated list. Two reasons, and
		// the second is the one that bites: the names come from workflow_defs,
		// so keeping them out of the SQL text is free; and MySQL binds `?` by
		// APPEARANCE while PostgreSQL and SQL Server bind by NUMBER, so the
		// numbers have to be written in the order the placeholders appear in the
		// statement. NextPos/AddArgs is exactly that contract -- AddArgs advances
		// the counter by the number of names written here.
		n := qb.NextPos()
		placeholders := make([]string, len(filter.ExcludeDefNames))
		args := make([]any, len(filter.ExcludeDefNames))
		for i, name := range filter.ExcludeDefNames {
			placeholders[i] = d.placeholder(n + i)
			args[i] = name
		}
		qb.AddRaw(" AND def_name NOT IN (" + strings.Join(placeholders, ", ") + ")")
		qb.AddArgs(args...)
	}
	if filter.ErrorCode != "" {
		qb.AddCondition("error_code = %s", filter.ErrorCode)
	}
	if filter.ConcurrencyKey != "" {
		// Exact match on the text column, not the hash: the caller has the key
		// string. cleat#1172, and cheap only because cleat#1214 put the column
		// on the row -- before that this needed a join to concurrency_keys,
		// which is why the issue called it the larger half.
		qb.AddCondition("concurrency_key = %s", filter.ConcurrencyKey)
	}
	if filter.IDPrefix != "" {
		// `id` is text on all three dialects, so no cast. Case-sensitive: run
		// ids are lowercase-hex UUIDs, and an ILIKE here would widen the match
		// for no caller's benefit.
		qb.AddLikeCondition(idColumn, filter.IDPrefix+"%", false)
	}
	if !filter.StartedAfter.IsZero() {
		qb.AddCondition("created_at >= %s", filter.StartedAfter)
	}
	if !filter.StartedBefore.IsZero() {
		// Exclusive, so adjacent windows tile without a row on the boundary
		// appearing in both.
		qb.AddCondition("created_at < %s", filter.StartedBefore)
	}
	if filter.InputContains != "" {
		qb.AddLikeCondition(d.castExpr("input"), "%"+filter.InputContains+"%", true)
	}
	if filter.ErrorContains != "" {
		qb.AddLikeCondition("error_msg", "%"+filter.ErrorContains+"%", true)
	}
	if filter.ResultContains != "" {
		qb.AddLikeCondition(d.castExpr("result"), "%"+filter.ResultContains+"%", true)
	}
	applyQueryStateFilter(qb, d, filter.QueryState)
	applyQueryStateOperators(qb, d, filter)
	if filter.Search != "" {
		pattern := "%" + filter.Search + "%"
		n := qb.NextPos()
		// TWO COLUMNS, NOT FOUR, AND BOTH INDEXABLE. A disjunction is only as
		// indexable as its WORST branch, so ORing input and result -- JSONB
		// cast to text, which no index covers -- forced a sequential scan over
		// the whole filter. It dragged down error_msg with it, which has had a
		// pg_trgm GIN index (migrations/postgres/001_schema.sql) and could never be used from
		// here: the index existed, was maintained on every write, and returned
		// nothing to any Search.
		//
		// Both remaining columns are short text, so this is cheaper than the
		// old form on every dialect even where neither is indexed. On
		// PostgreSQL both now carry trigram indexes and the planner can take a
		// BitmapOr across them.
		//
		// PAYLOAD SEARCH IS NOW EXPLICIT: InputContains and ResultContains.
		// A general search box that silently scans every stored payload is a
		// trap -- the cost is invisible at the call site and grows with total
		// history, without bound, since both workflow-row retention flags
		// default to 0. Naming the expensive question is both faster and more
		// honest than hiding it inside the cheap one.
		qb.AddRaw(fmt.Sprintf("AND (%s OR %s)",
			d.likeExpr("error_msg", n, true),
			d.likeExpr("def_name", n+1, true)))
		qb.AddArgs(pattern, pattern)
	}
}

// applyQueryStateFilter appends the predicate for WorkflowFilter.QueryState: every pair is published by
// the run with exactly that value. cleat#3775. Nothing for an empty map.
//
// THE POSTGRESQL FORM IS THE CONTAINMENT OPERATOR, `query_state @> '{...}'::jsonb`, and not
// `query_state ->> 'key' = 'value'`, because only `@>` can use a GIN index on the column. There is none
// by default (see WorkflowFilter.QueryState); this is what lets an operator add one with no change to
// cleat. One document carries every pair, which is the AND of the equalities.
//
// THE INDEX NAME IS A COMMITMENT. docs/how-to/find-a-run.md tells operators to create it as
// idx_payloads_query_state. If cleat ever ships that index in a migration it MUST use the same name with
// CREATE INDEX IF NOT EXISTS, so an operator's copy is adopted rather than duplicated or refused
// (coordinator, 2026-11-14).
//
// MySQL has JSON_CONTAINS, which means the same for an object candidate. SQL Server has no containment
// operator, so it is one EXISTS over OPENJSON per pair (at most MaxQueryStateFilterPairs of them). The
// VALUE comparison carries an explicit binary collation: OPENJSON returns [value] in the database's
// default collation, which is case-insensitive, and a JSON value that differs only by case is a different
// value. The KEY needs none -- OPENJSON returns [key] as Latin1_General_BIN2 already (read from
// sys.dm_exec_describe_first_result_set on the test instance, 2026-11-13; an earlier draft of this
// function collated it too, and removing that left every test green because there was nothing to remove).
// What pins both is TestARunIsFoundByWhatItPublished: its "KEY that differs only by case" and "VALUE that
// differs only by case" cases each fail on SQL Server when the property they name is lost.
func applyQueryStateFilter(qb *QueryBuilder, d Dialect, pairs map[string]string) {
	if len(pairs) == 0 {
		return
	}
	switch d {
	case DialectPostgres, DialectMySQL:
		// encoding/json writes a map[string]string in key order and cannot fail on one.
		doc, _ := json.Marshal(pairs)
		n := qb.NextPos()
		if d == DialectPostgres {
			qb.AddRaw("AND query_state @> " + d.placeholder(n) + "::jsonb")
		} else {
			qb.AddRaw("AND JSON_CONTAINS(query_state, CAST(" + d.placeholder(n) + " AS JSON))")
		}
		qb.AddArgs(string(doc))
	case DialectMSSQL:
		keys := make([]string, 0, len(pairs))
		for k := range pairs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			n := qb.NextPos()
			qb.AddRaw(fmt.Sprintf("AND EXISTS (SELECT 1 FROM OPENJSON(query_state) WHERE [key] = %s AND [value] = %s COLLATE Latin1_General_100_BIN2)",
				d.placeholder(n), d.placeholder(n+1)))
			qb.AddArgs(k, pairs[k])
		}
	default:
		panic("unknown dialect: " + string(d))
	}
}

// applyQueryStateOperators appends the predicates for QueryStateNe, QueryStateIn and QueryStateNotIn
// (cleat#4541), one per key, in key order so the statement is stable. Nothing for an empty filter.
//
// WHAT "NOT" MEANS, AND WHY IT IS WRITTEN AS IT IS. `!=` and `not_in` are the COMPLEMENT of `=` and `in`:
// they select a run that never published the key as well as one that published a different value, so the
// count of the one and the count of the other add up to every run. That is a property a caller does
// arithmetic on (X-Total-Count), and the SQL has to be written to keep it, because the obvious
// `NOT (query_state @> '{...}')` does not: where query_state is NULL the containment is NULL, NOT NULL is
// NULL, and the run is silently dropped from BOTH sides. The column is nullable on all three dialects
// (decodeQueryState has a branch for it), so each negation here is over a value that cannot be NULL:
// COALESCE(..., false) on PostgreSQL and MySQL, and NOT EXISTS over OPENJSON on SQL Server, which is
// true for a NULL document because OPENJSON of NULL yields no rows.
//
// THE FORMS ARE THE EQUALITY FILTER'S, so the three dialects keep meaning the same thing and the PostgreSQL
// one keeps using a GIN index an operator added (idx_payloads_query_state): `in` is an OR of containments,
// which the planner can serve with a BitmapOr, and the negations are `NOT` over those and cannot use it. The
// comparison is exact and case-sensitive on every dialect, as it is for `=` (SQL Server's value comparison
// carries the same binary collation, here on the column side of an IN).
//
// One placeholder per value, never an interpolated list, and the numbers are written in the order the
// placeholders appear in the statement, because MySQL binds by appearance and the other two by number.
func applyQueryStateOperators(qb *QueryBuilder, d Dialect, f WorkflowFilter) {
	for _, k := range sortedStringKeys(f.QueryStateNe) {
		applyQueryStateMembership(qb, d, k, []string{f.QueryStateNe[k]}, true)
	}
	for _, k := range sortedSetKeys(f.QueryStateIn) {
		applyQueryStateMembership(qb, d, k, f.QueryStateIn[k], false)
	}
	for _, k := range sortedSetKeys(f.QueryStateNotIn) {
		applyQueryStateMembership(qb, d, k, f.QueryStateNotIn[k], true)
	}
}

func sortedStringKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedSetKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// applyQueryStateMembership appends "the run published key with one of values" (or, negated, "it did not").
// An empty set never reaches here: queryStateFilterError refuses it first (ErrQueryStateFilterEmptySet).
func applyQueryStateMembership(qb *QueryBuilder, d Dialect, key string, values []string, negate bool) {
	if len(values) == 0 {
		return
	}
	n := qb.NextPos()
	switch d {
	case DialectPostgres, DialectMySQL:
		terms := make([]string, len(values))
		args := make([]any, len(values))
		for i, v := range values {
			doc, _ := json.Marshal(map[string]string{key: v})
			if d == DialectPostgres {
				terms[i] = "query_state @> " + d.placeholder(n+i) + "::jsonb"
			} else {
				terms[i] = "JSON_CONTAINS(query_state, CAST(" + d.placeholder(n+i) + " AS JSON))"
			}
			args[i] = string(doc)
		}
		expr := strings.Join(terms, " OR ")
		if negate {
			falsy := "false"
			if d == DialectMySQL {
				falsy = "0"
			}
			qb.AddRaw("AND NOT COALESCE((" + expr + "), " + falsy + ")")
		} else {
			qb.AddRaw("AND (" + expr + ")")
		}
		qb.AddArgs(args...)
	case DialectMSSQL:
		holders := make([]string, len(values))
		args := make([]any, 0, len(values)+1)
		args = append(args, key)
		for i, v := range values {
			holders[i] = d.placeholder(n + 1 + i)
			args = append(args, v)
		}
		not := ""
		if negate {
			not = "NOT "
		}
		qb.AddRaw(fmt.Sprintf("AND %sEXISTS (SELECT 1 FROM OPENJSON(query_state) WHERE [key] = %s AND [value] COLLATE Latin1_General_100_BIN2 IN (%s))",
			not, d.placeholder(n), strings.Join(holders, ", ")))
		qb.AddArgs(args...)
	default:
		panic("unknown dialect: " + string(d))
	}
}

// queryStateFilterError is the check every store's ListWorkflows and CountWorkflows makes first.
func queryStateFilterError(filter WorkflowFilter) error {
	if filter.queryStateConditionCount() > MaxQueryStateFilterPairs {
		return ErrQueryStateFilterTooManyPairs
	}
	for _, set := range []map[string][]string{filter.QueryStateIn, filter.QueryStateNotIn} {
		for _, values := range set {
			if len(values) == 0 {
				return ErrQueryStateFilterEmptySet
			}
			if len(values) > MaxQueryStateFilterValues {
				return ErrQueryStateFilterTooManyValues
			}
		}
	}
	return nil
}

// queryStateFilterError is the PostgreSQL form: the same, plus the refusal under encryption.
func (s *PostgresStore) queryStateFilterError(filter WorkflowFilter) error {
	if err := queryStateFilterError(filter); err != nil {
		return err
	}
	if filter.HasQueryStateCondition() && s.encryption != nil && s.encryptSensitivePayloads {
		return ErrQueryStateFilterUnavailableUnderEncryption
	}
	return nil
}

// workflowListOrder is the sort the listing pages over, and it is a TOTAL
// order. That is the whole point of the `, id DESC`.
//
// `ORDER BY created_at DESC` alone is not a total order, and the ties are
// structural rather than rare: created_at defaults to now(), which in
// PostgreSQL is TRANSACTION START time, so every row written by one
// transaction shares a timestamp to the microsecond. Measured on a scratch
// database -- 2006 rows inserted in a few transactions carried 3 distinct
// created_at values.
//
// Paging an untotally-ordered set with LIMIT/OFFSET is unsound: the database
// may return tied rows in any order, and it is free to choose differently for
// the query that fetches page 1 and the query that fetches page 2. Demonstrated
// before this line existed -- page 1, insert one row, page 2, and a row from
// page 1 came back on page 2 while another was never returned at all.
//
// `id` is the primary key, so appending it makes the order total on every
// dialect at the cost of one more sort key.
//
// workflowListOrder takes idColumn for the same reason applyWorkflowFilters
// does -- "id" is ambiguous in PostgresStore's leases/payloads join form.
// created_at needs no such parameter: it exists only on workflow_leases, so
// it stays unambiguous in that join.
func workflowListOrder(idColumn string, asc bool) string {
	if asc {
		return "ORDER BY created_at ASC, " + idColumn + " ASC"
	}
	return "ORDER BY created_at DESC, " + idColumn + " DESC"
}

// listOrderError is the check every store's ListWorkflows makes about the order and the position it was asked for.
func listOrderError(filter WorkflowFilter) error {
	if filter.OrderState != "" || (filter.OrderBy != "" && filter.OrderBy != ListOrderCreatedAt) ||
		(filter.After != nil && (filter.After.StateSortValue != nil || filter.After.Shard != "")) {
		return ErrListOrderUnsupported
	}
	if filter.After != nil && filter.Offset > 0 {
		return ErrListCursorWithOffset
	}
	return nil
}

// applyWorkflowListAfter appends the keyset predicate for WorkflowFilter.After: the runs strictly after the
// position in the listing's order. It is applied with the paging and NOT with the filters, because the count that
// accompanies a page must not shrink as the pages go by.
//
// PostgreSQL and MySQL take a row-value comparison, `(created_at, id) < (a, b)`, which both plan as one range over
// an index on those two columns. SQL Server has no row constructors, so it is the expanded form. They mean the same
// thing: the comparison on id is the table's own collation, the same one ORDER BY uses, so the predicate and the order
// cannot disagree about which of two ids is later.
func applyWorkflowListAfter(qb *QueryBuilder, d Dialect, filter WorkflowFilter, idColumn string) {
	if filter.After == nil {
		return
	}
	op := "<"
	if filter.OrderAsc {
		op = ">"
	}
	n := qb.NextPos()
	switch d {
	case DialectPostgres, DialectMySQL:
		qb.AddRaw(fmt.Sprintf("AND (created_at, %s) %s (%s, %s)", idColumn, op, d.placeholder(n), d.placeholder(n+1)))
		qb.AddArgs(filter.After.CreatedAt, filter.After.ID)
	case DialectMSSQL:
		qb.AddRaw(fmt.Sprintf("AND (created_at %s %s OR (created_at = %s AND %s %s %s))",
			op, d.placeholder(n), d.placeholder(n), idColumn, op, d.placeholder(n+1)))
		qb.AddArgs(filter.After.CreatedAt, filter.After.ID)
	default:
		panic("unknown dialect: " + string(d))
	}
}

// clampWorkflowListLimit is the store's own ceiling, applied regardless of what
// a caller asks for. 0 means "unspecified", not "none".
func clampWorkflowListLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	if limit > 1000 {
		return 1000
	}
	return limit
}

// applyWorkflowListPaging appends the order and the limit/offset.
func applyWorkflowListPaging(qb *QueryBuilder, d Dialect, filter WorkflowFilter, idColumn string) {
	applyWorkflowListAfter(qb, d, filter, idColumn)
	qb.AddRaw(workflowListOrder(idColumn, filter.OrderAsc))
	limit := clampWorkflowListLimit(filter.Limit)
	if filter.Offset > 0 {
		qb.AddRaw(d.limitOffset(qb.NextPos(), qb.NextPos()+1, true))
		qb.AddArgs(limit, filter.Offset)
	} else {
		qb.AddRaw(d.limitOffset(qb.NextPos(), 0, false))
		qb.AddArgs(limit)
	}
}

// CountWorkflows returns how many rows ListWorkflows would return for the same
// filter with no limit. It exists so a caller can tell a full page from the end
// of the data -- GET /api/workflows previously returned at most 100 rows in a
// bare array, and nothing distinguished that from a tenant that has exactly
// 100 (cleat#1182).
//
// It shares applyWorkflowFilters with the listing rather than restating the
// predicate, so "the count and the page disagree" is not a state this code can
// reach. A count assembled separately from the query it describes is the same
// defect as a summary table maintained by hand from the documents it
// summarises.
func (s *PostgresStore) CountWorkflows(ctx context.Context, filter WorkflowFilter) (int, error) {
	if err := s.queryStateFilterError(filter); err != nil {
		return 0, err
	}
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return 0, fmt.Errorf("count workflows: begin: %w", err)
	}
	defer tx.Rollback()

	d := s.dialect
	// cleat#3245 Phase 3 step 3 piece F: joined with workflow_payloads, same
	// FROM clause as ListWorkflows below, so the two cannot disagree about
	// which rows match -- the whole point of sharing applyWorkflowFilters.
	qb := NewQueryBuilder(d, "SELECT COUNT(*) FROM workflow_leases l JOIN workflow_payloads p ON l.id = p.id WHERE 1=1")
	applyWorkflowFilters(qb, d, filter, "l.id")
	if filter.HasQueryStateCondition() {
		// The listing is scoped by row-level security alone; the published-state filter names its tenant in
		// the SQL as well (cleat#3740 is what a statement with only the policy under it did).
		qb.AddCondition("p.tenant_id = %s", s.tenantID)
	}

	query, args := qb.SQL()
	var n int
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count workflows: %w", err)
	}
	return n, tx.Commit()
}

// CountWorkflows: MySQL. Tenant scoping is an explicit predicate here, as it is
// in this store's ListWorkflows -- MySQL has no row-level security.
func (s *MySQLStore) CountWorkflows(ctx context.Context, filter WorkflowFilter) (int, error) {
	if err := queryStateFilterError(filter); err != nil {
		return 0, err
	}
	d := s.dialect
	qb := NewQueryBuilder(d, "SELECT COUNT(*) FROM workflow_instances WHERE tenant_id = ?")
	qb.AddArgs(s.tenantID)
	applyWorkflowFilters(qb, d, filter, "id")

	query, args := qb.SQL()
	var n int
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count workflows: %w", err)
	}
	return n, nil
}

// CountWorkflows: SQL Server.
func (s *MSSQLStore) CountWorkflows(ctx context.Context, filter WorkflowFilter) (int, error) {
	if err := queryStateFilterError(filter); err != nil {
		return 0, err
	}
	// beginTxWithContext, not bare s.db -- cleat#2210: a WithTenant copy must
	// run under its own tenant's SESSION_CONTEXT, not whatever the pool's
	// original connection happened to carry.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("count workflows: begin: %w", err)
	}
	defer tx.Rollback()

	d := s.dialect
	qb := NewQueryBuilder(d, "SELECT COUNT(*) FROM workflow_instances WHERE tenant_id = @p1")
	qb.AddArgs(s.tenantID)
	applyWorkflowFilters(qb, d, filter, "id")

	query, args := qb.SQL()
	var n int
	//nolint:gosec // G701: same false positive as ListWorkflows (mssql_deployment.go,
	// cleat#3246) -- query is built by applyWorkflowFilters via QueryBuilder, which only ever
	// writes placeholder syntax into the text; every filter value is bound through
	// qb.args/AddArgs. See that line's comment for the full per-field audit.
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count workflows: %w", err)
	}
	return n, nil
}
