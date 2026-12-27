package schedulecoverage

import (
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// EnrollPath is the only route the controller serves.
const EnrollPath = "/v1/enrollments"

// Enrollment kinds. A boot sends one request per kind it needs: "shards" for a sharded
// worker, "plugin" for a split plugin target, and both, in that order, for a worker that
// is both. The two share one enrollment_id; the pair (enrollment_id, kind) is the
// identity of a request everywhere (lookup, replay comparison, ledger open rule).
const (
	KindShards = "shards"
	KindPlugin = "plugin"
)

// Response statuses.
const (
	StatusCommitted   = "committed"
	StatusIncomplete  = "incomplete"
	StatusRejected    = "rejected"
	StatusUnavailable = "unavailable"
)

const maxFieldLen = 256

// EnrollRequest is what a worker sends. It carries aliases, never connection strings.
type EnrollRequest struct {
	// EnrollmentID is one UUID per worker boot, reused across retries and across both kinds.
	EnrollmentID string `json:"enrollment_id"`
	Kind         string `json:"kind"`
	WorkerID     string `json:"worker_id"`
	Hostname     string `json:"hostname"`
	// EngineAliases are the engine databases this boot serves from (shard names, shard 0
	// first; for an unsharded split worker, its one engine alias).
	EngineAliases []string `json:"engine_aliases"`
	// PluginAlias names the plugin target; set only for kind "plugin".
	PluginAlias string `json:"plugin_alias,omitempty"`
	// Sharded is whether the worker's engine side is sharded.
	Sharded bool `json:"sharded"`
}

// MarkResult is one alias's outcome.
type MarkResult struct {
	Alias     string `json:"alias"`
	LineageID string `json:"lineage_id,omitempty"`
	Committed bool   `json:"committed"`
	Error     string `json:"error,omitempty"`
}

// EnrollResponse is the controller's answer. Status is "committed" only when every mark is.
type EnrollResponse struct {
	Status  string       `json:"status"`
	EventID string       `json:"event_id,omitempty"`
	Reason  string       `json:"reason,omitempty"`
	Marks   []MarkResult `json:"marks,omitempty"`
}

// ErrUnresolvedAlias is wrapped by every resolution failure.
var ErrUnresolvedAlias = errors.New("alias is not in the controller's registry")

// Key is the request identity: the canonical enrollment id and the kind.
func (r EnrollRequest) Key() string {
	id, err := uuid.Parse(r.EnrollmentID)
	if err != nil {
		return r.EnrollmentID + "/" + r.Kind
	}
	return id.String() + "/" + r.Kind
}

// Validate refuses a request that cannot name its targets unambiguously.
func (r EnrollRequest) Validate() error {
	if _, err := uuid.Parse(r.EnrollmentID); err != nil {
		return errors.New("enrollment_id must be a UUID")
	}
	switch r.Kind {
	case KindShards:
		if r.PluginAlias != "" {
			return errors.New(`kind "shards" must not carry a plugin_alias`)
		}
		if !r.Sharded {
			return errors.New(`kind "shards" requires sharded=true`)
		}
	case KindPlugin:
		if r.PluginAlias == "" {
			return errors.New(`kind "plugin" requires a plugin_alias`)
		}
	default:
		return fmt.Errorf("unknown kind %q", truncate(r.Kind))
	}
	if len(r.EngineAliases) == 0 {
		return errors.New("engine_aliases is empty")
	}
	seen := map[string]bool{}
	for _, a := range r.EngineAliases {
		if a == "" {
			return errors.New("engine_aliases contains an empty alias")
		}
		if seen[a] {
			return fmt.Errorf("engine_aliases names %q twice", truncate(a))
		}
		seen[a] = true
	}
	for _, s := range append([]string{r.PluginAlias, r.WorkerID, r.Hostname}, r.EngineAliases...) {
		if len(s) > maxFieldLen {
			return fmt.Errorf("a field is longer than %d bytes", maxFieldLen)
		}
	}
	return nil
}

func truncate(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}

func equalRequests(a, b EnrollRequest) bool {
	if a.EnrollmentID != b.EnrollmentID || a.Kind != b.Kind || a.WorkerID != b.WorkerID ||
		a.Hostname != b.Hostname || a.PluginAlias != b.PluginAlias || a.Sharded != b.Sharded ||
		len(a.EngineAliases) != len(b.EngineAliases) {
		return false
	}
	for i := range a.EngineAliases {
		if a.EngineAliases[i] != b.EngineAliases[i] {
			return false
		}
	}
	return true
}

// Admission routes (cleat#5142 D-I task 5). They are served only when the controller has
// admission tokens (Server.EnableAdmissions), and each authenticates the caller by a
// per-lineage admission token BEFORE it reads a body: the shared worker token opens none
// of them, and neither does the operator token.
const (
	AdmissionsPath = "/v1/admissions"
	RedeemPath     = AdmissionsPath + "/redeem"
	ReleasePath    = AdmissionsPath + "/release"
)

// AdmitRequest names the lineage a worker asks to be admitted under, by registry alias.
type AdmitRequest struct {
	Alias string `json:"alias"`
}

// AdmissionRequest is a redeem: the handle Admit returned and the four ids it carried.
type AdmissionRequest struct {
	AdmissionID string     `json:"admission_id"`
	Permit      PermitBody `json:"permit"`
}

// ReleaseRequest ends one admission by handle.
type ReleaseRequest struct {
	AdmissionID string `json:"admission_id"`
}

// AdmissionResponse is every admission route's body. AdmissionID is an opaque handle:
// 128 random bits, never the controller's sequential id.
type AdmissionResponse struct {
	Status      string      `json:"status"` // ok, refused, unavailable, rejected, error
	Code        string      `json:"code,omitempty"`
	Reason      string      `json:"reason,omitempty"`
	AdmissionID string      `json:"admission_id,omitempty"`
	Permit      *PermitBody `json:"permit,omitempty"`
}
