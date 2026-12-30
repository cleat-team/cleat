package pgvector

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"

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

// search performs a vector similarity search on the given collection. It finds
// the top-k nearest neighbor vectors by cosine distance, restricted to rows
// whose metadata contains the filter when one is given (cleat#3889). It is
// registered Idempotent but NOT SameValueOnReplay: it reads a mutable index, so
// a replay serves the recorded result and does not search again.
func (p *Plugin) search(ctx context.Context, inputJSON string) (string, error) {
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
	// Validated before the collection lookup, so a refused filter runs no query.
	filterText, err := metadataFilterText(input.Filter)
	if err != nil {
		return "", err
	}

	// Look up collection.
	var collectionID uuid.UUID
	var dimensions int
	err = plugin.ScanRow(p.db.QueryRow(ctx, `
		SELECT id, dimensions
		FROM pgvector_collections
		WHERE name = $1
	`, input.Collection), &collectionID, &dimensions)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("pgvector: collection not found: %s", input.Collection)
	}
	if err != nil {
		return "", fmt.Errorf("pgvector: lookup collection: %w", err)
	}

	// The metadata predicate is built once and shared by both branches, so they
	// cannot drift. $4 is appended after the three arguments both branches
	// already use; with no filter the statement and its arguments are exactly
	// what they were before cleat#3889.
	filterClause := ""
	args := []any{cc.TenantID, collectionID, input.TopK}
	if filterText != "" {
		filterClause = " AND e.metadata @> $4::jsonb"
		args = append(args, filterText)
	}

	var rows plugin.Rows
	if len(input.QueryVector) > 0 {
		vectorLit := vectorLiteral(input.QueryVector)
		query := fmt.Sprintf(`
			SELECT e.id, e.external_id, e.content, e.metadata,
			       1 - (e.embedding <=> '%s'::vector) AS score
			FROM pgvector_embeddings e
			WHERE e.tenant_id = $1 AND e.collection_id = $2%s
			ORDER BY e.embedding <=> '%s'::vector
			LIMIT $3
		`, vectorLit, filterClause, vectorLit)
		rows, err = p.db.Query(ctx, query, args...)
	} else {
		// No query vector: return most recently added embeddings.
		rows, err = p.db.Query(ctx, `
			SELECT e.id, e.external_id, e.content, e.metadata, 0.0 AS score
			FROM pgvector_embeddings e
			WHERE e.tenant_id = $1 AND e.collection_id = $2`+filterClause+`
			ORDER BY e.created_at DESC
			LIMIT $3
		`, args...)
	}
	if err != nil {
		return "", fmt.Errorf("pgvector: search: %w", err)
	}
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
			return "", fmt.Errorf("pgvector: scan: %w", err)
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
		if input.IncludeMeta && len(metaJSON) > 0 {
			var meta map[string]any
			if err := json.Unmarshal(metaJSON, &meta); err == nil {
				r.Metadata = meta
			}
		}
		results = append(results, r)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("pgvector: rows: %w", err)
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

// upsert inserts or updates an embedding vector in a collection. If external_id
// is provided and already exists for the tenant+collection, the existing row is
// updated. Otherwise a new row is inserted.
func (p *Plugin) upsert(ctx context.Context, inputJSON string) (string, error) {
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

	// Look up collection.
	var collectionID uuid.UUID
	err = plugin.ScanRow(p.db.QueryRow(ctx, `
		SELECT id FROM pgvector_collections WHERE name = $1
	`, input.Collection), &collectionID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("pgvector: collection not found: %s", input.Collection)
	}
	if err != nil {
		return "", fmt.Errorf("pgvector: lookup collection: %w", err)
	}

	// Convert embedding vector to pgvector literal.
	var vectorStr string
	if len(input.Embedding) > 0 {
		vectorStr = vectorLiteral(input.Embedding)
	}

	var id uuid.UUID

	if input.ExternalID != "" && vectorStr != "" {
		// Upsert by external_id.
		err = plugin.ScanRow(p.db.QueryRow(ctx, `
			INSERT INTO pgvector_embeddings (tenant_id, collection_id, external_id, content, metadata, embedding)
			VALUES ($1, $2, $3, $4, $5, $6::vector)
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
			VALUES ($1, $2, $3, $4, $5::vector)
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
		return "", fmt.Errorf("pgvector: upsert: %w", err)
	}

	output := upsertOutput{ID: id.String()}
	outJSON, err := json.Marshal(output)
	if err != nil {
		return "", fmt.Errorf("pgvector: marshal output: %w", err)
	}
	return string(outJSON), nil
}

// delete removes embedding vectors from a collection by row ID or external_id.
// It is NOT registered Idempotent (see RegisterHostFunctions), so a replay
// serves the recorded result and does not delete again.
func (p *Plugin) delete(ctx context.Context, inputJSON string) (string, error) {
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

// vectorLiteral formats a float64 slice as a pgvector literal string.
// Example: [1.0, 2.0, 3.0] -> "[1,2,3]"
func vectorLiteral(v []float64) string {
	b := make([]byte, 1, len(v)*8+2)
	b[0] = '['
	for i, f := range v {
		if i > 0 {
			b = append(b, ',')
		}
		b = fmt.Appendf(b, "%g", f)
	}
	b = append(b, ']')
	return string(b)
}
