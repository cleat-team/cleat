package main

// Target selection for the author-facing commands (cleat#4937): a worker's HTTP
// API or the database. This is the smallest helper those commands need and
// follows docs/design/deploy-targets.md.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Each deferral names the issue that tracks it. The messages format these with
// "#%d" and the tests assert on the same constant, so renumbering is one edit.
const (
	issueRollbackPinRoute = 5027
	issuePluginCatalogue  = 5028
	issueLockOverWorker   = 5029
)

var (
	workerURLFlag       string // --worker-url
	workerAPIAddrFlag   string // --api-addr, an alias of --worker-url in the global position only
	explicitGlobalFlags = map[string]bool{}
	// buildTarget is the target child resolution uses. nil means "not selected
	// yet", which is not targetNone.
	buildTarget *cliTarget
)

type targetKind int

const (
	targetNone targetKind = iota
	targetDatabase
	targetWorker
)

type cliTarget struct {
	Kind      targetKind
	Source    string // "--db", "CLEAT_DATABASE_URL", "--worker-url", "CLEAT_API", ...
	WorkerURL string
}

type targetInputs struct {
	DBFlag         string
	ProviderName   string
	Explicit       map[string]bool
	WorkerFlag     string
	WorkerFlagName string // "--worker-url" or "--api-addr"; empty when neither was passed
	Getenv         func(string) string
}

func globalTargetInputs() targetInputs {
	in := targetInputs{
		DBFlag:       dbConnStr,
		ProviderName: dbCredProviderName,
		Explicit:     explicitGlobalFlags,
		Getenv:       os.Getenv,
	}
	switch {
	case explicitGlobalFlags["worker-url"]:
		in.WorkerFlag, in.WorkerFlagName = workerURLFlag, "--worker-url"
	case explicitGlobalFlags["api-addr"]:
		in.WorkerFlag, in.WorkerFlagName = workerAPIAddrFlag, "--api-addr"
	}
	return in
}

func (in targetInputs) dbExplicit() bool {
	return in.Explicit["db"] || (in.Explicit["db-credential-provider"] && in.ProviderName != "env")
}

func (in targetInputs) databaseTarget() cliTarget {
	switch {
	case in.DBFlag != "":
		return cliTarget{Kind: targetDatabase, Source: "--db"}
	case in.Explicit["db-credential-provider"] && in.ProviderName != "env":
		return cliTarget{Kind: targetDatabase, Source: "--db-credential-provider " + in.ProviderName}
	default:
		return cliTarget{Kind: targetDatabase, Source: "CLEAT_DATABASE_URL"}
	}
}

// selectTarget never reads a credential and never contacts anything. "Explicit"
// means the flag was present on the command line, whatever its value: an empty
// value from an unset shell variable is still a choice, and must not fall
// through to some other target.
func selectTarget(in targetInputs, stderr io.Writer) (cliTarget, error) {
	workerExplicit := in.WorkerFlagName != ""
	if workerExplicit && strings.TrimSpace(in.WorkerFlag) == "" {
		return cliTarget{}, fmt.Errorf("%s was given an empty value (an unset shell variable?); pass the worker's base URL, or drop the flag", in.WorkerFlagName)
	}
	dbEx := in.dbExplicit()
	if dbEx && workerExplicit {
		return cliTarget{}, fmt.Errorf("--db (or --db-credential-provider) and %s both name a target; pass one", in.WorkerFlagName)
	}
	envDB := in.Getenv("CLEAT_DATABASE_URL")
	envAPI := in.Getenv("CLEAT_API")
	if workerExplicit {
		if envDB != "" {
			fmt.Fprintf(stderr, "note: CLEAT_DATABASE_URL is ignored: %s selects the worker\n", in.WorkerFlagName)
		}
		return cliTarget{Kind: targetWorker, Source: in.WorkerFlagName, WorkerURL: in.WorkerFlag}, nil
	}
	if dbEx {
		if in.DBFlag == "" && !(in.Explicit["db-credential-provider"] && in.ProviderName != "env") && envDB == "" {
			// `--db ""` and nothing else: no target, and never the ambient worker.
			if envAPI != "" {
				fmt.Fprintf(stderr, "note: CLEAT_API is ignored: --db was passed\n")
			}
			return cliTarget{Kind: targetNone}, nil
		}
		if envAPI != "" {
			fmt.Fprintf(stderr, "note: CLEAT_API is ignored: --db was passed\n")
		}
		return in.databaseTarget(), nil
	}
	if envDB != "" {
		if envAPI != "" {
			fmt.Fprintf(stderr, "note: CLEAT_API is ignored: CLEAT_DATABASE_URL selects the database (pass --worker-url to use the worker)\n")
		}
		return cliTarget{Kind: targetDatabase, Source: "CLEAT_DATABASE_URL"}, nil
	}
	if envAPI != "" {
		return cliTarget{Kind: targetWorker, Source: "CLEAT_API", WorkerURL: envAPI}, nil
	}
	return cliTarget{Kind: targetNone}, nil
}

// selectDatabaseOnlyTarget is for `cleat run`'s embedded build, which runs on a
// local engine and has only ever resolved children from the database. An
// ambient CLEAT_API is ignored silently, so its output is unchanged.
func selectDatabaseOnlyTarget(in targetInputs) cliTarget {
	if in.DBFlag != "" || (in.Explicit["db-credential-provider"] && in.ProviderName != "env") || in.Getenv("CLEAT_DATABASE_URL") != "" {
		return in.databaseTarget()
	}
	return cliTarget{Kind: targetNone}
}

// currentBuildTarget returns buildTarget, selecting it with the full rules on
// first use when no caller set it (in-process callers of runBuild).
func currentBuildTarget(stderr io.Writer) cliTarget {
	if buildTarget != nil {
		return *buildTarget
	}
	t, err := selectTarget(globalTargetInputs(), stderr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	buildTarget = &t
	return t
}

// refuseUnhonouredWorkerFlag fails an EXPLICIT global --worker-url/--api-addr
// before a command that does not take a worker target, rather than ignoring it.
// An ambient CLEAT_API is never refused here (cleat-mcp users set it).
func refuseUnhonouredWorkerFlag(command string, explicit map[string]bool) error {
	var name string
	switch {
	case explicit["worker-url"]:
		name = "--worker-url"
	case explicit["api-addr"]:
		name = "--api-addr"
	default:
		return nil
	}
	switch command {
	case "build", "versions", "schedule", "rollback", "plugin", "deploy":
		return nil
	}
	msg := fmt.Sprintf("%s does not apply to \"cleat %s\": only build, versions, schedule, rollback, plugin and deploy take a worker target", name, command)
	switch command {
	case "lock":
		msg += fmt.Sprintf("; lock over a worker is #%d, use --db or CLEAT_DATABASE_URL", issueLockOverWorker)
	case "run":
		if name == "--api-addr" {
			msg += "; to set run's listen address, put --api-addr after the subcommand: cleat run --api-addr <addr> <package>"
		}
	case "capability-check":
		msg += "; pass --worker-url after the subcommand: cleat capability-check --worker-url <url> <wasm>"
	}
	return errors.New(msg)
}

const noTargetMessage = "no target: set --worker-url (or CLEAT_API) for a worker, or --db (or CLEAT_DATABASE_URL) for the database"

// refuseTenantOnWorker: the worker scopes a request to the API key's tenant, so
// an explicit --tenant has nothing to select. An ambient CLEAT_TENANT_ID is
// reported as ignored.
func refuseTenantOnWorker(explicit map[string]bool, getenv func(string) string, stderr io.Writer) error {
	if explicit["tenant"] {
		return errors.New("--tenant does not apply to a worker target: the worker scopes the request to the API key's tenant (or unset CLEAT_API to use the database)")
	}
	if getenv("CLEAT_TENANT_ID") != "" {
		fmt.Fprintf(stderr, "note: CLEAT_TENANT_ID is ignored: the worker scopes the request to the API key's tenant\n")
	}
	return nil
}

// workerAddressable reports why name cannot be addressed by a name-scoped
// worker route, or "" if it can. A name containing "/" is addressable: the routes
// split the ENCODED path and the client sends the "/" as %2F, and a workflow named
// "stale" is listed at /api/versions/by-name/stale (cleat#5031, cleat#5032). What
// is left is a name that is no segment at all, and the "." and ".." that the
// client does not encode and a router or proxy may rewrite as dot segments
// (RFC 3986 section 5.2.4).
func workerAddressable(name string) string {
	switch {
	case name == "":
		return "an empty name"
	case name == "." || name == "..":
		return "a '.' or '..' path segment may be rewritten before it reaches the worker's route"
	}
	return ""
}

// ---------------------------------------------------------------------------
// Client
// ---------------------------------------------------------------------------

type workerClient struct {
	base *url.URL
	key  string
	http *http.Client
}

func newWorkerClient(rawURL string, getenv func(string) string, readFile func(string) ([]byte, error)) (*workerClient, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, errors.New("the worker URL is not a valid URL")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("the worker URL must be an absolute http or https URL with a host")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return nil, errors.New("the worker URL must not carry userinfo, a query or a fragment: the credential comes from CLEAT_API_KEY_FILE or CLEAT_API_KEY")
	}
	key := ""
	if p := getenv("CLEAT_API_KEY_FILE"); p != "" {
		b, err := readFile(p)
		if err != nil {
			return nil, fmt.Errorf("could not read the file named by CLEAT_API_KEY_FILE: %w", err)
		}
		key = strings.TrimSpace(string(b))
	} else {
		key = strings.TrimSpace(getenv("CLEAT_API_KEY"))
	}
	if key == "" {
		return nil, errors.New("set CLEAT_API_KEY_FILE or CLEAT_API_KEY to a tenant API key for the worker")
	}
	return &workerClient{
		base: u,
		key:  key,
		http: &http.Client{
			Timeout:       30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// baseText is scheme://host[/prefix]: no key and no userinfo (refused above).
func (c *workerClient) baseText() string {
	return c.base.Scheme + "://" + c.base.Host + strings.TrimRight(c.base.EscapedPath(), "/")
}

type workerHTTPError struct {
	Method, Path string
	Status       int
	Message      string
}

func (e *workerHTTPError) Error() string {
	s := fmt.Sprintf("the worker answered HTTP %d to %s %s", e.Status, e.Method, e.Path)
	if e.Message != "" {
		s += ": " + e.Message
	}
	switch e.Status {
	case 401, 403:
		s += " (check CLEAT_API_KEY_FILE / CLEAT_API_KEY)"
	}
	return s
}

// byNameSkew appends the upgrade hint to a 400 from a /api/versions/by-name
// request. A worker that predates the route reads by-name/{name} as a malformed
// legacy path and answers 400, which is not an answer about the workflow.
func byNameSkew(err error) error {
	var he *workerHTTPError
	if errors.As(err, &he) && he.Status == http.StatusBadRequest {
		return fmt.Errorf("%w (the worker may predate /api/versions/by-name; upgrade it or use --db)", err)
	}
	return err
}

// do sends one request. Path segments are escaped exactly once each and the
// base's path prefix is kept: the URL is built as one string and parsed by
// http.NewRequest, never assigned to URL.Path (which would escape '%' twice)
// and never resolved against an absolute path (which drops the prefix).
func (c *workerClient) do(ctx context.Context, method string, segs []string, body, out any) error {
	esc := make([]string, len(segs))
	for i, s := range segs {
		esc[i] = url.PathEscape(s)
	}
	path := "/" + strings.Join(esc, "/")
	raw := c.base.Scheme + "://" + c.base.Host + strings.TrimRight(c.base.EscapedPath(), "/") + path
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, raw, rd)
	if err != nil {
		return errors.New("could not build the request to the worker")
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the URL is not echoed
		}
		return fmt.Errorf("could not reach the worker at %s: %v", c.baseText(), err)
	}
	defer resp.Body.Close()
	// Read one byte past the cap so a reply over it is reported, not silently
	// truncated into a misleading "not the expected JSON" error.
	const maxReply = 8 << 20
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := ""
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil {
			msg = e.Error
		}
		he := &workerHTTPError{Method: method, Path: path, Status: resp.StatusCode, Message: msg}
		if resp.StatusCode == 404 && len(segs) == 2 && msg == "" {
			he.Message = "check the base URL, and that the worker's API address is set"
		}
		return he
	}
	if readErr != nil {
		return fmt.Errorf("could not read the worker's reply to %s %s: %v", method, path, readErr)
	}
	if len(data) > maxReply {
		return fmt.Errorf("the worker's reply to %s %s is larger than %d MiB", method, path, maxReply>>20)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("the worker's reply to %s %s was not the expected JSON", method, path)
	}
	return nil
}

// workerClientFor builds the client for a selected worker target, after the
// tenant refusal. The error is returned, never printed here.
func workerClientFor(t cliTarget, stderr io.Writer) (*workerClient, error) {
	if err := refuseTenantOnWorker(explicitGlobalFlags, os.Getenv, stderr); err != nil {
		return nil, err
	}
	return newWorkerClient(t.WorkerURL, os.Getenv, os.ReadFile)
}

// selectCommandTarget selects the target for a command and exits 1 on a
// contradiction.
func selectCommandTarget() cliTarget {
	t, err := selectTarget(globalTargetInputs(), os.Stderr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	return t
}

func exitErr(err error) {
	fmt.Fprintf(os.Stderr, "Error: %v\n", err)
	os.Exit(1)
}
