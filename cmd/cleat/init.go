package main

import (
	"embed"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"text/template"

	"golang.org/x/mod/module"
)

//go:embed templates/agent/*
var agentTemplates embed.FS

//go:embed templates/agent-python/*
var agentPythonTemplates embed.FS

//go:embed templates/agent-workflow/*
var agentWorkflowTemplates embed.FS

//go:embed templates/workflow/*
var workflowTemplates embed.FS

// The fullstack template has a web/ subdirectory, so this pattern is the
// directory rather than templates/fullstack/* -- `*` does not descend, and a
// scaffold missing its front-end would still build and still be wrong.
//
//go:embed templates/fullstack
var fullstackTemplates embed.FS

func runInit(args []string) {
	flags := flag.NewFlagSet("init", flag.ExitOnError)
	templateName := flags.String("template", "basic", "project template (basic, agent, agent-python, agent-workflow, workflow, fullstack)")
	_ = flags.Parse(args)

	if flags.NArg() < 1 {
		fmt.Fprintf(os.Stderr, "Usage: cleat init [--template agent|basic|agent-python|agent-workflow|workflow|fullstack] <project-name>\n")
		os.Exit(1)
	}
	projectName := flags.Arg(0)

	// failed is what a scaffold's `go mod tidy` reported, if it failed. init
	// still exits 0, so an offline user gets a project, but what it says
	// last is that the project will not build yet (cleat#3533).
	var failed *tidyFailure
	switch *templateName {
	case "agent":
		failed = scaffoldAgent(projectName)
	case "basic":
		failed = scaffoldBasic(projectName)
	case "agent-python":
		scaffoldAgentPython(projectName)
	case "agent-workflow":
		failed = scaffoldAgentWorkflow(projectName)
	case "workflow":
		failed = scaffoldWorkflow(projectName)
	case "fullstack":
		failed = scaffoldFullstack(projectName)
	default:
		fmt.Fprintf(os.Stderr, "Error: unknown template %q. Valid: basic, agent, agent-python, agent-workflow, workflow, fullstack\n", *templateName)
		os.Exit(1)
	}
	// Before failed.report: a tidy failure stays the LAST thing init prints (cleat#3533), and this hint is not about it.
	if hint := setupWasmtimeHint(projectName, goVersionOf(projectName)); hint != "" {
		fmt.Print(hint)
	}
	failed.report(os.Stderr)
}

// goVersionOf is the toolchain's version as `go env GOVERSION` reports it FROM THE PROJECT'S DIRECTORY, "" if go cannot be asked. In the project
// because that is where `go test` will run: with GOTOOLCHAIN=auto its go.mod's go and toolchain lines can select a newer toolchain than the one running
// init (found in review of #4633).
func goVersionOf(dir string) string {
	cmd := exec.Command("go", "env", "GOVERSION")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// goRefusesTheBundledWasmtimeLibrary reports whether goVersion is 1.27.4 or newer, the releases whose cgo rejects the libwasmtime.a the
// wasmtime-go module ships (wasmtime-go#299). An unparseable version is false: the hint is for a case known to fail, not a guess.
func goRefusesTheBundledWasmtimeLibrary(goVersion string) bool {
	v := strings.TrimPrefix(goVersion, "go")
	if i := strings.IndexAny(v, " -+"); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	if len(parts) < 2 {
		return false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	patch := 0
	if len(parts) > 2 {
		var err3 error
		if patch, err3 = strconv.Atoi(parts[2]); err3 != nil {
			return false
		}
	}
	if err1 != nil || err2 != nil {
		return false
	}
	return major > 1 || (major == 1 && (minor > 27 || (minor == 27 && patch >= 4)))
}

// setupWasmtimeHint is the one line `cleat init` adds when the scaffold's tests link wasmtime (its go.mod, after tidy, names the wasmtime-go module)
// and the Go that made it is 1.27.4 or newer: `go test` fails there until `cleat setup-wasmtime` has run (cleat#4609). It never runs the command, which
// writes to the user's cache and go.work. "" when no hint applies.
func setupWasmtimeHint(dir, goVersion string) string {
	if !goRefusesTheBundledWasmtimeLibrary(goVersion) {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil || !strings.Contains(string(b), "github.com/bytecodealliance/wasmtime-go") {
		return ""
	}
	return fmt.Sprintf("  %s: `go test` links wasmtime, which Go 1.27.4 or newer rejects until you run `cleat setup-wasmtime` once in %s/\n"+
		"  (the command is in release builds of cleat, not in one built from source; see the quick start)\n", goVersion, dir)
}

func scaffoldBasic(projectName string) *tidyFailure {
	dir := projectName
	// Before anything is written: a name that cannot be this project's module
	// path is refused, not scaffolded into a project `go mod tidy` cannot fix
	// (cleat#3557).
	modulePath, err := basicModulePath(projectName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	mainGo := filepath.Join(dir, "main.go")
	if err := os.WriteFile(mainGo, []byte(`package main

import "github.com/cleat-team/cleat/cleat"

func Hello(h cleat.HostCalls, input string) (string, error) {
	h.DurableLog("hello: greeting")
	return `+"`"+`{"greeting":"hello, world"}`+"`"+`, nil
}
`), 0644); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	// cleat#1888: main.go imports github.com/cleat-team/cleat/cleat, and
	// nothing here named a go.mod for that import to resolve against -- a
	// user's first command met a raw Go toolchain error with no cleat
	// context ("go.mod file not found").
	goModPath := filepath.Join(dir, "go.mod")
	if err := os.WriteFile(goModPath, []byte(scaffoldBasicGoMod(modulePath)), 0644); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	writeYAML(dir, projectName, "hello")
	failed := tidyScaffold(dir)
	fmt.Printf("Created basic project in %s/\n", dir)
	return failed
}

func scaffoldAgent(projectName string) *tidyFailure {
	dir := projectName
	if err := os.MkdirAll(dir, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	copyTemplate := func(name, dest string) {
		data, err := agentTemplates.ReadFile("templates/agent/" + name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error reading template %s: %v\n", name, err)
			os.Exit(1)
		}
		if strings.HasSuffix(dest, ".go") {
			data = stripScaffoldBuildTag(data)
		}
		if err := os.WriteFile(filepath.Join(dir, dest), data, 0644); err != nil {
			fmt.Fprintf(os.Stderr, "Error writing %s: %v\n", dest, err)
			os.Exit(1)
		}
	}

	copyTemplate("workflow.go", "workflow.go")
	// No tools.go since cleat#1983: the agent's tools are declarative entries
	// in the RUN's input, not Go functions compiled into the deployed
	// workflow, so one deployment of the agent serves every caller's tool set.
	copyTemplate("go.mod.txt", "go.mod")
	copyTemplate("docker-compose.yml", "docker-compose.yml")

	// README uses template substitution for project name.
	data, err := agentTemplates.ReadFile("templates/agent/README.md")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	tmpl, err := template.New("readme").Parse(string(data))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	f, err := os.Create(filepath.Join(dir, "README.md"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	defer f.Close()
	if err := tmpl.Execute(f, map[string]string{"ProjectName": projectName}); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	writeYAML(dir, projectName, "research_agent")
	failed := tidyScaffold(dir)
	fmt.Printf("Created AI agent project in %s/\n", dir)
	return failed
}

func scaffoldAgentPython(projectName string) {
	dir := projectName
	if err := os.MkdirAll(dir, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	copyTemplate := func(name, dest string) {
		data, err := agentPythonTemplates.ReadFile("templates/agent-python/" + name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error reading template %s: %v\n", name, err)
			os.Exit(1)
		}
		if strings.HasSuffix(dest, ".go") {
			data = stripScaffoldBuildTag(data)
		}
		if err := os.WriteFile(filepath.Join(dir, dest), data, 0644); err != nil {
			fmt.Fprintf(os.Stderr, "Error writing %s: %v\n", dest, err)
			os.Exit(1)
		}
	}

	copyTemplate("agent.py", "agent.py")
	copyTemplate("cleat.toml", "cleat.toml")
	copyTemplate(".gitignore", ".gitignore")
	copyTemplate("README.md", "README.md")
	copyTemplate("requirements.txt", "requirements.txt")

	fmt.Printf("Created Python agent project in %s/\n", dir)
}

// scaffoldAgentWorkflow scaffolds the agent LOOP itself -- a deployable
// definition, not a caller of one. cleat#2973: gated until a release carried
// `cleat/agentworkflow` (cleat/v0.4.0 does), because a scaffolded project
// resolves the SDK from the module proxy exactly as an external user's would,
// and could not import a package no published version carried yet. That is
// also why this is a DISTINCT template from "agent": "agent" is the existing
// client scaffold (it starts this as a child via h.ChildWorkflow/h.AwaitChild
// and has never needed agentworkflow itself), and the two coexist rather than
// one replacing the other.
//
// examples/agent/ carries the same definition and is NOT removed: see that
// file's own doc comment for why (tests/crash/agent_resume_test.go builds it
// against the LOCAL module, which a template -- resolved from the proxy --
// cannot stand in for).
func scaffoldAgentWorkflow(projectName string) *tidyFailure {
	dir := projectName
	if err := os.MkdirAll(dir, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	copyTemplate := func(name, dest string) {
		data, err := agentWorkflowTemplates.ReadFile("templates/agent-workflow/" + name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error reading template %s: %v\n", name, err)
			os.Exit(1)
		}
		if strings.HasSuffix(dest, ".go") {
			data = stripScaffoldBuildTag(data)
		}
		if err := os.WriteFile(filepath.Join(dir, dest), data, 0644); err != nil {
			fmt.Fprintf(os.Stderr, "Error writing %s: %v\n", dest, err)
			os.Exit(1)
		}
	}

	copyTemplate("workflow.go", "workflow.go")
	copyTemplate("go.mod.txt", "go.mod")
	copyTemplate("docker-compose.yml", "docker-compose.yml")
	writeScaffoldTemplate(agentWorkflowTemplates, "templates/agent-workflow/README.md", dir, "README.md", projectName)
	writeScaffoldTemplate(agentWorkflowTemplates, "templates/agent-workflow/Makefile", dir, "Makefile", projectName)

	// Entry point "agent", not one named after the project: cleat build names an
	// entry point after the exported function (Agent in workflow.go, so "agent"),
	// and cleat.yaml's entry_points must name what the module actually exports.
	writeYAML(dir, projectName, "agent")
	failed := tidyScaffold(dir)
	fmt.Printf("Created agent workflow project in %s/\n", dir)
	return failed
}

func scaffoldWorkflow(projectName string) *tidyFailure {
	dir := projectName
	if err := os.MkdirAll(dir, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	copyTemplate := func(name, dest string) {
		data, err := workflowTemplates.ReadFile("templates/workflow/" + name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error reading template %s: %v\n", name, err)
			os.Exit(1)
		}
		if strings.HasSuffix(dest, ".go") {
			data = stripScaffoldBuildTag(data)
		}
		if err := os.WriteFile(filepath.Join(dir, dest), data, 0644); err != nil {
			fmt.Fprintf(os.Stderr, "Error writing %s: %v\n", dest, err)
			os.Exit(1)
		}
	}

	copyTemplate("main.go", "main.go")
	copyTemplate("main_test.go", "main_test.go")
	copyTemplate("go.mod.txt", "go.mod")
	copyTemplate("README.md", "README.md")
	copyTemplate("docker-compose.yml", "docker-compose.yml")
	writeScaffoldTemplate(workflowTemplates, "templates/workflow/cleat.yaml", dir, "cleat.yaml", projectName)
	writeScaffoldTemplate(workflowTemplates, "templates/workflow/Makefile", dir, "Makefile", projectName)

	failed := tidyScaffold(dir)
	fmt.Printf("Created workflow project in %s/\n", dir)
	return failed
}

// scaffoldFullstack writes a project wiring a durable command path, the
// plugins in front of it, and a front-end.
//
// It walks the embedded tree rather than listing filenames, because this
// template has a subdirectory: a hand-maintained list silently stops copying
// whatever someone adds later, and the failure is a scaffold that is merely
// incomplete rather than broken -- which nobody notices.
func scaffoldFullstack(projectName string) *tidyFailure {
	dir := projectName
	const root = "templates/fullstack"

	entries, err := fs.Sub(fullstackTemplates, root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	err = fs.WalkDir(entries, ".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dir, path), 0755)
		}
		data, rerr := fs.ReadFile(entries, path)
		if rerr != nil {
			return rerr
		}
		dest := path
		// go.mod.txt is stored under that name so it is not treated as this
		// repository's own go.mod, exactly as the workflow template does.
		if dest == "go.mod.txt" {
			dest = "go.mod"
		}
		// cleat.yaml's `name:` is now what `cleat build` (cleat#2692) names
		// the compiled artifact after, and Makefile/README.md both reference
		// it, so none of the three can be a byte-for-byte copy of a fixed
		// "my-fullstack-app" any more -- see writeScaffoldTemplate below.
		if dest == "cleat.yaml" || dest == "Makefile" || dest == "README.md" {
			return nil
		}
		if strings.HasSuffix(dest, ".go") {
			data = stripScaffoldBuildTag(data)
		}
		return os.WriteFile(filepath.Join(dir, dest), data, 0644)
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	writeScaffoldTemplate(fullstackTemplates, "templates/fullstack/cleat.yaml", dir, "cleat.yaml", projectName)
	writeScaffoldTemplate(fullstackTemplates, "templates/fullstack/Makefile", dir, "Makefile", projectName)
	writeScaffoldTemplate(fullstackTemplates, "templates/fullstack/README.md", dir, "README.md", projectName)

	failed := tidyScaffold(dir)
	fmt.Printf("Created full-stack project in %s/\n", dir)
	fmt.Printf("  next: cd %s && make up && make logs | grep rate-limiter\n", dir)
	fmt.Printf("  the rate limiter must report mode=db; see README.md\n")
	return failed
}

// writeScaffoldTemplate renders one template file with the project's actual
// name substituted for {{.ProjectName}}, the same substitution scaffoldAgent
// already did for its README.md alone. It replaced a byte-for-byte
// copyTemplate call for cleat.yaml, Makefile and (fullstack only) README.md
// in both the workflow and fullstack scaffolds: `cleat build` did not read
// cleat.yaml at all until cleat#2692, so a fixed "my-workflow" /
// "my-fullstack-app" in the template was inert documentation everywhere it
// appeared. cleat.yaml's `name:` is now what `cleat build` names the
// artifact after (wasmOutputName, cmd/cleat/main.go), and the Makefile's
// `deploy`/`run` targets and the fullstack README's own commands reference
// that name and that artifact -- so a copy that ignored the actual project
// name would silently build, deploy and document every scaffold under the
// same fixed name regardless of what the user called it.
func writeScaffoldTemplate(fsys fs.FS, srcPath, dir, destName, projectName string) {
	data, err := fs.ReadFile(fsys, srcPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading template %s: %v\n", srcPath, err)
		os.Exit(1)
	}
	tmpl, err := template.New(destName).Parse(string(data))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	f, err := os.Create(filepath.Join(dir, destName))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	defer f.Close()
	if err := tmpl.Execute(f, map[string]string{"ProjectName": projectName}); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

// writeYAML backs the basic and agent scaffolds' cleat.yaml.
//
// `name:`, not `project:` -- until cleat#2692 this file was pure
// documentation and the field name did not matter to anything but a human
// reader. It matters now: `name:` is what wasmOutputName (cmd/cleat/main.go)
// reads to name the compiled artifact, and every OTHER cleat.yaml in this
// tree already uses that key (examples/*/cleat.yaml, the workflow and
// fullstack scaffold templates). Before this fix, `project:` meant neither
// scaffold's cleat.yaml carried a name wasmOutputName could see, so every
// basic or agent project fell back to the #2407 source-file rule -- and
// every agent scaffold's entry point lives in workflow.go, so every agent
// project, whatever the user called it, built to the same workflow.wasm
// (coordinator's review, cleat#2692).
//
// `entry_points: [<entryPoint>]`, a list of strings -- not the list of
// {name, function} maps this used to write, always naming "agent"/
// "AgentLoop" regardless of which scaffold called it. cleat#2698: that map
// shape was the second of two incompatible entry_points: schemas in the
// tree, and it was as inert as `project:` had been -- nothing ever
// unmarshalled it, so scaffoldBasic writing "AgentLoop" over its actual
// entry point ("Hello") went unnoticed the same way. cmd/cleat build now
// checks entry_points: against the real WASM export name
// (checkEntryPointsAgainstManifest, cmd/cleat/main.go), so a caller passes
// the snake_case name that function actually produces
// (wasm.ToSnakeCase("Hello") is "hello", wasm.ToSnakeCase("AgentLoop") is
// "agent_loop") rather than this function guessing at it.
func writeYAML(dir, projectName, entryPoint string) {
	yamlContent := fmt.Sprintf("name: %q\nlanguage: go\nentry_points:\n  - %s\n", projectName, entryPoint)
	_ = os.WriteFile(filepath.Join(dir, "cleat.yaml"), []byte(yamlContent), 0644)
}

// stripScaffoldBuildTag removes a leading `//go:build ignore` constraint (and
// the blank line after it) from an embedded Go template before it is written
// into a user's new project.
//
// Template .go files carry that constraint so they do NOT compile as packages
// of this repository. That is not tidiness: cmd/cleat/templates/workflow was
// a real package, it imported github.com/cleat-team/cleat/cleat, and that
// single import made the root module depend on the cleat/ module while cleat/
// already depended on the root -- a module cycle whose only fix was a
// `replace` directive in go.mod, which in turn makes
// `go install <pkg>@<version>` refuse the module outright:
//
//	"The go.mod file for the module providing named packages contains one or
//	 more replace directives."
//
// So README.md's `go install github.com/cleat-team/cleat/cmd/cleat@latest`
// could not work while these files compiled. Excluding them breaks the cycle.
//
// The constraint must not reach the user, though: before this function
// existed, `cleat init --template agent` copied templates/agent/workflow.go
// verbatim, `//go:build ignore` and all, so the generated project contained
// zero buildable Go files -- `go build ./...` in a fresh scaffold reported
// "matched no packages". Verified before the fix, and covered by
// TestScaffoldedGoFilesHaveNoBuildConstraint.
func stripScaffoldBuildTag(data []byte) []byte {
	s := string(data)
	for _, tag := range []string{"//go:build ignore\n", "// +build ignore\n"} {
		if strings.HasPrefix(s, tag) {
			s = strings.TrimPrefix(s, tag)
			s = strings.TrimPrefix(s, "\n")
		}
	}
	return []byte(s)
}

// tidyScaffold resolves the scaffold's dependencies and writes its go.sum.
//
// WHY THE SCAFFOLD DOES NOT PIN A VERSION ITSELF. The generated code imports
// github.com/cleat-team/cleat/cleat, which is its own Go module (cleat/go.mod).
// cleat#1888 shipped a version stamped into a require for the PARENT module,
// which the scaffold does not import, so `go mod tidy` rewrote it anyway and a
// scaffold that skipped tidy failed with "missing go.sum entry".
//
// So the go.mod written above carries `module` and `go` and nothing else, and
// this resolves the rest. That is correct whether or not the SDK is ever
// tagged: with a tag, tidy selects it; without one, tidy selects a
// pseudo-version off the default branch. Either way the scaffold builds, which
// stamping a version of a module it does not import never achieved.
//
// This paragraph used to say the SDK submodule "HAS NEVER BEEN TAGGED --
// `go list -m -versions` on it returns nothing", which is what made the
// no-tag branch the live one. That stopped being true on 2026-09-27, when
// cleat/v0.3.1 and cleat/v0.3.2 were cut alongside the release, so tidy now
// takes the tag branch instead. Measured 2026-10-04:
//
//	go list -m -versions github.com/cleat-team/cleat/cleat   ->  v0.3.1 v0.3.2
//	`cleat init` writes  require github.com/cleat-team/cleat/cleat v0.3.2
//
// The decision above is unaffected -- it was written to hold either way, and
// the fact that has changed is the one that selects which way.
//
// NOT FATAL ON FAILURE. tidy needs the network, and a user behind a proxy or
// offline should get a project plus one instruction, not no project. The
// message names the command rather than the failure, because "run go mod tidy"
// is the whole remedy.
//
// IT STAYS NON-FATAL, AND SAYS SO LAST (cleat#3533, owner decision D45). The
// warning printed here is in the middle of init's output: the scaffold prints
// "Created ... project" after it, and fullstack prints two more lines, so a
// user who scrolled past it was told the project was created and nothing more.
// It returns the failure instead, and runInit reports it as the final line.
func tidyScaffold(dir string) *tidyFailure {
	cmd := exec.Command("go", "mod", "tidy")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "\nWarning: could not resolve dependencies (%v).\n"+
			"Run 'go mod tidy' in %s before building.\n%s\n", err, dir, out)
		return &tidyFailure{dir: dir, transient: transientTidyCause(string(out))}
	}
	return nil
}

// tidyFailure records that a scaffold's `go mod tidy` failed. transient is set when the output names a
// network or stream error that a re-run usually clears (transientTidyCause); it changes the closing line's
// wording and nothing else. tidyScaffold does not retry (cleat#3659, owner decision D61).
type tidyFailure struct {
	dir       string
	transient bool
}

// transientFetchMarkers say a line of `go mod tidy` output is about fetching something over the network;
// transientTidyPhrases say how that fetch failed in a way a re-run usually clears. A line must carry one of
// each. Anchoring on the same line is deliberate: a bare "unexpected EOF" matched a compile error in the
// Docker scenarios' log matcher (cleat#3644), and a phrase from one line combined with a URL from another is
// that mistake again.
//
// EVERY PHRASE CONTAINS A SPACE, and that is a rule and not a style. The marker is a URL, and a URL is
// arbitrary text with no spaces in it: a phrase without one ("goaway", "internal_error", "client.timeout")
// matched a module named for it, on a 404 that no re-run clears (cleat-review on cleat#3673). A phrase with a
// space cannot match inside a URL, so the module path cannot supply the phrase.
// TestEveryTransientPhraseHasASpace holds the rule for the next phrase added.
//
// The direction of a miss matters, and it is the safe one: a cause this does not recognise prints the
// closing line it always printed. It is not exhaustive and is not meant to be. The shape that is measured is
// the HTTP/2 stream reset from the checksum database (cleat#3659, run 40907847227); the rest are the
// ordinary ways a fetch fails once and succeeds on the next try. A refused connection and a disabled proxy
// are NOT in the list: they are a proxy that is down and a setting, and re-running does not clear either.
var (
	transientFetchMarkers = []string{"http://", "https://", "dial tcp"}
	transientTidyPhrases  = []string{
		"stream error:", "sent goaway", "connection reset by peer", "unexpected eof",
		"i/o timeout", "tls handshake timeout", "timeout awaiting response headers", "context deadline exceeded",
		"client.timeout exceeded", "429 too many requests", "500 internal server error", "502 bad gateway",
		"503 service unavailable", "504 gateway timeout",
	}
)

// transientTidyCause reports whether `go mod tidy`'s output names a network or stream error that a re-run
// usually clears.
func transientTidyCause(out string) bool {
	for _, line := range strings.Split(strings.ToLower(out), "\n") {
		if containsAny(line, transientFetchMarkers) && containsAny(line, transientTidyPhrases) {
			return true
		}
	}
	return false
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// report prints the one line init ends with when the scaffold's dependencies
// were not resolved: what is wrong, and the command that fixes it. A nil
// failure prints nothing, so a successful init's output is unchanged.
func (f *tidyFailure) report(w io.Writer) {
	if f == nil {
		return
	}
	cause := "the cause is above"
	if f.transient {
		// cleat#3659, D61. The remedy is the same command; what changes is that the reader is told a re-run
		// is likely to be enough, so a transient fetch error does not read as a broken project.
		cause = "the cause is above, and looks like a transient network error, so re-running the command usually fixes it"
	}
	fmt.Fprintf(w, "WARNING: %s was created but will not build yet: its dependencies were not resolved (%s). Fix it with: cd %s && go mod tidy\n",
		f.dir, cause, shellWord(f.dir))
}

// shellWord quotes s for a POSIX shell only when it needs it, so the common
// project name prints bare.
func shellWord(s string) string {
	if s != "" && strings.Trim(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._/-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// basicModulePath is the module path basic's go.mod declares: the last element
// of the directory the project is created in, as `go mod init` run inside it
// would name it (cleat#3557). `cleat init /abs/path/foo` and `cleat init sub/foo`
// both give module foo, where the whole argument used to be written, so a path
// gave `go mod tidy` a module it refuses. A last element that is not an import
// path (a space, a quote, a `$`, a leading dash) is an error naming the rule.
//
// It is module.CheckImportPath, not module.CheckPath, that `go mod init`
// applies: CheckPath also wants a dot in the first element, as a domain has,
// which would refuse `foo`, and `go mod tidy` accepts it.
func basicModulePath(projectName string) (string, error) {
	abs, err := filepath.Abs(projectName)
	if err != nil {
		return "", err
	}
	base := filepath.Base(abs)
	if err := module.CheckImportPath(base); err != nil {
		return "", fmt.Errorf("the project directory %q cannot be this project's Go module path (%v); "+
			"the basic template names its module after the directory, which takes letters, digits and '-', '.', '_', '~'", base, err)
	}
	if why := reservedModuleName(base); why != "" {
		return "", fmt.Errorf("the project directory %q cannot be this project's Go module path: %s; "+
			"the basic template names its module after the directory, so choose another name", base, why)
	}
	return base, nil
}

// reservedModuleNames are names module.CheckImportPath accepts and the go command
// does not take as a module: `go` is "invalid module path", `std` and `cmd` are
// "not an importable package", and `toolchain` fails the same way when go.mod is
// read (cleat#3560 review, measured with `go mod tidy` online).
var reservedModuleNames = map[string]string{
	"go":        "the go command reserves it",
	"std":       "the go command reserves it for the standard library",
	"cmd":       "the go command reserves it for its own commands",
	"toolchain": "the go command reserves it",
}

var (
	stdPackagesOnce sync.Once
	stdPackages     map[string]bool
)

// standardPackages is the import paths of the Go standard library, as the toolchain
// that will run `go mod tidy` lists them, so a package added in a later Go is
// covered without this file knowing its name. It is empty if `go list std` cannot
// run, which leaves only reservedModuleNames: `go mod tidy` is about to fail and
// say why in that case anyway.
func standardPackages() map[string]bool {
	stdPackagesOnce.Do(func() {
		stdPackages = map[string]bool{}
		cmd := exec.Command("go", "list", "std")
		cmd.Dir = os.TempDir() // not inside a module that could change the answer
		out, err := cmd.Output()
		if err != nil {
			return
		}
		for _, p := range strings.Fields(string(out)) {
			stdPackages[p] = true
		}
	})
	return stdPackages
}

// reservedModuleName says why name cannot be a project's module, or "" if it can.
// A module named like a standard library package (`fmt`, `os`, `unsafe`) is one
// `go mod tidy` cannot resolve imports against, though `go mod init` writes it;
// a name that is only a prefix of such paths (`text`, `archive`) is fine.
func reservedModuleName(name string) string {
	if why, ok := reservedModuleNames[name]; ok {
		return why
	}
	if standardPackages()[name] {
		return "it is the name of a Go standard library package"
	}
	return ""
}

// scaffoldBasicGoMod is basic's go.mod, as a literal rather than an embedded
// template: scaffoldBasic has no templates/basic/ directory (its one source
// file is written inline, a few lines above), and adding a whole embed.FS for
// one file would be a heavier change than the defect warrants.
func scaffoldBasicGoMod(modulePath string) string {
	return fmt.Sprintf("module %s\n\ngo 1.24\n", modulePath)
}
