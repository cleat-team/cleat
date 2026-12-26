package backendkit

// cleat#3540, PR 4: installing a workflow library from a backend.
//
// The worker's tenant-facing library route for writing is POST /api/libraries/{library}/install,
// and this wraps it. Publishing is not a route: `cleatctl library publish` talks to the database
// with an operator's publisher login (D40). The two reads that go with the install, what a tenant
// holds and what is published, were not routes until cleat#3627 and are in library_reads.go.
//
// The result and error types are this package's own and do not import engine: engine
// needs cgo and every backend that links backendkit would inherit it.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Each install refusal has its own sentinel, because the statuses mean different things on
// this route and a caller acts differently on each. They are matched with errors.Is, and
// every one of them also satisfies errors.As for *UpstreamStatusError.
//
// They are scoped to InstallLibrary and NOT added to classifyError: 400, 404 and 422 mean
// other things on other routes, and a sentinel that named a library for a workflow-start
// refusal would be wrong.
var (
	// ErrLibraryBundleNotFound: 404 carrying the worker's detail code "library_bundle_not_found",
	// which only the install handler writes. The library or the bundle version has not been
	// published. Retrying does not help; publishing does.
	ErrLibraryBundleNotFound = errors.New("the library or bundle version is not published")

	// ErrLibraryDefinitionCollision: 409. The tenant already holds a definition under a name
	// and version the bundle installs, and it did not come from this library. The install
	// wrote nothing. Retrying does not help.
	ErrLibraryDefinitionCollision = errors.New("the tenant already has a definition under a name and version the bundle installs")

	// ErrLibraryPluginsUnmet: 422. A member declares a plugin no worker has ever registered
	// (owner decision D52), and an install has no override. The error is an
	// *UnmetLibraryPluginsError, which carries the list. It clears once the plugins are
	// deployed to a worker.
	ErrLibraryPluginsUnmet = errors.New("the bundle declares plugins that no worker has registered")

	// ErrLibraryCapabilitiesUnmet: 422 carrying the worker's detail code
	// "library_capabilities_unmet" (cleat#5260). A core member requires a call no worker in the
	// pool has ever served, and an install has no override. The error is an
	// *UnmetLibraryCapabilitiesError, which carries the list. It clears once a worker that
	// serves the calls has registered. Nothing was written.
	ErrLibraryCapabilitiesUnmet = errors.New("the bundle requires calls that no worker in the pool serves")

	// ErrLibraryCapabilityAdmissionUnavailable: 501 carrying the detail code
	// "capability_admission_unavailable". The worker could not read the pool capability record,
	// so it could not tell whether the bundle's calls are served and admitted nothing. Unlike
	// ErrLibraryInstallUnsupported, retrying may help.
	ErrLibraryCapabilityAdmissionUnavailable = errors.New("the worker could not read the pool capability record, so the install was not admitted")

	// ErrLibraryCapabilitySetUnderivable: 501 carrying the detail code
	// "capability_required_set_unavailable". The worker could not derive a member's required
	// capability set. That is a fault in the worker, not in the bundle, and retrying will not
	// help.
	ErrLibraryCapabilitySetUnderivable = errors.New("the worker could not derive a member's required capability set, so the install was not admitted")

	// ErrLibraryInstallBadRequest: 400. Either the library name or bundle version is not
	// valid, or the bundle declares exposure `public` and the operator has not opted this
	// tenant in. The worker uses one status for both, so tell them apart by the message in
	// the UpstreamStatusError body. Retrying unchanged does not help.
	ErrLibraryInstallBadRequest = errors.New("the worker refused the install request as invalid")

	// ErrLibraryInstallForbidden: 403. The worker's entitlement check refused this tenant the
	// library, or the key may not install. Nothing was written.
	ErrLibraryInstallForbidden = errors.New("this tenant may not install the library")

	// ErrLibraryInstallUnsupported: 501. This deployment cannot install libraries, by design:
	// a sharded deployment does not (owner decision D55, cleat#3606) and MySQL does not (D41).
	// Retrying never helps. A 501 that carries one of the two capability-admission detail codes
	// is NOT this: see ErrLibraryCapabilityAdmissionUnavailable and
	// ErrLibraryCapabilitySetUnderivable.
	ErrLibraryInstallUnsupported = errors.New("this deployment cannot install workflow libraries")

	// ErrLibraryRouteMissing: any 404 WITHOUT that detail code, so one the install handler did
	// not write. The worker answers an unmatched /api/ path with a JSON 404 of its own
	// ({"error":"not found"}), the same status and shape as a missing bundle, so the body
	// alone cannot tell them apart; only the detail code can. The worker does not serve this
	// route: it is older than this client, or is a build without workflow libraries. It is not
	// ErrLibraryBundleNotFound, and publishing the bundle would not help.
	ErrLibraryRouteMissing = errors.New("the worker does not answer the library install route; it is older than this client or a build without workflow libraries")
)

// libraryBundleNotFoundDetail is the detail code the worker's install handler puts on its 404
// for a bundle that is not published (cmd/cleat-worker/library_install.go, which pins it).
const libraryBundleNotFoundDetail = "library_bundle_not_found"

// The detail codes the install handler puts on its capability refusals (cleat#5260;
// cmd/cleat-worker/library_install.go pins them).
const (
	libraryCapabilitiesUnmetDetail     = "library_capabilities_unmet"
	libraryCapabilityAdmissionDetail   = "capability_admission_unavailable"
	libraryCapabilityRequiredSetDetail = "capability_required_set_unavailable"
)

// InstalledLibraryMember is one definition an install wrote or refreshed.
type InstalledLibraryMember struct {
	Name     string `json:"name"`
	Version  int    `json:"version"`
	Exposure string `json:"exposure"`
}

// InstallLibraryResult says what an install did. PreviousBundleVersion is "" for a tenant's
// first install of the library, and otherwise the bundle the tenant held before this call.
type InstallLibraryResult struct {
	Library               string                   `json:"library"`
	BundleVersion         string                   `json:"bundle_version"`
	PreviousBundleVersion string                   `json:"previous_bundle_version,omitempty"`
	Members               []InstalledLibraryMember `json:"members"`
	// CapabilityCheck is non-nil when a member's required capability set could not be judged
	// (a component, say) and the member was installed without that check.
	CapabilityCheck *CapabilityCheck `json:"capability_check,omitempty"`
}

// CapabilityCheck is the worker's declared body for an artefact whose required capability set
// could not be judged: Status is "unmeasured" and Reason says why, naming the member.
type CapabilityCheck struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// MissingLibraryCapability is one unmet requirement of one member of a bundle.
type MissingLibraryCapability struct {
	// ID is the call id, such as "call.cleat_complete".
	ID string `json:"id"`
	// Code is "tier-lacks-capability" (no worker has served it) or "disabled-by-deployment".
	Code   string `json:"code"`
	Detail string `json:"detail"`
	// RequiredBy names the member that requires the id.
	RequiredBy string `json:"required_by"`
}

// UnmetLibraryCapabilitiesError is the 422 an install answers when a core member requires calls
// no worker has served. It matches ErrLibraryCapabilitiesUnmet with errors.Is, and a caller
// gets the list with errors.As.
type UnmetLibraryCapabilitiesError struct {
	// Missing lists every unmet requirement, not the first.
	Missing []MissingLibraryCapability
	// Truncated is true when the worker's reply was longer than this client reads (4096
	// bytes) and the list could not be decoded. Missing is then empty or short, and "nothing
	// is missing" is NOT what that means.
	Truncated bool
	// Message is the worker's own sentence.
	Message string

	upstream *UpstreamStatusError
}

func (e *UnmetLibraryCapabilitiesError) Error() string {
	if e.Truncated {
		return fmt.Sprintf("%s (the list of missing capabilities was cut off by the %d-byte read limit): %s",
			ErrLibraryCapabilitiesUnmet.Error(), doRequestErrorBodyLimit, e.upstream.Error())
	}
	return ErrLibraryCapabilitiesUnmet.Error() + ": " + e.Message
}

// Unwrap lets errors.Is match ErrLibraryCapabilitiesUnmet and errors.As reach the
// *UpstreamStatusError.
func (e *UnmetLibraryCapabilitiesError) Unwrap() []error {
	return []error{ErrLibraryCapabilitiesUnmet, e.upstream}
}

// MissingPlugin is one unmet plugin dependency of a bundle.
//
// The worker sends snake_case keys in missing_plugins.
type MissingPlugin struct {
	Name string `json:"name"`
	// Constraint is the version constraint as the member declared it. When two members
	// declare the plugin differently, both appear ("a; b").
	Constraint string `json:"constraint"`
	// DeclaredBy names the member that declared the dependency.
	DeclaredBy string `json:"declared_by"`
}

// UnmetLibraryPluginsError is the 422 an install answers when the bundle needs plugins no
// worker has registered. It matches ErrLibraryPluginsUnmet with errors.Is, and a caller
// gets the list with errors.As.
type UnmetLibraryPluginsError struct {
	// Missing lists every unmet dependency, not the first.
	Missing []MissingPlugin
	// Truncated is true when the worker's reply was longer than this client reads (4096
	// bytes) and the list could not be decoded. Missing is then empty or short, and "no
	// missing plugins" is NOT what that means: deploy what the message names and try again.
	Truncated bool
	// Message is the worker's own sentence.
	Message string

	upstream *UpstreamStatusError
}

func (e *UnmetLibraryPluginsError) Error() string {
	if e.Truncated {
		return fmt.Sprintf("%s (the list of missing plugins was cut off by the %d-byte read limit): %s",
			ErrLibraryPluginsUnmet.Error(), doRequestErrorBodyLimit, e.upstream.Error())
	}
	return ErrLibraryPluginsUnmet.Error() + ": " + e.Message
}

// Unwrap lets errors.Is match ErrLibraryPluginsUnmet and errors.As reach the
// *UpstreamStatusError.
func (e *UnmetLibraryPluginsError) Unwrap() []error {
	return []error{ErrLibraryPluginsUnmet, e.upstream}
}

// InstallLibrary installs the published bundle `bundleVersion` of `library` into the
// tenant this client's key belongs to. The install is one transaction: every member is
// written and the install recorded, or nothing is. Installing the bundle the tenant
// already holds is idempotent; installing a different bundle of the same library is an
// upgrade, and in-flight runs stay on the definitions they started on.
//
// Install is callable with the tenant's own key (publish is operator-only, owner decision
// D40, and is not here). The tenant is the key's: Client.TenantID plays no part.
//
// A sharded deployment and a MySQL deployment answer 501 by design (owner decisions D55
// and D41), which is ErrLibraryInstallUnsupported. The refusals are listed on the
// ErrLibrary* variables; any other non-2xx is a plain *UpstreamStatusError.
func (c *Client) InstallLibrary(ctx context.Context, library, bundleVersion string) (*InstallLibraryResult, error) {
	if library == "" || bundleVersion == "" {
		return nil, errors.New("install library: a library name and a bundle version are both required")
	}
	body, err := json.Marshal(map[string]string{"bundle_version": bundleVersion})
	if err != nil {
		return nil, fmt.Errorf("marshal request body: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.BaseURL+"/api/libraries/"+url.PathEscape(library)+"/install", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.doRequest(req)
	if err != nil {
		var up *UpstreamStatusError
		if errors.As(err, &up) {
			return nil, fmt.Errorf("install library %q: %w", library, classifyLibraryInstall(up))
		}
		return nil, fmt.Errorf("install library %q: %w", library, err)
	}
	defer resp.Body.Close()

	var result InstallLibraryResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	return &result, nil
}

// classifyLibraryInstall turns the upstream refusal of an install into the typed error for
// its status, wrapping the *UpstreamStatusError so the status and body stay reachable.
func classifyLibraryInstall(up *UpstreamStatusError) error {
	switch up.Status {
	case http.StatusBadRequest:
		return fmt.Errorf("%w: %w", ErrLibraryInstallBadRequest, up)
	case http.StatusForbidden:
		return fmt.Errorf("%w: %w", ErrLibraryInstallForbidden, up)
	case http.StatusConflict:
		return fmt.Errorf("%w: %w", ErrLibraryDefinitionCollision, up)
	case http.StatusNotImplemented:
		switch installDetail(up.Body) {
		case libraryCapabilityAdmissionDetail:
			return fmt.Errorf("%w: %w", ErrLibraryCapabilityAdmissionUnavailable, up)
		case libraryCapabilityRequiredSetDetail:
			return fmt.Errorf("%w: %w", ErrLibraryCapabilitySetUnderivable, up)
		}
		return fmt.Errorf("%w: %w", ErrLibraryInstallUnsupported, up)
	case http.StatusNotFound:
		// Only the install handler writes the detail code, so its presence means the handler
		// ran and the bundle is what is missing. Its absence is NOT evidence of a missing
		// bundle: a worker without this route answers {"error":"not found"} here.
		var e struct {
			Detail string `json:"detail"`
		}
		if json.Unmarshal(up.Body, &e) == nil && e.Detail == libraryBundleNotFoundDetail {
			return fmt.Errorf("%w: %w", ErrLibraryBundleNotFound, up)
		}
		return fmt.Errorf("%w: %w", ErrLibraryRouteMissing, up)
	case http.StatusUnprocessableEntity:
		if isCapabilityRefusal(up.Body) {
			return unmetLibraryCapabilities(up)
		}
		return unmetLibraryPlugins(up)
	}
	return up
}

// installDetail returns the top-level detail code of a refusal body, or "" when the body does
// not decode or has none.
func installDetail(body []byte) string {
	var e struct {
		Detail string `json:"detail"`
	}
	if json.Unmarshal(body, &e) != nil {
		return ""
	}
	return e.Detail
}

// isCapabilityRefusal says whether a 422 is the capability refusal. The worker writes the detail
// first (a Go map is encoded key-sorted, and "detail" sorts before "error" and
// "missing_capabilities"), so a body cut at doRequest's read limit still carries it; that body
// does not decode, which is why the fallback reads the bytes. The plugin refusal carries no
// detail, so it never matches.
func isCapabilityRefusal(body []byte) bool {
	if installDetail(body) == libraryCapabilitiesUnmetDetail {
		return true
	}
	return bytes.Contains(body, []byte(`"detail":"`+libraryCapabilitiesUnmetDetail+`"`))
}

func unmetLibraryCapabilities(up *UpstreamStatusError) error {
	var parsed struct {
		Error   string                     `json:"error"`
		Missing []MissingLibraryCapability `json:"missing_capabilities"`
	}
	if err := json.Unmarshal(up.Body, &parsed); err != nil {
		return &UnmetLibraryCapabilitiesError{
			Truncated: len(up.Body) >= doRequestErrorBodyLimit,
			Message:   strings.TrimSpace(string(up.Body)),
			upstream:  up,
		}
	}
	return &UnmetLibraryCapabilitiesError{Missing: parsed.Missing, Message: parsed.Error, upstream: up}
}

func unmetLibraryPlugins(up *UpstreamStatusError) error {
	var parsed struct {
		Error          string          `json:"error"`
		MissingPlugins []MissingPlugin `json:"missing_plugins"`
	}
	if err := json.Unmarshal(up.Body, &parsed); err != nil {
		// The reply was cut at doRequest's read limit, or is not the worker's. Say that the
		// list is unknown rather than report an empty one.
		return &UnmetLibraryPluginsError{
			Truncated: len(up.Body) >= doRequestErrorBodyLimit,
			Message:   strings.TrimSpace(string(up.Body)),
			upstream:  up,
		}
	}
	return &UnmetLibraryPluginsError{Missing: parsed.MissingPlugins, Message: parsed.Error, upstream: up}
}
