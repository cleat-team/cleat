package main

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/cleat-team/cleat/engine"
)

// serviceGrantsOpen is the only grants mode this release applies: any tenant
// may call the service. Default-deny ("required") arrives in a later release.
const serviceGrantsOpen = "open"

// serviceDecl is one declared service, from --service-endpoints (legacy) or
// from --services-file.
type serviceDecl struct {
	// base is scheme://[userinfo@]host[:port][/path] with the trailing "/"
	// trimmed. User-info is possible only for a legacy entry: a file entry
	// that carries it is refused at boot.
	base string
	// grants is "open" only, in this release.
	grants string
	// pathTemplate is "" for the default route {base}/call/{service}/{operation}.
	pathTemplate string
	// operations is nil for "any operation"; non-nil is an allowlist, sorted.
	operations []string
	// legacy marks an entry that came from --service-endpoints.
	legacy bool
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
