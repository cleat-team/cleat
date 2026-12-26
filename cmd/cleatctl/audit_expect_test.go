package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/internal/auditexpect"
)

func expectCheckpoint(stream string, seq, rows int) string {
	return fmt.Sprintf(`{"type":"checkpoint","tenant_id":"tenant","stream":%q,"head_seq":%d,"head_hash":%q,"events":%d,"unchained":0}`+"\n", stream, seq, strings.Repeat("a", 64), rows)
}

func TestAuditExpectOfflineDispatch(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "cleatctl")
	if output, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build cleatctl: %v\n%s", err, output)
	}
	a := filepath.Join(dir, "audit=archive.jsonl")
	b := filepath.Join(dir, "audit.jsonl")
	writeProvisionFixture(t, a, []byte(expectCheckpoint("domain", 12, 5)+expectCheckpoint("access", 3, 1)))
	writeProvisionFixture(t, b, []byte(expectCheckpoint("domain", 4, 2)))
	t.Setenv("CLEAT_DB_URL", "")
	cmd := exec.Command(bin, "audit", "expect", "--file", "archive="+a, "--file", "public="+b, "--accept-unchained-loss")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || stderr.Len() != 0 || bytes.Count(out, []byte("\n")) != 1 || !bytes.HasSuffix(out, []byte("\n")) {
		t.Fatalf("offline command: stdout %q, stderr %q, %v", out, stderr.String(), err)
	}
	got, err := auditexpect.DecodeHeader(strings.TrimSuffix(string(out), "\n"))
	if err != nil || got.UnchainedLoss != "accepted" || len(got.Schemas) != 2 ||
		got.Schemas[0].Schema != "archive" || len(got.Schemas[0].Streams) != 2 ||
		got.Schemas[0].Streams[0].Seq != 3 || got.Schemas[0].Streams[1].Seq != 12 ||
		got.Schemas[1].Schema != "public" || len(got.Schemas[1].Streams) != 1 || got.Schemas[1].Streams[0].Events != 2 {
		t.Fatalf("offline expectation: %+v, %v", got, err)
	}
}

func TestAuditExpectOptions(t *testing.T) {
	unreadable := filepath.Join(t.TempDir(), "missing")
	for _, tc := range []struct {
		name    string
		args    []string
		code    int
		message string
	}{
		{"stray arg", []string{"extra"}, 2, "named flags"},
		{"duplicate", []string{"--file", "s=x", "--file", "s=y"}, 2, "duplicate schema"},
		{"missing path", []string{"--file", "s="}, 2, "schema=path"},
		{"missing schema", []string{"--file", "=x"}, 2, "schema=path"},
		{"unknown option", []string{"--bogus"}, 2, "flag provided but not defined"},
		{"unreadable", []string{"--file", "s=" + unreadable}, 1, "missing"},
		{"help", []string{"--help"}, 0, "audit expect"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := runAuditExpect(tc.args, &stdout, &stderr); code != tc.code || stdout.Len() != 0 ||
				!strings.Contains(stderr.String(), tc.message) {
				t.Fatalf("code %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
			}
		})
	}
	var stdout, stderr bytes.Buffer
	if code := runAuditExpect(nil, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("empty input: code %d, stderr %q", code, stderr.String())
	}
	got, err := auditexpect.DecodeHeader(strings.TrimSuffix(stdout.String(), "\n"))
	if err != nil || len(got.Schemas) != 0 || got.UnchainedLoss != "" {
		t.Fatalf("empty expectation: %+v, %v", got, err)
	}
	f, err := os.CreateTemp(t.TempDir(), "closed")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if code := runAuditExpect(nil, f, &stderr); code != 1 {
		t.Fatalf("stdout write failure: code %d, stderr %q", code, stderr.String())
	}
}
