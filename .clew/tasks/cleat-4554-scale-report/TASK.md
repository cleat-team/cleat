cleat#4554: the release check — idle long-lived runs with p99 update latency (Go and Python), MEASURED and reported; a report, not a gate

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits a new release-check test/benchmark (wherever the repository's release checks live: READ `ls scripts/ tests/ docs/ | grep -i release` and follow the closest convention), a fixture workflow per language, and one report document. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It must not run beside another task that starts database containers for tests: it runs ONE PostgreSQL container and two local workers; the machine allows two database task containers.**

## The issue and the owner's decision

**cleat#4554.** A "one run per business object" app keeps every open object as a live run, so the OPEN COUNT sets latency. Measured on the prior-auth app: 8 open requests saturated a worker with 1 s slices; 419 open runs with 30 s slices missed a 20 s update timeout; a used stack failed 13 reads and 53 barriers. **The owner decided (2026-12-04): the numbers are accepted; proceed with the release check as scoped: Go and Python, measure first, take the ceiling from the measured number plus margin, and report it — a report, not a gate.**

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4554` on a line of its own, whose body says "Closes nothing."** (a maintainer closes it when the report is accepted).

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**Estimate the total in the plan.** **This task measures; it must be BOUNDED: start at N = 1,000 idle runs per language; run N = 10,000 ONLY if disk is ≥ 55 GiB and load is quiet, and say what you measured. A run that would exceed the machine's headroom is stopped and marked UNMEASURED with the reading.**

**What to build:**
1. **The scale harness**: N long-lived runs (Go fixture and Python fixture: a long wait as the definition) suspended in a long wait; then a steady trickle of updates; measure p50 and p99 time-to-settled-promise and worker CPU at idle. READ the repository's existing load/scale conventions first (a script or a test; follow the closest).
2. **The wake-up cost, separately per language**: instantiate plus replay-to-the-wait-point for a Python component (a componentize-py build — the fixture's build is part of the setup) and for Go; report the two numbers side by side.
3. **The ceiling**: measured p99 + a stated margin, written into the report as the profile's acceptance bar (the owner's words: a report, not a gate — nothing fails CI on it; say so).
4. **The report document** (docs/performance/ or wherever release numbers live — READ before choosing): the method (N, slice length, update rate, stack shape), the numbers with their machine and date, the ceiling and its margin, what is UNMEASURED (e.g. N = 10,000 if not run), and the #4511 dependency (idle runs must not poll once it is fixed: state which behaviour was measured).
5. **Containers and cleanup**: ONE PostgreSQL container (ephemeral port, `docker rm -f -v`, the PR says what you created and that it is gone); the workers are LOCAL processes you start and stop by pid; **never `pkill -f`**, never touch another task's container. Disk gate: do not start below 55 GiB; stop and remove everything if it falls below 50.

## Acceptance

- What the task below asks for is built, or the PR says which part is not, and why.
- Tests that fail without the change and pass with it. Show that they fail: revert the fix, or disable
  the new arm, and name the test that went red and why (a red for an unrelated reason proves nothing).
- The Go modules you touched build, vet and test; for `dashboard/`, its tests and build pass.
- The PR body says what you ran, with each command and its summary line, and labels each claim
  measured, derived or read from the code.
- **Nothing here is promoted or deployed.** Live checks are operator steps after a promotion; list them.

CONTRACT.md is binding and wins where this file and it disagree.

- **Changelog:** a change users or operators can see adds one fragment, `changelog.d/<task id>.md`, as `changelog.d/README.md` says. Never edit `CHANGELOG.md`: it changes only at a release.

## Every task

- **No task changes the settings of `cleat-team/clew`**, **and no task touches
  `cleat-team/clew-public-feedback`** at all.
- **The session's PAT can't push `.github/workflows/`.**
- **clew-service stores no sensitive content.** Don't add a stored field that holds content.
- **No node waits on a deploy or an agent release.** Live checks are operator steps after promotion,
  listed in the PR.
- Fetch git refs without `--depth` (#547).
- **This machine is shared.**
  - Never run `go clean -cache` or `-modcache` or any prune.
  - Never delete outside your worktree and your own temp directories.
  - Never stop or remove containers or VMs you didn't create.
  - **Never connect to `ws-cleat-*` containers** (cleat's own test databases).
  - **Don't run `deploy/staging.sh`.** If the change needs a staging proof, say what it is under
    "Operator steps" in the PR.
  - **Before heavy work** (a full build, a test run, starting containers), check that
    `/Users/Shared/localssd/rcownie/DISK-LOW` does not exist. An hourly job writes it below 30 GB free.
    If it exists, don't start the work: stop, and say in your result that the machine is low on disk.
  - Containers you start for tests publish to ephemeral host ports (`-p 127.0.0.1::5432`, or
    testcontainers' random ports), never a fixed one, and you remove them when you finish.
  - **Start at most one database container at a time, PostgreSQL only** (the disk and the Docker VM are shared).
  - **Remove every container you create with `docker rm -f -v`** (the `-v` removes its anonymous volumes,
    which otherwise stay behind and fill the disk), also after a failed run, and say in your PR body what you
    created (names, images) and that each is gone.
