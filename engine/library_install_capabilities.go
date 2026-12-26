package engine

// cleat#5260: an install runs capability admission.
//
// A deploy through the definition POST refuses a module whose required call.* ids no worker in
// the pool has ever served (capability_admission.go). An install writes definition rows too, and
// until this file it did that without asking: the bytes stay in library.members, so nothing on
// the install path ever looked at them. The store now reads each member's published bytes inside
// its own transaction, derives the required ids with the function the caller supplies, and
// refuses the WHOLE bundle before the definitions are written.
//
// There is no override here, by the same decision (D52) that gives the plugin-dependency check
// none: an install goes into a running system. A refusal says to start a worker that serves the
// calls, and the route does not read allow_missing_capabilities.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// CapabilityCheckUnmeasured is the status of a CapabilityCheckPayload: the module's required set
// could not be judged, so it was admitted without a check (design §9.10).
const CapabilityCheckUnmeasured = "unmeasured"

// CapabilityCheckPayload is the declared body of §9.10: an artefact whose required set cannot be
// judged is admitted and says so. The json tags are the declared body (cleat#4935).
type CapabilityCheckPayload struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// UnmeasuredLibraryMember is one member the install admitted without judging its required set,
// kept for the route's WARN lines. It is not on the wire: the payload's reason already names it.
type UnmeasuredLibraryMember struct {
	Name    string
	Version int
	Reason  string
}

// MissingLibraryCapability is one unmet requirement of one member. The id, code and detail keys
// are the deploy's missing_capabilities entry (MissingCapability); required_by is the install's
// addition and names the member, as DeclaredBy does for a missing plugin.
type MissingLibraryCapability struct {
	ID         string `json:"id"`
	Code       string `json:"code"`
	Detail     string `json:"detail"`
	RequiredBy string `json:"required_by"`
}

// UnmetLibraryCapabilitiesError lists every unmet requirement of every core member, so a bundle
// refused for three missing ids says so in one answer.
type UnmetLibraryCapabilitiesError struct {
	Library       string
	BundleVersion string
	Missing       []MissingLibraryCapability
}

func (e *UnmetLibraryCapabilitiesError) Error() string {
	parts := make([]string, len(e.Missing))
	for i, m := range e.Missing {
		parts[i] = fmt.Sprintf("%q (%s) required by %s", m.ID, m.Code, m.RequiredBy)
	}
	return "capability requirements are not met; " + strings.Join(parts, "; ")
}

func (e *UnmetLibraryCapabilitiesError) Is(target error) bool { return target == ErrUnmetCapabilities }

// ErrCapabilityRequiredSetUnavailable is what an install returns, wrapped in a
// LibraryMemberRequiredSetError, when a member's required set could not be derived at all. That
// is a failure of the deriver, not a finding about the member: it fails closed.
var ErrCapabilityRequiredSetUnavailable = errors.New("cannot check capabilities: a member's required capability set could not be derived")

// LibraryMemberRequiredSetError names the member whose required set could not be derived.
type LibraryMemberRequiredSetError struct {
	Name    string
	Version int
	Err     error
}

func (e *LibraryMemberRequiredSetError) Error() string {
	return fmt.Sprintf("member %q version %d: %v: %v", e.Name, e.Version, ErrCapabilityRequiredSetUnavailable, e.Err)
}

func (e *LibraryMemberRequiredSetError) Is(target error) bool {
	return target == ErrCapabilityRequiredSetUnavailable
}

func (e *LibraryMemberRequiredSetError) Unwrap() error { return e.Err }

// querierCapabilitySource reads the pool capability record on a transaction or connection the
// caller already holds, which is how the install checks inside its own transaction. It is the
// twin of querierPluginSource.
type querierCapabilitySource struct {
	q querier
	d Dialect
}

func (s querierCapabilitySource) ServedCapabilities(ctx context.Context, ids []string) (map[string]CapabilityState, error) {
	return servedCapabilitiesOn(ctx, s.q, s.d, ids)
}

// checkMemberCapabilities is the install's form of the deploy admission. It reads every member's
// published bytes on q, derives each required set with req.RequiredCapabilities, and asks the
// pool record ONCE for the union. It returns:
//
//   - an *UnmetLibraryCapabilitiesError naming every unmet id with each member requiring it;
//   - a *LibraryMemberRequiredSetError when a set could not be derived;
//   - an error wrapping ErrCapabilityRecordUnavailable when there were ids to check and the
//     record could not be read (never read as "every id is served");
//   - otherwise a non-nil payload and the members behind it when some member's set could not be
//     judged (a component, unparseable imports, a newer artefact ABI), and nil, nil, nil when
//     every set was judged or the request has no deriver.
//
// A nil deriver runs no admission. That is for tests that exercise the install's other
// behaviour; every production caller sets it, and the handler's test pins that it does.
//
// One member's bytes are held at a time: each is derived as it is scanned and only its ids are
// kept. The rows are closed before the record is read, because the PostgreSQL driver cannot
// interleave a second statement on a transaction with a result set open and SQL Server runs
// without MARS.
func checkMemberCapabilities(ctx context.Context, q querier, d Dialect, req InstallLibraryRequest) (*CapabilityCheckPayload, []UnmeasuredLibraryMember, error) {
	if req.RequiredCapabilities == nil {
		return nil, nil, nil
	}
	rows, err := q.QueryContext(ctx, `
		SELECT m.name, m.version, m.wasm_bytes
		FROM library.bundle_members bm
		JOIN library.members m ON m.library = bm.library AND m.name = bm.name AND m.version = bm.version
		WHERE bm.library = `+d.placeholder(1)+` AND bm.bundle_version = `+d.placeholder(2)+`
		ORDER BY m.name, m.version`, req.Library, req.BundleVersion)
	if err != nil {
		return nil, nil, fmt.Errorf("read the members' bytes: %w", err)
	}
	requiredBy := make(map[string][]string) // id -> the members that require it
	var unmeasured []UnmeasuredLibraryMember
	for rows.Next() {
		var name string
		var version int
		var wasm []byte
		if err := rows.Scan(&name, &version, &wasm); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("scan a member's bytes: %w", err)
		}
		ids, reason, derr := req.RequiredCapabilities(wasm)
		if derr != nil {
			rows.Close()
			return nil, nil, &LibraryMemberRequiredSetError{Name: name, Version: version, Err: derr}
		}
		if reason != "" {
			unmeasured = append(unmeasured, UnmeasuredLibraryMember{Name: name, Version: version, Reason: reason})
			continue
		}
		by := fmt.Sprintf("member %q version %d of library %q", name, version, req.Library)
		for _, id := range ids {
			requiredBy[id] = append(requiredBy[id], by)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, fmt.Errorf("read the members' bytes: %w", err)
	}
	rows.Close()

	if len(requiredBy) > 0 {
		union := make([]string, 0, len(requiredBy))
		for id := range requiredBy {
			union = append(union, id)
		}
		sort.Strings(union)
		err := EnforceCapabilities(ctx, querierCapabilitySource{q: q, d: d}, union, CapabilityEnforceOptions{})
		var unmet *UnmetCapabilitiesError
		switch {
		case err == nil:
		case errors.As(err, &unmet):
			var missing []MissingLibraryCapability
			for _, m := range unmet.Missing { // the check returns them in the union's sorted order
				reqs := requiredBy[m.ID]
				sort.Strings(reqs)
				for _, by := range reqs {
					missing = append(missing, MissingLibraryCapability{ID: m.ID, Code: m.Code, Detail: m.Detail, RequiredBy: by})
				}
			}
			return nil, nil, &UnmetLibraryCapabilitiesError{Library: req.Library, BundleVersion: req.BundleVersion, Missing: missing}
		default:
			return nil, nil, err
		}
	}

	if len(unmeasured) == 0 {
		return nil, nil, nil
	}
	parts := make([]string, len(unmeasured))
	for i, u := range unmeasured {
		parts[i] = fmt.Sprintf("member %q version %d: %s", u.Name, u.Version, u.Reason)
	}
	return &CapabilityCheckPayload{Status: CapabilityCheckUnmeasured, Reason: strings.Join(parts, "; ")}, unmeasured, nil
}
