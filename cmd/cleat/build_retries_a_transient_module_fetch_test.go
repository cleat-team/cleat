package main

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const checksumMismatchLog = "verifying example.com/m@v1.0.0: checksum mismatch\n\tdownloaded: h1:AAAA\n\tgo.sum:     h1:BBBB\n\nSECURITY ERROR\nThis download does NOT match an earlier download recorded in go.sum.\n"

// stub returns a run func that serves outs in order (the last repeats) and counts its calls.
func stub(calls *int, outs ...string) func() ([]byte, error) {
	return func() ([]byte, error) {
		o := outs[min(*calls, len(outs)-1)]
		*calls++
		if o == "" {
			return nil, nil
		}
		return []byte(o), errors.New("exit status 1")
	}
}

func TestRunGoFetchRetriesTheRecordedSumDBStreamErrorOnce(t *testing.T) {
	var calls int
	var pauses []time.Duration
	var w bytes.Buffer
	_, err := runGoFetch("go mod tidy", 3, func(d time.Duration) { pauses = append(pauses, d) }, &w, stub(&calls, realTransientTidyLog, ""))
	if err != nil || calls != 2 || len(pauses) != 1 || pauses[0] != 2*time.Second {
		t.Fatalf("err=%v calls=%d pauses=%v, want nil, 2, [2s]", err, calls, pauses)
	}
	for _, want := range []string{"attempt 2 of 3", "in 2s", "sum.golang.org/tile"} {
		if !strings.Contains(w.String(), want) {
			t.Errorf("retry line lacks %q: %q", want, w.String())
		}
	}
}

func TestRunGoFetchFailsAtOnceOnAChecksumMismatch(t *testing.T) {
	mixed := realTransientTidyLog + "\n" + checksumMismatchLog
	if !transientTidyCause(mixed) {
		t.Fatal("the mixed output is not classified transient, so the deny check is not what refuses it")
	}
	for name, out := range map[string]string{"realistic": checksumMismatchLog, "mixed with a transient line": mixed} {
		t.Run(name, func(t *testing.T) {
			var calls int
			var pauses []time.Duration
			_, err := runGoFetch("go mod tidy", 3, func(d time.Duration) { pauses = append(pauses, d) }, &bytes.Buffer{}, stub(&calls, out))
			if err == nil || calls != 1 || len(pauses) != 0 {
				t.Fatalf("err=%v calls=%d pauses=%v, want error, 1, none", err, calls, pauses)
			}
		})
	}
}

func TestRunGoFetchDoesNotRetryAPermanentFailure(t *testing.T) {
	for name, out := range map[string]string{
		"compile error with the phrase": "./main.go:3:1: syntax error: unexpected EOF",
		"proxy disabled":                "go: module lookup disabled by GOPROXY=off",
		"404":                           "reading https://proxy.golang.org/example.com/nope/@v/list: 404 Not Found",
	} {
		t.Run(name, func(t *testing.T) {
			var calls int
			_, err := runGoFetch("go build", 3, func(time.Duration) { t.Error("paused") }, &bytes.Buffer{}, stub(&calls, out))
			if err == nil || calls != 1 {
				t.Fatalf("err=%v calls=%d, want error, 1", err, calls)
			}
		})
	}
}

func TestRunGoFetchStopsAtTheBound(t *testing.T) {
	var calls int
	var pauses []time.Duration
	run := func() ([]byte, error) {
		calls++
		return []byte(fmt.Sprintf("%s attempt=%d", realTransientTidyLog, calls)), errors.New("exit status 1")
	}
	out, err := runGoFetch("go mod tidy", goFetchAttempts, func(d time.Duration) { pauses = append(pauses, d) }, &bytes.Buffer{}, run)
	if err == nil || calls != 3 || len(pauses) != 2 || pauses[0] != 2*time.Second || pauses[1] != 4*time.Second || !strings.HasSuffix(string(out), "attempt=3") {
		t.Fatalf("err=%v calls=%d pauses=%v out=%q", err, calls, pauses, out)
	}
}

// fakeProxy serves example.com/m v1.0.0. failFirst makes the first request answer 503.
func fakeProxy(t *testing.T, failFirst bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	for name, body := range map[string]string{"example.com/m@v1.0.0/go.mod": "module example.com/m\n\ngo 1.21\n", "example.com/m@v1.0.0/m.go": "package m\n\nconst X = 1\n"} {
		f, _ := zw.Create(name)
		f.Write([]byte(body))
	}
	zw.Close()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 && failFirst {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/@v/list"):
			fmt.Fprintln(w, "v1.0.0")
		case strings.HasSuffix(r.URL.Path, ".info"):
			fmt.Fprint(w, `{"Version":"v1.0.0","Time":"2020-01-01T00:00:00Z"}`)
		case strings.HasSuffix(r.URL.Path, ".mod"):
			fmt.Fprint(w, "module example.com/m\n\ngo 1.21\n")
		case strings.HasSuffix(r.URL.Path, ".zip"):
			w.Write(zbuf.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func tidyAgainst(t *testing.T, proxy, goSum string, attempts int) (calls int, out []byte, err error, w string) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) {
		if e := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); e != nil {
			t.Fatal(e)
		}
	}
	write("go.mod", "module example.com/app\n\ngo 1.21\n\nrequire example.com/m v1.0.0\n")
	write("main.go", "package main\n\nimport \"example.com/m\"\n\nfunc main() { _ = m.X }\n")
	if goSum != "" {
		write("go.sum", goSum)
	}
	cache := t.TempDir()
	var buf bytes.Buffer
	out, err = runGoFetch("go mod tidy", attempts, func(time.Duration) {}, &buf, func() ([]byte, error) {
		calls++
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, "go", "mod", "tidy")
		c.Dir = dir
		c.Env = append(os.Environ(), "GOPROXY="+proxy, "GOSUMDB=off", "GONOSUMDB=", "GOPRIVATE=", "GOFLAGS=-modcacherw",
			"GOMODCACHE="+cache, "GOTOOLCHAIN=local", "GOWORK=off", "GONOPROXY=", "GOINSECURE=")
		o, e := c.CombinedOutput()
		if ctx.Err() != nil {
			t.Fatalf("go mod tidy against the fake proxy did not finish in 60s; output so far:\n%s", o)
		}
		return o, e
	})
	return calls, out, err, buf.String()
}

func TestRunGoFetchAgainstAFakeProxy(t *testing.T) {
	t.Run("transient then ok", func(t *testing.T) {
		srv, _ := fakeProxy(t, true)
		// Known positive: with one attempt the 503 must fail AND be classified transient.
		_, out, err, _ := tidyAgainst(t, srv.URL, "", 1)
		if err == nil || !transientTidyCause(string(out)) {
			t.Fatalf("the proxy's 503 was not reported as a transient failure, so this measured nothing: err=%v\n%s", err, out)
		}
		srv2, _ := fakeProxy(t, true)
		calls, out, err, w := tidyAgainst(t, srv2.URL, "", 3)
		if err != nil || calls != 2 || !strings.Contains(w, "attempt 2 of 3") {
			t.Fatalf("err=%v calls=%d retry lines=%q\n%s", err, calls, w, out)
		}
	})
	t.Run("checksum mismatch", func(t *testing.T) {
		srv, _ := fakeProxy(t, false)
		bad := "example.com/m v1.0.0 h1:" + strings.Repeat("A", 43) + "=\nexample.com/m v1.0.0/go.mod h1:" + strings.Repeat("A", 43) + "=\n"
		calls, out, err, _ := tidyAgainst(t, srv.URL, bad, 3)
		if err == nil || calls != 1 || !strings.Contains(string(out), "checksum mismatch") || !strings.Contains(string(out), "SECURITY ERROR") {
			t.Fatalf("err=%v calls=%d, want error after 1 call naming the mismatch:\n%s", err, calls, out)
		}
	})
}

// runBuild must reach both module-fetching commands through runGoFetch. The helper's own tests call it
// directly, so reverting a call site would leave them green.
func TestRunBuildFetchesModulesOnlyThroughRunGoFetch(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var fetch int
	var bare []string
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != "runBuild" {
			continue
		}
		ast.Inspect(fd, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				switch fn := c.Fun.(type) {
				case *ast.Ident:
					if fn.Name == "runGoFetch" {
						fetch++
					}
				case *ast.SelectorExpr:
					if fn.Sel.Name == "CombinedOutput" {
						// allowed only inside a runGoFetch closure; counted below
						bare = append(bare, fn.Sel.Name)
					}
				}
			}
			return true
		})
	}
	if fetch != 2 {
		t.Errorf("runBuild calls runGoFetch %d times, want 2 (go mod tidy and go build)", fetch)
	}
	if len(bare) != 2 {
		t.Errorf("runBuild has %d CombinedOutput calls, want 2 (one inside each runGoFetch closure)", len(bare))
	}
}
