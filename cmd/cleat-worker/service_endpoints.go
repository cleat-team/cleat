package main

import (
	"crypto/x509"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// The two grants modes a declaration can carry (cleat#4515 S4).
//
// serviceGrantsOpen: any tenant on the worker may call the service.
// serviceGrantsRequired: only a tenant the operator has granted the service may
// call it (default-deny). A --service-endpoints entry is always open; only a
// services-file entry can say "required".
const (
	serviceGrantsOpen     = "open"
	serviceGrantsRequired = "required"
)

// serviceDecl is one declared service, from --service-endpoints (legacy) or
// from --services-file.
type serviceDecl struct {
	// base is scheme://[userinfo@]host[:port][/path] with the trailing "/"
	// trimmed. User-info is possible only for a legacy entry: a file entry
	// that carries it is refused at boot.
	base string
	// grants is one of the two serviceGrants* modes above: "open" (any tenant)
	// or "required" (default-deny; the tenant needs a row in
	// admin.tenant_service_grants). A legacy --service-endpoints entry is
	// always "open".
	grants string
	// pathTemplate is "" for the default route {base}/call/{service}/{operation}.
	pathTemplate string
	// operations is nil for "any operation"; non-nil is an allowlist, sorted.
	operations []string
	// legacy marks an entry that came from --service-endpoints.
	legacy bool

	// loopback and private permit the declared host into the corresponding
	// exemptible range class (engine.EgressRangeClass): loopback for 127.0.0.0/8
	// and ::1/128, private for RFC1918-and-like space. BOTH DEFAULT FALSE: a
	// services-file entry reaches a private address only when it says so.
	//
	// A legacy flag entry keeps the class-blind exemption and never reads
	// these; they live on the one record type so the guard can be built from
	// it without a second struct. cleat#4515 S2b.
	loopback bool
	private  bool

	// caFile is the path of an optional per-service CA bundle; caDigest is the
	// sha256 of its CONTENT ("sha256:<hex>"), which is what the boot hash
	// carries; caPool is the system roots plus that bundle. A nil caPool means
	// no per-service CA was declared, and the client is built as it was.
	caFile   string
	caDigest string
	caPool   *x509.CertPool

	// timeout is the per-service client timeout, and 0 means "use the global"
	// (the reclaim-derived c.serviceCallTimeout). A services-file value must be
	// positive and no larger than that global; the loader refuses anything else.
	timeout time.Duration

	// maxResponseBytes is the per-service response-body cap. 0 means the
	// default, serviceResponseMaxBytes. A services-file value must be positive.
	maxResponseBytes int64

	// credentialHeader is the header the operator credential rides, and
	// credential is its value, read once at boot from credential_file or
	// credential_env. "" in credentialHeader means this service has no
	// operator credential. THE VALUE IS NEVER LOGGED, HASHED, RECORDED OR PUT
	// IN AN ERROR: the boot hash carries credentialHeader and a presence flag
	// only. cleat#4515 S3.
	credentialHeader string
	credential       string

	// secrets is the optional per-service allowlist: every ${secret:NAME} a
	// request body references must be named here, or the call is refused
	// permanently before any dial. nil is today's behaviour (no allowlist); a
	// NON-NIL empty slice is an allowlist that names nothing, which is not the
	// same thing (S-h). cleat#4515 S3.
	secrets []string
}

// responseLimit is the response-body cap this declaration gets: its own
// max_response_bytes when set, else the default serviceResponseMaxBytes.
func (d serviceDecl) responseLimit() int64 {
	if d.maxResponseBytes > 0 {
		return d.maxResponseBytes
	}
	return serviceResponseMaxBytes
}

// requestURL is the ONE place a service request URL is built: call,
// ResolveCall and ReplayUnderOriginalKey all use it, so the three cannot
// disagree about where a request goes.
func (d serviceDecl) requestURL(service, operation string) string {
	if d.pathTemplate == "" {
		return d.base + "/call/" + url.PathEscape(service) + "/" + url.PathEscape(operation)
	}
	return d.base + strings.Replace(d.pathTemplate, "{operation}", url.PathEscape(operation), 1)
}

// permits returns nil when the service declares no operations list or lists
// operation. Otherwise it is a PERMANENT error, raised before any dial.
func (d serviceDecl) permits(service, operation string) error {
	if d.operations == nil {
		return nil
	}
	for _, o := range d.operations {
		if o == operation {
			return nil
		}
	}
	return engine.NewPermanentError(service+"."+operation, "",
		fmt.Errorf("service %q does not declare operation %q in its operations list; refused before dialling",
			service, operation))
}

// permitsSecrets refuses, permanently and BEFORE any dial or secret resolution,
// a request body that references a secret this service's allowlist does not
// name. A nil list is today's behaviour: no allowlist, every reference
// permitted (row 18, "When absent, today's behaviour holds"). A non-nil empty
// list permits nothing, which is the plain meaning of an allowlist that names
// no secret.
//
// EVERY reference is checked, not only the first: a body may carry several, and
// stopping at the first permitted one would let the rest through. The scan is
// engine.SecretRefNames -- the same grammar the substitution uses, never a
// second regex.
//
// The message names the service, the secret and the allowlist; never a
// resolved value (there is none yet) and never the request body.
func (d serviceDecl) permitsSecrets(service, operation, requestJSON string) error {
	if d.secrets == nil {
		return nil
	}
	names := engine.SecretRefNames(requestJSON)
	if len(names) == 0 {
		return nil
	}
	allowed := make(map[string]bool, len(d.secrets))
	for _, s := range d.secrets {
		allowed[s] = true
	}
	for _, n := range names {
		if !allowed[n] {
			return engine.NewPermanentError(service+"."+operation, "", fmt.Errorf(
				"service %q: the request references secret %q, which its secrets allowlist %v does not name; refused before dialling",
				service, n, d.secrets))
		}
	}
	return nil
}

// validateServiceName is the name rule both --service-endpoints and
// --services-file apply: not empty, no dot.
func validateServiceName(name string) error {
	if name == "" {
		return fmt.Errorf("service has an empty name")
	}
	if strings.Contains(name, ".") {
		// The guest calls h.DurableCall("billing", "charge", ...), so the
		// service is the first argument alone. Accepting "billing.charge"
		// here would register a key nothing ever looks up, and the failure
		// would be a "not configured" error naming a service that is in
		// the config file.
		return fmt.Errorf("service endpoint name %q contains a dot: register the "+
			"service, not service.operation -- the operation is a route on it", name)
	}
	return nil
}

// validateServiceURL is the URL rule both flags apply: it parses, is http or
// https, and has a host. It returns the base (trailing "/" trimmed) and the
// parsed URL. Its messages echo raw, as the released flag always has; the
// --services-file loader screens a file entry for user-info first, so no file
// credential reaches them.
func validateServiceURL(name, raw string) (string, *url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", nil, fmt.Errorf("service %q: %w", name, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", nil, fmt.Errorf("service %q: url must be http or https, got %q", name, u.Scheme)
	}
	if u.Host == "" {
		return "", nil, fmt.Errorf("service %q: url has no host: %q", name, raw)
	}
	return strings.TrimRight(raw, "/"), u, nil
}

// parseServiceEndpoints turns --service-endpoints into a service -> serviceDecl map (each entry
// legacy, grants open, no template, no operations list).
//
// The format is `name=url`, comma separated, matching --egress-allowlist's
// shape rather than inventing a second one:
//
//	--service-endpoints "billing=https://billing.internal,crm=https://crm.internal"
//
// KEYED BY SERVICE, NOT BY SERVICE.OPERATION. forwardToService already builds
// `{base}/call/{service}/{operation}`, so the operation is a route on the
// service rather than a separate registration. A service that needs two base
// URLs for two operations is two services.
//
// EVERY ERROR HERE IS FATAL AT BOOT, and that is the point of validating in one
// place rather than at the call site. An endpoint that is missing, malformed or
// http-on-a-typo is a configuration mistake, and the moment to report a
// configuration mistake is startup -- not the first time a workflow reaches
// that service, which may be days later, inside a retry, with the error
// surfacing as a failed call rather than as a bad flag.
func parseServiceEndpoints(v string) (map[string]serviceDecl, error) {
	out := map[string]serviceDecl{}
	for _, entry := range splitCommaList(v) {
		name, raw, ok := strings.Cut(entry, "=")
		if !ok {
			return nil, fmt.Errorf("service endpoint %q is not name=url", entry)
		}
		name = strings.TrimSpace(name)
		raw = strings.TrimSpace(raw)
		if name == "" || raw == "" {
			return nil, fmt.Errorf("service endpoint %q has an empty name or url", entry)
		}
		if err := validateServiceName(name); err != nil {
			return nil, err
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("service %q is registered twice", name)
		}
		base, _, err := validateServiceURL(name, raw)
		if err != nil {
			return nil, err
		}
		out[name] = serviceDecl{base: base, grants: serviceGrantsOpen, legacy: true}
	}
	return out, nil
}
