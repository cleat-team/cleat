// cleat#2067. A newcomer who runs `cleat init --template fullstack` and follows the README gets a workflow
// that reaches `done`, and this test is that newcomer.
//
// The earlier version of this test could not see any of six breaks, because it stepped around each: it built
// the worker from source instead of using the compose file's image, started it with --require-auth=false
// instead of the compose file's worker command, migrated with --migrate-on-start instead of the compose file's
// one-shot --migrate-only step and app role, and deployed with CLEAT_DATABASE_URL instead of the Makefile's own
// --db. It proved the workflow code runs. It did not prove the documented commands do, which is how a template
// whose worker exited at boot (a superuser connection), whose `make deploy` deployed nothing and exited 0, and
// whose first run ended `failed` shipped with a green test.
//
// This one runs the scaffold's OWN files, unmodified, the way the README says:
//
//	make up, make logs, make deploy, make run       (docker compose, the compose file's flags and roles)
//
// with exactly two substitutions, both through variables the scaffold documents:
//
//   - the worker image. The compose file's default, ghcr.io/cleat-team/cleat-worker:latest, is published by a
//     release, so a PR cannot pull the one that reflects its own change. The test builds the repository's own
//     Dockerfile and points CLEAT_WORKER_IMAGE at it. The DEFAULT is asserted separately (below), so renaming
//     it in the compose file is still seen.
//   - the two host ports (CLEAT_PG_PORT, CLEAT_API_PORT), set to 0 so DOCKER allocates them and the test
//     reads back what it bound. A runner with something already on 5432 or 8080 does not fail a test about the
//     template, and -- since cleat#3131 -- neither does the gap between the test picking a port and compose
//     binding it, which is what cleat#3122's race was and what a hold cannot close on Linux.
//
// It asserts the state the README says the run reaches, `done` with `status` = `complete`, not merely that curl
// returned a run id: a route or entry-point bug can produce a 2xx with an id and fail a moment later
// (cleat#2066).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

// holdTCPPort reserves a kernel-assigned TCP port and returns it WITH ITS
// LISTENER STILL OPEN, plus the release the caller owes it. The contract is two
// lines and both matter:
//
//   - hold the port across every OTHER port this test picks, so no two picks can
//     come back with one number;
//   - release it BEFORE the consumer binds it -- not after. On Linux a live hold
//     refuses the bind outright, whatever the consumer's address.
//
// WHY A HELD LISTENER RATHER THAN freeTCPPort's RELEASED ONE (cleat#3122). The
// previous helper closed its listener before returning, so the number was free
// again the moment it was handed back, and two sequential calls could come back
// with the same one. That is the mechanism the report's evidence points at: in a
// merge-group run, postgres bound the port and reached Healthy, and then the
// worker -- the only other service publishing it -- failed with
//
//	Bind for 0.0.0.0:45265 failed: port is already allocated
//
// Holding makes the duplicate impossible by construction: the first port is still
// bound when the second is chosen. It also narrows the other branch -- the kernel
// will not hand 127.0.0.1:P to another allocator while this listener holds it, and
// every allocator here asks for 127.0.0.1:0 -- though see below for what it does
// not close.
//
// WHY THE RELEASE IS BEFORE THE BIND, AND NOT AFTER: THE PLATFORMS DIFFER, AND
// LINUX IS THE ONE CI RUNS. Measured with SO_REUSEADDR set on both sides, by
// binding 127.0.0.1:P and then attempting each of these on the same stack:
//
//	                               macOS (Darwin)   Linux (in a container)
//	wildcard after specific         ADMITTED         REFUSED (EADDRINUSE, 98)
//	specific after wildcard         ADMITTED         REFUSED (98)
//	same address, either order      REFUSED          REFUSED
//
// So the overlap is BSD behaviour, NOT a property of SO_REUSEADDR -- and on Linux
// a live hold refuses EVERY consumer's bind, wildcard included. A first version of
// this helper held through the consumer's bind and said "CI is Linux, where
// SO_REUSEADDR has the same effect"; that was wrong, and on Linux it would have
// produced the very `port is already allocated` failure this change exists to
// remove, on compose's 0.0.0.0:P publish and on the workers' ":P" alike. Found in
// review by cleat-review and reproduced here.
//
// The macOS docker measurement that appeared to support holding through the bind
// was vacuous, and it is worth recording why so nobody re-derives it: on macOS the
// docker VM is a SEPARATE NETWORK STACK, so a `docker run -p $P:80` publishing
// inside it cannot observe a host listener at all. Measure both sockets on one
// stack or measure nothing.
//
// WHAT IT DOES NOT DO: close the cross-allocator race. Releasing before the bind
// leaves a gap on every platform, and no local hold can close it for a wildcard
// consumer on Linux. What closes it is having the consumer allocate the port and
// report it back, and every real site now does that -- none of them needing this
// helper any more:
//
//   - the fullstack template test, via compose's own random host port (cleat#3131);
//   - both quick-start tests, via startWorkerWithDiscoveredPort: the worker binds
//     `127.0.0.1:0` and the test reads `ln.Addr()` back from its log;
//   - driveTheProxy, via discoverProxyAddr: the scratch proxy binds `127.0.0.1:0`
//     and the test reads its bound address back from its own log.
//
// The worker and proxy halves both needed a REPORTING fix first, not an absent
// consumer. Before cleat#3136 (#3137) the worker logged its CONFIGURED `--api-addr`,
// so `":0"` reported `":0"` and no caller could read back the bound port -- which is
// what this comment said until cleat-review read the source. The proxy carried the
// identical gap -- `-listen 127.0.0.1:$(CLEAT_WEB_PORT)`, handed a number and
// reporting it nowhere -- until this change (cleat#3131).
//
// One site still needs it: TestHoldTCPPortKeepsThePortReservedUntilReleased, which
// exercises the helper itself.
func holdTCPPort(t *testing.T) (port int, release func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("finding a free port: %v", err)
	}
	// A leak-guard, not the release point: it only matters if the test Fatals
	// before its own release(). Closing twice is harmless.
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().(*net.TCPAddr).Port, func() { ln.Close() }
}

// composePublishedPort asks the running compose project which host port it actually bound.
// That is the difference between choosing a port and being told one: docker does the
// allocation and the bind as one act, so there is no interval for anything to take the
// number in (cleat#3131).
//
// It reads the project's own record rather than guessing from output text. `docker compose
// port` prints "0.0.0.0:<port>" -- and "[::]:<port>" on hosts with IPv6 enabled -- so the
// port is what follows the LAST colon, and a project that is not running prints nothing.
// Both of those must fail here rather than becoming port 0, which would silently send the
// test at whatever is listening on the wildcard.
func composePublishedPort(t *testing.T, dir string, env []string, service string, containerPort int) int {
	t.Helper()
	cmd := exec.Command("docker", "compose", "port", service, fmt.Sprintf("%d", containerPort))
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("docker compose port %s %d: %v", service, containerPort, err)
	}
	text := strings.TrimSpace(string(out))
	if i := strings.LastIndex(text, ":"); i >= 0 {
		text = text[i+1:]
	}
	port, convErr := strconv.Atoi(text)
	if convErr != nil || port <= 0 {
		t.Fatalf("docker compose port %s %d printed %q, which is not a host port",
			service, containerPort, strings.TrimSpace(string(out)))
	}
	return port
}

// TestHoldTCPPortKeepsThePortReservedUntilReleased asserts the property the helper
// is FOR: while a port is held the kernel will not hand it to anyone else, and
// once released a consumer can bind it.
//
// The first assertion is the load-bearing one and it is a direct observation of
// the state the fix creates -- release-on-return reddens it, which was verified.
// What it buys is stated as a consequence rather than asserted separately: a
// number the kernel will not hand out cannot be handed out TWICE, so two picks
// with the first hold still live cannot collide -- which is the branch of
// cleat#3122 holding closes.
//
// A distinctness assertion ("pick twice, expect different ports") was written
// first and REMOVED, on cleat-review's objection and my own measurement: the
// kernel walks its ephemeral range rather than re-offering the number just freed
// (2000 sequential listen/close draws reused a port zero times on macOS), so that
// assertion stays GREEN through the release-on-return mutation it would exist to
// catch. An assertion over a draw the system almost never takes reports the code
// as correct for reasons that have nothing to do with the code. The construction
// above is the honest form, and this paragraph is here so it is not re-added.
func TestHoldTCPPortKeepsThePortReservedUntilReleased(t *testing.T) {
	port, release := holdTCPPort(t)

	if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
		ln.Close()
		t.Errorf("port %d was still bindable while it was held, so nothing is reserved: "+
			"a second caller -- or a container -- can take it, and two picks can return one "+
			"number, which is cleat#3122", port)
	}

	release()

	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Errorf("port %d was not released by release(): %v", port, err)
		return
	}
	ln.Close()
}

func TestFullstackTemplateRunStartsAWorkflow(t *testing.T) {
	if testing.Short() || cleatBinary == "" {
		t.Skip("needs the cleat binary, which TestMain does not build in short mode")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not available")
	}
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make not available -- the scaffold's own targets need it")
	}

	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}

	root := t.TempDir()
	if out, err := runCleatIn(t, root, "init", "--template", "fullstack", "my-fullstack-app"); err != nil {
		t.Fatalf("cleat init --template fullstack: %v\n%s", err, out)
	}
	proj := filepath.Join(root, "my-fullstack-app")

	// The default image is what a newcomer pulls; the test substitutes it, so pin the default here.
	compose, err := os.ReadFile(filepath.Join(proj, "docker-compose.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(regexp.MustCompile(`\$\{CLEAT_WORKER_IMAGE:-ghcr\.io/cleat-team/cleat-worker:latest\}`).FindAll(compose, -1)); n != 2 {
		t.Fatalf("docker-compose.yml names the published worker image as its default %d times, want 2 (migrate and cleat-worker)", n)
	}

	// The routes the README and the page name must be routes the worker has: `/state` never existed and every
	// poll of it was a 404 (found re-measuring cleat#2067).
	for _, f := range []string{"README.md", "web/index.html", "web/app.js", "main.go"} {
		data, err := os.ReadFile(filepath.Join(proj, f))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "/state") {
			t.Errorf("%s names a /state route; the worker's published-state route is /api/workflows/{id}/query", f)
		}
	}

	// The scaffold ships its own unit tests, and a project's first `go test` is the second thing a newcomer
	// runs. One of them once hung on a durable sleep it never advanced the clock for.
	unit := exec.Command("go", "test", "./...", "-count=1", "-timeout", "120s")
	unit.Dir = proj
	// GOTOOLCHAIN=go1.27.5: the scaffold is a NEWCOMER's project, outside any checkout, so it links the libwasmtime.a the wasmtime-go module ships, which Go 1.27.4
	// alone refused ("disallowed LTO section", wasmtime-go#299) and 1.27.5 links (cleat#4954). Only a checkout gets the prepared one (scripts/wasmtime-archive.sh). So this
	// runs on the Go a newcomer is told to use for it; the repository itself builds with go1.27.5.
	unit.Env = append(os.Environ(), "GOTOOLCHAIN=go1.27.5")
	if out, err := unit.CombinedOutput(); err != nil {
		t.Fatalf("the scaffold's own `go test ./...` fails: %v\n%s", err, out)
	}

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	image := "cleat-template-test-worker:" + suffix
	if out, err := exec.Command("docker", "build", "-t", image, repoRoot).CombinedOutput(); err != nil {
		t.Fatalf("docker build of the repository's Dockerfile: %v\n%s", err, out)
	}
	t.Cleanup(func() { exec.Command("docker", "rmi", "-f", image).Run() })

	// DOCKER PICKS BOTH PORTS AND THE TEST READS THEM BACK, which removes the window rather
	// than narrowing it (cleat#3131). `CLEAT_PG_PORT=0` is not "no port" -- it is an explicit
	// request for the allocation, measured: compose publishes `0.0.0.0:33290` and
	// `docker compose port postgres 5432` reports it back. Nothing is chosen before the bind,
	// so nothing can be taken in between, which is the branch a hold cannot close: on Linux a
	// live hold refuses the consumer's bind outright, so it must be released before `make up`
	// and the gap is inherent (see holdTCPPort's own note).
	//
	// The scaffold is untouched: its template still publishes 5432 and 8080 by default for a
	// newcomer reading the README. This test is setting the same two variables it already
	// substituted, to a value that means "you choose".
	env := append(os.Environ(),
		"PATH="+filepath.Dir(cleatBinary)+string(os.PathListSeparator)+os.Getenv("PATH"),
		"COMPOSE_PROJECT_NAME=cleat-template-test-"+suffix,
		"CLEAT_WORKER_IMAGE="+image,
		"CLEAT_POSTGRES_IMAGE="+sandboxPostgresImage,
		"CLEAT_PG_PORT=0",
		"CLEAT_API_PORT=0",
	)
	runMake := func(target string) (string, error) {
		cmd := exec.Command("make", target)
		cmd.Dir = proj
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	t.Cleanup(func() { runMake("down") }) // `make down` is `docker compose down -v`

	if out, err := runMake("up"); err != nil {
		t.Fatalf("make up: %v\n%s", err, out)
	}
	// READ BACK what docker bound, rather than choosing and hoping. The discovered values go
	// into env, which `runMake` reads at call time, so `make deploy` and `make run` -- which
	// reach postgres and the API by these numbers -- get the real ones.
	pgPort := composePublishedPort(t, proj, env, "postgres", 5432)
	apiPort := composePublishedPort(t, proj, env, "cleat-worker", 8080)
	env = append(env,
		fmt.Sprintf("CLEAT_PG_PORT=%d", pgPort),
		fmt.Sprintf("CLEAT_API_PORT=%d", apiPort),
	)
	t.Logf("docker allocated CLEAT_PG_PORT=%d and CLEAT_API_PORT=%d", pgPort, apiPort)
	base := fmt.Sprintf("http://localhost:%d", apiPort)
	dumpLogs := func() {
		if t.Failed() {
			out, _ := runMake("logs")
			t.Logf("make logs:\n%s", out)
		}
	}
	t.Cleanup(dumpLogs)
	waitForHealthz(t, base+"/healthz")

	// README: "make logs | grep rate-limiter ... You want `rate-limiter: initialized mode=db`", and the API key.
	logs, err := runMake("logs")
	if err != nil {
		t.Fatalf("make logs: %v\n%s", err, logs)
	}
	if !strings.Contains(logs, "rate-limiter: initialized mode=db") {
		t.Errorf("make logs does not show `rate-limiter: initialized mode=db`, which the README tells the reader to look for")
	}
	keyMatch := regexp.MustCompile(`Key:\s+(cleat_sk_[0-9a-f]+)`).FindStringSubmatch(logs)
	if keyMatch == nil {
		t.Fatalf("make logs shows no auto-generated API key, which the README says `make up` prints on first start:\n%s", logs)
	}
	env = append(env, "CLEAT_API_KEY="+keyMatch[1])

	if out, err := runMake("deploy"); err != nil {
		t.Fatalf("make deploy: %v\n%s", err, out)
	} else if !strings.Contains(out, `Deployed workflow "my-fullstack-app"`) {
		// `make deploy` used to exit 0 having deployed nothing.
		t.Fatalf("make deploy exited 0 but did not deploy:\n%s", out)
	}

	out, err := runMake("run")
	if err != nil {
		t.Fatalf("make run: %v\n%s", err, out)
	}
	// `make` echoes each recipe line, so the response is curl's last line.
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	var resp struct {
		ID string `json:"id"`
	}
	if jsonErr := json.Unmarshal([]byte(lines[len(lines)-1]), &resp); jsonErr != nil || resp.ID == "" {
		t.Fatalf("make run's last line is not a run id (%v):\n%s", jsonErr, out)
	}
	t.Logf("started run %s", resp.ID)

	status := pollWorkflowStatus(t, base+"/api/workflows/"+resp.ID, keyMatch[1])
	if status.Status != "done" {
		t.Fatalf("run %s ended %q (error: %q), want done: the README says the first run finishes", resp.ID, status.Status, status.Error)
	}

	// And what a poller reads (the README names this route): the published state, readable after the run has finished.
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, base+"/api/workflows/"+resp.ID+"/query?key=status", nil)
	req.Header.Set("Authorization", "Bearer "+keyMatch[1])
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET state: %v", err)
	}
	body, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != http.StatusOK || !strings.Contains(string(body), "complete") {
		t.Errorf("GET /query?key=status after the run finished = %d %s, want 200 containing \"complete\"", r.StatusCode, body)
	}

	// The page's own path, cleat#2307: `make web` serves web/index.html and the two calls it makes through a
	// same-origin proxy that holds the API key. Everything below is what a browser on that page can do, done
	// without any Authorization header of its own -- so a run that starts and finishes proves the proxy added
	// the key -- plus what it must NOT be able to do.
	driveTheProxy(t, proj, env, keyMatch[1])
}

// discoverProxyAddr reads the scratch proxy's own "proxy listening on" log line to learn the
// address it actually bound -- the same shape startWorkerWithDiscoveredPort reads the worker's,
// and for the same reason: with CLEAT_WEB_PORT=0 the kernel allocates the port and the proxy
// binds it as one act, closing the cross-allocator gap a pre-chosen, held port cannot (cleat#3131).
// It cannot wait on waitForHealthzAt first, because that needs the address to poll.
func discoverProxyAddr(t *testing.T, log *lockedBuffer, within time.Duration) string {
	t.Helper()
	addrRe := regexp.MustCompile(`proxy listening on (\S+)`)
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if m := addrRe.FindStringSubmatch(log.String()); m != nil {
			return m[1]
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("the proxy never logged its bound address within %v -- that is a startup failure, "+
		"not a slow start; its log:\n%s", within, log.String())
	return ""
}

// driveTheProxy runs the scaffold's own `make web` and drives it the way index.html does.
func driveTheProxy(t *testing.T, proj string, env []string, apiKey string) {
	t.Helper()
	// CLEAT_WEB_PORT=0, discovered via discoverProxyAddr below -- see its doc comment.
	webEnv := append(append([]string{}, env...), "CLEAT_WEB_PORT=0")

	// First, no key: it must refuse to start, not start and answer 401 to everything.
	noKey := exec.Command("make", "web")
	noKey.Dir = proj
	noKey.Env = withoutEnv(webEnv, "CLEAT_API_KEY", "CLEAT_API_KEY_FILE")
	if out, err := noKey.CombinedOutput(); err == nil || !strings.Contains(string(out), "no API key") {
		t.Fatalf("`make web` without CLEAT_API_KEY = err %v, want it to fail saying \"no API key\":\n%s", err, out)
	}

	var proxyLog lockedBuffer
	cmd := exec.Command("make", "web")
	cmd.Dir = proj
	cmd.Env = webEnv
	cmd.Stdout, cmd.Stderr = &proxyLog, &proxyLog
	inOwnProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("make web: %v", err)
	}
	t.Cleanup(func() { killProcessGroup(cmd) })
	addr := discoverProxyAddr(t, &proxyLog, 90*time.Second) // `go run` compiles first
	web := "http://" + addr
	waitForHealthzAt(t, web+"/", 90*time.Second, &proxyLog)

	call := func(method, path string, hdr map[string]string, body string) (int, http.Header, string) {
		t.Helper()
		req, _ := http.NewRequestWithContext(context.Background(), method, web+path, strings.NewReader(body))
		for k, v := range hdr {
			if k == "Host" {
				req.Host = v
				continue
			}
			req.Header.Set(k, v)
		}
		resp, err := (&http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}).Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v\n--- proxy log ---\n%s", method, path, err, proxyLog.String())
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(b)
	}
	noKeyIn := func(what string, h http.Header, body string) {
		t.Helper()
		if strings.Contains(body, apiKey) {
			t.Errorf("the API key is in %s's body", what)
		}
		for name, vals := range h {
			for _, v := range vals {
				if strings.Contains(v, apiKey) {
					t.Errorf("the API key is in %s's %s header", what, name)
				}
			}
		}
	}

	// The page, and the calls it makes: start, then poll published state, to `complete`.
	code, hdr, page := call(http.MethodGet, "/", nil, "")
	if code != 200 || !strings.Contains(page, `src="/app.js"`) {
		t.Fatalf("GET / = %d, want the scaffold's page loading /app.js", code)
	}
	noKeyIn("the page", hdr, page)
	if csp := hdr.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "script-src 'unsafe-inline'") {
		t.Errorf("the page is served under %q, want scripts from 'self' only", csp)
	}
	code, hdr, script := call(http.MethodGet, "/app.js", nil, "")
	if code != 200 || !strings.Contains(script, "my-fullstack-app/start") {
		t.Fatalf("GET /app.js = %d, want the page's script", code)
	}
	noKeyIn("the script", hdr, script)
	if strings.Contains(page+script, "http://localhost:8080") {
		t.Error("the page still names the worker's own address; it must call the proxy on its own origin")
	}
	code, hdr, body := call(http.MethodPost, "/api/workflows/my-fullstack-app/start",
		map[string]string{"Content-Type": "application/json", "Idempotency-Key": fmt.Sprintf("proxy-%d", time.Now().UnixNano())},
		`{"input":{"item":"widget","qty":1}}`)
	var started struct {
		ID string `json:"id"`
	}
	if code/100 != 2 || json.Unmarshal([]byte(body), &started) != nil || started.ID == "" {
		t.Fatalf("POST start through the proxy = %d %s, want a run id\n--- proxy log ---\n%s", code, body, proxyLog.String())
	}
	noKeyIn("start", hdr, body)
	var state string
	for deadline := time.Now().Add(45 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
		c, h, b := call(http.MethodGet, "/api/workflows/"+started.ID+"/query?key=status", nil, "")
		noKeyIn("query", h, b)
		var v struct {
			Value string `json:"value"`
		}
		if c == 200 && json.Unmarshal([]byte(b), &v) == nil {
			if state = v.Value; state == "complete" || state == "rejected" {
				break
			}
		}
	}
	if state != "complete" {
		t.Fatalf("through the proxy the run's published state is %q, want complete\n--- proxy log ---\n%s", state, proxyLog.String())
	}

	// What a page must not be able to do. A listed path with an unlisted method (405), an unlisted path (404),
	// and the three ways a request from another site reaches a loopback proxy (403, 415, 421).
	for _, c := range []struct {
		name, method, path string
		hdr                map[string]string
		want               int
	}{
		{"DELETE on the query route", http.MethodDelete, "/api/workflows/" + started.ID + "/query?key=status", nil, 405},
		{"DELETE on the start route", http.MethodDelete, "/api/workflows/my-fullstack-app/start", nil, 405},
		{"DELETE on a run", http.MethodDelete, "/api/workflows/" + started.ID, nil, 404},
		{"a run's full record", http.MethodGet, "/api/workflows/" + started.ID, nil, 404},
		{"another published key", http.MethodGet, "/api/workflows/" + started.ID + "/query?key=secret", nil, 404},
		{"the admin API", http.MethodPost, "/api/admin/drain", map[string]string{"Content-Type": "application/json"}, 404},
		{"another workflow", http.MethodPost, "/api/workflows/other/start", map[string]string{"Content-Type": "application/json"}, 404},
		{"a foreign Origin", http.MethodPost, "/api/workflows/my-fullstack-app/start",
			map[string]string{"Content-Type": "application/json", "Origin": "https://evil.example"}, 403},
		{"a non-JSON body (no preflight in a browser)", http.MethodPost, "/api/workflows/my-fullstack-app/start",
			map[string]string{"Content-Type": "text/plain"}, 415},
		{"a rebinding Host", http.MethodGet, "/", map[string]string{"Host": "rebind.evil.example"}, 421},
	} {
		if code, _, _ := call(c.method, c.path, c.hdr, `{}`); code != c.want {
			t.Errorf("%s: %s %s = %d, want %d", c.name, c.method, c.path, code, c.want)
		}
	}

	// It sends the browser's own credentials nowhere: the proxy, not the caller, authenticates. A call carrying a
	// WRONG Authorization header still works, because the header never reaches the worker.
	if code, _, body := call(http.MethodGet, "/api/workflows/"+started.ID+"/query?key=status",
		map[string]string{"Authorization": "Bearer not-the-key", "Cookie": "sid=1"}, ""); code != 200 {
		t.Errorf("a browser-supplied Authorization changed the result (%d %s); the proxy must ignore it", code, body)
	}

	if strings.Contains(proxyLog.String(), apiKey) {
		t.Errorf("the API key appears in the proxy's own log:\n%s", proxyLog.String())
	}
}

// waitForHealthzAt polls url until it answers 200, dumping the proxy's log if it never does.
func waitForHealthzAt(t *testing.T, url string, within time.Duration, log *lockedBuffer) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
		if resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatalf("the proxy at %s did not answer within %v\n--- proxy log ---\n%s", url, within, log.String())
}

// withoutEnv returns env minus the named variables.
func withoutEnv(env []string, names ...string) []string {
	var out []string
outer:
	for _, kv := range env {
		for _, n := range names {
			if strings.HasPrefix(kv, n+"=") {
				continue outer
			}
		}
		out = append(out, kv)
	}
	return out
}

// lockedBuffer is a bytes.Buffer safe to write from a running process and read from the test.
type lockedBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// pollWorkflowStatus polls a workflow's status endpoint until it reaches a
// terminal status (done, failed, terminated, dead_lettered) or 45s pass.
func pollWorkflowStatus(t *testing.T, url string, bearer ...string) struct {
	Status string `json:"status"`
	Error  string `json:"error"`
} {
	t.Helper()
	var resp struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	terminal := map[string]bool{"done": true, "failed": true, "terminated": true, "dead_lettered": true}
	deadline := time.Now().Add(45 * time.Second)
	client := &http.Client{Timeout: 2 * time.Second}
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
		if len(bearer) > 0 {
			req.Header.Set("Authorization", "Bearer "+bearer[0])
		}
		r, err := client.Do(req)
		if err == nil {
			body, _ := io.ReadAll(r.Body)
			r.Body.Close()
			if r.StatusCode == http.StatusOK {
				if jsonErr := json.Unmarshal(body, &resp); jsonErr == nil && terminal[resp.Status] {
					return resp
				}
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatalf("workflow at %s did not reach a terminal status within 45s (last status: %q)", url, resp.Status)
	return resp
}

// buildWorkerBinaryOnce builds cmd/cleat-worker once per test process and
// returns its path. Not folded into TestMain (vet_test.go): that TestMain is
// shared by every test in this package, and building a second binary there
// would cost every one of them the build time even though only this test
// needs it.
//
// workerBinaryDir is deliberately built with os.MkdirTemp, not t.TempDir().
// This used to use t.TempDir(), on the reasoning (stated here until
// cleat#2109) that per-package test serialization made that "safe" -- it
// does the opposite: t.TempDir()'s cleanup runs via t.Cleanup on the FIRST
// test that calls this, which fires when THAT test returns, and sequential
// execution guarantees every LATER caller runs after that cleanup has
// already deleted the directory. Invisible as long as there was only one
// caller (this file, cleat#1969/#2066); the second one, cleat#2109's live
// Rust test, hit it immediately: "fork/exec .../cleat-worker: no such file
// or directory". Cleaned up in TestMain (vet_test.go), which is what
// actually spans the whole process, rather than left to leak -- matching
// how that same TestMain already handles the `cleat` CLI binary's tmpDir.
var (
	workerBinaryPath  string
	workerBinaryDir   string
	workerBinaryErr   error
	workerBinaryBuilt bool
)

func buildWorkerBinaryOnce(t *testing.T) string {
	t.Helper()
	if workerBinaryBuilt {
		if workerBinaryErr != nil {
			t.Fatalf("cached cleat-worker build failure: %v", workerBinaryErr)
		}
		return workerBinaryPath
	}
	workerBinaryBuilt = true

	// OwnedTempDir, so a run killed during this test does not leave the built worker (about 70 MB) behind: the next run sweeps it (cleat#4234).
	// It is still removed by TestMain (vet_test.go) on a normal run.
	dir, err := testutil.OwnedTempDir("cleat-worker-build-")
	if err != nil {
		workerBinaryErr = err
		t.Fatalf("create temp dir for cleat-worker build: %v", err)
	}
	workerBinaryDir = dir
	bin := filepath.Join(dir, "cleat-worker")
	build := exec.Command("go", "build", "-o", bin, "../cleat-worker")
	build.Dir = "."
	out, buildErr := build.CombinedOutput()
	if buildErr != nil {
		workerBinaryErr = buildErr
		t.Fatalf("build cleat-worker: %v\n%s", buildErr, out)
	}
	workerBinaryPath = bin
	return bin
}

// Use the same pinned PostgreSQL image as the CI database services.
const sandboxPostgresImage = "mirror.gcr.io/library/postgres:16.14@sha256:95206741a5b214807675e14165369d05b93a9cf692223b616d07cca227e74b0b"

// startSandboxPostgres starts a dedicated, disposable PostgreSQL container
// and returns a DSN for it plus the container's name for cleanup. Not
// docker-compose: this test needs exactly one dependency (a database) and
// starting it directly avoids a second tool requirement and the compose
// file's use of a published image this test is not meant to validate.
func startSandboxPostgres(t *testing.T) (dsn, containerName string) {
	t.Helper()
	// A name unique to THIS run (cleat#3510). It used to be "cleat-test-1969-pg-" + t.Name(), removed
	// at the start "in case a prior run leaked one" and again in t.Cleanup, so a second run of the same
	// test on one docker daemon removed the first run's database out from under it, and its own cleanup
	// then removed the second's. Several sessions share one daemon here. The pre-clean is gone with the
	// fixed name: removing a container this run did not create is exactly the hazard. A leaked one is
	// findable by its labels (`docker ps -a --filter label=cleat.test=1969-pg`) and is left for a person
	// to remove.
	containerName = fmt.Sprintf("cleat-test-1969-pg-%s-%d-%x", t.Name(), os.Getpid(), time.Now().UnixNano())

	run := exec.Command("docker", "run", "-d", "--name", containerName,
		"--label", "cleat.test=1969-pg",
		"--label", "cleat.test.pid="+strconv.Itoa(os.Getpid()),
		"-e", "POSTGRES_USER=cleat",
		"-e", "POSTGRES_PASSWORD=cleat",
		"-e", "POSTGRES_DB=cleat",
		"-p", "0:5432", // let docker pick a free host port
		sandboxPostgresImage,
	)
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("docker run postgres: %v\n%s", err, out)
	}
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", "-v", containerName).Run() })

	portOut, err := exec.Command("docker", "port", containerName, "5432/tcp").Output()
	if err != nil {
		t.Fatalf("docker port: %v", err)
	}
	hostPort := strings.TrimSpace(string(portOut))
	if i := strings.LastIndex(hostPort, ":"); i >= 0 {
		hostPort = hostPort[i+1:]
	}
	if hostPort == "" {
		t.Fatalf("could not determine published port from %q", string(portOut))
	}

	dsn = "postgres://cleat:cleat@localhost:" + hostPort + "/cleat?sslmode=disable"

	// The official postgres image starts twice: once to run initdb, then it
	// shuts down and restarts for real. pg_isready can answer success during
	// the first instance -- confirmed by running both checks side by side
	// against a fresh container, where pg_isready already reports success
	// with only ONE "ready to accept connections" log line present. A client
	// that connects in that window gets the second startup's shutdown, which
	// reads back as "connection reset by peer" -- exactly what the worker
	// logged when this test failed in CI (fast enough locally not to lose the
	// race, slow enough on a loaded runner to lose it). Wait for the log line
	// twice, not just once, before trusting pg_isready at all.
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		logs, _ := exec.Command("docker", "logs", containerName).CombinedOutput()
		readyCount := strings.Count(string(logs), "database system is ready to accept connections")
		if readyCount >= 2 {
			if err := exec.Command("docker", "exec", containerName, "pg_isready", "-U", "cleat").Run(); err == nil {
				return dsn, containerName
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("postgres did not become ready within 60s")
	return "", ""
}

// waitForHealthz polls url until it answers 200 or the deadline passes.
func waitForHealthz(t *testing.T, url string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	client := &http.Client{Timeout: 2 * time.Second}
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatalf("worker at %s did not become healthy within 30s", url)
}

// startLiveTestWorker starts cleat-worker with `--api-addr 127.0.0.1:0` -- so the
// kernel allocates the port and the worker binds it as ONE act -- and reads the bound port
// back from the worker's own "HTTP API listening" log line. That closes the cross-allocator
// race holdTCPPort cannot: nothing can take the number between the allocation and the bind,
// because the allocator and the consumer are the same process (cleat#3131).
//
// It returns the base URL built from the ADDRESS the worker logged, NOT from "localhost":
// the worker logs `127.0.0.1:<port>`, and substituting "localhost" here would resolve ::1
// first and trade a port race for a family mismatch -- the ::1-vs-IPv4 hazard ci.yml's
// Test Go steps call out. The log carries the bound address only because of cleat#3136
// (fixed in #3137); before that it carried the configured `:0`.
//
// The caller owns the returned cmd and must kill it -- the sites below install a t.Cleanup.
// The worker's output is captured so a startup failure can be PRINTED rather than read as a
// slow start: "never logged an address" and "still coming up" would otherwise be identical.
// It takes the working directory and any extra flags, and returns the worker's captured log so a
// test can print it on failure. The three entry-point live tests use it with --migrate-on-start and
// --require-auth=false; before cleat#3510 each hard-coded :8080, so two runs on one host collided.
func startLiveTestWorker(t *testing.T, workerBin, dsn, dir string, extraArgs ...string) (base string, cmd *exec.Cmd, log *lockedBuffer) {
	t.Helper()
	log = &lockedBuffer{}
	cmd = exec.Command(workerBin, append([]string{"--db", dsn, "--api-addr", "127.0.0.1:0"}, extraArgs...)...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatalf("start cleat-worker: %v", err)
	}
	addrRe := regexp.MustCompile(`"addr":"(127\.0\.0\.1:[0-9]+)"`)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		for _, line := range strings.Split(log.String(), "\n") {
			// Only the API-listening record: the same worker also logs "pprof
			// listening" and "internal holds listening" with their own addr fields.
			if !strings.Contains(line, "HTTP API listening") {
				continue
			}
			if m := addrRe.FindStringSubmatch(line); m != nil {
				return "http://" + m[1], cmd, log
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	// The caller never receives cmd on this path, so it cannot install the kill the sites below do.
	cmd.Process.Kill()
	cmd.Wait()
	t.Fatalf("cleat-worker never logged its bound API address within 30s -- that is a startup "+
		"failure, not a slow start; its log:\n%s", log.String())
	return "", cmd, log
}

// startWorkerWithDiscoveredPort is startLiveTestWorker with no working directory, no extra flags and
// the log discarded by the caller.
func startWorkerWithDiscoveredPort(t *testing.T, workerBin, dsn string) (base string, cmd *exec.Cmd) {
	t.Helper()
	base, cmd, _ = startLiveTestWorker(t, workerBin, dsn, "")
	return base, cmd
}
