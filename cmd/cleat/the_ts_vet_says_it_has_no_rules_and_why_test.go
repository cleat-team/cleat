package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// tsVetRequired is the text the statement must keep. The tests assert on the
// TEXT and not only on the exit status: delete the line that carries one of
// these and a status-only test still passes, because exit 2 is returned by a
// different line.
var tsVetRequired = []string{
	"UNMEASURED:",
	"not a finding about",
	"Date.now()",
	"ctx.now()",
	"changes nothing",
	"performance",
	"ReferenceError",
	"dependency you bundle",
	"cleat build --target ts",
	"TS003",
}

// tsVetForbidden is text the statement must not carry, compared
// case-insensitively. The measurement found a read made before the first
// durable event returning 0 on a first run and the first event's timestamp on
// replay, in the in-process harness. So neither "replay-stable" nor
// "nondeterministic" is true of Date.now(), and the token "deterministic"
// covers both spellings. "use ctx.now() instead" would be false advice: it is
// the same value.
var tsVetForbidden = []string{
	"deterministic",
	"replay-stable",
	"use ctx.now() instead",
}

// TestTheTSVetSaysItHasNoRulesAndWhy asserts what `cleat vet --lang ts` prints
// and returns when it is called directly.
//
// The vet reads nothing, so the task's comment and string negatives do not
// apply to it: a vet that reads no file cannot report a call that sits in a
// comment or a string. The empty-dir arm is the evidence for that, and it is
// narrower than a proof. It shows that for these two directories the output does
// not depend on what the directory holds. It does not show that no code path
// reads files.
func TestTheTSVetSaysItHasNoRulesAndWhy(t *testing.T) {
	const fixture = `// performance.now() and Date.now() named in a comment
const s = "performance.now() Date.now()";
export function run() {
  return performance.now() + Date.now();
}
`
	// run returns the exit status and the diagnostics, with dir replaced by
	// <path> so two directories compare equal.
	run := func(t *testing.T, dir string) (int, string) {
		t.Helper()
		var buf bytes.Buffer
		code := runVetTS(dir, &buf)
		return code, strings.ReplaceAll(buf.String(), dir, "<path>")
	}
	withCalls := func(t *testing.T) (string, int, string) {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "workflow.ts"), []byte(fixture), 0o644); err != nil {
			t.Fatal(err)
		}
		code, out := run(t, dir)
		return dir, code, out
	}

	t.Run("with-calls", func(t *testing.T) {
		dir, code, out := withCalls(t)
		switch code {
		case vetExitUnmeasured:
		case vetExitOK:
			t.Errorf("exit 0: a vet that could not look agrees with every file.\n%s", out)
		case vetExitViolations:
			t.Errorf("exit 1: nothing was found about the file, so 1 is a false finding.\n%s", out)
		default:
			t.Errorf("exit %d, want %d", code, vetExitUnmeasured)
		}
		for _, want := range tsVetRequired {
			if !strings.Contains(out, want) {
				t.Errorf("missing required text %q in:\n%s", want, out)
			}
		}
		lower := strings.ToLower(out)
		for _, bad := range tsVetForbidden {
			if strings.Contains(lower, bad) {
				t.Errorf("FORBIDDEN text %q: the statement must make no determinism claim (cleat#4430 side finding)\n%s", bad, out)
			}
		}
		var buf bytes.Buffer
		runVetTS(dir, &buf)
		if !strings.Contains(buf.String(), dir) {
			t.Errorf("the statement does not name %s, the path it did not read:\n%s", dir, buf.String())
		}
	})

	t.Run("empty-dir", func(t *testing.T) {
		// Each arm computes both outputs, so it runs alone under -run.
		_, _, withOut := withCalls(t)
		code, emptyOut := run(t, t.TempDir())
		if code != vetExitUnmeasured {
			t.Errorf("exit %d on an empty directory, want %d", code, vetExitUnmeasured)
		}
		if emptyOut != withOut {
			t.Errorf("output depends on the directory's contents.\nempty:\n%s\nwith calls:\n%s", emptyOut, withOut)
		}
	})
}

// dateShimAnchors are the lines of shims.js that make Date.now() and new Date()
// the recorded clock. Each is anchored to the start of a line.
var dateShimAnchors = []string{
	`(?m)^\s*const now = \(\) => __cleat_now\(\);`,
	`(?m)^\s*CleatDate\.now = now;`,
	`(?m)^\s*g\.Date = CleatDate;`,
	`(?m)^\s*if \(args\.length === 0\) return new D\(now\(\)\);`,
}

// ctxNowAnchor is the line of index.ts that makes ctx.now() the same host call.
const ctxNowAnchor = `(?m)^\s*now: \(\) => __cleat_now\(\),`

// TestTheTSVetAnchorsRejectACommentedOutStatement is the known-positive for the
// anchors above: it comments out each anchored line in the real source and
// requires the anchor to stop matching. A substring anchor stays green here.
func TestTheTSVetAnchorsRejectACommentedOutStatement(t *testing.T) {
	cases := []struct{ rel, pattern string }{
		{"crates/cleat-js-plugin/src/shims.js", dateShimAnchors[0]},
		{"crates/cleat-js-plugin/src/shims.js", dateShimAnchors[1]},
		{"crates/cleat-js-plugin/src/shims.js", dateShimAnchors[2]},
		{"crates/cleat-js-plugin/src/shims.js", dateShimAnchors[3]},
		{"packages/cleat-ts/index.ts", ctxNowAnchor},
	}
	for _, c := range cases {
		b, err := os.ReadFile(filepath.Join("..", "..", c.rel))
		if err != nil {
			t.Fatalf("reading %s: %v", c.rel, err)
		}
		re := regexp.MustCompile(c.pattern)
		src := string(b)
		loc := re.FindStringIndex(src)
		if loc == nil {
			t.Errorf("%s does not match %s before any mutation; the control has nothing to mutate", c.rel, c.pattern)
			continue
		}
		// Comment out the matched line by prefixing it, and confirm the
		// mutation changed the text before believing the result.
		lineStart := strings.LastIndex(src[:loc[0]], "\n") + 1
		mutated := src[:lineStart] + "// " + src[lineStart:]
		if mutated == src {
			t.Fatalf("the mutation of %s did not change it", c.rel)
		}
		if re.MatchString(mutated) {
			t.Errorf("%s still matches %s with its line commented out", c.rel, c.pattern)
		}
	}
}

// TestTheTSVetStatementMatchesTheSourcesItDescribes pins the mechanism each
// claim in tsVetStatement rests on, by reading the sources it names. It is a
// READ-level guard and not a runtime measurement. If the lockdown stopped
// deleting performance, or the date shim stopped reading the host clock, the
// statement in cmd/cleat/vet_ts.go would be false, and this test is what says
// so. A runtime change with the source text unchanged is not caught, and stays
// UNMEASURED.
//
// A local `go test` caches on files opened inside the package directory, and
// these are read through "..", so an edited source is not noticed without
// -count=1. CI passes -count=1 on this package.
func TestTheTSVetStatementMatchesTheSourcesItDescribes(t *testing.T) {
	root := filepath.Join("..", "..")
	read := func(t *testing.T, rel string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("reading %s: %v (a missing source is not an empty one)", rel, err)
		}
		return string(b)
	}
	const where = "cmd/cleat/vet_ts.go states this; edit it with the source"
	matches := func(t *testing.T, rel, pattern string) {
		t.Helper()
		if !regexp.MustCompile(pattern).MatchString(read(t, rel)) {
			t.Errorf("%s no longer matches %s; %s", rel, pattern, where)
		}
	}

	// Each of these is anchored to the start of a line, so a statement that
	// has been commented out does not satisfy it. A substring match would: see
	// TestTheTSVetAnchorsRejectACommentedOutStatement.
	t.Run("date-shim", func(t *testing.T) {
		for _, p := range dateShimAnchors {
			matches(t, "crates/cleat-js-plugin/src/shims.js", p)
		}
	})
	t.Run("ctx-now-is-the-same-host-call", func(t *testing.T) {
		matches(t, "packages/cleat-ts/index.ts", ctxNowAnchor)
	})
	t.Run("performance-is-deleted-by-the-lockdown", func(t *testing.T) {
		// Inside the lockdown block, not anywhere in the file.
		matches(t, "crates/cleat-js-plugin/src/shims.js", `if \(on\("lockdown"\)\) \{[^}]*"performance"`)
	})
	t.Run("ts003", func(t *testing.T) {
		matches(t, "cmd/cleat-ts-check/scan.go", `"performance":\s*\{"TS003",`)
	})
	t.Run("the-build-runs-the-static-check", func(t *testing.T) {
		// Anchored to the start of a line, so a commented-out or prefixed invocation does not satisfy it.
		matches(t, "packages/cleat-ts/build.sh", `(?m)^"\$W/cleat-ts-check" "\$SRC_ABS" \|\| \{`)
	})
}

// TestCleatVetLangTSIsRegistered runs the built binary, because the language
// dispatch is inside main() and cannot be reached any other way.
func TestCleatVetLangTSIsRegistered(t *testing.T) {
	if testing.Short() {
		t.Skip("needs the cleat binary, which TestMain does not build in short mode")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "workflow.ts"), []byte("export const x = Date.now();\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, args ...string) (code int, stdout, stderr string) {
		t.Helper()
		cmd := exec.Command(cleatBinary, args...)
		var o, e bytes.Buffer
		cmd.Stdout, cmd.Stderr = &o, &e
		err := cmd.Run()
		var exitErr *exec.ExitError
		switch {
		case err == nil:
		case errors.As(err, &exitErr):
			code = exitErr.ExitCode()
		default:
			t.Fatalf("running cleat %v: %v", args, err)
		}
		return code, o.String(), e.String()
	}
	arms := []struct {
		name            string
		args            []string
		wantCode        int
		wantEmptyStdout bool
		stderr          []string
	}{
		{"ts", []string{"vet", "--lang", "ts", dir}, 2, true, []string{"UNMEASURED:", "ctx.now()"}},
		{"json", []string{"vet", "--lang", "ts", "--json", dir}, 2, true, []string{"UNMEASURED:"}},
		{"ci", []string{"vet", "--lang", "ts", "--ci", dir}, 2, true, []string{"UNMEASURED:"}},
		// flag.ExitOnError exits 0 on -h.
		{"help", []string{"vet", "-h"}, 0, false, []string{"python, ts"}},
		// The control: a language that is not registered, so the harness can see a different answer.
		{"bogus", []string{"vet", "--lang", "bogus", dir}, 1, false, []string{"unknown vet language", "python, ts"}},
	}
	for _, a := range arms {
		t.Run(a.name, func(t *testing.T) {
			code, stdout, stderr := run(t, a.args...)
			if code != a.wantCode {
				t.Errorf("exit %d, want %d\nstdout: %s\nstderr: %s", code, a.wantCode, stdout, stderr)
			}
			if a.wantEmptyStdout && stdout != "" {
				t.Errorf("stdout must be empty (a --json or --ci consumer gets no half-written document), got:\n%s", stdout)
			}
			if strings.Contains(stdout, "::error") || strings.Contains(stderr, "::error") {
				t.Errorf("an annotation was emitted for a statement that is not a finding:\n%s%s", stdout, stderr)
			}
			for _, want := range a.stderr {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr missing %q:\n%s", want, stderr)
				}
			}
		})
	}
}
