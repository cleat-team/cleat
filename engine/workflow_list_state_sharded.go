package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
)

// PostgreSQL 16, 17, and 18 deparse the documented CHECK identically.
const stateOrderIDConstraint = `CHECK ((id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}(\.c[0-9]+\.[0-9a-f]{12})?$'::text))`

func (s *PostgresStore) checkStateOrderCatalog(ctx context.Context, name string) error {
	return s.stateListing().read(ctx, func(db stateListDB) error {
		for _, column := range [][2]string{{"workflow_instances", "id"}, {"workflow_state_sort", "run_id"}} {
			var collation string
			var eligible bool
			err := db.QueryRowContext(ctx, `
     SELECT COALESCE((SELECT n.nspname || '.' || c.collname
       FROM pg_attribute a JOIN pg_collation c ON a.attcollation=c.oid
       JOIN pg_namespace n ON c.collnamespace=n.oid
       WHERE a.attrelid=to_regclass($1) AND a.attname=$2 AND NOT a.attisdropped),'missing'),
       EXISTS(SELECT 1 FROM pg_attribute a WHERE a.attrelid=to_regclass($1) AND a.attname=$2
       AND NOT a.attisdropped AND a.attcollation IN ('pg_catalog."C"'::regcollation,'pg_catalog."POSIX"'::regcollation))`, column[0], column[1]).Scan(&collation, &eligible)
			if err != nil {
				return err
			}
			if !eligible {
				return fmt.Errorf("%w: shard %q column %s.%s uses %s; use ALTER COLUMN with COLLATE \"C\"", ErrStateOrderShardNotEligible, name, column[0], column[1], collation)
			}
		}
		var canonical, validated bool
		err := db.QueryRowContext(ctx, `
   SELECT contype='c' AND conislocal AND conparentid=0 AND coninhcount=0 AND NOT connoinherit
      AND COALESCE((to_jsonb(c)->>'conenforced')::boolean,true)
      AND pg_get_constraintdef(oid) COLLATE pg_catalog."C"=
          CASE WHEN convalidated THEN $1 ELSE $1 || ' NOT VALID' END, convalidated
   FROM pg_constraint c
   WHERE conrelid=to_regclass('workflow_instances') AND conname='workflow_instances_id_shape_v1'`, stateOrderIDConstraint).Scan(&canonical, &validated)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("%w: shard %q is missing workflow_instances_id_shape_v1; ADD the canonical CHECK NOT VALID, then run VALIDATE CONSTRAINT", ErrStateOrderShardNotEligible, name)
		case err != nil:
			return err
		case !canonical:
			return fmt.Errorf("%w: shard %q has a noncanonical workflow_instances_id_shape_v1; DROP CONSTRAINT, ADD the canonical CHECK NOT VALID, then run VALIDATE CONSTRAINT", ErrStateOrderShardNotEligible, name)
		case !validated:
			return fmt.Errorf("%w: shard %q has an unvalidated workflow_instances_id_shape_v1; run VALIDATE CONSTRAINT", ErrStateOrderShardNotEligible, name)
		}
		return nil
	})
}

func (s *ShardedStore) ResolveStateOrder(ctx context.Context, f WorkflowFilter, key string) error {
	found := false
	for _, sh := range s.Shards() {
		resolver, ok := sh.Store.(StateOrderResolver)
		if !ok {
			return fmt.Errorf("shard %q cannot read sortable state declarations", sh.Config.Name)
		}
		err := resolver.ResolveStateOrder(ctx, f, key)
		switch {
		case err == nil:
			found = true
		case errors.Is(err, ErrStateKeyNotDeclared):
		default:
			return fmt.Errorf("shard %q: %w", sh.Config.Name, err)
		}
	}
	if !found {
		return fmt.Errorf("%w: %q requires --sortable-state-key on a visible definition", ErrStateKeyNotDeclared, key)
	}
	return nil
}

func (s *ShardedStore) stateOrderSources(ctx context.Context) ([]stateListing, error) {
	shards := s.Shards()
	seen := make(map[string]bool, len(shards))
	for _, sh := range shards {
		name := sh.Config.Name
		if name == "" || seen[name] {
			return nil, fmt.Errorf("%w: shard names must be nonempty and unique; check shard configuration for %q", ErrStateOrderShardNotEligible, name)
		}
		seen[name] = true
	}
	sources := make([]stateListing, 0, len(shards))
	for _, sh := range shards {
		pg, ok := sh.Store.(*PostgresStore)
		if !ok {
			return nil, fmt.Errorf("%w: shard %q requires PostgreSQL", ErrStateOrderShardNotEligible, sh.Config.Name)
		}
		if pg.SealsQueryState() {
			return nil, ErrStateOrderUnavailableUnderEncryption
		}
		if err := pg.checkStateOrderCatalog(ctx, sh.Config.Name); err != nil {
			return nil, fmt.Errorf("check state order catalog: %w", err)
		}
		source := pg.stateListing()
		source.name = sh.Config.Name
		sources = append(sources, source)
	}
	return sources, nil
}

func (s *ShardedStore) ActiveStateOrderShardNames(ctx context.Context) ([]string, error) {
	sources, err := s.stateOrderSources(ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(sources))
	for _, source := range sources {
		names = append(names, source.name)
	}
	return names, nil
}

func (s *ShardedStore) listByState(ctx context.Context, f WorkflowFilter) ([]WorkflowInstance, error) {
	if err := queryStateFilterError(f); err != nil {
		return nil, err
	}
	if err := stateListPositionError(f, true); err != nil {
		return nil, err
	}
	if err := s.ResolveStateOrder(ctx, f, f.OrderState); err != nil {
		return nil, err
	}
	sources, err := s.stateOrderSources(ctx)
	if err != nil {
		return nil, err
	}
	if f.After != nil && !slices.ContainsFunc(sources, func(source stateListing) bool { return source.name == f.After.Shard }) {
		return nil, ErrListOrderUnsupported
	}
	return listStatePage(ctx, f, sources)
}
