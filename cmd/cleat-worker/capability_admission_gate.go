package main

// cleat#4946 slice 3b: the definition POST's capability-admission gate.
//
// The analogue of plugin_deps_gate.go: it runs the shared check before anything is written, so a
// refusal leaves no row, and it writes the override's audit record before the definition.

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
)

// UnmeasuredCapabilitySet is the declared wire payload of §9.10: an artefact whose required set
// cannot be judged is admitted and says so. The json tags are the declared body (cleat#4935):
// status is "unmeasured" and reason is the sentence the derivation gave. It is an alias of
// engine.CapabilityCheckPayload, so the deploy and the library install (cleat#5260) share the
// one definition of the body.
type UnmeasuredCapabilitySet = engine.CapabilityCheckPayload

// Fixed sentences for the 501 arms. The body is the declared, operator-facing sentence; the
// driver text an error carries is logged, never echoed, because it can name the database.
const (
	capabilityRecordUnavailableSentence    = "the deploy was not admitted because the pool capability record could not be read; try again, and if it persists check the database this worker uses"
	capabilityOverrideUnrecordableSentence = "the deploy was not admitted because the capability-admission override could not be recorded, and there is no override without a record of it"
	// capabilityRequiredSetUnavailableSentence is for the defensive derivation failure, which is
	// a failure of THIS server rather than of the database: it must not read as the pool record's
	// fault, or the operator would go looking in the wrong place.
	capabilityRequiredSetUnavailableSentence = "the deploy was not admitted because the workflow's required capability set could not be derived by this server; this is a fault in the server, not in the workflow"
)

// capabilityRegistry is the pool capability record the deploy gate reads and in which it records
// an override: the record in the worker's own database, the one worker registration writes.
//
// In production it is built from s.db / s.factory.Dialect() -- the same database the plugin gate
// reads, and in a sharded deployment the FIRST shard's database, which is where registration
// writes, so the first shard's record is the pool's record. A nil database yields nil, which the
// check reads as "cannot check" (501), never as "every id is served".
//
// It is overridden only by tests that inject a fake for the 501 and override-unwritable paths;
// capabilityRegistry() then returns the fake, and a real read would be a 501.
func (s *apiServer) capabilityRegistry() engine.CapabilityRecordAccess {
	if s.capabilityReg != nil {
		return s.capabilityReg
	}
	if s.db == nil || s.factory == nil {
		return nil
	}
	return &engine.CapabilityRecord{DB: s.db, Dialect: s.factory.Dialect()}
}

// capabilityAdmission runs the deploy's capability check and, when it refuses, writes the
// response and returns refused=true. It returns the §9.10 payload (nil when the required set was
// known) for the handler to put in its success body.
//
// Outcomes:
//   - the required set cannot be judged: admit, WARN naming the definition and version, record
//     nothing (no override row, no pool write), and return the payload;
//   - ids to check and an unreadable record: 501, fail closed;
//   - missing and no override: 422 with the declared body;
//   - missing and the override: write the override record first, WARN, proceed; an
//     unwritable record is 501 and nothing else is written.
func (s *apiServer) capabilityAdmission(w http.ResponseWriter, r *http.Request, name string, version int, wasmBytes []byte, allowMissing bool) (*UnmeasuredCapabilitySet, bool) {
	ids, reason, err := requiredCallIDsFor(wasmBytes)
	if err != nil {
		// Defensive: unreachable in a running worker (see requiredCallIDsFor). Fail closed
		// rather than skip a check nobody could make.
		slog.ErrorContext(r.Context(), "the deploy's required capability set could not be derived", "error", err, "definition", name, "version", version)
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": capabilityRequiredSetUnavailableSentence})
		return nil, true
	}
	if reason != "" {
		slog.WarnContext(r.Context(), "deploy admitted with an unmeasured capability set", "definition", name, "version", version, "reason", reason)
		return &UnmeasuredCapabilitySet{Status: engine.CapabilityCheckUnmeasured, Reason: reason}, false
	}
	if len(ids) == 0 {
		return nil, false
	}

	src, rec := engine.CapabilityRecordSplit(s.capabilityRegistry())
	tenant := engine.DefaultTenantUUID
	if tid, ok := auth.TenantIDFromContext(r.Context()); ok {
		tenant = tid.String()
	}
	subject := ""
	if sub, ok := auth.SubjectFromContext(r.Context()); ok {
		subject = sub
	}

	err = engine.EnforceCapabilities(r.Context(), src, ids, engine.CapabilityEnforceOptions{
		AllowMissing: allowMissing,
		Log:          slog.Default(),
		Recorder:     rec,
		Override:     engine.CapabilityOverride{TenantID: tenant, Definition: name, Version: version, Via: "rest", Actor: subject},
	})
	if err == nil {
		return nil, false
	}

	var unmet *engine.UnmetCapabilitiesError
	switch {
	case errors.As(err, &unmet):
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"error":                err.Error() + `; start a worker that serves these calls, or send "allow_missing_capabilities": true to deploy anyway (logged and recorded)`,
			"missing_capabilities": unmet.Missing,
		})
	case errors.Is(err, engine.ErrCapabilityRecordUnavailable):
		// The body is a fixed sentence, so the cause has nowhere else to go: log it here. These
		// arms do not go through writeStoreErrorDuring, the only helper that logs a cause.
		slog.ErrorContext(r.Context(), "the pool capability record could not be read, so the deploy was not admitted", "error", err, "definition", name, "version", version)
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": capabilityRecordUnavailableSentence})
	case errors.Is(err, engine.ErrCapabilityOverrideNotRecordable):
		slog.ErrorContext(r.Context(), "the capability-admission override could not be recorded, so the deploy was not admitted", "error", err, "definition", name, "version", version)
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": capabilityOverrideUnrecordableSentence})
	default:
		s.writeStoreError(w, r, err)
	}
	return nil, true
}
