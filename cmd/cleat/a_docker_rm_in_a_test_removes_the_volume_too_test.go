package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// cleat#4678. A test that starts postgres:16 and removes it with `docker rm -f` removes the container and
// leaves the anonymous volume the image declares (VOLUME /var/lib/postgresql/data): one leaked volume per
// start, measured at five per `go test ./cmd/cleat/...` run. `-v` removes the volume with the container.
//
// This scans the tracked Go tests for a `docker rm` that does not carry `-v`. It does not ask whether the
// image declares a volume, because a test cannot know that of an image it has not pulled and a cleanup that
// carries `-v` is correct for an image that has none.

var dockerRmCall = regexp.MustCompile(`exec\.Command(?:Context)?\([^)]*?"docker",\s*"rm"[^)]*\)`)

// dockerRmWithoutV returns the docker rm calls in src that do not pass -v.
func dockerRmWithoutV(src string) []string {
	var bad []string
	for _, call := range dockerRmCall.FindAllString(src, -1) {
		if !strings.Contains(call, `"-v"`) {
			bad = append(bad, call)
		}
	}
	return bad
}

func TestADockerRmInATestRemovesTheContainersVolumeToo(t *testing.T) {
	// The known-positive first, so the scan below cannot be agreeing about nothing: the exact call this
	// replaced is reported, and the call that replaced it is not.
	broken := `t.Cleanup(func() { exec.Command("docker", "rm", "-f", containerName).Run() })`
	fixed := `t.Cleanup(func() { exec.Command("docker", "rm", "-f", "-v", containerName).Run() })`
	if got := dockerRmWithoutV(broken); len(got) != 1 {
		t.Fatalf("the scan does not report the call cleat#4678 fixed: %v", got)
	}
	if got := dockerRmWithoutV(fixed); len(got) != 0 {
		t.Fatalf("the scan reports a call that passes -v: %v", got)
	}
	if got := dockerRmWithoutV("exec.Command(\"docker\",\n\t\"rm\", \"-f\", name)"); len(got) != 1 {
		t.Fatalf("the scan misses a call split across lines: %v", got)
	}

	// The repo root, and `git -C` so the listed paths are relative to it and not to this package.
	root := ".." + string(filepath.Separator) + ".."
	out, err := exec.Command("git", "-C", root, "ls-files", "-z", "--", "*_test.go").Output()
	if err != nil {
		t.Fatalf("git ls-files: %v (this test reads the tracked files, so it needs a git checkout)", err)
	}
	files := strings.Split(strings.TrimRight(string(out), "\x00"), "\x00")
	scanned := 0
	for _, f := range files {
		if f == "" || filepath.Base(f) == "a_docker_rm_in_a_test_removes_the_volume_too_test.go" {
			continue
		}
		src, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		scanned++
		for _, call := range dockerRmWithoutV(string(src)) {
			t.Errorf("%s: %s\n\tdocker rm without -v leaves the image's anonymous volume behind (cleat#4678)", f, call)
		}
	}
	if scanned < 100 {
		t.Fatalf("scanned only %d test files: the tracked-file list is wrong, so a clean result means nothing", scanned)
	}
}
