package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/cleat-team/cleat/plugin"
	"golang.org/x/net/http/httpguts"
)

const (
	deployWorkerTimeout   = 5 * time.Minute
	workerDetailWithheld  = "[worker deploy detail withheld because it contained credentials or a credential-file path]"
	workerDetailUnchecked = "[worker deploy detail withheld because the key is too short to check safely]"
	deployKeySettings     = "Set CLEAT_API_KEY_FILE or CLEAT_API_KEY to a usable tenant API key."
)

func unsupportedDeployOption(detail string) error {
	return &deployError{Class: errTargetUnsupportedFlag, Stage: stageSelect, Cause: errors.New(detail)}
}

func parseDeployWorkerURL(raw, source string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, unsupportedDeployOption(source + " must be an absolute HTTP or HTTPS URL with a host")
	}
	if u.User != nil || strings.ContainsAny(raw, "?#") {
		return nil, unsupportedDeployOption(source + " must omit userinfo, query and fragment")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if strings.HasPrefix(u.Host, "[") {
		address, zone, zoned := strings.Cut(host, "%")
		ip = net.ParseIP(address)
		if ip == nil || !strings.Contains(address, ":") || (zoned && zone == "") {
			return nil, unsupportedDeployOption(source + " has an invalid IP address")
		}
	} else if strings.ContainsAny(host, ":%/[]") || strings.ContainsFunc(host, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !strings.ContainsRune(".-_", r)
	}) || strings.Trim(host, ".") == "" || strings.Contains(host, "..") || strings.HasPrefix(host, ".") {
		return nil, unsupportedDeployOption(source + " has an invalid hostname")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, unsupportedDeployOption(source + " has an invalid port")
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return nil, unsupportedDeployOption(source + " has an empty port")
	}
	if u.Scheme == "http" && !strings.EqualFold(host, "localhost") && !ip.IsLoopback() {
		return nil, unsupportedDeployOption(source + " requires HTTPS outside localhost or a loopback IP address")
	}
	return u, nil
}

type deployWorkerCredential struct {
	key       string
	spellings []string
}

func newDeployWorkerCredential(key, path string) deployWorkerCredential {
	c := deployWorkerCredential{key: key}
	for _, secret := range []string{key, path} {
		if secret == "" {
			continue
		}
		quoted := strconv.Quote(secret)
		encoded, _ := json.Marshal(secret)
		plainJSON := strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\u0026`, "&").Replace(string(encoded))
		c.spellings = append(c.spellings, secret, url.QueryEscape(secret), url.PathEscape(secret),
			html.EscapeString(secret), quoted[1:len(quoted)-1], string(encoded[1:len(encoded)-1]), plainJSON[1:len(plainJSON)-1])
	}
	return c
}

func readDeployWorkerCredential(getenv func(string) string) (deployWorkerCredential, error) {
	path := strings.TrimSpace(getenv("CLEAT_API_KEY_FILE"))
	var key string
	if path != "" {
		content, err := os.ReadFile(path)
		if err != nil {
			return deployWorkerCredential{}, &deployError{Class: errTargetAuthRefused, Stage: stageSelect,
				Cause: errors.New("could not read the configured CLEAT_API_KEY_FILE"), Advice: deployKeySettings}
		}
		key = strings.TrimSpace(string(content))
	} else {
		key = strings.TrimSpace(getenv("CLEAT_API_KEY"))
	}
	if key == "" || !httpguts.ValidHeaderFieldValue(key) || strings.ContainsFunc(key, unicode.IsSpace) {
		return deployWorkerCredential{}, &deployError{Class: errTargetAuthRefused, Stage: stageSelect,
			Cause: errors.New("missing or unusable worker API key"), Advice: deployKeySettings}
	}
	return newDeployWorkerCredential(key, path), nil
}

func (c deployWorkerCredential) safeDetail(detail string) string {
	if detail == "" {
		return ""
	}
	if c.key != "" && len(c.key) < 3 {
		return workerDetailUnchecked
	}
	// Decode escapes as well as checking common printed spellings. In
	// particular, a proxy can lowercase percent escapes or escape every byte.
	for _, candidate := range []string{detail, html.UnescapeString(detail)} {
		path, _ := url.PathUnescape(candidate)
		query, _ := url.QueryUnescape(candidate)
		for _, spelling := range c.spellings {
			if strings.Contains(candidate, spelling) || strings.Contains(path, spelling) || strings.Contains(query, spelling) {
				return workerDetailWithheld
			}
		}
	}
	return detail
}

type httpDeployTarget struct {
	base       *url.URL
	credential deployWorkerCredential
	stderr     io.Writer
	transport  http.RoundTripper // nil uses the production transport
}

func prepareWorkerDeploy(sel cliTarget, dryRun, force, emptyQueue bool, explicit map[string]bool,
	getenv func(string) string, stderr io.Writer) (*httpDeployTarget, error) {
	switch {
	case force:
		return nil, unsupportedDeployOption("--force applies only to direct database deploys. Build with a higher --version to deploy new bytes through a worker.")
	case emptyQueue:
		return nil, unsupportedDeployOption("--task-queue must not be empty when passed")
	}
	if err := refuseTenantOnWorker(explicit, getenv, stderr); err != nil {
		return nil, unsupportedDeployOption("--tenant does not apply to a worker target: the API key selects the tenant. Select the database with --db to use --tenant.")
	}
	base, err := parseDeployWorkerURL(sel.WorkerURL, sel.Source)
	if err != nil {
		return nil, err
	}
	var credential deployWorkerCredential
	if dryRun {
		credential = newDeployWorkerCredential(strings.TrimSpace(getenv("CLEAT_API_KEY")), strings.TrimSpace(getenv("CLEAT_API_KEY_FILE")))
	} else {
		credential, err = readDeployWorkerCredential(getenv)
		if err != nil {
			return nil, err
		}
	}
	return &httpDeployTarget{base: base, credential: credential, stderr: stderr}, nil
}

func (t *httpDeployTarget) endpoint(route string) url.URL {
	u := *t.base
	u.RawPath = strings.TrimRight(u.EscapedPath(), "/") + route
	// The base was parsed and route is a fixed, unescaped API path.
	u.Path, _ = url.PathUnescape(u.RawPath)
	return u
}

func (t *httpDeployTarget) destination() string {
	u := t.endpoint("")
	return t.credential.safeDetail(u.String())
}

type deployWorkerRequest struct {
	Name                     string            `json:"name"`
	WASMBytes                []byte            `json:"wasm_bytes_base64"`
	Version                  int               `json:"version,omitempty"`
	PluginDeps               map[string]string `json:"plugin_deps,omitempty"`
	TaskQueue                *string           `json:"task_queue,omitempty"`
	MaxHistory               int               `json:"max_history_length,omitempty"`
	MaxMemoryMB              int               `json:"max_memory_mb,omitempty"`
	Schemas                  json.RawMessage   `json:"entry_point_schemas,omitempty"`
	AllowMissingPlugins      bool              `json:"allow_missing_plugins,omitempty"`
	AllowMissingCapabilities bool              `json:"allow_missing_capabilities,omitempty"`
	AllowNoEntryPoint        bool              `json:"allow_no_entry_point,omitempty"`
}

func (t *httpDeployTarget) payload(req deployRequest) (deployWorkerRequest, error) {
	var warning bytes.Buffer
	schemas, err := readDeploySchemas(req.WASMPath, &warning)
	if warning.Len() > 0 {
		fmt.Fprintln(t.stderr, t.credential.safeDetail(strings.TrimSuffix(warning.String(), "\n")))
	}
	if err != nil {
		return deployWorkerRequest{}, &deployError{Class: errDeployRefused, Stage: stageSchemas,
			Cause: errors.New(t.credential.safeDetail(err.Error()))}
	}
	body := deployWorkerRequest{
		Name: req.Name, WASMBytes: req.WASMBytes, MaxHistory: req.MaxHistory, MaxMemoryMB: req.MaxMemoryMB, Schemas: schemas,
		AllowMissingPlugins: req.AllowMissingPlugins, AllowMissingCapabilities: req.AllowMissingCapabilities,
		AllowNoEntryPoint: req.AllowNoEntryPoint,
	}
	if req.TaskQueueSet {
		body.TaskQueue = &req.TaskQueue
	}
	if req.Meta != nil {
		body.Version = max(0, req.Meta.WorkflowVersion)
		body.PluginDeps = req.Meta.PluginDeps
	} else {
		fmt.Fprintln(t.stderr, "Note: no readable WASM metadata. The worker will allocate a version and receive an empty plugin declaration.")
	}
	return body, nil
}

func (t *httpDeployTarget) preview(stdout io.Writer, source string, req deployRequest) error {
	body, err := t.payload(req)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Would deploy workflow %s (%d bytes) to %s (selected by %s)\n",
		t.credential.safeDetail(strconv.Quote(body.Name)), len(body.WASMBytes), t.destination(), source)
	if body.Version > 0 {
		fmt.Fprintf(stdout, "  Version: %d\n", body.Version)
	} else {
		fmt.Fprintln(stdout, "  Version: allocated by the worker")
	}
	if len(body.PluginDeps) > 0 {
		fmt.Fprintf(stdout, "  Plugin deps: %s\n", t.credential.safeDetail(formatPluginDeps(req.Meta)))
	} else {
		fmt.Fprintln(stdout, "  Plugin deps: empty declaration")
	}
	if body.TaskQueue != nil {
		fmt.Fprintf(stdout, "  Task queue: %s\n", t.credential.safeDetail(strconv.Quote(*body.TaskQueue)))
	} else {
		fmt.Fprintln(stdout, "  Task queue: worker default for new versions, preserved on redeploy")
	}
	fmt.Fprintf(stdout, "  Max history length: %d (0 uses the worker default)\n", body.MaxHistory)
	fmt.Fprintf(stdout, "  Max memory: %d MiB (0 uses the worker default)\n", body.MaxMemoryMB)
	fmt.Fprintf(stdout, "  Entry point schemas present: %t\n", len(body.Schemas) > 0)
	if body.AllowMissingPlugins {
		fmt.Fprintln(stdout, "  Override: --allow-missing-plugins")
	}
	if body.AllowMissingCapabilities {
		fmt.Fprintln(stdout, "  Override: --allow-missing-capabilities")
	}
	if body.AllowNoEntryPoint {
		fmt.Fprintln(stdout, "  Override: --allow-no-entry-point")
	}
	return nil
}

type deployWorkerReceipt struct {
	destination      string
	name             string // scrubbed workflow name
	capabilityNotice string
	queue            string // scrubbed, quoted queue, or empty when absent
}

func (r *deployWorkerReceipt) render(stdout, stderr io.Writer, req deployRequest, res deployResult) {
	if res.Outcome == deployUnchanged {
		fmt.Fprintf(stdout, "Workflow %s version %d is unchanged. Build with a higher --version to deploy new bytes.\n", r.name, res.Version)
	} else {
		fmt.Fprintf(stdout, "Deployed workflow %q version %d (%d bytes) to %s\n", r.name, res.Version, len(req.WASMBytes), r.destination)
	}
	if r.queue != "" {
		fmt.Fprintf(stdout, "  Task queue: %s\n", r.queue)
	}
	if r.capabilityNotice != "" {
		fmt.Fprintf(stderr, "Warning: worker capability check is unmeasured: %s\n", r.capabilityNotice)
	}
}

func (t *httpDeployTarget) Deploy(ctx context.Context, req deployRequest) (deployResult, error) {
	payload, err := t.payload(req)
	if err != nil {
		return deployResult{}, err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return deployResult{}, &deployError{Class: errDeployRefused, Stage: stageWorkerUpload,
			Cause: errors.New(t.credential.safeDetail(err.Error()))}
	}

	transport := t.transport
	if transport == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		// HTTP/1.1 with a fresh connection per request avoids transport
		// retries on reused connections and HTTP/2 stream refusals.
		tr.DisableKeepAlives = true
		tr.Protocols = new(http.Protocols)
		tr.Protocols.SetHTTP1(true)
		if t.base.Scheme == "http" {
			tr.Proxy = nil // cleartext is local only
		}
		transport = tr
	}
	client := &http.Client{
		Transport: transport, Timeout: deployWorkerTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	// The schema check and upload belong to the same deployment trace.
	ctx = plugin.WithNewTrace(ctx)
	schema, err := t.exchange(ctx, client, stageWorkerSchema, nil)
	if err != nil {
		return deployResult{}, err
	}
	if err := checkDeployWorkerSchema(schema.body, body); err != nil {
		return deployResult{}, err
	}
	receipt, err := t.exchange(ctx, client, stageWorkerUpload, body)
	if err != nil {
		return deployResult{}, err
	}
	return t.decodeReceipt(req.Name, receipt)
}

type workerDeployResponse struct {
	status int
	body   []byte
}

func (t *httpDeployTarget) exchange(ctx context.Context, client *http.Client, stage deployStage, body []byte) (workerDeployResponse, error) {
	method, route, limit := http.MethodGet, "/api/openapi.json", int64(8<<20)
	if stage == stageWorkerUpload {
		method, route, limit = http.MethodPost, "/api/definitions", 1<<20
	}
	endpoint := t.endpoint(route)
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), nil)
	if err != nil {
		return workerDeployResponse{}, unsupportedDeployOption("invalid worker request URL")
	}
	req.Header.Set("Authorization", "Bearer "+t.credential.key)
	plugin.SetTraceparentFromContext(ctx, req)
	if method == http.MethodPost {
		req.Body = io.NopCloser(bytes.NewReader(body))
		req.ContentLength = int64(len(body))
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		var dns *net.DNSError
		var cert *tls.CertificateVerificationError
		var network net.Error
		cause := "worker connection failed. Check the worker's --api-addr"
		switch {
		case errors.Is(err, context.Canceled):
			cause = "worker request was canceled"
		case errors.As(err, &network) && network.Timeout():
			cause = "worker request timed out"
		case errors.As(err, &dns):
			cause = "worker hostname lookup failed"
		case errors.As(err, &cert):
			cause = "worker TLS certificate verification failed"
		}
		return workerDeployResponse{}, t.unreachable(stage, cause)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return workerDeployResponse{}, t.unreachable(stage, "worker redirects are refused")
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	tooLong := int64(len(data)) > limit
	if resp.StatusCode >= 400 {
		if readErr != nil || tooLong {
			data = nil
		}
		return workerDeployResponse{}, t.statusError(stage, resp, endpoint.EscapedPath(), len(body), data)
	}
	expected := resp.StatusCode == http.StatusOK || (method == http.MethodPost && resp.StatusCode == http.StatusCreated)
	if !expected {
		return workerDeployResponse{}, invalidWorkerResponse(stage, fmt.Sprintf("unexpected HTTP %d", resp.StatusCode))
	}
	if readErr != nil {
		return workerDeployResponse{}, t.unreachable(stage, "worker response was interrupted")
	}
	if tooLong {
		return workerDeployResponse{}, invalidWorkerResponse(stage, "worker response exceeded the client read limit")
	}
	return workerDeployResponse{status: resp.StatusCode, body: data}, nil
}

func (t *httpDeployTarget) unreachable(stage deployStage, cause string) error {
	advice := ""
	if stage == stageWorkerUpload {
		advice = "The upload outcome may be unknown. Check the deployed version before retrying. The worker defaults to a 64 MiB body limit and a 30 s HTTP read timeout."
	}
	return &deployError{Class: errTargetUnreachable, Stage: stage, Cause: fmt.Errorf("%s (%s)", cause, t.destination()), Advice: advice}
}

func invalidWorkerResponse(stage deployStage, cause string) error {
	advice := ""
	if stage == stageWorkerUpload {
		advice = "The write may have completed. Check the deployed version before retrying."
	}
	return &deployError{Class: errTargetServerFault, Stage: stage, Cause: errors.New(cause), Advice: advice}
}

// A property set can be decoded without retaining another copy of the base64 payload.
type ignoredJSONValue struct{}

func (*ignoredJSONValue) UnmarshalJSON([]byte) error { return nil }

func checkDeployWorkerSchema(schema, body []byte) error {
	const stage = stageWorkerSchema
	missing := func(name string) error {
		return &deployError{Class: errDeployRefused, Stage: stage,
			Cause: fmt.Errorf("worker OpenAPI lacks %s", name), Advice: "Upgrade to a worker with deploy upload support (S2)."}
	}
	raw := json.RawMessage(schema)
	for _, field := range []string{"components", "schemas", "CreateDefRequest"} {
		var object map[string]json.RawMessage
		if json.Unmarshal(raw, &object) != nil || object == nil {
			return invalidWorkerResponse(stage, "invalid worker OpenAPI document")
		}
		raw = object[field]
		if raw == nil {
			return missing("CreateDefRequest")
		}
	}
	var definition map[string]json.RawMessage
	if json.Unmarshal(raw, &definition) != nil || definition == nil {
		return invalidWorkerResponse(stage, "invalid CreateDefRequest schema")
	}
	var properties map[string]map[string]json.RawMessage
	if raw := definition["properties"]; raw != nil {
		if json.Unmarshal(raw, &properties) != nil || properties == nil {
			return invalidWorkerResponse(stage, "invalid CreateDefRequest properties")
		}
	}
	var emitted map[string]ignoredJSONValue
	if err := json.Unmarshal(body, &emitted); err != nil {
		return invalidWorkerResponse(stage, "could not inspect encoded deploy request")
	}
	var absent []string
	for field := range emitted {
		if properties[field] == nil {
			absent = append(absent, field)
		}
	}
	if len(absent) > 0 {
		sort.Strings(absent)
		return missing("CreateDefRequest properties: " + strings.Join(absent, ", "))
	}
	return nil
}

func (t *httpDeployTarget) decodeReceipt(name string, resp workerDeployResponse) (deployResult, error) {
	var reply struct {
		Name            string  `json:"name"`
		Version         int     `json:"version"`
		Status          string  `json:"status"`
		Created         bool    `json:"created"`
		TaskQueue       *string `json:"task_queue"`
		CapabilityCheck *struct {
			Status string `json:"status"`
			Reason string `json:"reason"`
		} `json:"capability_check"`
	}
	if json.Unmarshal(resp.body, &reply) != nil || reply.Name == "" || reply.Name != name || reply.Version <= 0 ||
		(resp.status == http.StatusOK && reply.Status != "unchanged") ||
		(resp.status == http.StatusCreated && !reply.Created) {
		return deployResult{}, invalidWorkerResponse(stageWorkerUpload, fmt.Sprintf("invalid worker deployment receipt (HTTP %d)", resp.status))
	}
	outcome := deployCreated
	if resp.status == http.StatusOK {
		outcome = deployUnchanged
	}
	receipt := &deployWorkerReceipt{destination: t.destination(), name: t.credential.safeDetail(name)}
	if reply.TaskQueue != nil {
		receipt.queue = t.credential.safeDetail(strconv.Quote(*reply.TaskQueue))
	}
	if reply.CapabilityCheck != nil && reply.CapabilityCheck.Status == "unmeasured" {
		receipt.capabilityNotice = t.credential.safeDetail(reply.CapabilityCheck.Reason)
		if receipt.capabilityNotice == "" {
			receipt.capabilityNotice = "the worker supplied no reason"
		}
	}
	return deployResult{Version: reply.Version, Outcome: outcome, Worker: receipt}, nil
}

func (t *httpDeployTarget) statusError(stage deployStage, resp *http.Response, path string, size int, data []byte) error {
	var reply map[string]json.RawMessage
	if json.Unmarshal(data, &reply) != nil {
		reply = nil
	}
	var reason string
	_ = json.Unmarshal(reply["error"], &reason)
	var detail []string
	if reason != "" {
		detail = append(detail, reason)
	}
	class := errDeployRefused
	if resp.StatusCode >= 500 {
		class = errTargetServerFault
	}
	var advice []string
	switch resp.StatusCode {
	case 502, 504:
		class = errTargetUnreachable
		advice = append(advice, "A proxy answered and could not complete the worker request.")
	case 401, 403:
		class = errTargetAuthRefused
		advice = append(advice, deployKeySettings)
	case 409:
		class = errTargetConflict
		if strings.Contains(strings.ToLower(reason), "open run") {
			advice = append(advice, "Build with a higher --version to deploy new bytes.")
		}
	case 404, 405:
		detail = append(detail, "request path: "+path)
		advice = append(advice, "Check the worker base URL and whether the worker serves this route.")
	case 413:
		class = errTargetTooLarge
		if stage == stageWorkerUpload {
			advice = append(advice, fmt.Sprintf("Encoded upload: %d bytes. Check --max-definition-body-size (default 64 MiB).", size))
		} else {
			advice = append(advice, "The OpenAPI request has no upload body. Check the worker base URL and proxy limits.")
		}
	case 422:
		var plugins []struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(reply["missing_plugins"], &plugins) == nil && len(plugins) > 0 {
			names := make([]string, 0, len(plugins))
			for _, plugin := range plugins {
				names = append(names, plugin.Name)
			}
			detail = append(detail, "missing plugins: "+strings.Join(names, ", "))
			advice = append(advice, "Deploy the plugins to a worker or explicitly pass --allow-missing-plugins.")
		}
		var capabilities []struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(reply["missing_capabilities"], &capabilities) == nil && len(capabilities) > 0 {
			ids := make([]string, 0, len(capabilities))
			for _, capability := range capabilities {
				ids = append(ids, capability.ID)
			}
			detail = append(detail, "missing capabilities: "+strings.Join(ids, ", "))
			advice = append(advice, "Start a worker that serves these capabilities or explicitly pass --allow-missing-capabilities.")
		}
	case 429:
		class = errTargetRateLimited
	case 501:
		class = errDeployRefused
	}
	if resp.StatusCode == 429 || resp.StatusCode == 500 || resp.StatusCode == 503 {
		if retry := resp.Header.Get("Retry-After"); retry != "" {
			detail = append(detail, "Retry-After: "+retry)
		}
	}
	if resp.StatusCode == 500 || resp.StatusCode == 503 {
		if id := resp.Header.Get("X-Request-Id"); id != "" {
			detail = append(detail, "X-Request-Id: "+id)
		}
	}
	message := fmt.Sprintf("HTTP %d", resp.StatusCode)
	if len(detail) > 0 {
		// Check decoded strings individually, then check the assembled detail.
		// Either match withholds the whole detail while retaining the status.
		joined := t.credential.safeDetail(strings.Join(detail, "\n"))
		for _, item := range detail {
			if safe := t.credential.safeDetail(item); safe != item {
				joined = safe
				break
			}
		}
		message += ": " + joined
	}
	return &deployError{Class: class, Stage: stage, Cause: errors.New(message), Advice: strings.Join(advice, "\n")}
}
