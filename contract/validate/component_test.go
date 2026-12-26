package validate

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/contract"
)

func TestCheckComponentJudgesAgainstBothTargetForms(t *testing.T) {
	const module, function = "cleat:host-calls/durable-sleep", "durable-sleep"
	// Type section: one instance type with one local function type and
	// one function export. Import section: one instance of that type.
	types := []byte{1, 0x42, 2, 1, 0x40, 0, 1, 0, 4, 0, byte(len(function))}
	types = append(types, function...)
	types = append(types, 1, 0)
	imports := append([]byte{1, 0, byte(len(module))}, module...)
	imports = append(imports, 5, 0)
	b := append([]byte("\x00asm\x0d\x00\x01\x00"), 7, byte(len(types)))
	b = append(b, types...)
	b = append(b, 10, byte(len(imports)))
	b = append(b, imports...)

	dir := t.TempDir()
	path := writeTemp(t, dir, "sleep.wasm", b)
	target := writeTemp(t, dir, "target.yaml", tierFile("call.plugin_call"))
	srv := newServedServer(t, http.StatusOK, servedAdvertisement(), nil)
	for _, opts := range []Options{
		{ArtifactPath: path, TargetFile: target},
		{ArtifactPath: path, WorkerURL: srv.URL, Getenv: func(string) string { return "" }},
	} {
		res := Check(opts)
		mustExit(t, res, 1)
		if len(res.Required) != 1 || res.Required[0].ID != "call.cleat_sleep" ||
			len(res.Findings) != 1 || res.Findings[0].Code != contract.TierLacksCapability ||
			res.Findings[0].ID != "call.cleat_sleep" {
			t.Fatalf("required = %+v, findings = %+v", res.Required, res.Findings)
		}
	}
}

func TestResolveCoreKeepsItsModuleRules(t *testing.T) {
	reg, err := contract.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range []Import{
		{Module: "cleat:host-calls/durable-call", Name: "durable-call"},
		{Module: "wasi:io/streams"},
	} {
		required, findings, notices := Resolve(reg, []Import{imp})
		if len(required) != 0 || len(notices) != 0 || len(findings) != 1 ||
			findings[0].Code != contract.NotInRegistry || findings[0].ID != imp.Module+"."+imp.Name {
			t.Errorf("Resolve(%+v) = %+v, %+v, %+v", imp, required, findings, notices)
		}
	}
}

func TestWriteTextFormatsImportsByArtefactForm(t *testing.T) {
	for _, tt := range []struct {
		form, name, subject, counts string
	}{
		{FormCore, "durable-call", "cleat:host-calls/durable-call.durable-call", "1 env, 2 support, 3 wasi"},
		{FormComponent, "durable-call", "cleat:host-calls/durable-call#durable-call", "1 cleat functions, 2 other interfaces, 3 wasi"},
		{FormComponent, "", "cleat:host-calls/durable-call", "1 cleat functions, 2 other interfaces, 3 wasi"},
	} {
		res := Result{Derived: true, Findings: []Finding{{
			Code: contract.NotInRegistry, Imports: []Import{{Module: "cleat:host-calls/durable-call", Name: tt.name}},
		}}}
		res.Preconditions.Artifact = ArtifactPrecondition{
			Form: tt.form, ImportsEnv: 1, ImportsSupport: 2, ImportsWASI: 3,
		}
		var report bytes.Buffer
		WriteText(&report, res)
		via := "via import " + tt.subject
		if tt.name != "" {
			via += " (function)"
		}
		for _, want := range []string{"imports=" + tt.counts + "\n", via + "\n"} {
			if !strings.Contains(report.String(), want) {
				t.Errorf("report lacks %q:\n%s", want, report.String())
			}
		}
	}
}
