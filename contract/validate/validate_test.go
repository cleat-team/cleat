package validate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/contract"
	"github.com/cleat-team/cleat/deploy/capabilities"
	"github.com/cleat-team/cleat/wasm"
)

const (
	javaFixture = "../../tests/plugin-harness/testdata/javaworkflow/prebuilt/workflow.wasm"
	pythonComp  = "../../tests/plugin-harness/testdata/pythonworkflow/call_all_plugins.wasm.component.wasm"
	shippedTier = "../../deploy/capabilities/database.yaml"
)

// ---- synthetic core modules -------------------------------------------------

func leb(n uint32) []byte {
	var out []byte
	for {
		b := byte(n & 0x7f)
		n >>= 7
		if n != 0 {
			out = append(out, b|0x80)
			continue
		}
		return append(out, b)
	}
}

func wasmName(s string) []byte { return append(leb(uint32(len(s))), []byte(s)...) }

func coreHeader() []byte { return []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00} }

func importEntry(module, name string) []byte {
	out := wasmName(module)
	out = append(out, wasmName(name)...)
	out = append(out, 0x00) // function
	return append(out, leb(0)...)
}

// tableImport is a non-function import entry: kind 1 (table), reference type
// 0x70 (funcref), limits flag 0x00 (minimum only), minimum 1. A table's
// descriptor is `reftype limits`, so the reference type comes first:
// `wasm-tools parse` of (module (import "env" "tbl" (table 1 funcref))) emits
// 70 00 01 after the two names.
func tableImport(module, name string) []byte {
	out := wasmName(module)
	out = append(out, wasmName(name)...)
	out = append(out, 0x01) // table
	out = append(out, 0x70) // funcref: a table's descriptor is reftype then limits
	out = append(out, 0x00) // limits: no maximum
	return append(out, leb(1)...)
}

func coreModule(entries ...[]byte) []byte {
	content := leb(uint32(len(entries)))
	for _, e := range entries {
		content = append(content, e...)
	}
	out := append(coreHeader(), 0x02)
	out = append(out, leb(uint32(len(content)))...)
	return append(out, content...)
}

// The builder's own control: a broken one would make every expectation pass
// vacuously. wasm.ScanWasmImports is the tolerant scanner and must agree on a
// valid module (the strict one is exercised by wasm's own tests).
func TestTheSyntheticModuleBuilderBuildsWhatTheReaderReads(t *testing.T) {
	b := coreModule(importEntry("env", "cleat_sleep"), importEntry("env", "cleat_now"))
	got, err := wasm.ScanWasmImports(b)
	if err != nil {
		t.Fatalf("the builder produced a module the reader rejects: %v", err)
	}
	if len(got) != 2 || got[0].Name != "cleat_sleep" || got[1].Name != "cleat_now" {
		t.Fatalf("builder/reader disagree: %+v", got)
	}
}

// ---- tier and registry fixtures --------------------------------------------

func tierFile(caps ...string) []byte {
	var b strings.Builder
	b.WriteString("schema_version: 1\ndeployment_tier: test\nimplementation: test\nregistry_version: 1\ncapabilities:\n")
	for _, c := range caps {
		fmt.Fprintf(&b, "  - %s\n", c)
	}
	return []byte(b.String())
}

func registryFile(roles map[string]string) []byte {
	ids := make([]string, 0, len(roles))
	for id := range roles {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var b strings.Builder
	b.WriteString("schema_version: 1\nregistry_version: 1\nabi_version: 1\ncapabilities:\n")
	for _, id := range ids {
		fmt.Fprintf(&b, "  - id: %s\n    kind: call\n    role: %s\n    spec: ABI.md#x\n    since_registry: 1\n",
			id, roles[id])
	}
	return []byte(b.String())
}

func writeTemp(t *testing.T, dir, name string, b []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	return p
}

func mustExit(t *testing.T, res Result, want int) {
	t.Helper()
	if got := res.Exit(); got != want {
		var out bytes.Buffer
		WriteText(&out, res)
		t.Fatalf("exit = %d, want %d\nunmeasured: %s\nreport:\n%s", got, want, res.Unmeasured, out.String())
	}
}

func findingCodes(res Result) []string {
	out := make([]string, 0, len(res.Findings))
	for _, f := range res.Findings {
		out = append(out, f.Code)
	}
	return out
}

func noticeCodes(res Result) []string {
	out := make([]string, 0, len(res.Notices))
	for _, n := range res.Notices {
		out = append(out, n.Code)
	}
	return out
}

// ---- the tests --------------------------------------------------------------

func TestCheckPassesTheJavaFixtureAgainstTheShippedTier(t *testing.T) {
	res := Check(Options{ArtifactPath: javaFixture, TargetFile: shippedTier})
	mustExit(t, res, 0)
	if !res.Derived {
		t.Fatal("Derived = false on a core module that parsed")
	}
	var ids []string
	for _, r := range res.Required {
		ids = append(ids, r.ID)
	}
	if strings.Join(ids, ",") != "call.plugin_call,call.plugin_call_streaming" {
		t.Errorf("required = %v, want the two plugin calls", ids)
	}
	var support int
	for _, n := range res.Notices {
		if n.Code == NoticeSupportImport {
			support++
		}
	}
	if support != 5 {
		t.Errorf("support-import notices = %d, want 5 (the fixture's five teavm imports): %v", support, noticeCodes(res))
	}
	if !contains(noticeCodes(res), NoticeABIUnknown) {
		t.Errorf("missing %q notice: %v", NoticeABIUnknown, noticeCodes(res))
	}
	if !contains(noticeCodes(res), NoticeGuarantees) || !contains(noticeCodes(res), NoticeLimits) {
		t.Errorf("missing fixed notices: %v", noticeCodes(res))
	}
	for _, n := range res.Notices {
		if n.Code == NoticeLimits {
			if !strings.Contains(n.Detail, "max-body-size=1048576") || !strings.Contains(n.Detail, "file form: defaults") {
				t.Errorf("limits notice = %q, want the file's five values and the file-form parenthetical", n.Detail)
			}
		}
	}
	if res.Preconditions.Artifact.ImportsEnv != 2 || res.Preconditions.Artifact.ImportsSupport != 5 || res.Preconditions.Artifact.ImportsWASI != 0 {
		t.Errorf("import counts = %d env, %d support, %d wasi; want 2, 5, 0",
			res.Preconditions.Artifact.ImportsEnv, res.Preconditions.Artifact.ImportsSupport, res.Preconditions.Artifact.ImportsWASI)
	}
}

func TestCheckReportsTierLacksCapabilityOncePerIDWithItsImports(t *testing.T) {
	dir := t.TempDir()
	target := writeTemp(t, dir, "tier.yaml", tierFile("call.cleat_sleep"))
	res := Check(Options{ArtifactPath: javaFixture, TargetFile: target})
	mustExit(t, res, 1)
	if len(res.Findings) != 2 {
		t.Fatalf("findings = %v, want two tier-lacks-capability findings (one per required id)", findingCodes(res))
	}
	for _, f := range res.Findings {
		if f.Code != contract.TierLacksCapability {
			t.Errorf("finding %s %s: the embedded known tier advertises the id, so this must not be no-tier-implements", f.Code, f.ID)
		}
		if len(f.Imports) != 1 || f.Imports[0].Module != "env" {
			t.Errorf("finding %s carries imports %+v, want its env import", f.ID, f.Imports)
		}
	}
}

func TestCheckNoTierImplementsAlone(t *testing.T) {
	dir := t.TempDir()
	target := writeTemp(t, dir, "tier.yaml", tierFile("call.cleat_sleep"))
	known := t.TempDir()
	writeTemp(t, known, "only.yaml", tierFile("call.cleat_sleep"))
	artefact := writeTemp(t, dir, "one.wasm", coreModule(importEntry("env", "plugin_call")))

	res := Check(Options{ArtifactPath: artefact, TargetFile: target, KnownTiersDir: known})
	mustExit(t, res, 1)
	if len(res.Findings) != 1 {
		t.Fatalf("findings = %v, want exactly one (no-tier-implements subsumes tier-lacks-capability)", findingCodes(res))
	}
	f := res.Findings[0]
	if f.Code != contract.NoTierImplements {
		t.Errorf("code = %q, want %q", f.Code, contract.NoTierImplements)
	}
	if !strings.Contains(f.Detail, "the target does not either") {
		t.Errorf("detail = %q, want it to say the target lacks it too", f.Detail)
	}
}

func TestCheckPrefixesANonWorkflowFacingRolesName(t *testing.T) {
	dir := t.TempDir()
	reg := writeTemp(t, dir, "registry.yaml", registryFile(map[string]string{"call.cleat_sleep": contract.RolePlumbing}))
	target := writeTemp(t, dir, "tier.yaml", tierFile())
	known := t.TempDir()
	writeTemp(t, known, "only.yaml", tierFile("call.cleat_sleep"))
	artefact := writeTemp(t, dir, "sleep.wasm", coreModule(importEntry("env", "cleat_sleep")))

	res := Check(Options{
		ArtifactPath: artefact, TargetFile: target,
		RegistryPath: reg, KnownTiersDir: known,
	})
	mustExit(t, res, 1)
	if len(res.Findings) != 1 {
		t.Fatalf("findings = %v, want one", findingCodes(res))
	}
	if !strings.HasPrefix(res.Findings[0].Detail, "role plumbing: ") {
		t.Errorf("detail = %q, want a %q prefix", res.Findings[0].Detail, "role plumbing: ")
	}
}

func TestCheckReportsNotInRegistry(t *testing.T) {
	dir := t.TempDir()
	artefact := writeTemp(t, dir, "bad.wasm", coreModule(importEntry("env", "cleat_not_a_call")))
	res := Check(Options{ArtifactPath: artefact, TargetFile: shippedTier})
	mustExit(t, res, 1)
	if len(res.Findings) != 1 {
		t.Fatalf("findings = %v, want one", findingCodes(res))
	}
	f := res.Findings[0]
	if f.Code != contract.NotInRegistry || f.ID != "env.cleat_not_a_call" {
		t.Errorf("finding = %s %s, want not-in-registry env.cleat_not_a_call", f.Code, f.ID)
	}
}

func TestCheckTreatsWASIImportsAsANotice(t *testing.T) {
	dir := t.TempDir()
	artefact := writeTemp(t, dir, "wasi.wasm", coreModule(importEntry("wasi_snapshot_preview1", "fd_write")))
	res := Check(Options{ArtifactPath: artefact, TargetFile: shippedTier})
	mustExit(t, res, 0)
	if !contains(noticeCodes(res), NoticeWASIImport) {
		t.Errorf("no %q notice: %v", NoticeWASIImport, noticeCodes(res))
	}
}

func TestCheckRequiresNothingOnAnEmptyImportSection(t *testing.T) {
	dir := t.TempDir()
	artefact := writeTemp(t, dir, "empty.wasm", coreModule())
	res := Check(Options{ArtifactPath: artefact, TargetFile: shippedTier})
	mustExit(t, res, 0)
	if !res.Derived || len(res.Required) != 0 {
		t.Errorf("Derived=%v required=%v, want a derived empty set", res.Derived, res.Required)
	}
}

func TestCheckGarbageIsUnmeasuredAndStillPrintsPreconditions(t *testing.T) {
	dir := t.TempDir()
	b := []byte("not wasm")
	artefact := writeTemp(t, dir, "garbage.wasm", b)

	res := Check(Options{ArtifactPath: artefact, TargetFile: shippedTier})
	mustExit(t, res, 2)
	if !strings.Contains(res.Unmeasured, "not a wasm binary") {
		t.Errorf("unmeasured = %q, want the not-a-wasm sentence", res.Unmeasured)
	}
	if res.Derived {
		t.Error("Derived = true on a file that does not parse")
	}
	if res.Preconditions.Artifact.Form != "" {
		t.Errorf("artefact.form = %q, want the empty string for a file with neither header", res.Preconditions.Artifact.Form)
	}
	sum := sha256.Sum256(b)
	if res.Preconditions.Artifact.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("sha256 = %q, want the digest of the bytes actually read", res.Preconditions.Artifact.SHA256)
	}
	if res.Preconditions.Target.Source != "" || res.Preconditions.KnownTiers.Source != "" {
		t.Errorf("target/known_tiers = %+v/%+v, want the zero values: the run stopped at the artefact",
			res.Preconditions.Target, res.Preconditions.KnownTiers)
	}

	var out bytes.Buffer
	WriteText(&out, res)
	text := out.String()
	for _, line := range []string{"  artefact        form=", "  registry        ", "  target          (not read)", "  known tiers     (not read)"} {
		if !strings.Contains(text, line) {
			t.Errorf("text report is missing %q:\n%s", line, text)
		}
	}
	if !strings.Contains(text, "imports=not read") {
		t.Errorf("the census line counts imports that were never read:\n%s", text)
	}
	if !strings.Contains(text, "required (not derived):") {
		t.Errorf("text report does not say the required set was not derived:\n%s", text)
	}
	// The reason must be on stdout too, not only on stderr: a reader who
	// captures the report alone would otherwise see an unmeasured verdict with
	// no statement of what could not be established.
	if !strings.Contains(text, "UNMEASURED: not a wasm binary") {
		t.Errorf("the text report carries no unmeasured reason:\n%s", text)
	}
	if !strings.Contains(text, "verdict: unmeasured  (exit 2)") {
		t.Errorf("text report has no unmeasured verdict line:\n%s", text)
	}
}

func TestCheckUnreadableArtefactIsUnmeasured(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.wasm")
	res := Check(Options{ArtifactPath: missing, TargetFile: shippedTier})
	mustExit(t, res, 2)
	if !strings.Contains(res.Unmeasured, missing) {
		t.Errorf("unmeasured %q does not name %q", res.Unmeasured, missing)
	}
	if res.Preconditions.Artifact.SHA256 != "" {
		t.Errorf("sha256 = %q, want empty: no bytes were read, and the zero-length digest identifies no artefact",
			res.Preconditions.Artifact.SHA256)
	}
}

func TestCheckTruncatedCoreIsUnmeasuredNeverAPass(t *testing.T) {
	dir := t.TempDir()
	b := append(coreHeader(), 0x02, 0xc8, 0x01) // import section declaring 200 bytes, file ends
	artefact := writeTemp(t, dir, "truncated.wasm", b)

	res := Check(Options{ArtifactPath: artefact, TargetFile: shippedTier})
	mustExit(t, res, 2)
	if !strings.Contains(res.Unmeasured, "import section did not parse") {
		t.Errorf("unmeasured = %q, want the import-section sentence", res.Unmeasured)
	}
}

func TestCheckUndecodableImportCountIsUnmeasured(t *testing.T) {
	dir := t.TempDir()
	b := append(coreHeader(), 0x02, 0x01, 0xff)
	artefact := writeTemp(t, dir, "count.wasm", b)

	res := Check(Options{ArtifactPath: artefact, TargetFile: shippedTier})
	mustExit(t, res, 2)
	if !strings.Contains(res.Unmeasured, "import section did not parse") {
		t.Errorf("unmeasured = %q, want the import-section sentence", res.Unmeasured)
	}
}

// An import count that fits in five bytes but not in a u32: `80 80 80 80 10`.
// The tolerant decoder truncates it to zero, so a reader built on it would
// report "requires nothing" and pass. The strict reader must refuse it, and
// this is the validator-level assertion that exit 2 is what that produces.
func TestCheckOverflowingImportCountIsUnmeasured(t *testing.T) {
	dir := t.TempDir()
	b := append(coreHeader(), 0x02, 0x05, 0x80, 0x80, 0x80, 0x80, 0x10)
	artefact := writeTemp(t, dir, "overflow.wasm", b)

	res := Check(Options{ArtifactPath: artefact, TargetFile: shippedTier})
	mustExit(t, res, 2)
	if !strings.Contains(res.Unmeasured, "import section did not parse") {
		t.Errorf("unmeasured = %q, want the import-section sentence", res.Unmeasured)
	}
	if res.Derived {
		t.Error("Derived = true on an import section that did not parse")
	}
}

// The census line and the notice list must agree. Resolve judges function
// imports only (§9.3 is about calls), so a table import raises no notice; the
// census must not count it either. The second half is the control: the same
// module shape as a function import does both.
func TestCheckANonFunctionImportIsNeitherCountedNorJudged(t *testing.T) {
	dir := t.TempDir()
	table := writeTemp(t, dir, "table.wasm",
		coreModule(tableImport("wasi_snapshot_preview1", "__indirect_function_table")))

	res := Check(Options{ArtifactPath: table, TargetFile: shippedTier})
	mustExit(t, res, 0)
	if !res.Derived {
		t.Fatal("Derived = false: the module parses, so the census must be a measurement")
	}
	if res.Preconditions.Artifact.ImportsWASI != 0 {
		t.Errorf("imports wasi = %d, want 0: a table import is not a call and raises no notice",
			res.Preconditions.Artifact.ImportsWASI)
	}
	if contains(noticeCodes(res), NoticeWASIImport) {
		t.Errorf("notices = %v: a table import must not raise %q", noticeCodes(res), NoticeWASIImport)
	}

	fn := writeTemp(t, dir, "fn.wasm",
		coreModule(importEntry("wasi_snapshot_preview1", "fd_write")))
	res = Check(Options{ArtifactPath: fn, TargetFile: shippedTier})
	mustExit(t, res, 0)
	if res.Preconditions.Artifact.ImportsWASI != 1 || !contains(noticeCodes(res), NoticeWASIImport) {
		t.Errorf("the function control disagrees: imports wasi = %d, notices = %v; want 1 and a %q notice",
			res.Preconditions.Artifact.ImportsWASI, noticeCodes(res), NoticeWASIImport)
	}
}

// A component header whose version is not 13 is still a component: version 13
// is what the first real fixture carried, and wasm.HasComponentHeader
// deliberately leaves the field free. This row is the one a hardcoded 0x0d
// would report as "not a wasm binary".
func TestCheckComponentWithANonThirteenVersionIsStillAComponent(t *testing.T) {
	dir := t.TempDir()
	header := writeTemp(t, dir, "component-v14.wasm",
		[]byte{0x00, 0x61, 0x73, 0x6d, 0x0e, 0x00, 0x01, 0x00}) // version 14, layer 1

	res := Check(Options{ArtifactPath: header, TargetFile: shippedTier})
	mustExit(t, res, 0)
	if res.Preconditions.Artifact.Form != FormComponent {
		t.Errorf("form = %q, want %q: the layer, not the version, makes it a component",
			res.Preconditions.Artifact.Form, FormComponent)
	}
	if !res.Derived || len(res.Required) != 0 {
		t.Fatalf("empty component verdict = %+v", res)
	}
}

func TestCheckComponentIsJudged(t *testing.T) {
	python, err := os.ReadFile(pythonComp)
	if err != nil {
		t.Fatal(err)
	}
	if form, imports, _, reason := DeriveImports(python); form != FormComponent || len(imports) != 0 || reason == "" {
		t.Fatalf("admission derivation = %q, %v, %q", form, imports, reason)
	}
	res := Check(Options{ArtifactPath: pythonComp, TargetFile: shippedTier})
	mustExit(t, res, 1)
	p := res.Preconditions.Artifact
	if !res.Derived || p.Form != FormComponent || p.ImportsEnv != 49 || p.ImportsSupport != 0 || p.ImportsWASI != 27 {
		t.Errorf("component preconditions = %+v, derived = %t", p, res.Derived)
	}
	// This fixture predates the current WIT. Independently measured with
	// wasm-tools print, matching function exports of each top-level imported
	// instance type to contract/capabilities.yaml's wit keys.
	wantRequired := strings.Fields(`
call.cleat_acquire_lock
call.cleat_await_all_children
call.cleat_await_child
call.cleat_await_promise
call.cleat_await_signals
call.cleat_call
call.cleat_call_heartbeat
call.cleat_call_retry
call.cleat_child_workflow
call.cleat_child_workflow_with_options
call.cleat_continue_as_new
call.cleat_continue_as_new_versioned
call.cleat_create_promise
call.cleat_defer
call.cleat_fetch
call.cleat_get_scope
call.cleat_log
call.cleat_min_version
call.cleat_now
call.cleat_poll_cancellation
call.cleat_poll_signal
call.cleat_random
call.cleat_register_update_handler
call.cleat_reject_promise
call.cleat_release_lock
call.cleat_resolve_promise
call.cleat_run_id
call.cleat_schedule_invoke
call.cleat_send
call.cleat_set_scope
call.cleat_side_effect
call.cleat_signal_workflow
call.cleat_sleep
call.cleat_uuid
call.cleat_version
call.cleat_workflow_id
call.plugin_call
call.plugin_call_streaming
call.set_query_state
`)
	var required []string
	for _, req := range res.Required {
		required = append(required, req.ID)
	}
	if !slices.Equal(required, wantRequired) {
		t.Errorf("required = %v, want %v", required, wantRequired)
	}
	wantFindings := []string{
		"cleat:host-calls/durable-signals#durable-send-signal-and-wait",
		"cleat:host-calls/durable-signals#durable-reply-to-signal",
		"cleat:host-calls/durable-handlers#durable-register-query-handler", // retired in cleat#4108
		"cleat:host-calls/durable-stream-state#set-state",
		"cleat:host-calls/durable-stream-state#get-state",
		"cleat:host-calls/durable-stream-state#delete-state",
		"cleat:host-calls/durable-stream-state#incr-state",
		"cleat:host-calls/durable-stream-state#has-state",
		"cleat:host-calls/durable-stream-state#list-state",
		"cleat:host-calls/durable-extended-children#child-workflow-in-schema",
	}
	var findings []string
	for _, f := range res.Findings {
		if f.Code != contract.NotInRegistry || len(f.Imports) != 1 || componentSubject(f.Imports[0]) != f.ID {
			t.Errorf("unexpected finding %+v", f)
		}
		findings = append(findings, f.ID)
	}
	if !slices.Equal(findings, wantFindings) {
		t.Errorf("findings = %v, want %v", findings, wantFindings)
	}
	wasi := 0
	for _, n := range res.Notices {
		if n.Code == NoticeWASIImport {
			wasi++
			if !strings.HasPrefix(n.Detail, "wasi:") {
				t.Errorf("unexpected WASI notice %+v", n)
			}
		}
	}
	if wasi != 27 {
		t.Errorf("got %d WASI notices, want 27", wasi)
	}
	var report bytes.Buffer
	WriteText(&report, res)
	if !strings.Contains(report.String(), "via import "+wantFindings[1]+" (function)") {
		t.Errorf("report lacks the import for %s", wantFindings[1])
	}
}

func TestCheckComponentUnreadableAndNewerABI(t *testing.T) {
	header := []byte("\x00asm\x0d\x00\x01\x00")
	withMetadata, err := wasm.WriteMetadata(header, &wasm.Metadata{
		WorkflowName: "abi", WorkflowVersion: 1, ABIVersion: 2, MinCompatibleVersion: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name   string
		bytes  []byte
		reason string
	}{
		{"truncated", header, "the component import sections did not parse"},
		{"newer ABI", withMetadata, "artefact ABI 2, registry ABI 1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Metadata must precede the overrun so ReadMetadata can find ABI 2.
			path := writeTemp(t, t.TempDir(), "truncated.wasm", append(tt.bytes, 10, 3, 1))
			res := Check(Options{ArtifactPath: path, TargetFile: shippedTier})
			mustExit(t, res, 2)
			if res.Derived || !strings.Contains(res.Unmeasured, tt.reason) {
				t.Fatalf("derived = %t, unmeasured = %q, want %q", res.Derived, res.Unmeasured, tt.reason)
			}
		})
	}
}

func TestCheckABINewerThanTheRegistryIsUnmeasured(t *testing.T) {
	dir := t.TempDir()
	b := coreModule(importEntry("env", "cleat_sleep"))
	b, err := wasm.WriteMetadata(b, &wasm.Metadata{
		WorkflowName: "abi", WorkflowVersion: 1, ABIVersion: 2, MinCompatibleVersion: 2,
	})
	if err != nil {
		t.Fatalf("WriteMetadata: %v", err)
	}
	artefact := writeTemp(t, dir, "abi2.wasm", b)

	res := Check(Options{ArtifactPath: artefact, TargetFile: shippedTier})
	mustExit(t, res, 2)
	if !strings.Contains(res.Unmeasured, "artefact ABI 2") || !strings.Contains(res.Unmeasured, "registry ABI 1") {
		t.Errorf("unmeasured = %q, want both versions named", res.Unmeasured)
	}
}

// The ABI comparison is §9.4's FIRST check, so it beats the component
// unmeasured when both apply.
func TestCheckABINewerWinsOverTheComponentUnmeasured(t *testing.T) {
	dir := t.TempDir()
	b := []byte{0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00}
	b, err := wasm.WriteMetadata(b, &wasm.Metadata{
		WorkflowName: "abi", WorkflowVersion: 1, ABIVersion: 2, MinCompatibleVersion: 2,
	})
	if err != nil {
		t.Fatalf("WriteMetadata: %v", err)
	}
	artefact := writeTemp(t, dir, "abi-component.wasm", b)

	res := Check(Options{ArtifactPath: artefact, TargetFile: shippedTier})
	mustExit(t, res, 2)
	if !strings.Contains(res.Unmeasured, "artefact ABI 2") {
		t.Errorf("unmeasured = %q, want the newer-ABI sentence (§9.4: the ABI version first)", res.Unmeasured)
	}
}

func TestCheckInvalidTargetTierSetIsUnmeasured(t *testing.T) {
	dir := t.TempDir()
	target := writeTemp(t, dir, "bad-tier.yaml", tierFile("call.cleat_teleport"))
	res := Check(Options{ArtifactPath: javaFixture, TargetFile: target})
	mustExit(t, res, 2)
	if res.Verdict() != "unmeasured" {
		t.Errorf("verdict = %q, want unmeasured", res.Verdict())
	}
	if !strings.Contains(res.Unmeasured, contract.InvalidTierSet) || !strings.Contains(res.Unmeasured, "call.cleat_teleport") {
		t.Errorf("unmeasured = %q, want invalid-tier-set naming the id", res.Unmeasured)
	}
	if len(res.Findings) != 1 || res.Findings[0].Code != contract.InvalidTierSet {
		t.Errorf("findings = %v, want one invalid-tier-set finding in the text findings block", findingCodes(res))
	}
}

func TestCheckInvalidKnownTierIsUnmeasuredEvenWhenTheVerdictWouldPass(t *testing.T) {
	known := t.TempDir()
	writeTemp(t, known, "bad.yaml", tierFile("call.cleat_teleport"))
	res := Check(Options{ArtifactPath: javaFixture, TargetFile: shippedTier, KnownTiersDir: known})
	mustExit(t, res, 2)
	if !strings.Contains(res.Unmeasured, "bad.yaml") {
		t.Errorf("unmeasured = %q, want the file named", res.Unmeasured)
	}
	if !strings.Contains(res.Unmeasured, "call.cleat_teleport") {
		t.Errorf("unmeasured = %q, want the finding named", res.Unmeasured)
	}
}

// §9.7's clause is conditional: an unreadable set is exit 2 only while a
// required id is absent from the target. With every id present it is a notice.
func TestCheckUnparseableKnownTierWithEveryIDPresentIsANotice(t *testing.T) {
	known := t.TempDir()
	writeTemp(t, known, "broken.yaml", []byte("schema_version: [not a mapping"))
	res := Check(Options{ArtifactPath: javaFixture, TargetFile: shippedTier, KnownTiersDir: known})
	mustExit(t, res, 0)
	if !contains(noticeCodes(res), NoticeKnownTiersAbsent) {
		t.Errorf("notices = %v, want a %q notice", noticeCodes(res), NoticeKnownTiersAbsent)
	}
}

func TestCheckEmptyKnownTierSetWithAnAbsentIDIsUnmeasured(t *testing.T) {
	dir := t.TempDir()
	target := writeTemp(t, dir, "tier.yaml", tierFile("call.cleat_sleep"))
	artefact := writeTemp(t, dir, "one.wasm", coreModule(importEntry("env", "plugin_call")))
	known := t.TempDir() // no tier files

	res := Check(Options{ArtifactPath: artefact, TargetFile: target, KnownTiersDir: known})
	mustExit(t, res, 2)
	if !strings.Contains(res.Unmeasured, "known-tier set is empty") {
		t.Errorf("unmeasured = %q, want the empty-set sentence", res.Unmeasured)
	}
	if contains(findingCodes(res), contract.NoTierImplements) {
		t.Errorf("findings = %v: no-tier-implements must never be reported from a set that was not read", findingCodes(res))
	}
}

func TestCheckRegistryOverrideUnreadableOrUnparseableIsUnmeasured(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "absent-registry.yaml")
	garbage := writeTemp(t, dir, "garbage-registry.yaml", []byte("schema_version: 1\nabi_version: 2\nregistry_version: 1\n"))

	for _, tc := range []struct {
		name string
		path string
		want string
	}{
		{"unreadable", missing, "could not be read"},
		{"unparseable", garbage, "did not parse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := Check(Options{ArtifactPath: javaFixture, TargetFile: shippedTier, RegistryPath: tc.path})
			mustExit(t, res, 2)
			if !strings.Contains(res.Unmeasured, tc.path) || !strings.Contains(res.Unmeasured, tc.want) {
				t.Errorf("unmeasured = %q, want the path and %q", res.Unmeasured, tc.want)
			}
			if res.Preconditions.Registry.Source != tc.path {
				t.Errorf("registry.source = %q, want %q", res.Preconditions.Registry.Source, tc.path)
			}
		})
	}
}

func TestCheckInjectedReadFileErrorIsUnmeasured(t *testing.T) {
	wantErr := errors.New("permission denied")
	res := Check(Options{
		ArtifactPath: "/no/such.wasm",
		TargetFile:   shippedTier,
		ReadFile: func(p string) ([]byte, error) {
			if p == "/no/such.wasm" {
				return nil, wantErr
			}
			return os.ReadFile(p)
		},
	})
	mustExit(t, res, 2)
	if !strings.Contains(res.Unmeasured, "/no/such.wasm") || !strings.Contains(res.Unmeasured, "permission denied") {
		t.Errorf("unmeasured = %q, want the path and the error", res.Unmeasured)
	}
}

// The embedded known-tier set is one file (deploy/capabilities/embed.go's
// //go:embed database.yaml). CONTRACT forbids editing deploy/, so this test is
// the mechanism that keeps the embed honest when a second tier file lands.
func TestTheEmbeddedKnownTierSetIsTheWholeDirectory(t *testing.T) {
	entries, err := os.ReadDir("../../deploy/capabilities")
	if err != nil {
		t.Fatalf("read deploy/capabilities: %v", err)
	}
	var tierFiles []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if ext == ".yaml" || ext == ".yml" {
			tierFiles = append(tierFiles, e.Name())
		}
	}
	sort.Strings(tierFiles)
	if len(tierFiles) != 1 {
		t.Fatalf("deploy/capabilities holds %d tier files (%v); deploy/capabilities/embed.go embeds exactly one. "+
			"Add the new file to the embed and to loadKnownTiers, or explain why it is not a tier.", len(tierFiles), tierFiles)
	}
	b, err := os.ReadFile(filepath.Join("../../deploy/capabilities", tierFiles[0]))
	if err != nil {
		t.Fatalf("read %s: %v", tierFiles[0], err)
	}
	if !bytes.Equal(b, capabilities.Bytes()) {
		t.Errorf("deploy/capabilities/%s and the embedded bytes differ; the embed is stale", tierFiles[0])
	}
}

func contains(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}
