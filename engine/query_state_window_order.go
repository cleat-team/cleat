package engine

// Ordered windows group absent values last before applying direction to the
// value and ID comparisons. PostgreSQL ranks IDs in the database's native
// collation. The lookahead row can shift ranks but preserves their relative
// order and is never included among the examined candidates.

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
)

func (s *PostgresStore) searchOrderedStateWindow(ctx context.Context, f WorkflowFilter, window int) (*QueryStateWindowResult, error) {
	listing := s.stateListing()
	for range 3 {
		res := &QueryStateWindowResult{Window: window}
		var sizes []int
		err := listing.read(ctx, func(db stateListDB) error {
			declared, err := s.stateWindowDeclarations(ctx, db, f.OrderState)
			if err != nil {
				return err
			}
			selected, err := s.orderedStateWindowCandidates(ctx, db, f, res, declared)
			if err != nil {
				return err
			}
			res.Matched = len(selected)
			start, end := pageBounds(res.Matched, f.Offset, clampWorkflowListLimit(f.Limit))
			res.Runs, sizes, err = hydrateStatePage(f, selected[start:end], []stateListing{listing}, func(_ int, ids []string, visit func(WorkflowInstance)) error {
				return listing.readWinners(ctx, db, f, ids, visit)
			})
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("ordered query-state window: %w", err)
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
		return res, nil
	}
	return nil, ErrListReselectExhausted
}

type stateWindowDefinition struct {
	name    sql.NullString
	version sql.NullInt64
}

func (s *PostgresStore) stateWindowDeclarations(ctx context.Context, db stateListDB, key string) (map[stateWindowDefinition]struct{}, error) {
	rows, err := db.QueryContext(ctx, "SELECT name, version FROM workflow_defs WHERE tenant_id = $1 AND $2 = ANY(sortable_state_keys)", s.tenantID, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	declared := make(map[stateWindowDefinition]struct{})
	for rows.Next() {
		var def stateWindowDefinition
		if err := rows.Scan(&def.name, &def.version); err != nil {
			return nil, err
		}
		declared[def] = struct{}{}
	}
	return declared, rows.Err()
}

func (s *PostgresStore) orderedStateWindowCandidates(ctx context.Context, db stateListDB, f WorkflowFilter, res *QueryStateWindowResult, declared map[stateWindowDefinition]struct{}) ([]stateCandidate, error) {
	qb := s.stateWindowCandidates(f, "l.id, p.query_state, p.def_name, p.def_version, l.created_at", res.Window)
	query, args := qb.SQL()
	rows, err := db.QueryContext(ctx, "SELECT c.id, c.query_state, c.def_name, c.def_version, row_number() OVER (ORDER BY c.id) FROM ("+
		query+") c "+workflowListOrder("c.id", false), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var matched []stateCandidate
	hasCondition := f.HasQueryStateCondition()
	for rows.Next() {
		if res.Scanned == res.Window {
			res.Exhausted = true
			break
		}
		var c stateCandidate
		var raw sql.NullString
		var def stateWindowDefinition
		var rank int64
		if err := rows.Scan(&c.id, &raw, &def.name, &def.version, &rank); err != nil {
			return nil, err
		}
		res.Scanned++
		doc, err := s.openQueryStateRaw(raw)
		if err != nil {
			res.Unreadable++
			continue
		}
		if hasCondition && !holdsEveryCondition(renderQueryState(doc), f) {
			continue
		}
		c.value.Absent = true
		if _, ok := declared[def]; ok && len(c.id) <= 1024 {
			c.value = extractStateSortValue(doc[f.OrderState])
		}
		c.value.IDRank = rank
		matched = append(matched, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(matched, func(a, b stateCandidate) int {
		if a.value.Absent != b.value.Absent {
			if a.value.Absent {
				return 1
			}
			return -1
		}
		order := bytes.Compare(a.value.Bytes, b.value.Bytes)
		if order == 0 {
			order = cmp.Compare(a.value.IDRank, b.value.IDRank)
		}
		return directedCompare(order, f.OrderAsc)
	})
	return matched, nil
}

func extractStateSortValue(raw json.RawMessage) StateSortValue {
	var value string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return StateSortValue{Absent: true}
	}
	// The projection cuts bytes, including when the cut splits a rune.
	return StateSortValue{Bytes: bytes.TrimRight([]byte(value[:min(len(value), 512)]), "\x00")}
}
