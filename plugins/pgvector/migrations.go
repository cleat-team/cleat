package pgvector

import "github.com/cleat-team/cleat/plugin"

// dialectSpecific is the reason both migrations carry plugin.Migration's
// DialectSpecific field: pgvector's vector type exists only on PostgreSQL, so
// there is no MySQL or SQL Server arm to write. Init refuses those dialects
// and issues no statement, which is the proof cmd/cleat-worker's
// TestEveryLinkedPluginSupportsEveryDialectTheWorkerRunsOn accepts in place of
// an arm (cleat#3890).
const dialectSpecific = "PostgreSQL only: pgvector's vector type exists only there; " +
	"Init refuses other dialects and issues no statement (cleat#3890)."

// Migrations returns the database schema for pgvector collections and
// embeddings. Tables are idempotent (IF NOT EXISTS) and safe to run
// multiple times.
//
// NO MIGRATION NAMES THE `vector` TYPE, and that is the design rather than an
// omission. Version 1 used to declare `embedding vector(1536)`, which is a
// fatal statement on every PostgreSQL without the extension -- the reason this
// plugin could not be linked into cmd/cleat-worker (cleat#3890). The embedding
// is a REAL[] now; the extension, when present, is used at query time by a cast
// (`embedding::vector(N)`) and by a per-collection index built from Init
// (vector_schema.go), neither of which a migration can do: the runner splits a
// migration on every semicolon and cannot branch on the extension, and the
// production runtime role owns no table, so an ALTER at run time would be
// refused (docs/design/plugin-database-handle.md).
func (p *Plugin) Migrations() []plugin.Migration {
	return []plugin.Migration{
		{
			Version: 1,
			// Edited in place: `embedding vector(1536)` became `embedding REAL[]`.
			// Left alone, version 1 is the fatal statement on every fresh
			// database. No shipped worker ever ran it, because the plugin was not
			// linked (cmd/cleat-worker/main.go), so there is no database whose
			// recorded version 1 has a different shape other than a custom
			// binary's, and version 2 converts that one.
			Up: `
				CREATE TABLE IF NOT EXISTS pgvector_collections (
					id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
					name               TEXT NOT NULL UNIQUE,
					dimensions         INTEGER NOT NULL DEFAULT 1536,
					embedding_provider TEXT NOT NULL DEFAULT '',
					embedding_model    TEXT NOT NULL DEFAULT '',
					created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
					updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
				);

				CREATE TABLE IF NOT EXISTS pgvector_embeddings (
					id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
					tenant_id       UUID NOT NULL,
					collection_id   UUID NOT NULL REFERENCES pgvector_collections(id) ON DELETE CASCADE,
					external_id     TEXT NOT NULL DEFAULT '',
					content         TEXT NOT NULL DEFAULT '',
					metadata        JSONB NOT NULL DEFAULT '{}',
					embedding       REAL[],
					created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
					updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
					UNIQUE (tenant_id, collection_id, external_id)
				);

				CREATE INDEX IF NOT EXISTS idx_pgvector_embeddings_tenant_collection
					ON pgvector_embeddings (tenant_id, collection_id);

				CREATE INDEX IF NOT EXISTS idx_pgvector_embeddings_external_id
					ON pgvector_embeddings (tenant_id, collection_id, external_id);
			`,
			Down: `
				DROP TABLE IF EXISTS pgvector_embeddings;
				DROP TABLE IF EXISTS pgvector_collections;
			`,
			// pgvector_collections is NOT here: it carries no tenant_id, so a
			// policy on cleat.tenant_row_is_visible(tenant_id) would fail the
			// migration on "column tenant_id does not exist". Collections are
			// global by construction -- `name TEXT NOT NULL UNIQUE` is unique
			// across the deployment, not per tenant -- and the per-tenant
			// thing is the embedding.
			//
			// pgvector_embeddings qualifies: every statement this plugin
			// issues against it already names tenant_id, and it runs no
			// background sweep, which is the condition the field's own doc
			// sets. The policy is a backstop behind those WHERE clauses
			// rather than a replacement for them. cleat#1277, cleat#1512.
			TenantScoped:    []string{"pgvector_embeddings"},
			DialectSpecific: dialectSpecific,
		},
		{
			Version: 2,
			// Converts a database whose version 1 ran BEFORE version 1 became
			// REAL[] (a custom binary that linked the plugin): `vector(1536)` to
			// REAL[], row contents intact. On a fresh database the column is
			// already REAL[] and this changes nothing.
			//
			// The CHECK is NOT VALID so that an old-version-1 row holding
			// dimensions = 0 (the old default path could write one) cannot make
			// this migration fatal; Init refuses a collection whose stored
			// dimensions are outside the range instead (vector_schema.go).
			// 16000 is the largest dimension the vector type accepts.
			//
			// An operator's OWN hnsw or ivfflat index on an old version 1's
			// embedding column makes the type change fail, because it rebuilds
			// every index on the column; docs/how-to/use-plugins.md tells such an
			// operator to drop it first.
			Up: `
				ALTER TABLE pgvector_embeddings
					ALTER COLUMN embedding TYPE REAL[] USING embedding::real[];

				ALTER TABLE pgvector_collections
					ADD CONSTRAINT pgvector_collections_dimensions_range
					CHECK (dimensions BETWEEN 1 AND 16000) NOT VALID
			`,
			// Leaves REAL[]: converting back to vector(1536) would be the fatal
			// statement this migration exists to remove.
			Down: `
				ALTER TABLE pgvector_collections
					DROP CONSTRAINT IF EXISTS pgvector_collections_dimensions_range
			`,
			DialectSpecific: dialectSpecific,
		},
	}
}
