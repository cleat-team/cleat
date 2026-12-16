package engine

import (
	"database/sql"
	"encoding/json"
	"fmt"
)

// decodeQueryState turns the stored query_state document into key -> value.
//
// ONE DECODER FOR ALL FOUR STORES. The single-key readers differ per dialect
// because each needs the database to reach into the document; reading the whole
// document does not, so the decode is shared and there is no per-dialect JSON
// behaviour to diverge.
//
// VALUES ARE DECODED AS json.RawMessage AND THEN UNQUOTED, rather than into
// map[string]string directly. SetQueryState stores whatever the guest
// published, and a guest that published a number or an object would make a
// map[string]string decode fail outright -- turning "show me what this run
// published" into an error precisely when the published value is the
// interesting part. A non-string value is rendered as its JSON instead, which
// is what GetQueryState's ->> already returns for the same row.
//
// A NULL or absent column is an empty map, not an error: a run that published
// nothing has an answer, and it is "nothing".
func decodeQueryState(raw sql.NullString) (map[string]string, error) {
	if !raw.Valid {
		return map[string]string{}, nil
	}
	return queryStateFromJSON([]byte(raw.String))
}

// queryStateFromJSON is the decoder proper, split out so it can be tested
// without a database.
func queryStateFromJSON(data []byte) (map[string]string, error) {
	doc, err := queryStateRawFromJSON(data)
	if err != nil {
		return nil, err
	}
	return renderQueryState(doc), nil
}

func queryStateRawFromJSON(data []byte) (map[string]json.RawMessage, error) {
	if len(data) == 0 {
		return nil, nil
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("list query state: stored document is not a JSON object: %w", err)
	}
	return doc, nil
}

func renderQueryState(doc map[string]json.RawMessage) map[string]string {
	out := make(map[string]string, len(doc))
	for k, v := range doc {
		var str string
		if err := json.Unmarshal(v, &str); err == nil {
			// Note this also catches a JSON null, which unmarshals into a
			// string as "" rather than failing. That is deliberate and is the
			// consistent answer: PostgreSQL's ->> on a null yields SQL NULL,
			// which GetQueryState already surfaces as "". Two readers of one
			// column must not disagree about what is stored there.
			out[k] = str
			continue
		}
		// Not a JSON string -- a number, bool, array or object. Render it as
		// written rather than refusing the whole listing.
		out[k] = string(v)
	}
	return out
}

// listedStateColumn is what a listing appends to its column list when WorkflowFilter.IncludeState is set
// (cleat#4541), and listedStateColumn("") is nothing. The PostgreSQL listing reads the payload side of its
// join, so it passes the table alias; the other two read workflow_instances, which has no alias.
func listedStateColumn(include bool, qualifier string) string {
	if !include {
		return ""
	}
	// The version rides with the state it versions (cleat#4552): one is not useful without the other, and a listing that has the state has already paid for the row.
	return ", " + qualifier + "query_state, " + qualifier + "query_state_version"
}

// setListedState decodes one listed row's state column into wf, for a listing that asked for it. open turns
// the stored text into a map and says whether it could (PostgreSQL's also decrypts; the other two dialects
// never seal this column). keys, when non-empty, keeps only those keys.
//
// A state that cannot be opened is NOT shown as "published nothing": State stays empty and
// StateUnreadable is set, because an empty map and an unreadable one mean different things to a caller.
func setListedState(wf *WorkflowInstance, raw sql.NullString, open func(sql.NullString) (map[string]string, bool), keys []string) {
	state, ok := open(raw)
	if !ok {
		wf.StateUnreadable = true
		return
	}
	wf.State = pickStateKeys(state, keys)
}

// pickStateKeys returns the pairs of state whose key is in keys, or state itself when keys is empty. A
// key that was not published is absent from the result, not present with an empty value. It returns nil
// rather than an empty map, which `omitempty` drops either way.
func pickStateKeys(state map[string]string, keys []string) map[string]string {
	if len(keys) == 0 {
		if len(state) == 0 {
			return nil
		}
		return state
	}
	var out map[string]string
	for _, k := range keys {
		if v, ok := state[k]; ok {
			if out == nil {
				out = make(map[string]string, len(keys))
			}
			out[k] = v
		}
	}
	return out
}

// openPlainQueryState is the open func for the dialects that store query_state as plain JSON.
func openPlainQueryState(raw sql.NullString) (map[string]string, bool) {
	state, err := decodeQueryState(raw)
	return state, err == nil
}

// listedStateBudget counts the published state a listing has read, and refuses at the run that passes the
// bound (WorkflowFilter.MaxStateBytes). One per listing call, charged once per scanned row.
type listedStateBudget struct {
	limit, used, runs int
}

// charge adds wf's state to the budget. It returns a *ListedStateTooLargeError the moment the sum passes the
// limit, which the store returns instead of reading on.
func (b *listedStateBudget) charge(wf *WorkflowInstance) error {
	b.runs++
	if b.limit <= 0 {
		return nil
	}
	b.used += queryStateBytes(wf.State)
	if b.used > b.limit {
		return &ListedStateTooLargeError{Limit: b.limit, Runs: b.runs}
	}
	return nil
}

// queryStateBytes is the measure a listing charges its state budget by: the sum of len(key)+len(value). The
// change feed shares it, so a page of the feed and a page of the list are cut at the same size by construction.
func queryStateBytes(state map[string]string) int {
	n := 0
	for k, v := range state {
		n += len(k) + len(v)
	}
	return n
}
