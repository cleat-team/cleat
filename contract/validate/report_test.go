package validate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func decodeJSONReport(t *testing.T, res Result) map[string]any {
	t.Helper()
	var buf bytes.Buffer
	if err := WriteJSON(&buf, res); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("the JSON report does not decode: %v\n%s", err, buf.String())
	}
	return out
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func sameSet(got []string, want ...string) bool {
	if len(got) != len(want) {
		return false
	}
	seen := map[string]bool{}
	for _, g := range got {
		seen[g] = true
	}
	for _, w := range want {
		if !seen[w] {
			return false
		}
	}
	return true
}

func TestTheJSONReportHasExactlyTheDeclaredSchema(t *testing.T) {
	res := Check(Options{ArtifactPath: javaFixture, TargetFile: shippedTier})
	mustExit(t, res, 0)
	obj := decodeJSONReport(t, res)

	if got := keysOf(obj); !sameSet(got, "schema_version", "verdict", "exit", "preconditions", "required", "findings", "notices") {
		t.Errorf("top-level keys = %v, want §9.8's seven (unmeasured absent on a pass)", got)
	}
	if obj["schema_version"] != float64(1) {
		t.Errorf("schema_version = %v, want 1", obj["schema_version"])
	}
	if obj["verdict"] != "pass" || obj["exit"] != float64(0) {
		t.Errorf("verdict/exit = %v/%v, want pass/0", obj["verdict"], obj["exit"])
	}

	pre, ok := obj["preconditions"].(map[string]any)
	if !ok {
		t.Fatalf("preconditions is %T, want an object", obj["preconditions"])
	}
	if got := keysOf(pre); !sameSet(got, "artefact", "registry", "target", "known_tiers") {
		t.Errorf("preconditions keys = %v", got)
	}
	wantNested := map[string][]string{
		"artefact":    {"form", "abi_version", "sha256"},
		"registry":    {"registry_version", "abi_version", "source"},
		"target":      {"source", "ref", "registry_version"},
		"known_tiers": {"source"},
	}
	for name, want := range wantNested {
		sub, ok := pre[name].(map[string]any)
		if !ok {
			t.Fatalf("preconditions.%s is %T, want an object", name, pre[name])
		}
		if got := keysOf(sub); !sameSet(got, want...) {
			t.Errorf("preconditions.%s keys = %v, want %v", name, got, want)
		}
	}

	artefact := pre["artefact"].(map[string]any)
	if artefact["form"] != "core" {
		t.Errorf("preconditions.artefact.form = %v, want core", artefact["form"])
	}
	if artefact["abi_version"] != nil {
		t.Errorf("preconditions.artefact.abi_version = %v, want null on a fixture with no metadata section", artefact["abi_version"])
	}

	req, ok := obj["required"].([]any)
	if !ok {
		t.Fatalf("required is %T, want an array", obj["required"])
	}
	var ids []string
	for _, r := range req {
		ids = append(ids, r.(string))
	}
	if strings.Join(ids, ",") != "call.plugin_call,call.plugin_call_streaming" {
		t.Errorf("required = %v, want the flat id list", ids)
	}

	if obj["findings"] == nil {
		t.Error("findings is null; it must be [] on a pass")
	}
	if obj["notices"] == nil {
		t.Error("notices is null; it must be [] on a pass")
	}
	if _, present := obj["unmeasured"]; present {
		t.Error("unmeasured is present on a pass; §9.8 says only an unmeasured verdict carries it")
	}

	for _, n := range obj["notices"].([]any) {
		if got := keysOf(n.(map[string]any)); !sameSet(got, "code", "detail") {
			t.Errorf("notice keys = %v, want code and detail", got)
		}
	}
}

func TestTheJSONReportElementKeysAreExact(t *testing.T) {
	dir := t.TempDir()
	artefact := writeTemp(t, dir, "bad.wasm", coreModule(importEntry("env", "cleat_not_a_call")))
	res := Check(Options{ArtifactPath: artefact, TargetFile: shippedTier})
	mustExit(t, res, 1)
	obj := decodeJSONReport(t, res)

	findings, ok := obj["findings"].([]any)
	if !ok || len(findings) != 1 {
		t.Fatalf("findings = %v, want one array element", obj["findings"])
	}
	f := findings[0].(map[string]any)
	if got := keysOf(f); !sameSet(got, "code", "id", "kind", "spec", "detail") {
		t.Errorf("finding keys = %v, want all five", got)
	}
	if f["code"] != "not-in-registry" {
		t.Errorf("code = %v, want not-in-registry", f["code"])
	}
	if f["spec"] != "" {
		t.Errorf("spec = %v, want the empty string (a not-in-registry finding has no registry row)", f["spec"])
	}
}

func TestTheJSONReportOnAnUnmeasuredVerdict(t *testing.T) {
	dir := t.TempDir()
	b := []byte("not wasm")
	artefact := writeTemp(t, dir, "garbage.wasm", b)
	res := Check(Options{ArtifactPath: artefact, TargetFile: shippedTier})
	mustExit(t, res, 2)
	obj := decodeJSONReport(t, res)

	if obj["verdict"] != "unmeasured" || obj["exit"] != float64(2) {
		t.Errorf("verdict/exit = %v/%v, want unmeasured/2", obj["verdict"], obj["exit"])
	}
	if got := keysOf(obj); !sameSet(got, "schema_version", "verdict", "exit", "preconditions", "required", "findings", "notices", "unmeasured") {
		t.Errorf("top-level keys = %v, want the eight on an unmeasured verdict", got)
	}
	u, ok := obj["unmeasured"].(map[string]any)
	if !ok {
		t.Fatalf("unmeasured is %T, want an object", obj["unmeasured"])
	}
	if got := keysOf(u); !sameSet(got, "reason") {
		t.Errorf("unmeasured keys = %v, want reason", got)
	}
	if s, _ := u["reason"].(string); !strings.Contains(s, "not a wasm binary") {
		t.Errorf("unmeasured.reason = %v", u["reason"])
	}

	pre := obj["preconditions"].(map[string]any)
	artefactObj := pre["artefact"].(map[string]any)
	if artefactObj["form"] != "" {
		t.Errorf("artefact.form = %v, want the empty string", artefactObj["form"])
	}
	sum := sha256.Sum256(b)
	if artefactObj["sha256"] != hex.EncodeToString(sum[:]) {
		t.Errorf("artefact.sha256 = %v, want the digest of the bytes read", artefactObj["sha256"])
	}
	req, ok := obj["required"].([]any)
	if !ok || req == nil {
		t.Errorf("required = %v, want [] (always an array, never null)", obj["required"])
	}
	if len(req) != 0 {
		t.Errorf("required = %v, want empty: nothing was derived", req)
	}
}

func TestTheTextReportCarriesOneLinePerRequiredIDAndImportsUnderAFinding(t *testing.T) {
	dir := t.TempDir()
	target := writeTemp(t, dir, "tier.yaml", tierFile("call.cleat_sleep"))
	res := Check(Options{ArtifactPath: javaFixture, TargetFile: target})
	mustExit(t, res, 1)

	var out bytes.Buffer
	WriteText(&out, res)
	text := out.String()
	for _, want := range []string{
		"  required  call.plugin_call  kind=call  spec=ABI.md#249-plugin_call  role=workflow-facing",
		"  required  call.plugin_call_streaming  kind=call  spec=ABI.md#250-plugin_call_streaming  role=workflow-facing",
		"  FINDING tier-lacks-capability call.plugin_call  ABI.md#249-plugin_call  not in the target's capabilities",
		"    via import env.plugin_call (function)",
		"verdict: findings  (exit 1)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text report is missing %q:\n%s", want, text)
		}
	}
}

// A stage that was never reached must say "not read", never a zero. The
// registry line used to print an empty parenthetical when its source was the
// zero value; the target/known-tier lines already said "(not read)".
func TestWriteTextMarksEveryStageThatWasNeverRead(t *testing.T) {
	var out bytes.Buffer
	WriteText(&out, Result{})
	text := out.String()
	for _, want := range []string{
		"imports=not read",
		"  registry        registry_version=0  abi_version=0  (not read)",
		"  target          (not read)",
		"  known tiers     (not read)",
		"required (not derived):",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text report is missing %q:\n%s", want, text)
		}
	}
}

func TestPreconditionsArePrintedBesideEveryVerdict(t *testing.T) {
	dir := t.TempDir()
	target := writeTemp(t, dir, "tier.yaml", tierFile("call.cleat_sleep"))
	garbage := writeTemp(t, dir, "garbage.wasm", []byte("not wasm"))

	for _, tc := range []struct {
		name string
		opts Options
	}{
		{"pass", Options{ArtifactPath: javaFixture, TargetFile: shippedTier}},
		{"finding", Options{ArtifactPath: javaFixture, TargetFile: target}},
		{"garbage", Options{ArtifactPath: garbage, TargetFile: shippedTier}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := Check(tc.opts)
			var out bytes.Buffer
			WriteText(&out, res)
			text := out.String()
			for _, line := range []string{"  artefact        ", "  registry        ", "  target          ", "  known tiers     "} {
				if !strings.Contains(text, line) {
					t.Errorf("missing precondition line %q:\n%s", line, text)
				}
			}
			if !strings.Contains(text, "verdict: ") {
				t.Errorf("missing verdict line:\n%s", text)
			}
		})
	}
}
