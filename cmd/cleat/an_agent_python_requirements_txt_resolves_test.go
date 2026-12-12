package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestAnAgentPythonRequirementsTxtResolves is the regression test for
// cleat#1971. requirements.txt pinned `cleat-sdk>=0.2.0`, which has never
// been published to PyPI, so `pip install -r requirements.txt` -- the FIRST
// command the template's own README tells a new user to run -- failed
// unconditionally, on every machine, for every user.
//
// Nothing caught it. agent-python is excluded from
// TestEveryGoTemplateScaffoldsIntoAProjectThatBuilds
// (a_scaffold_builds_test.go) because building it needs Python >= 3.10, and
// that exclusion took the package-resolution question down with it -- which
// the reason given for the exclusion never actually covered. A pip resolve
// failure is a property of the pinned package name, not of the build
// toolchain.
//
// So this checks resolution only, with `pip download --no-deps`, and
// deliberately does not attempt `cleat build` on the scaffold -- that stays
// out of scope for the same Python-version reason the sibling test states.
//
// NOT GUARDED ON NETWORK AVAILABILITY, for the same reason as the sibling
// test: resolving the template's own dependencies against a real index is
// the thing under test, and skipping when the network is absent would report
// clean in the one situation this test has measured nothing.
func TestAnAgentPythonRequirementsTxtResolves(t *testing.T) {
	if testing.Short() || cleatBinary == "" {
		t.Skip("needs the cleat binary, which TestMain does not build in short mode")
	}

	pip := findPipOnPathOrSkip(t)

	root := t.TempDir()
	out, err := runCleatIn(t, root, "init", "--template", "agent-python", "p_agent_python")
	if err != nil {
		t.Fatalf("cleat init --template agent-python failed: %v\n%s", err, out)
	}

	reqs := filepath.Join(root, "p_agent_python", "requirements.txt")
	dl := t.TempDir()

	cmd := exec.Command(pip, "download", "--no-deps", "-r", reqs, "-d", dl)
	pipOut, pipErr := cmd.CombinedOutput()
	if pipErr == nil {
		return
	}

	// The one legitimate environmental precondition: the interpreter pip is
	// bound to is older than the SDK's own `requires-python` (pythonSDKMinVersion,
	// vet_python_hint.go) -- the exact reason a_scaffold_builds_test.go already
	// excludes this template from the full build. Anything else is a real
	// resolution failure and must fail the test, not skip it.
	if strings.Contains(string(pipOut), "requires a different Python") {
		t.Skip(pipTooOldSkip(pip, pipOut))
	}

	t.Fatalf("requirements.txt does not resolve -- this is the FIRST command "+
		"the template's own README tells a new user to run.\n%v\n%s", pipErr, pipOut)
}

// findPipOnPathOrSkip locates pip. Absence is a genuine environmental
// precondition (a toolchain that is not installed), not the defect under
// test, so it skips rather than fails.
func findPipOnPathOrSkip(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"pip3", "pip"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	t.Skip("neither pip3 nor pip is on PATH")
	return ""
}

// pipPythonVersionRE matches the interpreter field pip prints in `pip --version`:
// "pip 26.0.1 from /path/site-packages/pip (python 3.9)". The closing paren is
// not required, so a pip that printed a patch level would still yield major.minor.
var pipPythonVersionRE = regexp.MustCompile(`\(python (\d+\.\d+)`)

// parsePipPythonVersion returns "3.Y" from `pip --version` output, or
// "not determinable". It takes the LAST match, so a path that itself contains
// "(python x.y)" cannot win over the real field, which pip prints last.
func parsePipPythonVersion(out string) string {
	m := pipPythonVersionRE.FindAllStringSubmatch(out, -1)
	if len(m) == 0 {
		return "not determinable"
	}
	return m[len(m)-1][1]
}

// pipInterpreterVersion runs `<pip> --version` and returns the interpreter pip is
// bound to. Best effort, like pythonVersionOnPath: it only composes a skip
// message, so a failure here returns "not determinable" and never replaces the
// skip.
//
// The pip skip used to print pythonVersionOnPath() -- python3's version -- which
// is not the interpreter pip runs under (cleat#4464).
func pipInterpreterVersion(pip string) string {
	out, err := exec.Command(pip, "--version").Output()
	if err != nil {
		return "not determinable"
	}
	return parsePipPythonVersion(string(out))
}

// sameMajorMinor reports whether pipVer ("3.Y") and py3Ver ("3.Y.Z") name the
// same major.minor. Compared numerically, not by string prefix: "3.1" is a
// prefix of "3.12.15". ok is false when either does not parse.
func sameMajorMinor(pipVer, py3Ver string) (same, ok bool) {
	var a1, a2, b1, b2 int
	if n, _ := fmt.Sscanf(pipVer, "%d.%d", &a1, &a2); n != 2 {
		return false, false
	}
	if n, _ := fmt.Sscanf(py3Ver, "%d.%d", &b1, &b2); n != 2 {
		return false, false
	}
	return a1 == b1 && a2 == b2, true
}

// pipTooOldSkipMessage is the skip text, pure so a test needs no interpreter.
// It names pip's interpreter, and python3's too unless the two are known to be
// the same. "A different interpreter" is only claimed when both versions were
// read and differ.
func pipTooOldSkipMessage(pipPath, pipVer, py3Ver string, pipOut []byte) string {
	msg := fmt.Sprintf("pip (%s) is bound to Python %s, older than the SDK needs (>= %s)",
		pipPath, pipVer, pythonSDKMinVersion)
	same, ok := sameMajorMinor(pipVer, py3Ver)
	switch {
	case ok && same:
	case ok:
		msg += fmt.Sprintf("; python3 on PATH is %s, a different interpreter -- pip and python3 resolve to different installs", py3Ver)
	default:
		msg += fmt.Sprintf("; python3 on PATH is %s (could not compare it with pip's interpreter)", py3Ver)
	}
	return msg + "\n" + string(pipOut)
}

// pipTooOldSkip gathers both versions and builds the skip text. The skip site
// calls this and nothing else, so a test of it is a test of what the skip prints.
func pipTooOldSkip(pip string, pipOut []byte) string {
	return pipTooOldSkipMessage(pip, pipInterpreterVersion(pip), pythonVersionOnPath(), pipOut)
}

func TestParsePipPythonVersion(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"macos", "pip 26.0.1 from /u/Library/Python/3.9/lib/python/site-packages/pip (python 3.9)\n", "3.9"},
		{"two digit minor", "pip 24.0 from /opt/py/lib/python3.12/site-packages/pip (python 3.12)", "3.12"},
		{"last match wins", "pip 24.0 from /x (python 3.8)/site-packages/pip (python 3.11)", "3.11"},
		{"patch level", "pip 24.0 from /x/pip (python 3.9.6)", "3.9"},
		{"empty", "", "not determinable"},
		{"garbage", "garbage", "not determinable"},
	} {
		if got := parsePipPythonVersion(c.in); got != c.want {
			t.Errorf("%s: parsePipPythonVersion(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestSameMajorMinor(t *testing.T) {
	for _, c := range []struct {
		pip, py3 string
		same, ok bool
	}{
		{"3.12", "3.12.15", true, true},
		{"3.9", "3.12.15", false, true},
		{"3.1", "3.12.15", false, true}, // the string-prefix trap
		{"not determinable", "3.12.15", false, false},
		{"3.9", "not determinable", false, false},
	} {
		same, ok := sameMajorMinor(c.pip, c.py3)
		if same != c.same || ok != c.ok {
			t.Errorf("sameMajorMinor(%q, %q) = (%v, %v), want (%v, %v)", c.pip, c.py3, same, ok, c.same, c.ok)
		}
	}
}

func TestPipTooOldSkipMessageNamesPipsInterpreter(t *testing.T) {
	const differs = "different installs"
	for _, c := range []struct {
		name, pipVer, py3Ver string
		want, notWant        []string
	}{
		{"differ", "3.9", "3.12.15",
			[]string{"Python 3.9", "python3 on PATH is 3.12.15", differs, "/p/pip3", "PIPOUT"}, nil},
		{"same", "3.9", "3.9.6",
			[]string{"Python 3.9", "/p/pip3", "PIPOUT"}, []string{"python3 on PATH", differs}},
		{"pip undeterminable", "not determinable", "3.12.15",
			[]string{"python3 on PATH is 3.12.15", "could not compare"}, []string{differs}},
		{"python3 undeterminable", "3.9", "not determinable",
			[]string{"Python 3.9", "python3 on PATH is not determinable", "could not compare"}, []string{differs}},
	} {
		msg := pipTooOldSkipMessage("/p/pip3", c.pipVer, c.py3Ver, []byte("PIPOUT"))
		for _, w := range c.want {
			if !strings.Contains(msg, w) {
				t.Errorf("%s: message lacks %q:\n%s", c.name, w, msg)
			}
		}
		for _, w := range c.notWant {
			if strings.Contains(msg, w) {
				t.Errorf("%s: message must not contain %q:\n%s", c.name, w, msg)
			}
		}
	}
}

// writeFakeTool writes an executable /bin/sh script named name into dir.
func writeFakeTool(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestPipTooOldSkipReadsPipNotPython3 is the cleat#4464 case: pip is bound to
// 3.9 while python3 is 3.12.15. The skip printed python3's version, "3.12.15",
// as the interpreter that was too old. It runs no cleat binary and no network.
func TestPipTooOldSkipReadsPipNotPython3(t *testing.T) {
	dir := t.TempDir()
	pip := writeFakeTool(t, dir, "pip3", "echo 'pip 24.0 from /fake/site-packages/pip (python 3.9)'")
	writeFakeTool(t, dir, "python3", "echo 3.12.15")
	t.Setenv("PATH", dir)

	msg := pipTooOldSkip(pip, []byte("ERROR: requires a different Python: 3.9.6 not in '>=3.10'"))
	if !strings.Contains(msg, "Python 3.9") {
		t.Errorf("skip does not name pip's interpreter (3.9):\n%s", msg)
	}
	i := strings.Index(msg, "python3 on PATH")
	if i < 0 {
		t.Fatalf("skip does not name python3's interpreter separately:\n%s", msg)
	}
	if !strings.Contains(msg[i:], "3.12.15") {
		t.Errorf("skip does not name python3's version 3.12.15:\n%s", msg)
	}
	if strings.Contains(msg[:i], "3.12.15") {
		t.Errorf("python3's 3.12.15 is reported as pip's interpreter:\n%s", msg)
	}
}

// A pip that exits non-zero still yields a message, and python3's version is named.
func TestPipTooOldSkipWhenPipVersionFails(t *testing.T) {
	dir := t.TempDir()
	pip := writeFakeTool(t, dir, "pip3", "exit 1")
	writeFakeTool(t, dir, "python3", "echo 3.12.15")
	t.Setenv("PATH", dir)

	msg := pipTooOldSkip(pip, nil)
	if !strings.Contains(msg, "python3 on PATH is 3.12.15") || strings.Contains(msg, "different installs") {
		t.Errorf("unexpected message when pip --version fails:\n%s", msg)
	}
}
