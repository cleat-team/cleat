// Package validate judges a built workflow artefact against a tier
// advertisement (cleat#4946 slice 2).
//
// The contract it implements is docs/design/tier-capabilities.md §9: the
// required call set is derived from the artefact's own import section, every
// import is classified by §9.3's rules, and the required ids are judged against
// the target's effective set. A verdict is one of three, and they are not
// interchangeable:
//
//	0  every required id is present in the target
//	1  a finding about the workflow or the inputs (tier-lacks-capability,
//	   no-tier-implements, disabled-by-deployment, not-in-registry)
//	2  the verdict could not be established, because an input could not be read
//	   (UNMEASURED); this is a failure of the check, not a finding about the
//	   workflow
//
// The package is pure Go: it imports contract, wasm and deploy/capabilities,
// all root-module packages that compile without the wasmtime library, so the
// Lint job's chained GOWORK=off `go test` can run it before that job prepares
// the library.
package validate

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cleat-team/cleat/contract"
	"github.com/cleat-team/cleat/deploy/capabilities"
	"github.com/cleat-team/cleat/wasm"
)

// The two artefact forms §9.4 names.
const (
	FormCore      = "core"
	FormComponent = "component"
)

// Notice codes. The first two are §9.3's; the rest are §9.6's always-printed
// notices, with the design's wording kept as the code where it reads as one
// ("abi_version: unknown") so the report and the design use one vocabulary.
const (
	NoticeSupportImport    = "support-import"
	NoticeWASIImport       = "wasi-import"
	NoticeABIUnknown       = "abi_version: unknown"
	NoticeGuarantees       = "guarantees"
	NoticeLimits           = "limits"
	NoticeKnownTiersAbsent = "known-tiers-unavailable"
)

// Import is one import entry of the artefact. Kind is the WASM import kind:
// 0 function, 1 table, 2 memory, 3 global.
type Import struct {
	Module string
	Name   string
	Kind   byte
}

// Requirement is one registry id the artefact requires, with every import that
// requires it in encounter order.
type Requirement struct {
	ID      string
	Kind    string
	Spec    string
	Role    string
	Imports []Import
}

// Notice never changes an exit status and is always printed (§9.6).
type Notice struct {
	Code   string
	Detail string
}

// Finding is one verdict about a required id (or an input advertisement),
// carrying the imports that produced it. It mirrors contract.Finding and adds
// the per-import detail the text report prints (the declared JSON schema has no
// field for imports, so they ride in text only).
type Finding struct {
	Code    string
	ID      string
	Kind    string
	Spec    string
	Detail  string
	Imports []Import
}

// ArtifactPrecondition is the artefact block of the preconditions. ImportsEnv,
// ImportsSupport and ImportsWASI are text-only counts; the JSON schema declares
// form, abi_version and sha256. For a component they count Cleat functions,
// other imports, and WASI interfaces, respectively.
type ArtifactPrecondition struct {
	Form           string
	ABIVersion     *int
	SHA256         string
	ImportsEnv     int
	ImportsSupport int
	ImportsWASI    int
}

// RegistryPrecondition is the registry block of the preconditions.
type RegistryPrecondition struct {
	RegistryVersion int
	ABIVersion      int
	Source          string
}

// TargetPrecondition is the target block of the preconditions.
type TargetPrecondition struct {
	Source          string
	Ref             string
	RegistryVersion int
}

// KnownTiersPrecondition is the known-tier block of the preconditions. Files is
// text-only: the JSON schema declares source and nothing else.
type KnownTiersPrecondition struct {
	Source string
	Files  int
}

// Preconditions are printed beside every verdict, so "checked" and "never
// looked" cannot read alike (§9.8).
type Preconditions struct {
	Artifact   ArtifactPrecondition
	Registry   RegistryPrecondition
	Target     TargetPrecondition
	KnownTiers KnownTiersPrecondition
}

// Result is one run. Zero values are the honest values for a stage that never
// ran: an empty source, a zero version, a nil abi_version.
type Result struct {
	Preconditions Preconditions
	Required      []Requirement
	// Derived reports whether the artefact's import list was parsed. When it is
	// false, Required is empty because nothing was looked at, not because the
	// workflow requires nothing, and the report says "not derived" rather than
	// "0".
	Derived    bool
	Findings   []Finding
	Notices    []Notice
	Unmeasured string
}

// Exit is §9.7's table: 2 could not establish, 1 a finding, 0 all required ids
// present.
func (r Result) Exit() int {
	if r.Unmeasured != "" {
		return 2
	}
	if len(r.Findings) > 0 {
		return 1
	}
	return 0
}

// Verdict is the wire name of Exit's outcome.
func (r Result) Verdict() string {
	switch r.Exit() {
	case 2:
		return "unmeasured"
	case 1:
		return "findings"
	default:
		return "pass"
	}
}

// Options are one invocation. Exactly one of TargetFile and WorkerURL is set.
type Options struct {
	ArtifactPath  string
	TargetFile    string
	WorkerURL     string
	RegistryPath  string // "" = the embedded registry
	KnownTiersDir string // "" = the embedded known-tier set
	// HTTPClient is used only for WorkerURL. Tests inject one; the default has
	// a 10s timeout and refuses a redirect to a different host (see
	// defaultHTTPClient), so the advertisement judged is the one the flag's URL
	// served.
	HTTPClient *http.Client
	// Getenv and ReadFile are injectable so a test can drive the credential
	// path and the unreadable-file paths without touching the real environment.
	Getenv   func(string) string
	ReadFile func(string) ([]byte, error)
}

// DeriveImports classifies the artefact: its form, its core import list, and
// its abi_version (nil when the metadata section is absent or unreadable). It
// does not compare the abi against a registry — it has none; Check does that.
//
// Order: metadata first, then form, then the core import section (§9.4's
// outcomes hold in either of the last two orders; metadata-first is stated in
// the PR body). Admission derives only core imports; Check reads component
// imports separately for the CLI verdict.
func DeriveImports(b []byte) (form string, imports []Import, abi *int, unmeasured string) {
	if len(b) < 8 || (string(b[:4]) != "\x00asm") {
		return "", nil, nil, "not a wasm binary (no core or component header)"
	}
	// Metadata first: its presence is evidence for §9.4's ABI check even when
	// the form turns out to be a component.
	if m, err := wasm.ReadMetadata(b); err == nil && m != nil {
		v := m.ABIVersion
		abi = &v
	}

	header := b[:8]
	// One definition of "is this a component": wasm.HasComponentHeader leaves
	// the version field unconstrained, exactly as ReadMetadata does. Hardcoding
	// one version here (it read 13 in the first real component fixture) would
	// report a valid component from another toolchain as "not a wasm binary".
	if wasm.HasComponentHeader(b) {
		return FormComponent, nil, abi, "component import listing not implemented; required set unknown"
	}
	if string(header) != "\x00asm\x01\x00\x00\x00" {
		return "", nil, abi, fmt.Sprintf("not a wasm binary (header %x is neither a core nor a component module)", header)
	}

	scanned, err := wasm.StrictImportList(b)
	if err != nil {
		return FormCore, nil, abi, "the import section did not parse: " + err.Error()
	}
	imports = make([]Import, 0, len(scanned))
	for _, s := range scanned {
		imports = append(imports, Import{Module: s.Module, Name: s.Name, Kind: s.Kind})
	}
	return FormCore, imports, abi, ""
}

// Check runs one validation.
func Check(opts Options) Result {
	readFile := opts.ReadFile
	if readFile == nil {
		readFile = os.ReadFile
	}
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}

	res := Result{}
	failf := func(format string, a ...any) Result {
		res.Unmeasured = fmt.Sprintf(format, a...)
		return res
	}

	// 1. The registry: embedded at build time, or the caller's override.
	var reg *contract.Registry
	if opts.RegistryPath == "" {
		r, err := contract.Load()
		if err != nil {
			return failf("the embedded registry did not load: %v", err)
		}
		reg = r
		res.Preconditions.Registry = RegistryPrecondition{
			RegistryVersion: r.RegistryVersion, ABIVersion: r.ABIVersion, Source: "embedded",
		}
	} else {
		res.Preconditions.Registry.Source = opts.RegistryPath
		b, err := readFile(opts.RegistryPath)
		if err != nil {
			return failf("the registry file %q could not be read: %v", opts.RegistryPath, err)
		}
		r, err := contract.ParseRegistry(b)
		if err != nil {
			return failf("the registry file %q did not parse: %v", opts.RegistryPath, err)
		}
		reg = r
		res.Preconditions.Registry.RegistryVersion = r.RegistryVersion
		res.Preconditions.Registry.ABIVersion = r.ABIVersion
	}

	// 2. The artefact. The digest is of the bytes actually read; when none were
	// read it stays "", never the zero-length digest, which identifies no
	// artefact.
	b, err := readFile(opts.ArtifactPath)
	if err != nil {
		return failf("the artefact %q could not be read: %v", opts.ArtifactPath, err)
	}
	res.Preconditions.Artifact.SHA256 = sha256Hex(b)

	form, imports, abi, reason := DeriveImports(b)
	res.Preconditions.Artifact.Form = form
	res.Preconditions.Artifact.ABIVersion = abi
	res.Preconditions.Artifact.ImportsEnv, res.Preconditions.Artifact.ImportsSupport, res.Preconditions.Artifact.ImportsWASI = countImports(imports)

	// §9.4: the artefact's ABI version first, before the form's own unmeasured
	// reason, so a component with a newer ABI reports the newer-ABI sentence.
	if abi != nil && *abi > reg.ABIVersion {
		return failf("this tool is older than the artefact (artefact ABI %d, registry ABI %d); required set not judged", *abi, reg.ABIVersion)
	}
	if form == FormComponent {
		imports, err := componentImports(b)
		if err != nil {
			return failf("the component import sections did not parse: %v", err)
		}
		res.Preconditions.Artifact.ImportsEnv, res.Preconditions.Artifact.ImportsSupport, res.Preconditions.Artifact.ImportsWASI = countComponentImports(imports)
		res.Required, res.Findings, res.Notices = resolveComponent(reg, imports)
	} else {
		if reason != "" {
			return failf("%s", reason)
		}
		res.Required, res.Findings, res.Notices = Resolve(reg, imports)
	}
	res.Derived = true

	// 4. The target.
	var target contract.Advertisement
	if opts.TargetFile != "" {
		res.Preconditions.Target = TargetPrecondition{Source: "file", Ref: opts.TargetFile}
		tb, err := readFile(opts.TargetFile)
		if err != nil {
			return failf("the tier file %q could not be read: %v", opts.TargetFile, err)
		}
		ad, err := contract.ParseAdvertisement(tb)
		if err != nil {
			return failf("the tier file %q did not parse: %v", opts.TargetFile, err)
		}
		res.Preconditions.Target.RegistryVersion = ad.RegistryVersion
		target = ad
	} else {
		// ref is empty when the URL was refused (userinfo, query, fragment), so a
		// credential carried in the URL never reaches a report; otherwise it is
		// the flag's value, which §9.8's precondition block names.
		ad, ref, err := fetchServed(opts.WorkerURL, opts.HTTPClient, getenv, readFile)
		res.Preconditions.Target = TargetPrecondition{Source: "worker", Ref: ref}
		if err != nil {
			return failf("%v", err)
		}
		res.Preconditions.Target.RegistryVersion = ad.RegistryVersion
		target = ad
	}

	// 5. The known-tier set (finding (b)'s input).
	known := loadKnownTiers(opts.KnownTiersDir, reg, readFile)
	res.Preconditions.KnownTiers = KnownTiersPrecondition{Source: known.Source, Files: known.Files}
	if known.Invalid != "" {
		res.Findings = append(res.Findings, known.InvalidFindings...)
		res.Notices = appendFixedNotices(res.Notices, abi, target)
		return failf("%s", known.Invalid)
	}

	// 6. Judge.
	jf, jn, unmeasured := Judge(reg, target, res.Required, known)
	res.Findings = append(res.Findings, jf...)
	res.Notices = append(res.Notices, jn...)

	// 7. The notices §9.6 says are always printed.
	res.Notices = appendFixedNotices(res.Notices, abi, target)

	if unmeasured != "" {
		return failf("%s", unmeasured)
	}
	return res
}

// appendFixedNotices adds the notices §9.6 says are always printed. It is
// called wherever an artefact was derived and a target was parsed — a run that
// never got that far has nothing true to say about limits, and printing zeros
// would be the "checked" and "never looked" ambiguity the preconditions exist
// to remove.
func appendFixedNotices(notices []Notice, abi *int, target contract.Advertisement) []Notice {
	if abi == nil {
		notices = append(notices, Notice{
			Code:   NoticeABIUnknown,
			Detail: "the artefact has no readable cleat.metadata section; its import list is the evidence (§9.4)",
		})
	}
	notices = append(notices, Notice{
		Code:   NoticeGuarantees,
		Detail: "not judged per workflow (v1: client-side commitments; see tier coverage)",
	})
	return append(notices, Notice{
		Code:   NoticeLimits,
		Detail: limitsDetail(target),
	})
}

// limitsDetail prints the target's five limits and says which form supplied
// them (§9.2: the served form reports effective values, the file form reports
// defaults). It treats the target as an unknown shape at this point, so it
// reads only the Limits field both forms carry.
func limitsDetail(target contract.Advertisement) string {
	var l contract.Limits
	form := "file form: defaults"
	switch ad := target.(type) {
	case *contract.FileAdvertisement:
		l = ad.Limits
	case *contract.ServedAdvertisement:
		l = ad.Limits
		form = "served form: effective values"
	}
	return fmt.Sprintf("max-body-size=%d  max-priority-magnitude=%d  wasm-memory-max-mb=%d  wasm-instance-timeout=%s  max-queued=%d  (%s)",
		l.MaxBodySize, l.MaxPriorityMagnitude, l.WasmMemoryMaxMB, l.WasmInstanceTimeout, l.MaxQueued, form)
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// countImports classifies the artefact's function imports into the three
// counts the precondition line prints: env, support (teavm.* and env.abort),
// wasi. Non-function imports are excluded, matching Resolve: a table, memory or
// global import is not a call, so counting one here would print a count that
// no notice or required id accounts for.
func countImports(imports []Import) (env, support, wasi int) {
	for _, imp := range imports {
		if imp.Kind != 0 {
			continue
		}
		switch {
		case imp.Module == "wasi_snapshot_preview1":
			wasi++
		case imp.Module == "teavm" || (imp.Module == "env" && imp.Name == "abort"):
			support++
		case imp.Module == "env":
			env++
		}
	}
	return env, support, wasi
}

// fetchServed reads one worker's served advertisement. The credential comes
// from CLEAT_API_KEY_FILE (a file holding the key), then CLEAT_API_KEY, both
// trimmed; it is sent as a bearer token and never appears in an error or a
// report. A missing key is not an error: a --require-auth=false worker still
// answers, and one that wants a key answers 401 with a message naming the
// variables.
func fetchServed(base string, client *http.Client, getenv func(string) string, readFile func(string) ([]byte, error)) (*contract.ServedAdvertisement, string, error) {
	u, err := url.Parse(base)
	if err != nil {
		// A parse error must never echo the URL: net/url's error string carries
		// the raw URL verbatim, and the userinfo refusal below only runs when
		// parsing succeeded. So a value whose authority could hold userinfo gets
		// a fixed sentence instead of the cause, and every other value reports
		// the underlying cause with the *url.Error wrapper removed.
		if urlCouldCarryUserinfo(base) {
			return nil, "", fmt.Errorf("the --worker-url did not parse and carries userinfo; credentials come from CLEAT_API_KEY / CLEAT_API_KEY_FILE, not the URL")
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, "", fmt.Errorf("the --worker-url did not parse: %v", err)
	}
	if u.User != nil {
		return nil, "", fmt.Errorf("the --worker-url carries userinfo; credentials come from CLEAT_API_KEY / CLEAT_API_KEY_FILE, not the URL")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return nil, "", fmt.Errorf("the --worker-url carries a query string; a base URL carries neither credentials nor a query")
	}
	if u.Fragment != "" {
		return nil, "", fmt.Errorf("the --worker-url carries a fragment; a base URL is a base URL, not a document")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, "", fmt.Errorf("the --worker-url must be an absolute http or https URL")
	}
	if u.Host == "" {
		return nil, "", fmt.Errorf("the --worker-url has no host")
	}
	ref := base

	key, err := apiKey(getenv, readFile)
	if err != nil {
		return nil, ref, err
	}

	u.Path = strings.TrimSuffix(u.Path, "/") + "/api/admin/capabilities"
	u.RawPath = ""
	req, err := http.NewRequest(http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, ref, fmt.Errorf("the worker request could not be built: %v", err)
	}
	req.Header.Set("Accept", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	if client == nil {
		client = defaultHTTPClient()
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, ref, fmt.Errorf("the worker request failed: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, ref, fmt.Errorf("the worker's response body could not be read: %v", err)
	}

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, ref, fmt.Errorf("the worker answered HTTP 404; is --enable-admin-api on? A 404 means the route is not registered, not an empty capability set")
	case http.StatusUnauthorized:
		return nil, ref, fmt.Errorf("the worker answered HTTP 401; set CLEAT_API_KEY or CLEAT_API_KEY_FILE")
	case http.StatusForbidden:
		return nil, ref, fmt.Errorf("the worker answered HTTP 403; /api/admin/capabilities needs an admin-scoped operator key (a tenant key is refused), so set CLEAT_API_KEY or CLEAT_API_KEY_FILE to one")
	default:
		return nil, ref, fmt.Errorf("the worker answered HTTP %d (%s)", resp.StatusCode, http.StatusText(resp.StatusCode))
	}

	ad, err := contract.ParseServed(body)
	if err != nil {
		return nil, ref, fmt.Errorf("the worker's capabilities response did not parse: %v", err)
	}
	return ad, ref, nil
}

// defaultHTTPClient is the client used when Options.HTTPClient is nil. It
// refuses a redirect whose target has a different host from the request that
// started the chain: a worker that bounced the capability fetch to another
// server would otherwise have that server's advertisement judged while the
// report named the flag's URL. A same-host redirect (a path move, an added
// slash) is still followed. Refusing surfaces as exit 2 like any other failed
// request.
func defaultHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 0 && req.URL.Host != via[0].URL.Host {
				return fmt.Errorf("the worker redirected to a different host (%s); refusing to judge a server the --worker-url did not name", req.URL.Host)
			}
			return nil
		},
	}
}

// urlCouldCarryUserinfo reports whether raw's authority section holds an '@'.
// It is the pre-parse test used on a URL that did not parse: it must answer
// true whenever a credential could reach the parse error's text, and a false
// positive only costs a less specific message. The authority is everything
// after "://" up to the first '/', '?' or '#'.
func urlCouldCarryUserinfo(raw string) bool {
	i := strings.Index(raw, "://")
	if i < 0 {
		return false
	}
	authority := raw[i+3:]
	if j := strings.IndexAny(authority, "/?#"); j >= 0 {
		authority = authority[:j]
	}
	return strings.Contains(authority, "@")
}

// apiKey reads the credential without ever naming its path or value in an
// error. A file that is set but unreadable is an error rather than a silent
// anonymous request: the 401 that followed would tell the operator to set the
// variables that are already set.
func apiKey(getenv func(string) string, readFile func(string) ([]byte, error)) (string, error) {
	if path := strings.TrimSpace(getenv("CLEAT_API_KEY_FILE")); path != "" {
		b, err := readFile(path)
		if err != nil {
			return "", fmt.Errorf("CLEAT_API_KEY_FILE is set but its contents could not be read")
		}
		return strings.TrimSpace(string(b)), nil
	}
	return strings.TrimSpace(getenv("CLEAT_API_KEY")), nil
}

// KnownTier is one loaded advertisement from the known-tier set.
type KnownTier struct {
	Adv             contract.Advertisement
	RegistryVersion int
	Source          string
}

// KnownTierSet is the known-tier set, with the two ways loading can fail kept
// apart because §9.7 treats them differently:
//
//   - Unreadable: a file could not be read or parsed, or the embedded set did
//     not parse. §9.7's exit-2 clause is conditional: exit 2 only when a
//     required id is absent from the target, and a notice otherwise, because
//     the verdict does not then depend on the set.
//   - Invalid: a file parsed but failed validate mode (§9.1 item 4). That is a
//     precondition failure in its own right and is exit 2 unconditionally; an
//     unvalidated tier could otherwise convert an honest no-tier-implements
//     into a tier-lacks-capability.
type KnownTierSet struct {
	Tiers           []KnownTier
	Source          string
	Files           int
	Unreadable      string
	Invalid         string
	InvalidFindings []Finding
}

// loadKnownTiers reads the embedded set or every *.yaml/*.yml in dir, sorted by
// filename. Every advertisement is then read in validate mode (§9.1 item 4).
func loadKnownTiers(dir string, reg *contract.Registry, readFile func(string) ([]byte, error)) KnownTierSet {
	out := KnownTierSet{Source: "embedded"}

	type namedBytes struct {
		name string
		data []byte
	}
	var files []namedBytes

	if dir == "" {
		// deploy/capabilities/embed.go is `//go:embed database.yaml`: one file,
		// not a directory glob. A directory-vs-set test in this package keeps
		// that honest when a second tier file lands.
		files = append(files, namedBytes{name: "database.yaml", data: capabilities.Bytes()})
	} else {
		out.Source = dir
		entries, err := os.ReadDir(dir)
		if err != nil {
			out.Unreadable = fmt.Sprintf("the known-tier directory %q could not be read: %v", dir, err)
			return out
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(e.Name()))
			if ext != ".yaml" && ext != ".yml" {
				continue
			}
			b, err := readFile(filepath.Join(dir, e.Name()))
			if err != nil {
				out.Unreadable = fmt.Sprintf("the known-tier file %q could not be read: %v", e.Name(), err)
				return out
			}
			files = append(files, namedBytes{name: e.Name(), data: b})
		}
		sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	}
	out.Files = len(files)

	for _, f := range files {
		ad, err := contract.ParseAdvertisement(f.data)
		if err != nil {
			out.Unreadable = fmt.Sprintf("the known-tier file %q did not parse: %v", f.name, err)
			return out
		}
		if vf, _ := contract.Validate(reg, ad); len(vf) > 0 {
			out.Invalid = fmt.Sprintf("the known-tier file %q is not a valid advertisement (invalid-tier-set): %s", f.name, joinFindings(vf))
			for _, v := range vf {
				out.InvalidFindings = append(out.InvalidFindings, Finding{
					Code: v.Code, ID: v.ID, Kind: v.Kind, Spec: v.Spec,
					Detail: fmt.Sprintf("known tier %q: %s", f.name, v.Detail),
				})
			}
			return out
		}
		out.Tiers = append(out.Tiers, KnownTier{Adv: ad, RegistryVersion: ad.RegistryVersion, Source: f.name})
	}
	return out
}
func joinFindings(fs []contract.Finding) string {
	parts := make([]string, 0, len(fs))
	for _, f := range fs {
		parts = append(parts, f.String())
	}
	return strings.Join(parts, "; ")
}
