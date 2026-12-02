cleat#4535: re-replay of a failed run: four measured cases as permanent chaos tests (test-only; no engine change)

A failed run can be sent back with `re-replay`, and in two measured shapes it fails again on its own audit row. Nobody has measured what happens to a run that failed after its guest ran, which is what the operation is for. This task measures four such cases on PostgreSQL, keeps them as chaos tests, and posts the numbers. It changes no product code.

## For this task

**Deliverable: one test-only PR to `develop`** (`Refs #4535`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4535" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails) **and one comment on issue #4535 with the measurement.** The tests go in `tests/chaos` under the build tags `chaos timing`, as their neighbours (`a_held_signal_wait_resumes_no_later_than_a_suspended_one_timing_test.go` is the closest in shape), so Tier 1 never runs them. **No engine, store, SDK or worker file changes: this task measures; it does not fix.**

**The issue (read it first, with its three comments):** https://github.com/cleat-team/cleat/issues/4535. `POST /api/admin/instances/<id>/re-replay` on a `failed` run appends an `admin_action` audit row to the run's history, and the replay then meets that row where the guest's next call records. It was measured in two shapes (`call, await_signals 1h, call` and `call, sleep 4s, call`) on PostgreSQL, and it was measured to complete in a third (a loop of two updates in one `AwaitSignals`). **How the run was brought to `failed` in the issue was a test device (one stored checksum corrupted, then restored), not a failure of the guest.** The issue says: it was NOT shown what happens to a run that failed AFTER its guest ran, "the usual use of the operation". **That is what this task measures.**

**Four cases, each a permanent test in `tests/chaos` on PostgreSQL, black box (a real `cleat-worker` subprocess started with `--enable-admin-api`, a real database, the recording service of the harness).** Read `tests/chaos/README.md`, `env_test.go` and `chaos_test.go` first: they give the helpers you reuse (`newEnv`, `deploy`, `startWorker`, `freeLoopbackAddr`, `apiKey`, `signalOverHTTP`, `scriptInput`, `startRun`, `parkedNow`, `awaitStatus`) and the script guest (`testdata/chaosscript`, a JSON list of operations: `call`, `call_retry`, `side_effect`, `sleep`, `defer`, an await op). **A helper's signature may differ from what you expect: read it.** The database address comes from `CLEAT_CRASH_DB`, as the README says.

**The admin call, for every case:** read the run's lease generation (`SELECT generation FROM workflow_leases WHERE id = $1`), then `POST http://<api-addr>/api/admin/instances/<run>/re-replay` with the headers `Authorization: Bearer <key>`, `Content-Type: application/json` and `X-Confirm: re-replay`, and the body `{"generation": <that generation>}`. A 200 `queued_for_replay` means it was accepted; the run is then claimed again. `force-fail` is the same call with `X-Confirm: force-fail` (read `cmd/cleat-worker/api_admin.go` for the exact route and body of each).

- **A3d, the known-positive, FIRST (the issue's device).** Park a run in `call A, await_signals 1 h, call B` and, separately, one in `call A, sleep 4 s, call B`. Precondition for each: call A reached the recording service AND the run is parked in the store (`parkedNow`), else the test says `UNMEASURED` and fails. While parked, save the TRUE checksum of the last `event_history` row, replace it with a wrong one (`UPDATE event_history SET checksum = 'not-the-checksum' WHERE workflow_id = $1 AND step = <the last row's step>`), wake the run (a signal over HTTP, or let the sleep end), and wait for status `failed` (`checksum verification failed`; the guest never ran: the recording service saw only call A). Then restore the true checksum, and re-replay. **Expected on `develop` (the issue's measurement; yours is the one that counts): the run fails again with `replay divergence at step N: expected call, got admin_action`.** If it does not reproduce on your head, **the other three cases measure on a moved base: say so first in the PR body and the comment.**
- **A3a, a run that failed on a recorded call error, after calls A and B.** Script `call A, call B, <a call whose error is recorded and not retried to success>, call D` (read the script guest and the service stub to find the operation shape that records a call's error and ends the run `failed`; `call_retry` with its attempts exhausted by `fail` is the likely one; **say in the PR which operations you used and why**). Precondition: the run reached `failed` through that error with A and B performed once each. Then make the service answer the failing call correctly from now on, and re-replay. Record, for the run: the status it reaches, its `error_msg`, the history rows before and after (step, event type, the operation), and how many times the recording service saw each of A, B, the failing call and D. **A and B must not be performed again; if they are, that is the finding.**
- **A3b, an administrator's `force-fail` while the run is suspended in an await, then re-replay.** Script `call A, await_signals 1 h, call B`, parked. `force-fail` it (the run goes `failed`, with the audit row of that action), then re-replay, then deliver the signal. Record the same things as A3a, and what the await answers (the signal, or a timeout that never happened: the `MISS` branch of the script, as in the issue's first table).
- **A3c, a call that exceeds `--wasm-wall-clock-ceiling` and ends the run mid-call, then re-replay.** Start the worker with a short ceiling (read the flag's help: it must be at least `--wasm-instance-timeout`) and a script whose second call the service delays beyond it (the op's `Delay`). **Hard precondition: the run failed at the ceiling with the call IN FLIGHT, that is, its history holds the call's recorded intent without its result** (read the history rows to show it; a run whose calls were all already recorded when the ceiling fired does not meet it). **If the precondition is not met, the case reports UNMEASURED and says why; it does not go on to re-replay as if it were.** The embedded starting point does NOT check this precondition: yours must. `ReReplay` (`engine/admin_ops.go`) has a branch for a history with an unresolved ambiguous call (`isPendingIntent`). **Whether this case reaches it has not been run: record exactly what happens** (the HTTP status and message, or the acceptance and the run's outcome). If the request is refused with a message that names a step to resolve, then also do what the message says (resolve the step) and re-replay again, and record that too.

**A starting point that ran once** (cases A3a to A3c; read the harness helpers it calls, **rewrite it in the repository's test style**, keep the four-case table, three repetitions each, and make the tests assert what they measure; it logs and does not assert, its history query guesses column names, and helper signatures may have moved):

```go
//go:build chaos && timing

package chaos

// A starting point for cases A3a-A3c of cleat#4535 (A3d is the issue's checksum device, written separately). Every row prints its preconditions
// (status, generation, history rows before and after, error_msg, calls seen) and says UNMEASURED, with the reason, when it could not reach the
// state it measures. This version logs and does not assert: the committed tests assert what they measure.

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func a3Rows(t *testing.T, env *env, run string) []string {
	rs, err := env.db.Query(`SELECT step, event_type, coalesce(operation,''), coalesce(error,'') FROM event_history WHERE workflow_id = $1 ORDER BY step`, run)
	if err != nil {
		// the column list is a guess about the schema: say so rather than print nothing
		return []string{"UNREADABLE: " + err.Error()}
	}
	defer rs.Close()
	var out []string
	for rs.Next() {
		var step int
		var typ, op, em string
		if err := rs.Scan(&step, &typ, &op, &em); err != nil {
			return []string{"UNREADABLE: " + err.Error()}
		}
		out = append(out, fmt.Sprintf("%d:%s/%s%s", step, typ, op, map[bool]string{true: "(err)", false: ""}[em != ""]))
	}
	return out
}

func a3Post(t *testing.T, addr, key, path, confirm, body string) (int, string) {
	req, _ := http.NewRequest(http.MethodPost, "http://"+addr+path, bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	if confirm != "" {
		req.Header.Set("X-Confirm", confirm)
	}
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return 0, "request error: " + err.Error()
	}
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, strings.TrimSpace(buf.String())
}

// a3Row runs one shape. failIt takes the run to a settled non-done state and returns what it did; it reports UNMEASURED by returning ok=false.
func a3Row(t *testing.T, name string, ops []op, workerExtra []string, parkFirst bool, failIt func(env *env, run, addr, key string) (ok bool, how string)) {
	env := newEnv(t)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	queue := "chaos-" + strings.ToLower(name) + "-" + suffix
	addr := freeLoopbackAddr(t)
	deploy(t, env.db, env.wasm, queue)
	args := append([]string{"--api-addr", addr, "--resident-max-runs", "0", "--enable-admin-api"}, workerExtra...)
	w := startWorker(t, env.bin, queue, env.svc.srv.URL, args...)
	key := apiKey(t, env.bin)
	run := "chaos-" + strings.ToLower(name) + "-" + suffix
	startRun(t, env.db, run, scriptInput(run, scenario{name, ops, nil}), queue)

	if parkFirst {
		parked := false
		for d := time.Now().Add(30 * time.Second); time.Now().Before(d); time.Sleep(100 * time.Millisecond) {
			sawA := false
			for _, r := range env.svc.requestsOf(run) {
				if r.Op == "A" && !r.Failed {
					sawA = true
				}
			}
			if sawA && parkedNow(env.db, run) {
				parked = true
				break
			}
		}
		if !parked {
			t.Fatalf("%s UNMEASURED: the run never parked
%s", name, w.output())
		}
	}
	ok, how := failIt(env, run, addr, key)
	status, msg, _, settled := awaitStatus(env.db, run, 60*time.Second, func(s string) bool { return s == "failed" || s == "terminated" || s == "dead_lettered" || s == "done" })
	t.Logf("%s PRECONDITION: how=%q reached=%v settled=%v status=%s error_msg=%.300q", name, how, ok, settled, status, msg)
	t.Logf("%s lease before re-replay: %s", name, leaseLine(t, env, run))
	t.Logf("%s history before: %v", name, a3Rows(t, env, run))
	t.Logf("%s calls seen before: %v", name, opsOf(env, run))
	if !ok || !settled || status == "done" {
		t.Fatalf("%s UNMEASURED: the run did not reach a settled non-done state by the stated means (reached=%v settled=%v status=%s)
%s", name, ok, settled, status, w.output())
	}
	var gen int64
	if err := env.db.QueryRow(`SELECT generation FROM workflow_leases WHERE id = $1`, run).Scan(&gen); err != nil {
		t.Fatalf("%s UNMEASURED: reading the generation: %v", name, err)
	}
	code, body := a3Post(t, addr, key, "/api/admin/instances/"+run+"/re-replay", "re-replay", fmt.Sprintf(`{"generation":%d}`, gen))
	t.Logf("%s RE-REPLAY: generation=%d HTTP %d body=%s", name, gen, code, body)
	if code != 200 {
		t.Logf("%s result: re-replay REFUSED or errored (no audit row written if refused); history after: %v", name, a3Rows(t, env, run))
		return
	}
	status3, msg3, result3, ok3 := awaitStatus(env.db, run, 40*time.Second, func(s string) bool { return s == "done" || s == "failed" })
	t.Logf("%s AFTER: settled=%v status=%s result=%.200q error_msg=%.400q", name, ok3, status3, result3, msg3)
	t.Logf("%s history after: %v", name, a3Rows(t, env, run))
	t.Logf("%s calls seen after: %v", name, opsOf(env, run))
	for _, l := range strings.Split(w.output(), "
") {
		if strings.Contains(l, "re-replay") || strings.Contains(l, "execution error") || strings.Contains(l, "divergence") {
			t.Logf("%s worker log: %.300s", name, l)
		}
	}
}

// A3a: the run fails on a RECORDED call error (the retry policy gives up).
func TestA3aRecordedCallError(t *testing.T) {
	a3Row(t, "a3a", []op{{Op: "call", Name: "A"}, {Op: "call", Name: "B"}, {Op: "call_retry", Name: "C", Attempts: 2, Fail: 5}, {Op: "call", Name: "D"}}, nil, false,
		func(env *env, run, addr, key string) (bool, string) { return true, "service fails C's first 5 requests; retry gives up after 2" })
}

// A3b: the operator force-fails a run suspended in a wait, then re-replays it. History: [A, await_signals, admin_action(force-fail)] + admin_action(re-replay).
func TestA3bForceFailedWhileSuspended(t *testing.T) {
	a3Row(t, "a3b", []op{{Op: "call", Name: "A"}, {Op: "await_signal", Name: "go", Ms: 3_600_000, Hit: "HIT", Miss: "MISS"}, {Op: "call", Name: "B"}}, nil, true,
		func(env *env, run, addr, key string) (bool, string) {
			var gen int64
			if err := env.db.QueryRow(`SELECT generation FROM workflow_leases WHERE id = $1`, run).Scan(&gen); err != nil {
				return false, "reading generation: " + err.Error()
			}
			code, body := a3Post(t, addr, key, "/api/admin/instances/"+run+"/force-fail", "force-fail", fmt.Sprintf(`{"generation":%d,"error_message":"a3b operator force-fail"}`, gen))
			return code == 200, fmt.Sprintf("POST force-fail generation=%d -> HTTP %d %s", gen, code, body)
		})
}

// A3c: the wall-clock ceiling stops a run blocked in a 40 s service call.
func TestA3cWallClockCeilingInASlowCall(t *testing.T) {
	a3Row(t, "a3c", []op{{Op: "call", Name: "A"}, {Op: "call", Name: "SLOW", Delay: 40000}, {Op: "call", Name: "D"}}, []string{"--wasm-wall-clock-ceiling", "5s"}, false,
		func(env *env, run, addr, key string) (bool, string) { return true, "SLOW call (40 s) under --wasm-wall-clock-ceiling 5s" })
}
```

**For each case, three repetitions, and a table** (case, repetition, precondition met yes or no, the admin call's HTTP status and body, the run's final status, `error_msg`, the calls the recording service saw, the history before and after). **Each test asserts what you measured on this head** (its status, its message, its counts) so that the engine fix for #4535 changes it deliberately, and carries a comment saying exactly that: "pins the behaviour measured on <sha>; the fix for #4535 changes this expectation". **A test that asserts a failure persists is a characterization, not an endorsement: name it so.** A case whose result differs between repetitions is reported with all three, not summarised.

**What the PR body and the issue comment must say** (the same table in both; if your token cannot post an issue comment, say so in the PR body and put the table there, and a maintainer posts it): the base sha; the commands and the container; the table; for each case whether the issue's failure (`expected call, got admin_action`) appears, and where in the history the audit row sat; **what the four cases do NOT cover (MySQL, SQL Server, a held run, any shape not listed)**; and, **labelled READ, not measured, what these results imply for the "usual use" claim**, if they imply anything.

**Before the first push:** the whole-package guards that apply to a new test file (`scripts/check-skips.sh` and the tree-scanning guards, the pinned lint), and, for tests written for one dialect, the repository's skip-ledger rule (read it; the neighbours' tags decide whether a fragment is needed) with what the guards printed. The tests are PostgreSQL only: **MySQL and SQL Server are not run here, and the PR says so.**

**Out of scope:**
- any change to the engine, a store, the admin API, `re-replay`'s behaviour or the audit row (the fix is a later change, designed after these numbers);
- MySQL and SQL Server, held runs, and any other history shape;
- the #4539 wait-for-event defect and its poll behaviour;
- the engine-level differential test and the other tests of a fix (a later task's).

**Which files:** the new `tests/chaos/*_test.go` file(s) (and a helper file if the cases share one), a skip-ledger fragment only if the guards require it, and nothing else.

## Acceptance

- The change the task describes is made, and **nothing else**: the PR says which files it touched and why each is needed.
- Each new test is shown **red on the code before your change and green after**: name the test, the command, and the failing line you saw. A red for an unrelated reason proves nothing.
- Every claim in the PR body is READ, MEASURED or UNMEASURED, with its place or command.
- The pre-push guards above were run, and the PR body lists each with its result line.
- Every container you started is gone (`docker ps -a` shows none of yours), and the PR body says so.

CONTRACT.md is binding and wins where this file and it disagree.

## Every task in this repository

- **Read `CLAUDE.md` first, and its section "Rules every PR follows (including clew tasks)" in full.** It is binding. In short:
  - the repository is public: no internal paths, no commercial or strategy words, no exploitation detail, no names of people or internal sessions;
  - every claim is labelled (below);
  - a user-visible change needs a `changelog.d` fragment, anything else a `no-changelog: <reason>` line.
- **Develop only.** The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.
- **This machine is shared.** Never run `go clean -cache`, `-modcache` or any prune. Never touch a container you did not create, and never a `ws1-*`, `ws-cleat-*` or `wt*` container. **Start at most one database container at a time, PostgreSQL only,** name it `cleat-<this task id>-<random>`, and remove it with `docker rm -f -v` when you are done, and on every exit path. **Disk gate: do not start the container if free disk is below 55 GiB** (read it with `df -k /System/Volumes/Data`), **and if it falls below 50 GiB while the container runs, remove the container and stop**, and say so in the PR body. Say in the PR body what you created and that you removed it. No MySQL or SQL Server container, no matter what a test would like.
- No `.github/workflows/` edit: the token can't push one.
- Commits keep their `Signed-off-by` line. Add no other trailer.

## How claims are marked, and how the review treats an unmarked one

Every statement in the PR body, in a code comment you add, and in a test's name or comment that says what the system does is labelled one of:

- **READ**: you read it in the code at the head you branched from, and you name the file and the function or line;
- **MEASURED**: you ran it, and you say the date, the command, and what it printed (the failing line, then the passing line);
- **UNMEASURED**: you did not run it, and you say what would measure it.

**A claim without one of these labels is a BLOCKER in review.** So is a MEASURED that names no command, and a READ that names no place. A "the test fails without the fix" that you did not see fail is UNMEASURED, not MEASURED.

## How the review gate works, so you can finish in one round

Two reviewers read the PR. A round loops back to you only when any reviewer raises a **BLOCKER**, or when the reviewers together raise **more than 3 SHOULD_FIX**. Up to 3 SHOULD_FIX pass and are carried forward. A task that is still blocked after 3 rounds is escalated to a person and stops. So: fix **every** BLOCKER in the round it is raised, with the change the reviewer asked for or with an argument the reviewer can check, and do not leave more than 3 SHOULD_FIX open. Do not answer a BLOCKER with a longer explanation of the same unmarked claim.

## Run these before the FIRST push

CI scans the whole tree, and a targeted `go test` does not. Before the first push, run all of these on your branch and put each command and its result line in the PR body:

1. `scripts/ci-check.sh`;
2. `scripts/check-plan-references.py --self-test` and `scripts/check-plan-references.py` (the Lint job's "Plan cross-reference guard"; a document or comment that names a file, test or section that does not exist fails it);
3. `scripts/check-skips.sh`, `scripts/check-skip-budget.sh` and `scripts/check-test-only-code.sh`;
4. the repository's pinned lint, at the version the Lint job pins (read it from the job);
5. every package whose test files you touched, whole (`go test ./<pkg>/ -count=1`), not only `-run` of your new test;
6. **for any test that ranges over `registeredBackends` or is written for one dialect:** run it once per dialect that you can run **with only that dialect's DSN set**, read the skip names it prints, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit. A test that skips in the multi-database job skips there for a reason you must name.

A guard you could not run is UNMEASURED: say so, and say why.

