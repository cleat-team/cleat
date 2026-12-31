package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// VersionStoreResolver resolves the WorkflowStore scoped to an HTTP
// request's authenticated tenant. Implementations write the error response
// themselves and return ok=false when no store can be resolved (no
// authenticated tenant, or a tenant whose store cannot be opened), mirroring
// cmd/cleat-worker's apiServer.scopedStore -- which is exactly what
// production wiring passes here (see the call in cmd/cleat-worker/main.go).
//
// This type exists because RegisterVersionHandler used to take a single
// process-wide WorkflowStore, opened once at boot against the default
// tenant. Every version endpoint -- including
// POST /api/versions/<name>/<v>/purge, which permanently deletes workflow
// definitions -- then served every caller from that one tenant's data
// regardless of who authenticated, and any caller could purge the default
// tenant's definitions. Routing each request through a resolver is the same
// fix cmd/cleat-worker/server.go applies to every other handler; this
// package cannot import cmd/cleat-worker's apiServer or the auth package
// directly (auth already imports engine), so the resolver is the seam
// between them.
type VersionStoreResolver func(w http.ResponseWriter, r *http.Request) (store WorkflowStore, ok bool)

// StaticVersionStore returns a VersionStoreResolver that always resolves to
// store, regardless of the request. It exists for callers that have no
// per-request tenant to scope to -- tests, and an embedded/local-dev setup
// that only ever has one tenant. Production HTTP wiring must not use this:
// it recreates exactly the defect VersionStoreResolver exists to close.
func StaticVersionStore(store WorkflowStore) VersionStoreResolver {
	return func(http.ResponseWriter, *http.Request) (WorkflowStore, bool) {
		return store, true
	}
}

// RegisterVersionHandler adds version management HTTP endpoints to the given
// ServeMux. All routes are prefixed with /api/versions. resolve is called
// once per request to obtain the tenant-scoped store; see
// VersionStoreResolver.
//
// Endpoints:
//
//	GET    /api/versions              — list all versions with metrics
//	GET    /api/versions/<name>       — list versions for a specific workflow
//	                                    (cannot address a workflow named "stale":
//	                                    that path is the alert report below)
//	GET    /api/versions/by-name/<name>       — the same listing, for any name,
//	                                    including "stale" and names containing "/"
//	GET    /api/versions/by-name/<name>/tags  — channel tags of the definition, of
//	                                    any exposure (an internal one too); 404
//	                                    when the name has no versions
//	POST   /api/versions/<name>/<v>/deprecate     — mark version deprecated
//	POST   /api/versions/<name>/<v>/restore       — mark version active
//	POST   /api/versions/<name>/<v>/purge         — delete version permanently
//	GET    /api/versions/stale        — list stale version alerts
//	POST   /api/versions/gc           — run garbage collection. An empty name
//	                                    under by-name/ is a 400, never "all".
//	                                    Query: dry_run=true, min_versions=N,
//	                                    max_age=<Go duration, e.g. 720h>
func RegisterVersionHandler(mux *http.ServeMux, resolve VersionStoreResolver) {
	h := &versionHandler{resolve: resolve}
	mux.HandleFunc("/api/versions", h.handleVersions)
	mux.HandleFunc("/api/versions/", h.handleVersions)
}

type versionHandler struct {
	resolve VersionStoreResolver
}

func (h *versionHandler) handleVersions(w http.ResponseWriter, r *http.Request) {
	// Segments of the ENCODED path, each decoded on its own, so a name containing
	// "/" arrives as one segment (cleat#5032). Splitting the decoded URL.Path made
	// the %2F of "team/x" a separator and the name unaddressable.
	parts, ok := versionSegments(r)
	if !ok {
		writeVersionError(w, 404, "not found")
		return
	}

	// Exact match: /api/versions, and /api/versions/ (one empty segment).
	if len(parts) == 0 || (len(parts) == 1 && parts[0] == "") {
		h.listAllVersions(w, r)
		return
	}

	// Stale alerts: /api/versions/stale. A workflow named "stale" cannot be
	// listed here; it is listed at /api/versions/by-name/stale (cleat#5031).
	if len(parts) == 1 && parts[0] == "stale" {
		h.listStaleAlerts(w, r)
		return
	}

	// Garbage collection: /api/versions/gc
	if len(parts) == 1 && parts[0] == "gc" && r.Method == http.MethodPost {
		h.runGC(w, r)
		return
	}

	// /api/versions/by-name/<name> and /api/versions/by-name/<name>/tags. Two and
	// three segments: the legacy listing is one and the actions are three with a
	// numeric second segment, so a workflow named "by-name" keeps both. An empty
	// name is refused, because ListWorkflowDefs("") means every definition.
	if len(parts) == 2 && parts[0] == "by-name" {
		if parts[1] == "" {
			writeVersionError(w, 400, "workflow name is required")
			return
		}
		h.listWorkflowVersions(w, r, parts[1])
		return
	}
	if len(parts) == 3 && parts[0] == "by-name" && parts[2] == "tags" {
		if parts[1] == "" {
			writeVersionError(w, 400, "workflow name is required")
			return
		}
		h.listWorkflowTags(w, r, parts[1])
		return
	}

	// /api/versions/<name> or /api/versions/<name>/<v>/<action>
	name := parts[0]

	if len(parts) == 1 {
		h.listWorkflowVersions(w, r, name)
		return
	}

	if len(parts) < 3 {
		writeVersionError(w, 400, "bad request")
		return
	}

	version, err := strconv.Atoi(parts[1])
	if err != nil {
		writeVersionError(w, 400, "invalid version: "+parts[1])
		return
	}

	action := parts[2]
	switch action {
	case "deprecate":
		h.markDeprecated(w, r, name, version, true)
	case "restore":
		h.markDeprecated(w, r, name, version, false)
	case "purge":
		h.purgeVersion(w, r, name, version)
	default:
		writeVersionError(w, 404, "unknown action: "+action)
	}
}

// versionSegments returns the decoded segments of r's path after /api/versions,
// one per "/" in the encoded path. ok is false for a path outside /api/versions
// or an escape that does not decode. A bare "/api/versions" is no segments and
// "/api/versions/" is one empty segment; no other trailing empty segment is
// dropped, so by-name/ stays ["by-name", ""] and is refused as an empty name.
func versionSegments(r *http.Request) ([]string, bool) {
	got := strings.Split(r.URL.EscapedPath(), "/")
	if len(got) < 3 {
		return nil, false
	}
	dec := make([]string, len(got))
	for i, seg := range got {
		d, err := url.PathUnescape(seg)
		if err != nil {
			return nil, false
		}
		dec[i] = d
	}
	if dec[0] != "" || dec[1] != "api" || dec[2] != "versions" {
		return nil, false
	}
	return dec[3:], true
}

func (h *versionHandler) listAllVersions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeVersionError(w, 405, "method not allowed")
		return
	}
	store, ok := h.resolve(w, r)
	if !ok {
		return
	}
	summary, err := CollectVersionMetrics(r.Context(), store)
	if err != nil {
		writeVersionError(w, 500, err.Error())
		return
	}
	writeVersionJSON(w, 200, summary)
}

func (h *versionHandler) listWorkflowVersions(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodGet {
		writeVersionError(w, 405, "method not allowed")
		return
	}
	store, ok := h.resolve(w, r)
	if !ok {
		return
	}
	defs, err := store.ListWorkflowDefs(r.Context(), name)
	if err != nil {
		writeVersionError(w, 500, err.Error())
		return
	}
	if defs == nil {
		defs = []WorkflowDef{}
	}
	writeVersionJSON(w, 200, defs)
}

// listWorkflowTags answers GET /api/versions/by-name/<name>/tags: the channel
// tags of a definition, whatever the exposure of its versions (cleat#5030).
//
// GET /api/workflows/<name>/tags answers 404 for a definition with any internal
// version, because that route is an ingress route and exposure governs ingress.
// Reading a tag is administration, like listing the versions beside it, which
// has never consulted exposure; a build resolving an internal child's channel
// needs the read. The store is the request's tenant-scoped one, so another
// tenant's definition is as absent here as anywhere.
//
// A name with no versions is a 404 with the text the workflow route uses, and a
// definition with no tags is {} rather than null.
func (h *versionHandler) listWorkflowTags(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodGet {
		writeVersionError(w, 405, "method not allowed")
		return
	}
	store, ok := h.resolve(w, r)
	if !ok {
		return
	}
	defs, err := store.ListWorkflowDefs(r.Context(), name)
	if err != nil {
		h.writeTagsReadError(w, r, "versions", err)
		return
	}
	if len(defs) == 0 {
		writeVersionError(w, 404, "workflow definition not found")
		return
	}
	tags, err := store.GetWorkflowTags(r.Context(), name)
	if err != nil {
		h.writeTagsReadError(w, r, "tags", err)
		return
	}
	if tags == nil {
		tags = map[string]int{}
	}
	writeVersionJSON(w, 200, tags)
}

// writeTagsReadError logs a failed store read and answers a fixed 500, so a
// driver's text does not reach the client (cleat#3785).
func (h *versionHandler) writeTagsReadError(w http.ResponseWriter, r *http.Request, what string, err error) {
	slog.Default().ErrorContext(r.Context(), "reading a definition's tags failed",
		"method", r.Method, "what", what, "error", err)
	writeVersionError(w, 500, "internal error")
}

func (h *versionHandler) listStaleAlerts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeVersionError(w, 405, "method not allowed")
		return
	}
	store, ok := h.resolve(w, r)
	if !ok {
		return
	}
	alerts, err := CheckStaleVersions(r.Context(), store, defaultStaleThreshold, defaultPurgeThreshold)
	if err != nil {
		writeVersionError(w, 500, err.Error())
		return
	}
	if alerts == nil {
		alerts = []StaleVersionAlert{}
	}
	writeVersionJSON(w, 200, alerts)
}

func (h *versionHandler) runGC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeVersionError(w, 405, "method not allowed")
		return
	}
	store, ok := h.resolve(w, r)
	if !ok {
		return
	}
	opts := DefaultGCOptions()
	q := r.URL.Query()
	if q.Get("dry_run") == "true" {
		opts.DryRun = true
	}
	// RETENTION IS OVERRIDABLE HERE TOO. Until cleat#1315 this read only
	// dry_run and took DefaultGCOptions() wholesale, so the policy --
	// MinVersionsToKeep=3, MaxVersionAge=30d -- was compiled in and unreachable
	// from any interface.
	//
	// A malformed value is REFUSED rather than ignored. Falling back to the
	// default would run a destructive sweep under a policy the caller did not
	// ask for and report success, which is the shape this change exists to
	// remove.
	if v := q.Get("min_versions"); v != "" {
		n, err := strconv.Atoi(v)
		// n >= 1, not n >= 0. GarbageCollectVersions normalises
		// MinVersionsToKeep <= 0 back to DefaultMinVersionsToKeep, so accepting
		// 0 here would answer 200 and then sweep under a policy of 3 -- the
		// silent substitution this change exists to remove, reintroduced at the
		// boundary meant to prevent it.
		if err != nil || n < 1 {
			writeVersionError(w, 400, fmt.Sprintf(
				"min_versions must be an integer >= 1, got %q (0 is not accepted: the "+
					"sweep treats it as unset and substitutes %d)", v, DefaultMinVersionsToKeep))
			return
		}
		opts.MinVersionsToKeep = n
	}
	if v := q.Get("max_age"); v != "" {
		d, err := time.ParseDuration(v)
		// d > 0 for the same reason as min_versions above.
		if err != nil || d <= 0 {
			writeVersionError(w, 400, fmt.Sprintf(
				"max_age must be a positive Go duration such as 720h, got %q (0 is not "+
					"accepted: the sweep treats it as unset and substitutes %s)",
				v, DefaultMaxVersionAge))
			return
		}
		opts.MaxVersionAge = d
	}
	result, err := GarbageCollectVersions(r.Context(), store, opts)
	if err != nil {
		writeVersionError(w, 500, err.Error())
		return
	}
	writeVersionJSON(w, 200, result)
}

func (h *versionHandler) markDeprecated(w http.ResponseWriter, r *http.Request, name string, version int, deprecated bool) {
	if r.Method != http.MethodPost {
		writeVersionError(w, 405, "method not allowed")
		return
	}
	store, ok := h.resolve(w, r)
	if !ok {
		return
	}
	if err := store.MarkVersionDeprecated(r.Context(), name, version, deprecated); err != nil {
		writeVersionError(w, versionWriteStatus(err), err.Error())
		return
	}
	status := "deprecated"
	if !deprecated {
		status = "restored"
	}
	writeVersionJSON(w, 200, map[string]string{"status": status})
}

func (h *versionHandler) purgeVersion(w http.ResponseWriter, r *http.Request, name string, version int) {
	if r.Method != http.MethodPost {
		writeVersionError(w, 405, "method not allowed")
		return
	}
	store, ok := h.resolve(w, r)
	if !ok {
		return
	}
	if err := store.PurgeWorkflowDef(r.Context(), name, version); err != nil {
		writeVersionError(w, versionWriteStatus(err), err.Error())
		return
	}
	writeVersionJSON(w, 200, map[string]string{"status": "purged"})
}

// versionWriteStatus is the HTTP status for a failed deprecate or purge. Only the cross-shard lock
// timeout (cleat#3547) is a conflict: another write to this version holds the lock, nothing was
// written, and the same request will work once it finishes. Every other store error stays a 500.
func versionWriteStatus(err error) int {
	if errors.Is(err, ErrWorkflowDefDeployInProgress) {
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

// writeVersionJSON is a standalone JSON response writer for this package.
//
// The four 200 bodies that carry data -- the metrics summary, the stale alerts,
// the GC result and, through the same aliases, their elements -- are the
// versionwire types the OpenAPI document declares (cleat#5005), so the encoder
// and the document name one type.
func writeVersionJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// writeVersionError writes a JSON error response.
func writeVersionError(w http.ResponseWriter, status int, msg string) {
	writeVersionJSON(w, status, map[string]string{"error": msg})
}

// Default thresholds for stale version checking.
const (
	defaultStaleThreshold = 7 * 24 * time.Hour  // 7 days
	defaultPurgeThreshold = 30 * 24 * time.Hour // 30 days
)
