package main

// cleat#4453. `cleat build` runs two commands that fetch modules: `go mod tidy` and `go build`. A transient
// stream error from sum.golang.org or a 5xx from the module proxy used to fail the whole build, and a re-run
// of the CI job was the only remedy.
//
// Bound: each command runs at most goFetchAttempts (3) times, one run and two retries, pausing 2s then 4s.
// That is up to 6s of waiting per command, and a build runs two commands.
//
// What is retried: only output that transientTidyCause (init.go) classifies, which is the list of phrases
// kept there and not copied here. What is never retried: output naming a checksum mismatch or a SECURITY
// ERROR (moduleVerificationFailure), checked first over the whole output, because a re-run cannot fix it and
// would hide a corrupted or tampered module behind a pass.
//
// Not covered: `cleat init`'s tidy keeps its single attempt (cleat#3659, D61), and cleat/wasmtest's BuildWasm
// does not use this helper because it lives in a separate module that requires the published root module, so
// a new root package imported from it would not resolve for outside consumers.

import (
	"fmt"
	"io"
	"strings"
	"time"
)

const goFetchAttempts = 3

// goFetchDelay is the pause before retry n (n = 1, 2): 2s, then 4s.
func goFetchDelay(n int) time.Duration { return time.Duration(n) * 2 * time.Second }

// goFetchSleep is the production pause; runBuild passes it and tests pass a recorder.
func goFetchSleep(d time.Duration) { time.Sleep(d) }

// moduleVerificationFailure reports whether go's output says a downloaded module did not match its recorded checksum.
func moduleVerificationFailure(out string) bool {
	l := strings.ToLower(out)
	return strings.Contains(l, "checksum mismatch") || strings.Contains(l, "security error")
}

// firstTransientLine returns the first line transientTidyCause would match, trimmed, or "".
func firstTransientLine(out string) string {
	for _, line := range strings.Split(out, "\n") {
		l := strings.ToLower(line)
		if containsAny(l, transientFetchMarkers) && containsAny(l, transientTidyPhrases) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// runGoFetch runs run up to attempts times, retrying only while the output names a transient fetch error and
// no verification failure. Before each retry it writes one line to w. run must build a new exec.Cmd on every
// call. It returns the last output and error.
func runGoFetch(what string, attempts int, pause func(time.Duration), w io.Writer, run func() ([]byte, error)) ([]byte, error) {
	for i := 1; ; i++ {
		out, err := run()
		if err == nil || i >= attempts {
			return out, err
		}
		s := string(out)
		if moduleVerificationFailure(s) || !transientTidyCause(s) {
			return out, err
		}
		d := goFetchDelay(i)
		fmt.Fprintf(w, "cleat build: %s failed with a transient fetch error, retrying (attempt %d of %d) in %s: %s\n",
			what, i+1, attempts, d, firstTransientLine(s))
		pause(d)
	}
}
