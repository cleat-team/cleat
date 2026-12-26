package engine

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

var (
	ErrStateKeyNotDeclared                  = errors.New("state order key is not declared")
	ErrStateOrderUnavailableUnderEncryption = errors.New("state order is unavailable with --encrypt-sensitive-payloads")
	ErrStateOrderShardNotEligible           = errors.New("shard is not eligible for state order")
	ErrListReselectExhausted                = errors.New("selected runs disappeared; retry the listing")
)

// StateSortValue is the selected ordering value, before the final run read.
type StateSortValue struct {
	Absent bool
	Bytes  []byte
	IDRank int64
}

type StateOrderResolver interface {
	ResolveStateOrder(context.Context, WorkflowFilter, string) error
}

type StateOrderShardEligibility interface {
	ActiveStateOrderShardNames(context.Context) ([]string, error)
}

func ValidStateOrderKey(key string) bool { return sortableStateKeyPattern.MatchString(key) }

type stateListDB interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type stateListing struct {
	dialect Dialect
	tenant  string
	db      *sql.DB
	begin   func(context.Context) (*sql.Tx, error)
	scan    func(context.Context, *sql.Rows, WorkflowFilter) (WorkflowInstance, error)
	name    string
}

func (s *PostgresStore) stateListing() stateListing {
	return stateListing{dialect: s.dialect, tenant: s.tenantID, scan: s.scanStateListRow, begin: func(ctx context.Context) (*sql.Tx, error) {
		return s.beginTxWithRLSOptions(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	}}
}
func (s *MySQLStore) stateListing() stateListing {
	return stateListing{dialect: s.dialect, tenant: s.tenantID, db: s.db, scan: s.scanStateListRow}
}
func (s *MSSQLStore) stateListing() stateListing {
	return stateListing{dialect: s.dialect, tenant: s.tenantID, begin: s.beginTxWithContext, scan: s.scanStateListRow}
}
func (s *PostgresStore) ResolveStateOrder(ctx context.Context, f WorkflowFilter, key string) error {
	return s.stateListing().resolve(ctx, f, key)
}
func (s *MySQLStore) ResolveStateOrder(ctx context.Context, f WorkflowFilter, key string) error {
	return s.stateListing().resolve(ctx, f, key)
}
func (s *MSSQLStore) ResolveStateOrder(ctx context.Context, f WorkflowFilter, key string) error {
	return s.stateListing().resolve(ctx, f, key)
}

func (s stateListing) read(ctx context.Context, fn func(stateListDB) error) error {
	if s.begin == nil {
		return fn(s.db)
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s stateListing) resolve(ctx context.Context, f WorkflowFilter, key string) error {
	if !ValidStateOrderKey(key) {
		return ErrListOrderUnsupported
	}
	d := s.dialect
	columns := "SELECT 1"
	if d == DialectMSSQL {
		columns = "SELECT TOP (1) 1"
	}
	qb := NewQueryBuilder(d, columns+" FROM workflow_defs WHERE 1=1")
	qb.AddCondition("tenant_id = %s", s.tenant)
	switch d {
	case DialectPostgres:
		qb.AddCondition(`%s = ANY(sortable_state_keys)`, key)
	case DialectMySQL:
		qb.AddCondition(`(CONVERT(%s USING ascii) COLLATE ascii_bin) MEMBER OF (sortable_state_keys)`, key)
	case DialectMSSQL:
		qb.AddCondition(`EXISTS (SELECT 1 FROM OPENJSON(sortable_state_keys) WHERE CONVERT(varbinary(max),[value]) = CONVERT(varbinary(max),CONVERT(nvarchar(64),%s)))`, key)
	}
	if f.DefName != "" {
		qb.AddCondition("name = %s", f.DefName)
	}
	addStateListNames(qb, "name", "NOT IN", f.ExcludeDefNames)
	if d != DialectMSSQL {
		qb.AddRaw("LIMIT 1")
	}
	query, args := qb.SQL()
	err := s.read(ctx, func(db stateListDB) error {
		var found int
		return db.QueryRowContext(ctx, query, args...).Scan(&found)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %q requires --sortable-state-key on a visible definition", ErrStateKeyNotDeclared, key)
	}
	return err
}

func addStateListNames(qb *QueryBuilder, column, op string, values []string) {
	if len(values) == 0 {
		return
	}
	marks := make([]string, len(values))
	for i, value := range values {
		marks[i] = qb.d.placeholder(qb.NextPos())
		qb.AddArgs(value)
	}
	qb.AddRaw("AND " + column + " " + op + " (" + strings.Join(marks, ", ") + ")")
}

type stateCandidate struct {
	id     string
	value  StateSortValue
	source int
}

func (s stateListing) join(left, right string) string {
	if s.name != "" {
		return left + ` = ` + right + ` COLLATE pg_catalog."C"`
	}
	return left + " = " + right
}

func (s stateListing) arm(f WorkflowFilter, present, inclusive bool) *QueryBuilder {
	d := s.dialect
	direction, op := "DESC", "<"
	if f.OrderAsc {
		direction, op = "ASC", ">"
	}
	idOp := op
	if inclusive {
		idOp += "="
	}

	leasePredicates := f.Status != "" || f.ConcurrencyKey != "" || !f.StartedAfter.IsZero() || !f.StartedBefore.IsZero()
	payloadPredicates := f.DefName != "" || len(f.ExcludeDefNames) > 0 || f.ErrorCode != "" ||
		f.InputContains != "" || f.ResultContains != "" || f.ErrorContains != "" ||
		f.Search != "" || f.HasQueryStateCondition()
	id, from, tenant := "i.id", "workflow_instances i", "i.tenant_id"
	if present {
		id, from, tenant = "s.run_id", "workflow_state_sort s", "s.tenant_id"
	}
	if d == DialectPostgres {
		// The split tables are needed only for their run predicates. Leaving
		// an unused join in the absent arm can make every cursor page scan an
		// earlier prefix of that table even when the instance ID is bounded.
		if leasePredicates {
			from += " JOIN workflow_leases l ON " + s.join("l.id", id)
		}
		if payloadPredicates {
			from += " JOIN workflow_payloads p ON " + s.join("p.id", id)
		}
	} else if present && (leasePredicates || payloadPredicates) {
		from += " JOIN workflow_instances i ON i.id = s.run_id"
	}
	selectList := id
	if present {
		selectList = "s.run_id, s.sort_bytes"
	}
	qb := NewQueryBuilder(d, "SELECT "+selectList+" FROM "+from+" WHERE 1=1")
	qb.AddCondition(tenant+" = %s", s.tenant)
	if present {
		if d != DialectPostgres && (leasePredicates || payloadPredicates) {
			qb.AddCondition("i.tenant_id = %s", s.tenant)
		}
		qb.AddCondition("s.state_key = %s", f.OrderState)
	} else {
		probe := "NOT EXISTS (SELECT 1 FROM workflow_state_sort s WHERE s.tenant_id = " + tenant +
			" AND s.state_key = %s AND " + s.join("s.run_id", id)
		// The equality and the instance cursor imply this bound. Spell it out
		// for PostgreSQL's merge anti-join, which otherwise starts the projection
		// scan at its beginning on every absent page.
		if d == DialectPostgres && f.After != nil && f.After.StateSortValue.Absent {
			probe += " AND s.run_id " + idOp + " " + d.placeholder(qb.NextPos()+1)
			qb.AddCondition(probe+")", f.OrderState)
			qb.AddArgs(f.After.ID)
		} else {
			qb.AddCondition(probe+")", f.OrderState)
		}
	}
	applyWorkflowFilters(qb, d, f, id)
	if f.After != nil {
		if present {
			value := f.After.StateSortValue.Bytes
			if value == nil {
				value = []byte{}
			}
			n := qb.NextPos()
			first, second, third := d.placeholder(n), d.placeholder(n+1), d.placeholder(n+2)
			if d == DialectPostgres {
				qb.AddRaw(fmt.Sprintf("AND (s.sort_bytes, s.run_id) %s (%s, %s)", idOp, first, second))
				qb.AddArgs(value, f.After.ID)
			} else {
				qb.AddRaw(fmt.Sprintf("AND (s.sort_bytes %s %s OR (s.sort_bytes = %s AND s.run_id %s %s))", op, first, second, idOp, third))
				qb.AddArgs(value, value, f.After.ID)
			}
		} else if f.After.StateSortValue.Absent {
			qb.AddCondition(id+" "+idOp+" %s", f.After.ID)
		}
	}
	order := id + " " + direction
	if present {
		order = "s.sort_bytes " + direction + ", s.run_id " + direction
	}
	qb.AddRaw("ORDER BY " + order)
	qb.AddRaw(d.limitOffset(qb.NextPos(), 0, false))
	qb.AddArgs(clampWorkflowListLimit(f.Limit))
	return qb
}

func (s stateListing) candidates(ctx context.Context, f WorkflowFilter, inclusive bool) ([]stateCandidate, error) {
	limit := clampWorkflowListLimit(f.Limit)
	var out []stateCandidate
	seen := make(map[string]bool)
	// Fetch the full limit in the absent arm. Publication can change
	// between statements and make up to len(out) absent candidates duplicates.
	for _, present := range []bool{true, false} {
		if present && f.After != nil && f.After.StateSortValue.Absent {
			continue
		}
		query, args := s.arm(f, present, inclusive).SQL()
		err := s.read(ctx, func(db stateListDB) error {
			rows, err := db.QueryContext(ctx, query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for len(out) < limit && rows.Next() {
				var c stateCandidate
				c.value.Absent = !present
				dest := []any{&c.id}
				if present {
					dest = append(dest, &c.value.Bytes)
				}
				if err := rows.Scan(dest...); err != nil {
					return err
				}
				if !seen[c.id] {
					seen[c.id] = true
					out = append(out, c)
				}
			}
			return rows.Err()
		})
		if err != nil {
			return nil, err
		}
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

func (s stateListing) winners(ctx context.Context, f WorkflowFilter, ids []string, visit func(WorkflowInstance)) error {
	return s.read(ctx, func(db stateListDB) error {
		return s.readWinners(ctx, db, f, ids, visit)
	})
}

func (s stateListing) readWinners(ctx context.Context, db stateListDB, f WorkflowFilter, ids []string, visit func(WorkflowInstance)) error {
	cols, from, id, tenant := s.dialect.workflowInstanceColumns()+listedStateColumn(f.IncludeState, ""), "workflow_instances", "id", "tenant_id"
	if s.dialect == DialectPostgres {
		cols = postgresWorkflowListJoinColumns() + listedStateColumn(f.IncludeState, "p.")
		from, id, tenant = "workflow_leases l JOIN workflow_payloads p ON l.id = p.id", "l.id", "p.tenant_id"
	}
	qb := NewQueryBuilder(s.dialect, "SELECT "+cols+" FROM "+from+" WHERE 1=1")
	qb.AddCondition(tenant+" = %s", s.tenant)
	addStateListNames(qb, id, "IN", ids)
	query, args := qb.SQL()
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		wf, err := s.scan(ctx, rows, f)
		if err != nil {
			return err
		}
		visit(wf)
	}
	return rows.Err()
}

func stateListPositionError(f WorkflowFilter, sharded bool) error {
	if !ValidStateOrderKey(f.OrderState) || (f.OrderBy != "" && f.OrderBy != ListOrderCreatedAt) {
		return ErrListOrderUnsupported
	}
	if f.Offset != 0 {
		return fmt.Errorf("%w: state order requires cursor pagination; omit offset", ErrListOrderUnsupported)
	}
	if a := f.After; a != nil {
		if a.ID == "" || (a.Shard != "") != sharded || a.StateSortValue == nil || !a.CreatedAt.IsZero() {
			return ErrListOrderUnsupported
		}
		v := a.StateSortValue
		if len(v.Bytes) > 512 || (len(v.Bytes) > 0 && (v.Absent || v.Bytes[len(v.Bytes)-1] == 0)) {
			return ErrListOrderUnsupported
		}
	}
	return nil
}

func (s stateListing) list(ctx context.Context, f WorkflowFilter) ([]WorkflowInstance, error) {
	if err := stateListPositionError(f, false); err != nil {
		return nil, err
	}
	if err := s.resolve(ctx, f, f.OrderState); err != nil {
		return nil, err
	}
	return listStatePage(ctx, f, []stateListing{s})
}

func listStatePage(ctx context.Context, f WorkflowFilter, sources []stateListing) ([]WorkflowInstance, error) {
	limit := clampWorkflowListLimit(f.Limit)
	for range 3 {
		var selected []stateCandidate
		for i, s := range sources {
			inclusive := f.After != nil && s.name != "" && directedCompare(strings.Compare(s.name, f.After.Shard), f.OrderAsc) > 0
			local, err := s.candidates(ctx, f, inclusive)
			if err != nil {
				return nil, fmt.Errorf("select state order candidates on %q: %w", s.name, err)
			}
			for _, c := range local {
				c.source = i
				selected = append(selected, c)
			}
		}
		if len(sources) > 1 {
			slices.SortFunc(selected, func(a, b stateCandidate) int {
				if a.value.Absent != b.value.Absent {
					if a.value.Absent {
						return 1
					}
					return -1
				}
				order := bytes.Compare(a.value.Bytes, b.value.Bytes)
				if order == 0 {
					order = strings.Compare(a.id, b.id)
				}
				if order == 0 {
					order = strings.Compare(sources[a.source].name, sources[b.source].name)
				}
				return directedCompare(order, f.OrderAsc)
			})
		}
		// Every candidate after a shard's local prefix already has a full
		// page ahead of it, so only the local prefixes can supply winners.
		selected = selected[:min(limit, len(selected))]
		page, sizes, err := hydrateStatePage(f, selected, sources, func(i int, ids []string, visit func(WorkflowInstance)) error {
			return sources[i].winners(ctx, f, ids, visit)
		})
		if err != nil {
			return nil, err
		}
		if sizes == nil {
			continue
		}
		if f.AfterStateOrderRead != nil {
			if err := f.AfterStateOrderRead(ctx); err != nil {
				return nil, err
			}
		}
		if err := statePageBudget(f, sizes); err != nil {
			return nil, err
		}
		return page, nil
	}
	return nil, ErrListReselectExhausted
}

func hydrateStatePage(f WorkflowFilter, selected []stateCandidate, sources []stateListing, read func(int, []string, func(WorkflowInstance)) error) ([]WorkflowInstance, []int, error) {
	var page []WorkflowInstance
	if len(selected) > 0 {
		page = make([]WorkflowInstance, len(selected))
	}
	// Hydration is batched by source. Record bytes by page position and
	// keep scanning for missing winners even after crossing the budget.
	sizes := make([]int, len(selected))
	retained, found := 0, 0
	for i, s := range sources {
		positions := make(map[string]int)
		var ids []string
		for pos, c := range selected {
			if c.source == i {
				positions[c.id] = pos
				ids = append(ids, c.id)
			}
		}
		if len(ids) == 0 {
			continue
		}
		err := read(i, ids, func(wf WorkflowInstance) {
			pos, ok := positions[wf.ID]
			if !ok {
				return
			}
			delete(positions, wf.ID)
			found++
			wf.ListSortValue = &selected[pos].value
			wf.ListShard = s.name
			sizes[pos] = queryStateBytes(wf.State)
			if f.MaxStateBytes > 0 && retained+sizes[pos] > f.MaxStateBytes {
				wf.State = nil
			} else {
				retained += sizes[pos]
			}
			page[pos] = wf
		})
		if err != nil {
			return nil, nil, fmt.Errorf("hydrate state order winners on %q: %w", s.name, err)
		}
	}
	if found != len(selected) {
		return nil, nil, nil
	}
	return page, sizes, nil
}

func statePageBudget(f WorkflowFilter, sizes []int) error {
	total := 0
	for pos, size := range sizes {
		total += size
		if f.MaxStateBytes > 0 && total > f.MaxStateBytes {
			return &ListedStateTooLargeError{Limit: f.MaxStateBytes, Runs: pos + 1}
		}
	}
	return nil
}

func directedCompare(order int, asc bool) int {
	if asc {
		return order
	}
	return -order
}

// StateOrderMarkerIdentity identifies the pool shared by tenant-scoped PostgreSQL stores.
func (s *PostgresStore) StateOrderMarkerIdentity() *sql.DB { return s.db }
