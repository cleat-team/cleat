package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// --services-file: a JSON file of declared services, merged at boot with
// --service-endpoints. cleat#4515, S2a; the specification is
// docs/design/declared-services.md.
//
//	{"services": {"priorauth": {
//	    "url": "https://priorauth.internal/api",
//	    "grants": "open",
//	    "path_template": "/v1/{operation}",
//	    "operations": ["GetCoverage"]}}}
//
// EVERY ERROR HERE IS FATAL AT BOOT and names the entry, for the reason
// parseServiceEndpoints gives. A file that cannot be read, is empty or names no
// service is refused rather than read as "no services", because an operator who
// passed the flag meant to declare something.

// servicesFileTop and servicesFileEntry are the shapes this release accepts.
// A field they do not name is a boot error (DisallowUnknownFields), so a typo
// is never silently ignored. S2b has added its fields HERE (and to
// laterReleaseFields' test); S3 and S4 add theirs the same way, deliberately.
type servicesFileTop struct {
	Services json.RawMessage `json:"services"`
}

type servicesFileEntry struct {
	URL          string    `json:"url"`
	Grants       *string   `json:"grants"`        // pointer: missing is not ""
	PathTemplate string    `json:"path_template"` // "" = the default route
	Operations   *[]string `json:"operations"`    // pointer: absent is not []

	// S2b. Both default false; see serviceDecl's fields.
	Private  bool `json:"private"`
	Loopback bool `json:"loopback"`

	// ca_file is an optional PEM bundle of extra CAs for this service's TLS
	// connections. timeout is a duration string ("100ms"); max_response_bytes
	// is a pointer so "absent" is told apart from a 0 the loader must refuse.
	CAFile           string `json:"ca_file"`
	Timeout          string `json:"timeout"`
	MaxResponseBytes *int64 `json:"max_response_bytes"`

	// S3. credential_header names the header the operator credential rides,
	// and exactly one of credential_file / credential_env is its boot-time
	// source. secrets is a pointer: absent (nil) is not an empty list ([]),
	// and the two mean different things -- no allowlist versus an allowlist
	// that names nothing.
	CredentialHeader string    `json:"credential_header"`
	CredentialFile   string    `json:"credential_file"`
	CredentialEnv    string    `json:"credential_env"`
	Secrets          *[]string `json:"secrets"`
}

// laterReleaseFields names the fields this release of the worker does not
// accept, with the recorded reason each is refused. It is used ONLY to word a
// refusal that DisallowUnknownFields already produces: deleting a name changes
// the wording, never whether the entry is refused.
//
// S3 removed the four fields it implements (credential_header, credential_file,
// credential_env, secrets), which now load. tenant_auth_header stays refused
// because the design does not yet say where the header's own secret name is
// written (recorded question S-a in the slice's PR); "a later release" would be
// the wrong wording, because this IS the release that carries S3.
var laterReleaseFields = map[string]string{
	"tenant_auth_header": "the design does not yet say where the header's secret name is written",
}

func laterReleaseRefusal(service, field string) (string, bool) {
	reason, ok := laterReleaseFields[field]
	if !ok {
		return "", false
	}
	return fmt.Sprintf("service %q: field %q is not supported by this release of the worker: %s (cleat#4515)",
		service, field, reason), true
}

// jsonFieldNames returns the json tag names of a struct, by reflection, so a
// field added to the struct teaches jsonObjectKeys without a second edit.
func jsonFieldNames(v any) []string {
	t := reflect.TypeOf(v)
	var out []string
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name != "" && name != "-" {
			out = append(out, name)
		}
	}
	return out
}

// jsonObjectKeys walks one JSON object and returns its keys in DOCUMENT order
// with each raw value. encoding/json cannot say any of what this refuses: it
// keeps the last of a repeated key, matches a key without regard to case, and
// reads null as absent. For a file whose "grants" decides whether a service is
// open, each of those is a way to load something other than what the operator
// wrote, so each is a boot error here.
//
// It does NOT refuse an unknown key: that is DisallowUnknownFields' job.
// fieldsOf, when non-nil, is a struct whose json names a key must spell
// exactly.
func jsonObjectKeys(raw json.RawMessage, where string, fieldsOf any) ([]string, map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, nil, fmt.Errorf("%s is not a JSON object: %v", where, err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, nil, fmt.Errorf("%s is not a JSON object", where)
	}
	var known []string
	if fieldsOf != nil {
		known = jsonFieldNames(fieldsOf)
	}
	var keys []string
	vals := map[string]json.RawMessage{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %v", where, err)
		}
		key, _ := kt.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, nil, fmt.Errorf("%s: field %q: %v", where, key, err)
		}
		if _, dup := vals[key]; dup {
			return nil, nil, fmt.Errorf("%s: key %q appears twice; a repeated key would silently keep only the last value", where, key)
		}
		for _, k := range known {
			if k != key && strings.EqualFold(k, key) {
				return nil, nil, fmt.Errorf("%s: field %q must be spelled %q", where, key, k)
			}
		}
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			if fieldsOf != nil {
				if msg, ok := laterReleaseRefusal(strings.TrimPrefix(where, "service "), key); ok {
					return nil, nil, errors.New(msg)
				}
			}
			return nil, nil, fmt.Errorf("%s: field %q is null; omit it or give a value", where, key)
		}
		keys = append(keys, key)
		vals[key] = v
	}
	if _, err := dec.Token(); err != nil { // the closing }
		return nil, nil, fmt.Errorf("%s: %v", where, err)
	}
	return keys, vals, nil
}

// strictDecode decodes raw into out refusing an unknown field and any data
// after the value.
func strictDecode(raw []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("unexpected data after the JSON value")
	}
	return nil
}

// The text encoding/json gives for a field the struct does not name. The
// translation below depends on it deliberately: if a Go release rewords it the
// generic branch is taken, and the test that asserts the later-release wording
// goes red, which is the loud direction.
var unknownFieldRE = regexp.MustCompile(`^json: unknown field "(.*)"$`)

// validOperationName is the charset a workflow can name a service or an
// operation with: [a-zA-Z0-9._-]+. It COPIES the rule of engine/memory.go's
// validServiceName, which is unexported, so the engine cannot be edited here.
func validOperationName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// loadServicesFile reads and validates a --services-file.
func loadServicesFile(path string) (map[string]serviceDecl, error) {
	decls, err := loadServicesFileBytes(path)
	if err != nil {
		return nil, fmt.Errorf("--services-file %s: %w", path, err)
	}
	return decls, nil
}

func loadServicesFileBytes(path string) (map[string]serviceDecl, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, errors.New("the file is empty")
	}
	if _, _, err := jsonObjectKeys(b, "top level", servicesFileTop{}); err != nil {
		return nil, err
	}
	var top servicesFileTop
	if err := strictDecode(b, &top); err != nil {
		if m := unknownFieldRE.FindStringSubmatch(err.Error()); m != nil {
			return nil, fmt.Errorf("top level: unknown field %q (the file is {\"services\": {...}})", m[1])
		}
		return nil, err
	}
	if len(top.Services) == 0 {
		return nil, errors.New(`the file names no services (it must be {"services": {"<name>": {...}}})`)
	}
	names, vals, err := jsonObjectKeys(top.Services, "services", nil)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, errors.New(`the file names no services (the "services" object is empty)`)
	}
	out := make(map[string]serviceDecl, len(names))
	for _, name := range names { // document order: a file with two bad entries always names the first
		d, err := decodeServiceEntry(name, vals[name])
		if err != nil {
			return nil, err
		}
		out[name] = d
	}
	return out, nil
}

func decodeServiceEntry(name string, raw json.RawMessage) (serviceDecl, error) {
	where := "service " + name
	if _, _, err := jsonObjectKeys(raw, where, servicesFileEntry{}); err != nil {
		return serviceDecl{}, err
	}
	var e servicesFileEntry
	if err := strictDecode(raw, &e); err != nil {
		if m := unknownFieldRE.FindStringSubmatch(err.Error()); m != nil {
			if msg, ok := laterReleaseRefusal(name, m[1]); ok {
				return serviceDecl{}, errors.New(msg)
			}
			return serviceDecl{}, fmt.Errorf("service %q: unknown field %q", name, m[1])
		}
		return serviceDecl{}, fmt.Errorf("service %q: %w", name, err)
	}

	if err := validateServiceName(name); err != nil {
		return serviceDecl{}, err
	}
	// A file entry's name is limited to the characters a workflow can name:
	// an entry called "a/b" or "a b" would load and no guest could ever match it.
	if !validOperationName(name) {
		return serviceDecl{}, fmt.Errorf("service %q: a service name may contain only [a-zA-Z0-9_-] (the characters a workflow can name); no workflow could call this one", name)
	}

	// THE URL IS NEVER ECHOED while it can still carry a credential: a loader
	// error is logged, so a message that quoted "https://svc:hunter2@h" would
	// write the password into the boot log. Each check below names the service
	// and the rule only.
	if e.URL == "" {
		return serviceDecl{}, fmt.Errorf("service %q: has no url", name)
	}
	u, perr := url.Parse(e.URL)
	if perr != nil {
		return serviceDecl{}, fmt.Errorf("service %q: url is not a valid URL", name)
	}
	if u.User != nil {
		return serviceDecl{}, fmt.Errorf("service %q: a url may not carry user-info (a URL is logged and hashed; a credential in it would be too)", name)
	}
	if u.RawQuery != "" || u.ForceQuery || strings.Contains(e.URL, "?") {
		return serviceDecl{}, fmt.Errorf("service %q: a url may not carry a query (a URL is logged and hashed)", name)
	}
	if u.Fragment != "" || strings.Contains(e.URL, "#") {
		return serviceDecl{}, fmt.Errorf("service %q: a url may not carry a fragment", name)
	}
	base, _, err := validateServiceURL(name, e.URL)
	if err != nil {
		return serviceDecl{}, err
	}

	switch {
	case e.Grants == nil:
		return serviceDecl{}, fmt.Errorf(`service %q: grants is required (only "open" is accepted in this release)`, name)
	case *e.Grants == "required":
		return serviceDecl{}, fmt.Errorf(`service %q: grants "required" (default-deny) arrives in a later release; this worker would not apply it, so the file must not state it`, name)
	case *e.Grants != serviceGrantsOpen:
		return serviceDecl{}, fmt.Errorf(`service %q: grants %q is not accepted (only "open" in this release)`, name, *e.Grants)
	}

	d := serviceDecl{base: base, grants: serviceGrantsOpen, pathTemplate: e.PathTemplate}
	if e.PathTemplate != "" {
		if err := validatePathTemplate(name, e.PathTemplate); err != nil {
			return serviceDecl{}, err
		}
		if e.Operations == nil || len(*e.Operations) == 0 {
			return serviceDecl{}, fmt.Errorf("service %q: operations is required, and must not be empty, when path_template is set", name)
		}
	}
	if e.Operations != nil {
		ops, err := validateOperationsList(name, *e.Operations)
		if err != nil {
			return serviceDecl{}, err
		}
		d.operations = ops
	}

	// S2b. loopback and private admit the declared host into one range class
	// each; both default false, which is what makes a file entry narrow the
	// exemption the flag form has always had.
	d.loopback = e.Loopback
	d.private = e.Private

	if e.CAFile != "" {
		pool, digest, err := loadServiceCABundle(name, e.CAFile)
		if err != nil {
			return serviceDecl{}, err
		}
		d.caFile, d.caDigest, d.caPool = e.CAFile, digest, pool
	}
	if e.Timeout != "" {
		dur, err := time.ParseDuration(e.Timeout)
		if err != nil {
			return serviceDecl{}, fmt.Errorf("service %q: timeout %q is not a duration (for example \"100ms\" or \"2s\")", name, e.Timeout)
		}
		// REFUSED, not read as "use the global": a duration of 0 (or below) would
		// otherwise mean a silent no-op, which is the same trap max_response_bytes
		// <= 0 refuses. An operator who wants the global OMITS the field.
		if dur <= 0 {
			return serviceDecl{}, fmt.Errorf("service %q: timeout %q must be positive; omit the field to use the worker's own call timeout", name, e.Timeout)
		}
		d.timeout = dur
	}
	if e.MaxResponseBytes != nil {
		// The UPPER bound is representational, not the policy cap the design
		// declines to state: forwardToService and ReplayUnderOriginalKey read
		// limit+1 bytes, so a limit of MaxInt64 makes limit+1 negative and
		// LimitReader returns EOF at once -- a 200 would be recorded as an empty
		// successful body rather than refused. Refusing the top value keeps that
		// arithmetic legible without inventing a policy bound.
		if *e.MaxResponseBytes <= 0 || *e.MaxResponseBytes > math.MaxInt64-1 {
			return serviceDecl{}, fmt.Errorf("service %q: max_response_bytes is %d; it must be positive and at most %d (the readers request one byte past the cap)", name, *e.MaxResponseBytes, int64(math.MaxInt64-1))
		}
		d.maxResponseBytes = *e.MaxResponseBytes
	}

	// S3, row 16. Exactly one source, and a header for it to ride: a source
	// with no header (S-i, recorded) is the same operator mistake as a header
	// with no source, and both are refused at boot rather than surfacing as a
	// credential that silently never arrives.
	hasFile := e.CredentialFile != ""
	hasEnv := e.CredentialEnv != ""
	switch {
	case hasFile && hasEnv:
		return serviceDecl{}, fmt.Errorf("service %q: credential_file and credential_env cannot both be set; give exactly one", name)
	case (hasFile || hasEnv) && e.CredentialHeader == "":
		return serviceDecl{}, fmt.Errorf("service %q: a credential source needs credential_header (the header name the credential rides)", name)
	case e.CredentialHeader != "" && !hasFile && !hasEnv:
		return serviceDecl{}, fmt.Errorf("service %q: credential_header needs exactly one of credential_file or credential_env", name)
	}
	if e.CredentialHeader != "" {
		if err := checkServiceHeaderName(name, e.CredentialHeader); err != nil {
			return serviceDecl{}, err
		}
		value, err := readServiceCredential(name, e.CredentialFile, e.CredentialEnv)
		if err != nil {
			return serviceDecl{}, err
		}
		// S-b, recorded: the design does not state the validity rule, so the
		// refusal that cannot leak or loop is the boot refusal. A value that
		// failed inside client.Do would be wrapped TRANSIENT by
		// forwardToService and retried forever.
		if err := checkServiceCredentialValue(value); err != nil {
			return serviceDecl{}, fmt.Errorf("service %q: %w", name, err)
		}
		d.credentialHeader = e.CredentialHeader
		d.credential = value
	}

	// S3, row 18 plus S-h and S-k. A nil pointer is absent (today's behaviour);
	// a present list -- EMPTY INCLUDED -- is an allowlist, and its entries must
	// be names the reference grammar can actually match, with no duplicate.
	if e.Secrets != nil {
		names := make([]string, len(*e.Secrets))
		copy(names, *e.Secrets)
		seen := make(map[string]bool, len(names))
		for _, s := range names {
			// One grammar: the name must be exactly what a ${secret:...}
			// reference would collect. Never a second regex.
			if got := engine.SecretRefNames("${secret:" + s + "}"); len(got) != 1 || got[0] != s {
				return serviceDecl{}, fmt.Errorf("service %q: secrets entry %q is not a name a ${secret:...} reference can use", name, s)
			}
			if seen[s] {
				return serviceDecl{}, fmt.Errorf("service %q: secrets lists %q twice", name, s)
			}
			seen[s] = true
		}
		sort.Strings(names)
		d.secrets = names
	}
	return d, nil
}

// reservedServiceHeaderNames is the set §6 says the request builder sets
// itself, so a file may not name one as the credential's header. Header names
// are case-insensitive, so the comparison is too; the form written here is the
// canonical one.
var reservedServiceHeaderNames = []string{
	"Idempotency-Key",
	"traceparent",
	"Content-Length",
	"Content-Type",
	"Host",
	"X-Cleat-Tenant",
	"X-Cleat-Run-Id",
	"X-Cleat-Workflow",
}

// checkServiceHeaderName refuses a credential header name that the request
// builder already owns (§6, design-decided) and one that is not an RFC 7230
// token (S-j, recorded: §6 names the reserved set and is silent on syntax).
// The token rule is a boot refusal rather than a call-time one because a name
// that fails inside client.Do is wrapped TRANSIENT by forwardToService and
// retried -- a loop the operator cannot see the end of.
//
// The message names the rule; the name itself is operator-written
// configuration and is not a credential, so naming it is safe.
func checkServiceHeaderName(service, header string) error {
	for _, reserved := range reservedServiceHeaderNames {
		if strings.EqualFold(reserved, header) {
			return fmt.Errorf("service %q: credential_header %q is reserved: the request builder sets it itself", service, header)
		}
	}
	if !isHTTPToken(header) {
		return fmt.Errorf("service %q: credential_header %q is not a header name (RFC 7230 token: letters, digits and !#$%%&'*+-.^_`|~)", service, header)
	}
	return nil
}

// isHTTPToken reports whether s is an RFC 7230 token, the only shape a header
// name may take.
func isHTTPToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)):
		default:
			return false
		}
	}
	return true
}

// readServiceCredential reads the one configured source, AT BOOT and on no
// tenant path (row 16). The errors name the entry and the path or the variable,
// never a value.
func readServiceCredential(service, file, env string) (string, error) {
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("service %q: credential_file %q cannot be read: %w", service, file, err)
		}
		return string(b), nil
	}
	v, ok := os.LookupEnv(env)
	if !ok {
		return "", fmt.Errorf("service %q: credential_env %q is not set in the worker's environment", service, env)
	}
	return v, nil
}

// checkServiceCredentialValue is S-b (recorded: the design does not state a
// validity rule). A credential is refused at boot when it is empty, empty after
// TrimSpace, or holds any control byte (including a trailing newline from a
// file, and CR or NUL). The value is NOT trimmed: what the operator wrote is
// what is sent, so a value that would arrive different from what they wrote is
// a refusal rather than a silent edit.
//
// The error names the rule and, at most, the offending byte's value; never the
// credential. A boot refusal is logged (main.go logs the loader's error), so a
// message quoting the value would put the secret in the boot log.
func checkServiceCredentialValue(v string) error {
	switch {
	case v == "":
		return errors.New("the credential is empty")
	case strings.TrimSpace(v) == "":
		return errors.New("the credential is whitespace only")
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] == 0x7f {
			return fmt.Errorf("the credential holds a control byte (0x%02x) at offset %d; a header value may not", v[i], i)
		}
	}
	return nil
}

// loadServiceCABundle reads and parses a per-service CA bundle AT BOOT. A file
// that cannot be read, or that contains no PEM certificate, is fatal and names
// the entry: a TLS connection that then fails at the first call would be a far
// worse place to learn it.
//
// The digest is of the file's CONTENT, which is what the boot hash carries: two
// workers with the same path and different bytes are not the same
// configuration. A relative path resolves against the worker process's working
// directory, not the services file's directory -- there is no second resolution
// rule.
func loadServiceCABundle(name, path string) (*x509.CertPool, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("service %q: ca_file %q cannot be read: %w", name, path, err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		// Fatal rather than a bundle-only fallback: the two would make the same
		// configuration trust different roots on different hosts.
		return nil, "", fmt.Errorf("service %q: ca_file %q: the system certificate pool is unavailable: %w", name, path, err)
	}
	if !pool.AppendCertsFromPEM(b) {
		return nil, "", fmt.Errorf("service %q: ca_file %q contains no PEM certificate", name, path)
	}
	sum := sha256.Sum256(b)
	return pool, "sha256:" + hex.EncodeToString(sum[:]), nil
}

// mergeServiceDecls is the union of the flag's and the file's declarations. A
// name in both is refused: two declarations of one service is a mistake, and
// picking one silently is the kind of choice an operator never sees.
func mergeServiceDecls(flagDecls, fileDecls map[string]serviceDecl) (map[string]serviceDecl, error) {
	names := make([]string, 0, len(fileDecls))
	for n := range fileDecls {
		names = append(names, n)
	}
	sort.Strings(names) // the same name is reported on every run
	out := make(map[string]serviceDecl, len(flagDecls)+len(fileDecls))
	for n, d := range flagDecls {
		out[n] = d
	}
	for _, n := range names {
		if _, dup := out[n]; dup {
			return nil, fmt.Errorf("service %q is declared by both --service-endpoints and --services-file", n)
		}
		out[n] = fileDecls[n]
	}
	return out, nil
}

// validatePathTemplate refuses a path template that could send a request
// anywhere other than {base} + a path with the operation in it.
func validatePathTemplate(name, tmpl string) error {
	if !strings.HasPrefix(tmpl, "/") {
		return fmt.Errorf(`service %q: path_template %q must start with "/"`, name, tmpl)
	}
	if strings.Count(tmpl, "{operation}") != 1 {
		return fmt.Errorf("service %q: path_template %q must contain exactly one {operation}", name, tmpl)
	}
	for i := 0; i < len(tmpl); i++ {
		c := tmpl[i]
		if c == '?' || c == '#' || c == '%' || c == '\\' || c <= 0x20 || c == 0x7f {
			return fmt.Errorf("service %q: path_template %q may not contain %q", name, tmpl, string(c))
		}
	}
	if strings.ContainsAny(strings.Replace(tmpl, "{operation}", "", 1), "{}") {
		return fmt.Errorf("service %q: path_template %q has a brace outside {operation}", name, tmpl)
	}
	for _, seg := range strings.Split(tmpl, "/") {
		// A dot-segment would leave the operator's declared base path
		// (base https://h/api with /../{operation}).
		if seg == "." || seg == ".." {
			return fmt.Errorf(`service %q: path_template %q has a "." or ".." segment`, name, tmpl)
		}
	}
	return nil
}

// validateOperationsList checks an operations allowlist and returns a sorted copy.
func validateOperationsList(name string, ops []string) ([]string, error) {
	if len(ops) == 0 {
		return nil, fmt.Errorf("service %q: operations names no operations", name)
	}
	seen := make(map[string]bool, len(ops))
	for _, o := range ops {
		if !validOperationName(o) {
			return nil, fmt.Errorf("service %q: operation %q may contain only [a-zA-Z0-9._-]", name, o)
		}
		if o == "." || o == ".." {
			return nil, fmt.Errorf("service %q: operation %q is a path dot-segment", name, o)
		}
		if seen[o] {
			return nil, fmt.Errorf("service %q: operation %q is listed twice", name, o)
		}
		seen[o] = true
	}
	out := append([]string(nil), ops...)
	sort.Strings(out)
	return out, nil
}

// validateLookupOperationEscaping refuses a --ambiguity-lookup lookup operation
// that this release would send to a DIFFERENT path than the one before it:
// iff url.PathEscape(op) != op, or op is exactly "." or "..".
//
// ResolveCall used to interpolate the lookup operation raw; it now builds its
// URL through serviceDecl.requestURL like the other two callers, which escape.
// The predicate is exactly the set of values that changes, so every value it
// admits goes to a byte-identical path by construction. "." and ".." are
// refused for the reason refuseDotSegments gives (a server may resolve them one
// level up). This IS a new boot refusal of a value the released flag accepted;
// the upgrade fragment says so.
func validateLookupOperationEscaping(lookups map[string]ambiguityLookupEntry) error {
	keys := make([]string, 0, len(lookups))
	for k := range lookups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		op := lookups[k].LookupOperation
		if esc := url.PathEscape(op); esc != op || op == "." || op == ".." {
			return fmt.Errorf("--ambiguity-lookup %s=%s.%s: lookup operation %q would be sent to a different path by this release (%q); "+
				"rename it, or ask on cleat#4515", k, lookups[k].Service, op, op, esc)
		}
	}
	return nil
}

// validateDeclaredOperationsCoverFlags refuses an --ambiguity-lookup or
// --idempotency-key-ops operation that names a service whose operations list
// does not contain it: the operator's own flag would be refused at runtime.
func validateDeclaredOperationsCoverFlags(decls map[string]serviceDecl, lookups map[string]ambiguityLookupEntry, idemOps map[string]bool) error {
	lkeys := make([]string, 0, len(lookups))
	for k := range lookups {
		lkeys = append(lkeys, k)
	}
	sort.Strings(lkeys)
	for _, k := range lkeys {
		e := lookups[k]
		d, ok := decls[e.Service]
		if !ok || d.operations == nil {
			continue
		}
		for _, op := range []string{e.Operation, e.LookupOperation} {
			if err := d.permits(e.Service, op); err != nil {
				return fmt.Errorf("--ambiguity-lookup %q: service %q lists operations %v, which does not include %q", k, e.Service, d.operations, op)
			}
		}
	}
	ikeys := make([]string, 0, len(idemOps))
	for k := range idemOps {
		ikeys = append(ikeys, k)
	}
	sort.Strings(ikeys)
	for _, k := range ikeys {
		svc, op, _ := strings.Cut(k, ".")
		d, ok := decls[svc]
		if !ok || d.operations == nil {
			continue
		}
		if err := d.permits(svc, op); err != nil {
			return fmt.Errorf("--idempotency-key-ops %q: service %q lists operations %v, which does not include %q", k, svc, d.operations, op)
		}
	}
	return nil
}

// validateServiceDeclLimits refuses a declaration whose per-service timeout
// exceeds the worker's own call-timeout cap (durableCallClientTimeout of the
// configured heartbeat). It is a boot check rather than a call-time one because
// an operator cannot act on it once workflows are running, and a value above the
// cap would otherwise be silently ignored -- serviceCallTimeoutFor takes the
// smaller of the two.
//
// It lives here rather than in the loader so the loader's signature and its
// tests are untouched; main.go calls it after the flags and the file are merged.
func validateServiceDeclLimits(decls map[string]serviceDecl, cap time.Duration) error {
	names := make([]string, 0, len(decls))
	for n := range decls {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		d := decls[n]
		if d.timeout > 0 && d.timeout > cap {
			return fmt.Errorf("service %q: timeout %s is above this worker's call-timeout cap of %s (derived from --heartbeat); a workflow-blocking call may not be given a client deadline longer than the reclaim window", n, d.timeout, cap)
		}
	}
	return nil
}

// validateServiceFlagsAgainstDecls is the ONE boot entry point main calls, and
// it calls it unconditionally: an --ambiguity-lookup-only deployment is
// ordinary, so it must not sit inside either flag's own "if set" block.
func validateServiceFlagsAgainstDecls(decls map[string]serviceDecl, lookups map[string]ambiguityLookupEntry, idemOps map[string]bool) error {
	if err := validateLookupOperationEscaping(lookups); err != nil {
		return err
	}
	return validateDeclaredOperationsCoverFlags(decls, lookups, idemOps)
}

// THE HASH IS HOW TWO WORKERS PROVE THEY CARRY THE SAME DECLARATIONS, so every
// field a later slice adds to serviceDecl (S2b, S3 and S4) is added to
// serviceDeclsCanonical, deliberately, and not in a second encoding.
//
// The encoding is one line per declaration, each field %q-quoted, and not
// JSON: this package's JSON-serialiser census (TestNoHandlerSerialisesJSONAroundTheResponseWriter)
// is about HTTP bodies and event records, and this is neither.
//
// serviceDeclsCanonical sorts by name and sorts operations. A legacy URL's
// password is removed first: the hash is logged, and a digest of a known URL
// plus a weak password is something to brute-force the password from. Only the
// user-info PASSWORD is removed; a legacy URL's query is hashed as written, and
// the docs say so.
func serviceDeclsCanonical(decls map[string]serviceDecl) []byte {
	names := make([]string, 0, len(decls))
	for n := range decls {
		names = append(names, n)
	}
	sort.Strings(names)
	var b bytes.Buffer
	for _, n := range names {
		d := decls[n]
		base := d.base
		if u, err := url.Parse(base); err == nil && u.User != nil {
			base = u.Redacted()
		}
		ops := "null" // no list is not an empty list
		if d.operations != nil {
			sorted := append([]string{}, d.operations...)
			sort.Strings(sorted)
			quoted := make([]string, len(sorted))
			for i, o := range sorted {
				quoted[i] = fmt.Sprintf("%q", o)
			}
			ops = "[" + strings.Join(quoted, ",") + "]"
		}
		// S3's secrets list, rendered like operations: "null" when there is no
		// allowlist, and "[]" for a present list that names nothing -- the two
		// are different configurations and the hash must say so.
		secs := "null"
		if d.secrets != nil {
			sorted := append([]string{}, d.secrets...)
			sort.Strings(sorted)
			quoted := make([]string, len(sorted))
			for i, s := range sorted {
				quoted[i] = fmt.Sprintf("%q", s)
			}
			secs = "[" + strings.Join(quoted, ",") + "]"
		}
		// S2b's five fields. ca_digest is the sha256 of the bundle's CONTENT and
		// the authoritative half: two workers naming the same ca_file path with
		// different bytes are not the same configuration, and a path-only entry
		// would say they were. The path is carried too, so an operator can see
		// which file was meant.
		//
		// S3 carries the credential HEADER NAME and a PRESENCE FLAG, never the
		// value and never the source path or env name: row 16 says the
		// credential is "left out of the boot hash except as a presence flag".
		fmt.Fprintf(&b, "name=%q url=%q grants=%q path_template=%q operations=%s legacy=%t loopback=%t private=%t ca_file=%q ca_digest=%q timeout=%s max_response_bytes=%d credential_header=%q credential_present=%t secrets=%s\n",
			n, base, d.grants, d.pathTemplate, ops, d.legacy,
			d.loopback, d.private, d.caFile, d.caDigest, d.timeout, d.maxResponseBytes,
			d.credentialHeader, d.credential != "", secs)
	}
	return b.Bytes()
}

// serviceDeclsHash is "sha256:" and the hex SHA-256 of serviceDeclsCanonical.
func serviceDeclsHash(decls map[string]serviceDecl) string {
	sum := sha256.Sum256(serviceDeclsCanonical(decls))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// serviceDeclsSummary is
// "name(grants,loopback=…,private=…,ca=…,timeout=…,max=…,cred=…,secrets=…),…"
// sorted by name. A legacy name may contain "(" or ",": it is read by a person,
// and the hash is what compares.
//
// It carries S2b's five fields and S3's two so two operators comparing workers
// by eye can see every per-service setting, not only grants. An unset ca_file
// renders "ca=-"; an unset timeout or max_response_bytes renders "default". The
// CA digest is abbreviated here (the boot hash is the full value) so one entry
// stays on one line. S3: "cred=-" is no operator credential and "secrets=-" is
// no allowlist; the credential VALUE never appears, only its header name.
func serviceDeclsSummary(decls map[string]serviceDecl) string {
	names := make([]string, 0, len(decls))
	for n := range decls {
		names = append(names, n)
	}
	sort.Strings(names)
	parts := make([]string, len(names))
	for i, n := range names {
		d := decls[n]
		ca := "-"
		if d.caDigest != "" {
			const keep = len("sha256:") + 12
			ca = d.caDigest
			if len(ca) > keep {
				ca = ca[:keep] + "…"
			}
		}
		timeout := "default"
		if d.timeout > 0 {
			timeout = d.timeout.String()
		}
		max := "default"
		if d.maxResponseBytes > 0 {
			max = strconv.FormatInt(d.maxResponseBytes, 10)
		}
		// S3. "cred=-" means no operator credential; the header name is shown
		// when there is one (the loader guarantees a source whenever a header
		// is named, so a name means a value is present). The value itself is
		// never shown. "secrets=-" is no allowlist; "secrets=[]" is an
		// allowlist that names nothing.
		cred := "-"
		if d.credentialHeader != "" {
			cred = d.credentialHeader
		}
		secrets := "-"
		if d.secrets != nil {
			secrets = "[" + strings.Join(d.secrets, ",") + "]"
		}
		parts[i] = fmt.Sprintf("%s(%s,loopback=%t,private=%t,ca=%s,timeout=%s,max=%s,cred=%s,secrets=%s)",
			n, d.grants, d.loopback, d.private, ca, timeout, max, cred, secrets)
	}
	return strings.Join(parts, ",")
}
