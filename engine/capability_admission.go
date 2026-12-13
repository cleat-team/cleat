package engine

// cleat#4946 slice 3b: the deploy admission check against the pool capability record.
//
// A definition's module requires a set of call.* ids (RequiredCallIDs). A deploy through the
// definition POST refuses a requirement no worker in the pool has ever served, because a run
// nothing can serve is a run that fails or releases for ever at claim time instead of at deploy
// time (design tier-capabilities.md §9.9 item 2). This file is the check, its override and the
// record of each use of the override.
//
// "Met" is the same deliberately weak fact the plugin-dependency precedent uses: some worker has
// registered the id at least once. It does not say a worker serving it is up now, and a
// disabled row does not erase an older served one; the claiming worker re-derives the run's
// required set and checks its OWN served set, which is slice 3c's backstop and what actually
// decides whether a run proceeds. So a pass here is advisory at write time.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
)

// The two codes a missing capability carries. They are the design's (§9.9 item 2) and appear in
// the declared 422 body, so they are a wire vocabulary: change one and a client's switch breaks.
const (
	// CapabilityCodeTierLacks: no worker has ever served this id.
	CapabilityCodeTierLacks = "tier-lacks-capability"
	// CapabilityCodeDisabledByDeployment: workers serve the id but have it disabled, and
	// MissingCapability.Detail names what disabled it.
	CapabilityCodeDisabledByDeployment = "disabled-by-deployment"
)

// detailNoServedRow is what a missing id with no served row says. It is worded to cover both
// cases that produce it -- an id nobody recorded, and an id the contract does not define (which
// no worker can ever serve) -- because CheckCapabilities is not told which one it is looking at.
const detailNoServedRow = "no worker in the pool has ever served this call; an id the contract does not define can never be served"

// MissingCapability is one unmet requirement.
//
// The json tags are load-bearing: the 422 body's missing_capabilities entries are these structs,
// and a client reads id/code/detail. The plugin-dependency precedent's MissingPlugin has no tags
// and leaks Go field names into the wire body (cleat#4935); this deliberately does not copy that.
type MissingCapability struct {
	ID     string `json:"id"`
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

// ErrUnmetCapabilities is what CheckCapabilities returns, wrapped in an UnmetCapabilitiesError,
// when a required call id is not met.
var ErrUnmetCapabilities = errors.New("capability requirements are not met")

// UnmetCapabilitiesError lists every unmet requirement, not just the first.
type UnmetCapabilitiesError struct {
	// Missing is the way to read the ids. There is no MissingIDs() accessor: the 422 body uses
	// this field and the WARN line uses it too, so an accessor would have no production caller.
	Missing []MissingCapability
}

func (e *UnmetCapabilitiesError) Error() string {
	parts := make([]string, len(e.Missing))
	for i, m := range e.Missing {
		parts[i] = fmt.Sprintf("%q (%s)", m.ID, m.Code)
	}
	return "capability requirements are not met; " + strings.Join(parts, "; ")
}

func (e *UnmetCapabilitiesError) Is(target error) bool { return target == ErrUnmetCapabilities }

// ErrCapabilityRecordUnavailable is returned when there are ids to check and the pool record
// cannot be read. It fails closed: a record that cannot be read must never be read as "every id
// is served". The deploy gate answers it with 501, the status the plugin precedent gives
// ErrPluginSourceUnavailable.
var ErrCapabilityRecordUnavailable = errors.New("cannot check capabilities: the pool capability record could not be read")

// ErrCapabilityOverrideNotRecordable is returned when the override was asked for, something is
// missing, and the use cannot be recorded. The override is never honoured without its record.
var ErrCapabilityOverrideNotRecordable = errors.New("the capability-admission override needs somewhere to record its use, and there is none")

// CheckCapabilities returns an *UnmetCapabilitiesError naming every required id the pool record
// does not show as served, or nil. With nothing required it returns nil without touching src.
// With something required and a nil src, or a read error, it returns
// ErrCapabilityRecordUnavailable.
func CheckCapabilities(ctx context.Context, src CapabilitySource, required []string) error {
	if len(required) == 0 {
		return nil
	}
	if src == nil {
		return ErrCapabilityRecordUnavailable
	}
	known, err := src.ServedCapabilities(ctx, required)
	if err != nil {
		// Deliberately stronger than the plugin precedent, which lets a registry read error
		// fall through to the store-error path and answer 500. The design requires the
		// capability check to fail closed, so the error is folded into the sentinel here and
		// the gate's 501 arm logs the driver text.
		return fmt.Errorf("%w: %v", ErrCapabilityRecordUnavailable, err)
	}
	var missing []MissingCapability
	for _, id := range required {
		st, ok := known[id]
		switch {
		case !ok:
			// No row at all for this id. The map lookup, not a pair of flag tests, is what makes
			// PRESENCE answerable: a present entry with neither flag reaches the default arm
			// below, and flag tests alone would let it fall through as met.
			missing = append(missing, MissingCapability{ID: id, Code: CapabilityCodeTierLacks, Detail: detailNoServedRow})
		case st.Served:
			// Met. A served and a disabled row for one id coexist; the served row wins.
		case st.Disabled:
			missing = append(missing, MissingCapability{
				ID: id, Code: CapabilityCodeDisabledByDeployment,
				Detail: "disabled by " + strings.Join(st.DisabledBy, ", "),
			})
		default:
			// Present with neither flag. Only a fake source can produce one -- the real reader
			// builds the state from rows whose state is CHECKed to served or disabled -- but the
			// zero value must refuse rather than read as met, so it is spelled out rather than
			// left to a branch that does not exist. Under this check's own rule ("some served
			// row means met"), present-with-no-served-row is the absent case.
			missing = append(missing, MissingCapability{ID: id, Code: CapabilityCodeTierLacks, Detail: detailNoServedRow})
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return &UnmetCapabilitiesError{Missing: missing}
}

// CapabilityOverride is one use of the override.
type CapabilityOverride struct {
	// TenantID is the tenant the definition is deployed for; the default tenant's id over REST
	// when the request carries no tenant.
	TenantID   string
	Definition string
	Version    int
	// Via names the path that took the override. Today only "rest": the definition POST is the
	// only deploy path this check runs on, and its document says so.
	Via string
	// Actor is who asked, as the path knows them: the authenticated subject over REST.
	Actor string
	// Missing is what the override went past. Set by EnforceCapabilities, not by the caller.
	Missing []MissingCapability
}

// CapabilityOverrideRecorder writes the record of one use of the override.
type CapabilityOverrideRecorder interface {
	RecordCapabilityAdmissionOverride(ctx context.Context, o CapabilityOverride) error
}

// CapabilityRecordAccess is what a deploy path needs of the pool capability record: to ask which
// ids are served and to record an override. *CapabilityRecord is the database-backed one.
type CapabilityRecordAccess interface {
	CapabilitySource
	CapabilityOverrideRecorder
}

var _ CapabilityRecordAccess = (*CapabilityRecord)(nil)

// CapabilityEnforceOptions is how a deploy path calls EnforceCapabilities.
type CapabilityEnforceOptions struct {
	// AllowMissing is the explicit override (allow_missing_capabilities on the REST body).
	AllowMissing bool
	// Log receives the WARN line for an override; nil means slog.Default().
	Log *slog.Logger
	// Recorder writes the durable record of an override. Required for the override to be honoured.
	Recorder CapabilityOverrideRecorder
	// Override says who and what the record is about. Missing is filled in from the check.
	Override CapabilityOverride
}

// EnforceCapabilities is the one call a deploy path makes. With AllowMissing the check still
// runs, so the missing ids are known; when something is missing it WRITES THE RECORD of the
// override (opts.Recorder, before the caller writes anything), logs at WARN, and returns nil.
//
// It does NOT suppress ErrCapabilityRecordUnavailable, because that says the check could not be
// made, which is not the same as "an id is missing". And a record that cannot be written is a
// refusal: the error wraps ErrCapabilityOverrideNotRecordable so a caller's errors.Is reaches it
// and answers 501. (The plugin-dependency precedent's write-failure arm wraps only the cause, so
// its gate answers 500 for the same condition; this one is deliberately different.)
func EnforceCapabilities(ctx context.Context, src CapabilitySource, required []string, opts CapabilityEnforceOptions) error {
	err := CheckCapabilities(ctx, src, required)
	var unmet *UnmetCapabilitiesError
	if opts.AllowMissing && errors.As(err, &unmet) {
		if opts.Recorder == nil {
			return fmt.Errorf("%w: %s", ErrCapabilityOverrideNotRecordable, unmet.Error())
		}
		rec := opts.Override
		rec.Missing = unmet.Missing
		if rerr := opts.Recorder.RecordCapabilityAdmissionOverride(ctx, rec); rerr != nil {
			return fmt.Errorf("%w: %v", ErrCapabilityOverrideNotRecordable, rerr)
		}
		log := opts.Log
		if log == nil {
			log = slog.Default()
		}
		ids := make([]string, len(unmet.Missing))
		for i, m := range unmet.Missing {
			ids[i] = m.ID
		}
		log.WarnContext(ctx, "deploying with unmet capability requirements because of allow_missing_capabilities; a run that needs them is released until a worker serving them claims it",
			"missing_capabilities", ids, "detail", unmet.Error(),
			"tenant_id", rec.TenantID, "definition", rec.Definition, "version", rec.Version, "via", rec.Via, "actor", rec.Actor)
		return nil
	}
	return err
}

// RecordCapabilityAdmissionOverride implements CapabilityOverrideRecorder.
func (r *CapabilityRecord) RecordCapabilityAdmissionOverride(ctx context.Context, o CapabilityOverride) error {
	return recordCapabilityOverrideOn(ctx, r.DB, r.Dialect, o)
}

func recordCapabilityOverrideOn(ctx context.Context, q querier, d Dialect, o CapabilityOverride) error {
	if len(o.Missing) == 0 {
		return fmt.Errorf("capability-admission override: nothing was missing, so there is nothing to record")
	}
	raw, err := json.Marshal(o.Missing)
	if err != nil {
		return fmt.Errorf("capability-admission override: %w", err)
	}
	ph := make([]string, 7)
	for i := range ph {
		ph[i] = d.placeholder(i + 1)
	}
	stmt := "INSERT INTO " + d.capabilityAdmissionOverridesTable() +
		" (override_id, for_tenant_id, definition_name, definition_version, via, actor, missing_capabilities) VALUES (" +
		strings.Join(ph, ", ") + ")"
	if _, err := q.ExecContext(ctx, stmt, uuid.NewString(), o.TenantID, o.Definition, o.Version, o.Via, o.Actor, string(raw)); err != nil {
		return fmt.Errorf("capability-admission override: record: %w", err)
	}
	return nil
}

func (d Dialect) capabilityAdmissionOverridesTable() string {
	if d == DialectMySQL {
		return "capability_admission_overrides"
	}
	return "admin.capability_admission_overrides"
}

// CapabilityRecordSplit separates a possibly-nil record into the two interfaces
// CapabilityEnforceOptions takes, so that a nil record is a nil source and a nil recorder and
// never a non-nil interface wrapping a nil pointer, which would defeat the "cannot check" and
// "cannot record" refusals. The same shape as RegistrySplit.
func CapabilityRecordSplit(reg CapabilityRecordAccess) (CapabilitySource, CapabilityOverrideRecorder) {
	if reg == nil {
		return nil, nil
	}
	return reg, reg
}
