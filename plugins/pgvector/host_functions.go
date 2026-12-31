package pgvector

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

// RegisterHostFunctions registers workflow-callable functions on the scoped
// function registry. The plugin name is implicit -- each plugin gets its own
// scope, so function names need not be globally unique.
func (p *Plugin) RegisterHostFunctions(scope plugin.FuncRegistry) error {
	if scope == nil {
		return fmt.Errorf("pgvector: nil function registry")
	}
	if err := scope.Register(plugin.FuncOptions{
		Name: "search",
		// Idempotent -- a search writes nothing. NOT stable: it reads a mutable
		// index, and any insert between the original call and the replay
		// changes the result set. cleat#1318.
		Idempotent:        true,
		SameValueOnReplay: false,
	}, p.search); err != nil {
		return err
	}
	if err := scope.Register(plugin.FuncOptions{Name: "upsert"}, p.upsert); err != nil {
		return err
	}
	// Not Idempotent, for upsert's reason: it writes, and a replay serves the
	// recorded ids rather than writing again. One call and one history event
	// for a document's chunks, where upsert is one per chunk (cleat#3890).
	if err := scope.Register(plugin.FuncOptions{Name: "upsert_batch"}, p.upsertBatch); err != nil {
		return err
	}
	// NOT Idempotent, and the flag's name is why it once was. Idempotent is
	// read by the engine's REPLAY path: a function marked so has its recorded
	// output DISCARDED and is called live again on every replay
	// (engine/plugins.go). That needs "returns the same value on replay", and
	// the flag says "safe to re-invoke" -- two different properties, and this
	// function has neither.
	//
	// It runs `DELETE FROM pgvector_embeddings`. Idempotent in the HTTP sense
	// (deleting twice leaves the same end state) and re-executed on every
	// replay, so a replay re-deletes rows the workflow may legitimately have
	// re-created since. cleat#1318.
	if err := scope.Register(plugin.FuncOptions{Name: "delete"}, p.delete); err != nil {
		return err
	}
	return nil
}

// ---- Input/output types ----

type searchInput struct {
	Collection  string    `json:"collection"`
	QueryVector []float64 `json:"query_vector,omitempty"`
	TopK        int       `json:"top_k,omitempty"`
	// Filter is a JSON object of metadata keys to match, applied as JSONB
	// containment (`metadata @> filter`, cleat#3889): a row is returned only if
	// every top-level key is present in its metadata with a contained value.
	// Scalars compare by JSON equality (1 matches 1.0), arrays by element
	// containment and nested objects by containment. An absent, null or empty
	// filter applies nothing. Anything that is not a JSON object is refused with
	// a readable error; it used to fail the whole input's decode with a Go type
	// error. A non-empty OBJECT is what used to be ignored.
	//
	// RAW, not a map: a map[string]any would decode 12345678901234567890 to a
	// float64 and re-marshal it as 12345678901234567000, a filter for a
	// different number than the caller wrote (the cleat#1622 class).
	Filter      json.RawMessage `json:"filter,omitempty"`
	IncludeMeta bool            `json:"include_meta,omitempty"`
}

type searchOutput struct {
	Results []searchResult `json:"results"`
}

type searchResult struct {
	ID         string         `json:"id"`
	ExternalID string         `json:"external_id,omitempty"`
	Content    string         `json:"content,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
	Score      float64        `json:"score"`
}

type upsertInput struct {
	Collection string `json:"collection"`
	ExternalID string `json:"external_id,omitempty"`
	Content    string `json:"content,omitempty"`
	// Metadata is raw for the same reason searchInput.Filter is: a search with
	// the filter {"n":12345678901234567890} must be able to find a row this
	// plugin wrote with that metadata, and a map would have stored the
	// respelled number.
	Metadata  json.RawMessage `json:"metadata,omitempty"`
	Embedding []float64       `json:"embedding,omitempty"`
}

type upsertOutput struct {
	ID string `json:"id"`
}

// maxBatchItems bounds one upsert_batch statement: 4 bind parameters per item
// plus one, 4001 at the cap, under the protocol's 65535. The request limit
// binds first in practice: a plugin_call input is capped at 2 MiB, which is
// about 60 items of 1536 dimensions (docs/how-to/use-plugins.md).
const maxBatchItems = 1000

type upsertBatchInput struct {
	Collection string            `json:"collection"`
	Items      []upsertBatchItem `json:"items"`
}

type upsertBatchItem struct {
	ExternalID string          `json:"external_id"`
	Content    string          `json:"content,omitempty"`
	Metadata   json.RawMessage `json:"metadata,omitempty"`
	Embedding  []float64       `json:"embedding,omitempty"`
}

type upsertBatchOutput struct {
	// IDs are the row ids in the order of the input items.
	IDs []string `json:"ids"`
}

type deleteInput struct {
	Collection string `json:"collection"`
	ID         string `json:"id,omitempty"`
	ExternalID string `json:"external_id,omitempty"`
}

type deleteOutput struct {
	Deleted int `json:"deleted"`
}

// metadataObject validates a raw JSON metadata value and returns its original
// text. present is false for an absent or null value. A JSON object (decoded
// with UseNumber, nothing trailing) is present and its text is returned
// UNCHANGED, so digits a float64 cannot hold survive to the database. Anything
// else is an error. The caller names the field in its own message.
func metadataObject(raw json.RawMessage) (text string, present bool, err error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return "", false, errNotAnObject
	}
	if _, err := dec.Token(); err == nil || !errors.Is(err, io.EOF) {
		return "", false, errNotAnObject
	}
	return string(trimmed), true, nil
}

var errNotAnObject = errors.New("not a JSON object")

// metadataFilterText returns the text of the filter to apply, or "" for none.
// An object with no keys applies nothing, so it takes the same path as an
// absent filter and the statement is byte-identical to the unfiltered one.
func metadataFilterText(raw json.RawMessage) (string, error) {
	text, present, err := metadataObject(raw)
	if err != nil {
		return "", fmt.Errorf("pgvector: filter must be a JSON object of metadata keys to match")
	}
	if !present {
		return "", nil
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &obj) == nil && len(obj) == 0 {
		return "", nil
	}
	return text, nil
}

// ---- Host functions ----

// lookupCollection resolves a collection for a call that stores or compares
// vectors, and refuses one that cannot be used: a stored dimension outside
// 1..16000 (an old-version-1 row may hold 0, and a cast to vector(0) would fail
// with a raw error) or a recorded conflict. Both refusals run before any cast.
func (p *Plugin) lookupCollection(ctx context.Context, name string) (uuid.UUID, int, error) {
	var collectionID uuid.UUID
	var dimensions int
	err := plugin.ScanRow(p.db.QueryRow(ctx, `
		SELECT id, dimensions
		FROM pgvector_collections
		WHERE name = $1
	`, name), &collectionID, &dimensions)
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, 0, fmt.Errorf("pgvector: collection not found: %s", name)
	}
	if err != nil {
		return uuid.Nil, 0, fmt.Errorf("pgvector: lookup collection: %w", err)
	}
	if dimensions < 1 || dimensions > maxDimensions {
		return uuid.Nil, 0, fmt.Errorf("pgvector: collection %q is refused: its stored dimensions are %d, outside 1..%d",
			name, dimensions, maxDimensions)
	}
	if why, bad := p.conflictFor(name); bad {
		return uuid.Nil, 0, fmt.Errorf("pgvector: collection %q is refused until the worker restarts: %s", name, why)
	}
	return collectionID, dimensions, nil
}

// checkVector validates a caller's vector: every element finite and within
// float32 range (the column is REAL, and 1e39 fails with a raw 22003), and the
// length the collection stores. what names the vector in the message.
func checkVector(v []float64, what, collection string, dimensions int) error {
	for i, f := range v {
		if math.IsNaN(f) || math.IsInf(f, 0) || math.Abs(f) > math.MaxFloat32 {
			return fmt.Errorf("pgvector: %s element %d is %v; every element must be finite and within float32 range", what, i, f)
		}
	}
	if len(v) != dimensions {
		return fmt.Errorf("pgvector: collection %q stores %d-dimensional embeddings; this %s has %d",
			collection, dimensions, what, len(v))
	}
	return nil
}

// checkFinite is checkVector's range half, run before the collection lookup.
func checkFinite(v []float64, what string) error {
	for i, f := range v {
		if math.IsNaN(f) || math.IsInf(f, 0) || math.Abs(f) > math.MaxFloat32 {
			return fmt.Errorf("pgvector: %s element %d is %v; every element must be finite and within float32 range", what, i, f)
		}
	}
	return nil
}

// search performs a vector similarity search on the given collection. It finds
// the top-k nearest neighbor vectors by cosine distance, restricted to rows
// whose metadata contains the filter when one is given (cleat#3889). It is
// registered Idempotent but NOT SameValueOnReplay: it reads a mutable index, so
// a replay serves the recorded result and does not search again.
func (p *Plugin) search(ctx context.Context, inputJSON string) (string, error) {
	if err := p.refuseDialect(); err != nil {
		return "", err
	}
	cc := plugin.CallContextFromContext(ctx)
	if cc == nil || cc.TenantID == "" {
		return "", fmt.Errorf("pgvector: no tenant context")
	}

	var input searchInput
	if err := json.Unmarshal([]byte(inputJSON), &input); err != nil {
		return "", fmt.Errorf("pgvector: invalid input: %w", err)
	}
	if input.Collection == "" {
		return "", fmt.Errorf("pgvector: collection is required")
	}
	if input.TopK <= 0 {
		input.TopK = 10
	}
	// hnsw.ef_search accepts at most 1000, and an unbounded LIMIT was never a
	// feature. Refused, not clamped: a caller asking for 5000 would otherwise
	// get fewer rows than it asked for without being told.
	if input.TopK > maxTopK {
		return "", fmt.Errorf("pgvector: top_k %d is above the maximum of %d", input.TopK, maxTopK)
	}
	// Validated before the collection lookup, so a refused filter runs no query.
	filterText, err := metadataFilterText(input.Filter)
	if err != nil {
		return "", err
	}
	if err := checkFinite(input.QueryVector, "query_vector"); err != nil {
		return "", err
	}

	collectionID, dimensions, err := p.lookupCollection(ctx, input.Collection)
	if err != nil {
		return "", err
	}

	var results []searchResult
	if len(input.QueryVector) > 0 {
		version, err := p.requireVector(ctx)
		if err != nil {
			return "", err
		}
		if err := checkVector(input.QueryVector, "query_vector", input.Collection, dimensions); err != nil {
			return "", err
		}
		results, err = p.vectorSearch(ctx, cc.TenantID, collectionID, dimensions, version, input, filterText)
		if err != nil {
			return "", p.dimensionRefusal(err, input.Collection)
		}
	} else {
		// No query vector: return most recently added embeddings. Needs no extension.
		args := []any{cc.TenantID, collectionID, input.TopK}
		filterClause := ""
		if filterText != "" {
			filterClause = " AND e.metadata @> $4::jsonb"
			args = append(args, filterText)
		}
		rows, err := p.db.Query(ctx, `
			SELECT e.id, e.external_id, e.content, e.metadata, 0.0 AS score
			FROM pgvector_embeddings e
			WHERE e.tenant_id = $1 AND e.collection_id = $2`+filterClause+`
			ORDER BY e.created_at DESC
			LIMIT $3
		`, args...)
		if err != nil {
			return "", fmt.Errorf("pgvector: search: %w", err)
		}
		results, err = scanResults(rows, input.IncludeMeta)
		if err != nil {
			return "", err
		}
	}

	if results == nil {
		results = []searchResult{}
	}

	output := searchOutput{Results: results}
	outJSON, err := json.Marshal(output)
	if err != nil {
		return "", fmt.Errorf("pgvector: marshal output: %w", err)
	}
	return string(outJSON), nil
}

// vectorSearch runs the cosine query in one transaction so the two settings it
// needs apply to it and to nothing else (set_config's third argument, true, is
// transaction-local):
//
//   - hnsw.ef_search = max(top_k, 40). The index returns at most ef_search
//     candidates and RLS and the metadata filter discard rows after it, so a
//     top_k above the default 40 would return fewer than asked for.
//   - hnsw.iterative_scan = strict_order, pgvector >= 0.8.0: the index keeps
//     scanning until LIMIT rows survive the filters, which is what lets a small
//     tenant sharing a collection with a large one still get top_k rows.
//
// The query casts the stored REAL[] to vector(N) and the collection id is a
// literal, so the planner can prove the per-collection partial index's
// predicate. The cast also checks every row it scans against N.
func (p *Plugin) vectorSearch(ctx context.Context, tenantID string, collectionID uuid.UUID, dimensions int, version string,
	input searchInput, filterText string) ([]searchResult, error) {
	tx, err := p.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("pgvector: search: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	ef := defaultEfSearch
	if input.TopK > ef {
		ef = input.TopK
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('hnsw.ef_search', $1, true)`, strconv.Itoa(ef)); err != nil {
		return nil, fmt.Errorf("pgvector: search: %w", err)
	}
	if extAtLeast(version, iterativeScanVersion) && !p.iterativeScanOff {
		if _, err := tx.Exec(ctx, `SELECT set_config('hnsw.iterative_scan', 'strict_order', true)`); err != nil {
			return nil, fmt.Errorf("pgvector: search: %w", err)
		}
	}

	// $4 is the filter in both branches of search, so the metadata predicate has
	// one shape (cleat#3889).
	args := []any{tenantID, input.TopK, vectorLiteral(input.QueryVector)}
	filterClause := ""
	if filterText != "" {
		filterClause = " AND e.metadata @> $4::jsonb"
		args = append(args, filterText)
	}
	query := fmt.Sprintf(`
		SELECT e.id, e.external_id, e.content, e.metadata,
		       1 - ((e.embedding::vector(%[1]d)) <=> $3::vector(%[1]d)) AS score
		FROM pgvector_embeddings e
		WHERE e.tenant_id = $1 AND e.collection_id = '%[2]s'%[3]s
		  AND e.embedding IS NOT NULL
		ORDER BY (e.embedding::vector(%[1]d)) <=> $3::vector(%[1]d)
		LIMIT $2
	`, dimensions, collectionID, filterClause)
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("pgvector: search: %w", err)
	}
	results, err := scanResults(rows, input.IncludeMeta)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("pgvector: search: %w", err)
	}
	return results, nil
}

// dimensionRefusal turns pgvector's "expected N dimensions" data error, raised
// when the cast meets a stored row of another length, into the readable
// collection refusal. PER CALL and not recorded: the row belongs to one
// tenant, and recording it would deny every tenant the collection until a
// restart.
func (p *Plugin) dimensionRefusal(err error, collection string) error {
	if isDimensionMismatch(err) {
		return fmt.Errorf("pgvector: collection %q holds a stored embedding whose length is not the collection's dimensions (%v); "+
			"delete or re-embed the rows with the wrong length", collection, err)
	}
	return err
}

// scanResults reads a search's rows and closes them.
func scanResults(rows plugin.Rows, includeMeta bool) ([]searchResult, error) {
	defer rows.Close()
	var results []searchResult
	for rows.Next() {
		var (
			id         uuid.UUID
			externalID sql.NullString
			content    sql.NullString
			metaJSON   []byte
			score      float64
		)
		if err := plugin.ScanRow(rows, &id, &externalID, &content, &metaJSON, &score); err != nil {
			return nil, fmt.Errorf("pgvector: scan: %w", err)
		}
		r := searchResult{
			ID:    id.String(),
			Score: score,
		}
		if externalID.Valid {
			r.ExternalID = externalID.String
		}
		if content.Valid {
			r.Content = content.String
		}
		if includeMeta && len(metaJSON) > 0 {
			var meta map[string]any
			if err := json.Unmarshal(metaJSON, &meta); err == nil {
				r.Metadata = meta
			}
		}
		results = append(results, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pgvector: rows: %w", err)
	}
	return results, nil
}

// upsert inserts or updates an embedding vector in a collection. If external_id
// is provided and already exists for the tenant+collection, the existing row is
// updated. Otherwise a new row is inserted.
func (p *Plugin) upsert(ctx context.Context, inputJSON string) (string, error) {
	if err := p.refuseDialect(); err != nil {
		return "", err
	}
	cc := plugin.CallContextFromContext(ctx)
	if cc == nil || cc.TenantID == "" {
		return "", fmt.Errorf("pgvector: no tenant context")
	}

	var input upsertInput
	if err := json.Unmarshal([]byte(inputJSON), &input); err != nil {
		return "", fmt.Errorf("pgvector: invalid input: %w", err)
	}
	if input.Collection == "" {
		return "", fmt.Errorf("pgvector: collection is required")
	}
	// The metadata keeps the spelling the caller wrote (see upsertInput.Metadata)
	// and is checked before the collection lookup, so a refused value runs no query.
	metaText, hasMeta, err := metadataObject(input.Metadata)
	if err != nil {
		return "", fmt.Errorf("pgvector: metadata must be a JSON object")
	}
	metaJSON := []byte("{}")
	if hasMeta {
		metaJSON = []byte(metaText)
	}
	if err := checkFinite(input.Embedding, "embedding"); err != nil {
		return "", err
	}

	collectionID, dimensions, err := p.lookupCollection(ctx, input.Collection)
	if err != nil {
		return "", err
	}

	// The embedding is stored as REAL[] in a `{...}` literal; the extension is
	// needed to compare vectors and to index them, and a row written without it
	// could never be validated by the index, so the write refuses too.
	var vectorStr string
	if len(input.Embedding) > 0 {
		if _, err := p.requireVector(ctx); err != nil {
			return "", err
		}
		if err := checkVector(input.Embedding, "embedding", input.Collection, dimensions); err != nil {
			return "", err
		}
		vectorStr = realArrayLiteral(input.Embedding)
	}

	var id uuid.UUID

	if input.ExternalID != "" && vectorStr != "" {
		// Upsert by external_id.
		err = plugin.ScanRow(p.db.QueryRow(ctx, `
			INSERT INTO pgvector_embeddings (tenant_id, collection_id, external_id, content, metadata, embedding)
			VALUES ($1, $2, $3, $4, $5, $6::real[])
			ON CONFLICT (tenant_id, collection_id, external_id) DO UPDATE
			SET content = EXCLUDED.content,
			    metadata = EXCLUDED.metadata,
			    embedding = EXCLUDED.embedding,
			    updated_at = now()
			RETURNING id
		`, cc.TenantID, collectionID, input.ExternalID, input.Content, metaJSON, vectorStr), &id)
	} else if input.ExternalID != "" {
		// Upsert without embedding.
		err = plugin.ScanRow(p.db.QueryRow(ctx, `
			INSERT INTO pgvector_embeddings (tenant_id, collection_id, external_id, content, metadata)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (tenant_id, collection_id, external_id) DO UPDATE
			SET content = EXCLUDED.content,
			    metadata = EXCLUDED.metadata,
			    updated_at = now()
			RETURNING id
		`, cc.TenantID, collectionID, input.ExternalID, input.Content, metaJSON), &id)
	} else if vectorStr != "" {
		// Insert new row with embedding.
		err = plugin.ScanRow(p.db.QueryRow(ctx, `
			INSERT INTO pgvector_embeddings (tenant_id, collection_id, content, metadata, embedding)
			VALUES ($1, $2, $3, $4, $5::real[])
			RETURNING id
		`, cc.TenantID, collectionID, input.Content, metaJSON, vectorStr), &id)
	} else {
		// Insert new row without embedding.
		err = plugin.ScanRow(p.db.QueryRow(ctx, `
			INSERT INTO pgvector_embeddings (tenant_id, collection_id, content, metadata)
			VALUES ($1, $2, $3, $4)
			RETURNING id
		`, cc.TenantID, collectionID, input.Content, metaJSON), &id)
	}
	if err != nil {
		return "", fmt.Errorf("pgvector: upsert: %w", p.dimensionRefusal(err, input.Collection))
	}

	output := upsertOutput{ID: id.String()}
	outJSON, err := json.Marshal(output)
	if err != nil {
		return "", fmt.Errorf("pgvector: marshal output: %w", err)
	}
	return string(outJSON), nil
}

// upsertBatch stores many embeddings in one statement, so ingesting a
// document's chunks is one plugin call and one history event. Every item needs
// a non-empty external_id: two empty ones would collide on the unique key, and
// the key is how the returned ids are matched back to the items. An item
// without an embedding keeps the one already stored for its external_id.
func (p *Plugin) upsertBatch(ctx context.Context, inputJSON string) (string, error) {
	if err := p.refuseDialect(); err != nil {
		return "", err
	}
	cc := plugin.CallContextFromContext(ctx)
	if cc == nil || cc.TenantID == "" {
		return "", fmt.Errorf("pgvector: no tenant context")
	}

	var input upsertBatchInput
	if err := json.Unmarshal([]byte(inputJSON), &input); err != nil {
		return "", fmt.Errorf("pgvector: invalid input: %w", err)
	}
	if input.Collection == "" {
		return "", fmt.Errorf("pgvector: collection is required")
	}
	n := len(input.Items)
	if n == 0 {
		return "", fmt.Errorf("pgvector: items must hold at least one item")
	}
	if n > maxBatchItems {
		return "", fmt.Errorf("pgvector: %d items is above the maximum of %d per call", n, maxBatchItems)
	}
	// All of it before the collection lookup, so a refused batch runs no query.
	metas := make([]string, n)
	seen := make(map[string]int, n)
	anyEmbedding := false
	for i, it := range input.Items {
		if it.ExternalID == "" {
			return "", fmt.Errorf("pgvector: items[%d] has no external_id", i)
		}
		if first, dup := seen[it.ExternalID]; dup {
			return "", fmt.Errorf("pgvector: items[%d] and items[%d] have the same external_id %q", first, i, it.ExternalID)
		}
		seen[it.ExternalID] = i
		text, present, err := metadataObject(it.Metadata)
		if err != nil {
			return "", fmt.Errorf("pgvector: items[%d] metadata must be a JSON object", i)
		}
		metas[i] = "{}"
		if present {
			metas[i] = text
		}
		if err := checkFinite(it.Embedding, fmt.Sprintf("items[%d] embedding", i)); err != nil {
			return "", err
		}
		if len(it.Embedding) > 0 {
			anyEmbedding = true
		}
	}

	collectionID, dimensions, err := p.lookupCollection(ctx, input.Collection)
	if err != nil {
		return "", err
	}
	if anyEmbedding {
		if _, err := p.requireVector(ctx); err != nil {
			return "", err
		}
	}

	var sb strings.Builder
	sb.WriteString(`INSERT INTO pgvector_embeddings (tenant_id, collection_id, external_id, content, metadata, embedding) VALUES `)
	args := make([]any, 1, 4*n+1)
	args[0] = cc.TenantID
	for i, it := range input.Items {
		var emb any // nil stores NULL, and COALESCE below keeps the stored embedding
		if len(it.Embedding) > 0 {
			if err := checkVector(it.Embedding, fmt.Sprintf("items[%d] embedding", i), input.Collection, dimensions); err != nil {
				return "", err
			}
			emb = realArrayLiteral(it.Embedding)
		}
		b := len(args) + 1
		if i > 0 {
			sb.WriteString(", ")
		}
		// The collection id is a uuid's string form, never caller text.
		fmt.Fprintf(&sb, "($1, '%s', $%d, $%d, $%d::jsonb, $%d::real[])", collectionID, b, b+1, b+2, b+3)
		args = append(args, it.ExternalID, it.Content, metas[i], emb)
	}
	sb.WriteString(` ON CONFLICT (tenant_id, collection_id, external_id) DO UPDATE
		SET content = EXCLUDED.content,
		    metadata = EXCLUDED.metadata,
		    embedding = COALESCE(EXCLUDED.embedding, pgvector_embeddings.embedding),
		    updated_at = now()
		RETURNING id, external_id`)

	// An explicit transaction, so the COMMIT's error is this call's error.
	// Query on a tenant-scoped adapter commits when the rows run out and
	// discards that error, which would report success for a write that was
	// never persisted.
	tx, err := p.db.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("pgvector: upsert_batch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.Query(ctx, sb.String(), args...)
	if err != nil {
		return "", fmt.Errorf("pgvector: upsert_batch: %w", p.dimensionRefusal(err, input.Collection))
	}
	idByExternal := make(map[string]string, n)
	err = func() error {
		defer rows.Close()
		for rows.Next() {
			var id uuid.UUID
			var ext string
			if err := plugin.ScanRow(rows, &id, &ext); err != nil {
				return fmt.Errorf("pgvector: scan: %w", err)
			}
			idByExternal[ext] = id.String()
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("pgvector: rows: %w", err)
		}
		return nil
	}()
	if err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("pgvector: upsert_batch: commit: %w", err)
	}
	ids := make([]string, n)
	for i, it := range input.Items {
		id, ok := idByExternal[it.ExternalID]
		if !ok {
			return "", fmt.Errorf("pgvector: upsert_batch: no id returned for items[%d] (external_id %q)", i, it.ExternalID)
		}
		ids[i] = id
	}

	outJSON, err := json.Marshal(upsertBatchOutput{IDs: ids})
	if err != nil {
		return "", fmt.Errorf("pgvector: marshal output: %w", err)
	}
	return string(outJSON), nil
}

// delete removes embedding vectors from a collection by row ID or external_id.
// It is NOT registered Idempotent (see RegisterHostFunctions), so a replay
// serves the recorded result and does not delete again.
//
// It needs no extension and does not consult a collection's conflict: deleting
// a wrong-length row is how a tenant repairs the conflict that refuses the
// collection's reads.
func (p *Plugin) delete(ctx context.Context, inputJSON string) (string, error) {
	if err := p.refuseDialect(); err != nil {
		return "", err
	}
	cc := plugin.CallContextFromContext(ctx)
	if cc == nil || cc.TenantID == "" {
		return "", fmt.Errorf("pgvector: no tenant context")
	}

	var input deleteInput
	if err := json.Unmarshal([]byte(inputJSON), &input); err != nil {
		return "", fmt.Errorf("pgvector: invalid input: %w", err)
	}
	if input.Collection == "" {
		return "", fmt.Errorf("pgvector: collection is required")
	}
	if input.ID == "" && input.ExternalID == "" {
		return "", fmt.Errorf("pgvector: id or external_id is required")
	}

	// Look up collection.
	var collectionID uuid.UUID
	err := plugin.ScanRow(p.db.QueryRow(ctx, `
		SELECT id FROM pgvector_collections WHERE name = $1
	`, input.Collection), &collectionID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("pgvector: collection not found: %s", input.Collection)
	}
	if err != nil {
		return "", fmt.Errorf("pgvector: lookup collection: %w", err)
	}

	var result int64
	if input.ID != "" {
		result, err = p.db.Exec(ctx, `
			DELETE FROM pgvector_embeddings
			WHERE id = $1 AND tenant_id = $2 AND collection_id = $3
		`, input.ID, cc.TenantID, collectionID)
	} else {
		result, err = p.db.Exec(ctx, `
			DELETE FROM pgvector_embeddings
			WHERE external_id = $1 AND tenant_id = $2 AND collection_id = $3
		`, input.ExternalID, cc.TenantID, collectionID)
	}
	if err != nil {
		return "", fmt.Errorf("pgvector: delete: %w", err)
	}

	output := deleteOutput{Deleted: int(result)}
	outJSON, err := json.Marshal(output)
	if err != nil {
		return "", fmt.Errorf("pgvector: marshal output: %w", err)
	}
	return string(outJSON), nil
}

// appendFloat32 appends v in the shortest form that round-trips as a float32.
// The column is REAL, so a float64 outside float32's precision is rounded here
// rather than by the server, and one below its range (1e-50) becomes 0 instead
// of failing as "out of range for type real".
func appendFloat32(b []byte, v float64) []byte {
	return strconv.AppendFloat(b, float64(float32(v)), 'g', -1, 32)
}

// vectorLiteral formats a float64 slice as a pgvector literal string.
// Example: [1.0, 2.0, 3.0] -> "[1,2,3]"
func vectorLiteral(v []float64) string {
	return floatListLiteral(v, '[', ']')
}

// realArrayLiteral formats a float64 slice as a PostgreSQL REAL[] literal.
// Example: [1.0, 2.0, 3.0] -> "{1,2,3}"
func realArrayLiteral(v []float64) string {
	return floatListLiteral(v, '{', '}')
}

func floatListLiteral(v []float64, open, close byte) string {
	b := make([]byte, 1, len(v)*10+2)
	b[0] = open
	for i, f := range v {
		if i > 0 {
			b = append(b, ',')
		}
		b = appendFloat32(b, f)
	}
	b = append(b, close)
	return string(b)
}
