package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/cleat-team/cleat/engine"
)

type stateListCursor struct {
	V      int             `json:"v"`
	Key    string          `json:"k"`
	Absent *bool           `json:"a"`
	Value  json.RawMessage `json:"sv,omitempty"`
	ID     string          `json:"id"`
	Shard  json.RawMessage `json:"sh,omitempty"`
	Hash   string          `json:"h"`
}

func stateOrderHash(q url.Values, tenant string, p listOrderParams) string {
	return listQueryHashForOrder(q, tenant, p.Asc, "state."+p.StateKey)
}

func encodeStateCursor(last engine.WorkflowInstance, p listOrderParams, hash string) string {
	value := last.ListSortValue
	// A present sort value can encode to an empty string. Use a pointer
	// so only an absent sort value omits sv.
	cursor := struct {
		V      int     `json:"v"`
		Key    string  `json:"k"`
		Absent bool    `json:"a"`
		Value  *string `json:"sv,omitempty"`
		ID     string  `json:"id"`
		Shard  string  `json:"sh,omitempty"`
		Hash   string  `json:"h"`
	}{V: 2, Key: p.StateKey, Absent: value.Absent, ID: last.ID, Shard: last.ListShard, Hash: hash}
	if !value.Absent {
		encoded := base64.StdEncoding.EncodeToString(value.Bytes)
		cursor.Value = &encoded
	}
	b, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeStateCursor(raw, key, hash string, shards []string) (*engine.WorkflowListPosition, error) {
	var c stateListCursor
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(b, &c) != nil || c.V != 2 || c.Absent == nil || !engine.ValidStateOrderKey(c.Key) || c.ID == "" || c.Hash == "" {
		return nil, errCursorMalformed
	}
	v := engine.StateSortValue{Absent: *c.Absent}
	if v.Absent {
		if c.Value != nil {
			return nil, errCursorMalformed
		}
	} else {
		var s *string
		if json.Unmarshal(c.Value, &s) != nil || s == nil || strings.ContainsAny(*s, "\r\n") || len(*s) > base64.StdEncoding.EncodedLen(512) {
			return nil, errCursorMalformed
		}
		v.Bytes, err = base64.StdEncoding.Strict().DecodeString(*s)
		if err != nil || len(v.Bytes) > 512 || (len(v.Bytes) > 0 && v.Bytes[len(v.Bytes)-1] == 0) {
			return nil, errCursorMalformed
		}
	}
	var shard string
	if shards != nil {
		if json.Unmarshal(c.Shard, &shard) != nil || shard == "" {
			return nil, errCursorMalformed
		}
	} else if c.Shard != nil {
		return nil, errCursorMalformed
	}
	if c.Hash != hash {
		return nil, errCursorOtherList
	}
	if c.Key != key || (shards != nil && !slices.Contains(shards, shard)) {
		return nil, errCursorMalformed
	}
	return &engine.WorkflowListPosition{StateSortValue: &v, ID: c.ID, Shard: shard}, nil
}

// A positive marker is monotonic. Cache it per underlying pool so scoped
// wrappers share it and independent databases never inherit it.
func (s *apiServer) stateOrderMarker(ctx context.Context, st engine.WorkflowStore, required bool) (bool, error) {
	if sh, ok := st.(*engine.ShardedStore); ok {
		marked := false
		for _, shard := range sh.Shards() {
			value, err := s.stateOrderMarker(ctx, shard.Store, true)
			if err != nil {
				return false, fmt.Errorf("shard %q: %w", shard.Config.Name, err)
			}
			marked = marked || value
		}
		return marked, nil
	}
	reader, ok := st.(engine.PayloadEncryptionState)
	if !ok {
		if required {
			return false, fmt.Errorf("store %T cannot read the encryption marker", st)
		}
		return false, nil
	}
	var identity any
	if db, ok := st.(interface{ StateOrderMarkerIdentity() *sql.DB }); ok {
		identity = db.StateOrderMarkerIdentity()
	} else if reflect.ValueOf(st).Kind() == reflect.Pointer {
		identity = st
	}
	if identity != nil {
		if _, ok := s.stateOrderMarkers.Load(identity); ok {
			return true, nil
		}
	}
	marked, err := reader.PayloadEncryptionEverEnabled(ctx)
	if err == nil && marked && identity != nil {
		s.stateOrderMarkers.Store(identity, true)
	}
	return marked, err
}

func (s *apiServer) checkStateOrderMarker(ctx context.Context, st engine.WorkflowStore) error {
	marked, err := s.stateOrderMarker(ctx, st, false)
	if err != nil {
		return err
	}
	if ws, ok := st.(engine.QueryStateWindowSearcher); ok {
		marked = marked || ws.SealsQueryState()
	}
	if s.worker != nil {
		marked = marked || (s.worker.encryption != nil && s.worker.encryptSensitivePayloads)
	}
	if marked {
		return engine.ErrStateOrderUnavailableUnderEncryption
	}
	return nil
}

func (s *apiServer) listByPublishedState(w http.ResponseWriter, r *http.Request, st engine.WorkflowStore, f engine.WorkflowFilter, p listOrderParams, tenant string) {
	ctx := r.Context()
	resolver, ok := st.(engine.StateOrderResolver)
	if !ok {
		s.writeStateOrderError(w, r, fmt.Errorf("%w: this store cannot order by published state", engine.ErrListOrderUnsupported))
		return
	}
	if err := resolver.ResolveStateOrder(ctx, f, p.StateKey); err != nil {
		s.writeStateOrderError(w, r, err)
		return
	}
	marked, err := s.stateOrderMarker(ctx, st, false)
	if err != nil {
		s.writeStateOrderError(w, r, err)
		return
	}
	ws, supportsWindow := st.(engine.QueryStateWindowSearcher)
	localSeals := supportsWindow && ws.SealsQueryState()
	configSeals := s.worker != nil && s.worker.encryption != nil && s.worker.encryptSensitivePayloads
	if !localSeals && (marked || configSeals) {
		s.writeStateOrderError(w, r, engine.ErrStateOrderUnavailableUnderEncryption)
		return
	}
	if localSeals {
		f.AfterStateOrderRead = func(ctx context.Context) error {
			_, err := s.stateOrderMarker(ctx, st, false)
			return err
		}
		if !s.searchSealedQueryState(w, r, st, f, p.RawCursor) {
			s.writeStateOrderError(w, r, engine.ErrStateOrderUnavailableUnderEncryption)
		}
		return
	}
	f.AfterStateOrderRead = func(ctx context.Context) error { return s.checkStateOrderMarker(ctx, st) }
	var shards []string
	if sh, ok := st.(engine.StateOrderShardEligibility); ok {
		var err error
		shards, err = sh.ActiveStateOrderShardNames(ctx)
		if err != nil {
			s.writeStateOrderError(w, r, err)
			return
		}
	}
	if f.Offset > 0 {
		s.writeError(w, 400, "state order requires cursor pagination; omit offset")
		return
	}
	hash := stateOrderHash(r.URL.Query(), tenant, p)
	if p.RawCursor != "" {
		var err error
		f.After, err = decodeStateCursor(p.RawCursor, p.StateKey, hash, shards)
		if err != nil {
			s.writeError(w, 400, err.Error())
			return
		}
	}
	total, err := st.CountWorkflows(ctx, f)
	if err != nil {
		s.writeStateOrderError(w, r, err)
		return
	}
	rows, err := st.ListWorkflows(ctx, f)
	if err != nil {
		s.writeStateOrderError(w, r, err)
		return
	}
	if !s.listedStateFits(w, rows) {
		return
	}
	next := ""
	if len(rows) >= f.Limit {
		last := rows[len(rows)-1]
		if last.ListSortValue == nil {
			s.writeStateOrderError(w, r, errors.New("missing state sort position"))
			return
		}
		next = encodeStateCursor(last, p, hash)
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	if next != "" {
		w.Header().Set(hdrNextCursor, next)
	}
	if rows == nil {
		rows = []engine.WorkflowInstance{}
	}
	s.writeJSON(w, http.StatusOK, workflowInstanceWiresFrom(rows, false))
}

func (s *apiServer) writeStateOrderError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, engine.ErrStateKeyNotDeclared):
		s.writeError(w, 400, err.Error())
	case errors.Is(err, engine.ErrStateOrderUnavailableUnderEncryption), errors.Is(err, engine.ErrStateOrderShardNotEligible), errors.Is(err, engine.ErrSearchUnavailableUnderEncryption):
		s.writeError(w, 422, err.Error())
	case errors.Is(err, engine.ErrListReselectExhausted):
		w.Header().Set("Retry-After", "1")
		s.writeError(w, 503, err.Error())
	case errors.Is(err, engine.ErrListOrderUnsupported), errors.Is(err, engine.ErrListCursorWithOffset), errors.As(err, new(*engine.ListedStateTooLargeError)):
		s.writeListWorkflowsError(w, r, err)
	default:
		s.writeAccessCheckUnavailable(w, r, "state order availability", err)
	}
}
