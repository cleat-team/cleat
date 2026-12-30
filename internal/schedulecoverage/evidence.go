package schedulecoverage

import (
	"encoding/json"
	"sort"

	"github.com/google/uuid"
)

// Evidence is one mark's content. The two JSON fields are stored as text and compared
// byte for byte by the routine (034, 049), so they are rendered once and replayed from
// the ledger verbatim.
type Evidence struct {
	IsSharded bool `json:"is_sharded"`
	IsSplit   bool `json:"is_split"`
	// Affected and Destinations are canonical JSON arrays of lowercase UUIDs.
	Affected     string `json:"affected_engine_lineage_ids"`
	Destinations string `json:"destination_ids"`
	// Scheduler is the scheduler destination id; empty is SQL NULL.
	Scheduler string `json:"scheduler_destination_id,omitempty"`
}

// NewEvidence builds the canonical form: the ids are parsed values, deduplicated, sorted
// and rendered lowercase without whitespace. Lowercasing a raw string instead would
// disagree with the database, which treats upper-case hex as different evidence.
func NewEvidence(sharded, split bool, affected, destinations []uuid.UUID, scheduler *uuid.UUID) Evidence {
	e := Evidence{IsSharded: sharded, IsSplit: split, Affected: canonicalIDs(affected), Destinations: canonicalIDs(destinations)}
	if scheduler != nil {
		e.Scheduler = scheduler.String()
	}
	return e
}

func canonicalIDs(ids []uuid.UUID) string {
	seen := map[uuid.UUID]bool{}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id.String())
		}
	}
	sort.Strings(out)
	b, _ := json.Marshal(out) // a []string cannot fail to marshal
	return string(b)
}
