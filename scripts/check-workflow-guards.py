#!/usr/bin/env python3
"""Structural guards over .github/workflows/, run by the Lint job.

Ten checks, each catching a *class* of defect that has already cost this repo
a session to find one instance of by hand:

  1. Every context in .github/required-checks.txt resolves to a job that
     exists.  A context naming a job that is gone blocks every PR forever.
  2. No job whose display name is a required context carries job-level
     `continue-on-error`.  A required check that cannot report failure is the
     shape of #370 and #373.
  3. No `services:` image uses a floating tag.  #377's shape: a required check
     running on whatever the registry served that morning.
  4. Every `--filter ancestor=<ref>` names a reference that is also a
     `services.*.image` in the same file.  Pinning `image:` alone silently
     breaks the lookup, because the filter matches on the pull reference.
  5. Every `mssql/server` service sets `MSSQL_MEMORY_LIMIT_MB`.  SQL Server on
     Linux sizes its buffer pool to 80% of VISIBLE host memory by default,
     with no awareness that it shares a runner with Postgres, MySQL and
     whatever else the job also starts (cleat#2101).  A service missing the
     cap does not fail loudly -- it runs fine alone and contends for memory
     only once the runner is busy.
  6. No `run:` or `actions/github-script` `script:` in a workflow triggered by
     one of PRIVILEGED_TRIGGERS (`workflow_run`, `pull_request_target`,
     `issue_comment`, `issues`, `pull_request_review`,
     `pull_request_review_comment`, `discussion`, `discussion_comment`)
     splices ANY `${{ }}` expression directly into its text, unless that
     expression is one of a short safe list (SAFE_EXPRESSION_BODIES:
     github.sha/run_id/run_attempt/repository/workflow, runner.*).  Every one
     of those triggers can execute in the base repository's trusted context on
     content authored by someone who is not a committer, so a spliced
     expression becomes part of the shell or script TEXT itself before
     anything parses it -- not data handed to an already-running program.
     cleat#2150 found exactly this shape in review (`workflow_run`'s
     `head_branch`, a fork-controlled string, headed for a `run:` block) and
     #2309 fixed it by routing everything through `env:` instead. This is an
     ALLOWLIST rather than a denylist of dangerous patterns on purpose: this
     guard's own first version denylisted four named shapes and cleat-review
     broke it with a fifth on the guard's own PR -- `${{ env.X }}` where X was
     itself assigned from event data one step earlier, which is still a
     YAML-level splice into the run: text and not a shell variable read
     despite looking like the fix. See SAFE_EXPRESSION_BODIES' doc comment for
     the rest. cleat#2310.
  7. A PyPI publish gated by required reviewers pauses with the distributions
     ALREADY BUILT.  `environment:` gates a JOB, so if the job carrying it also
     builds, the pause lands before checkout and approving means "run the build
     and publish" -- there is then no instant at which an artifact exists and
     the upload has not happened, and nothing to inspect before approving.
     publish-pypi.yml had exactly that shape (one job, `environment: pypi` at
     job level, `python -m build` at step 3 of 4) until 2026-09-26. The guard
     requires a `build` job that uploads the distributions and a `publish` job
     that `needs:` it, downloads them, and carries `environment: pypi`; it also
     holds `id-token: write` to that job alone (the builder runs `pip install
     build`, i.e. code fetched from PyPI) and keeps the tag-vs-pyproject guard
     in a job with no environment, so it still refuses BEFORE the approval
     (cleat#2127's acceptance).
  8. Every step in ci.yml's `lint` job carries the fail-fast-safe shape #2896
     gave it (cleat#2895/#2902).  GitHub stops a job at its first failing step,
     so this job -- which runs ~50 guards -- wraps each one's `run:` so an
     internal failure is recorded into $LINT_FAILURES_FILE rather than failing
     the STEP, with `if: always()` (or `always() && (...)`) so a step is only
     ever skipped by its OWN condition, never by an earlier step's result. A
     third party adding a new guard step and forgetting either half silently
     reintroduces the exact cascade #2895 was filed to fix, for every guard
     added after it -- and the job reads green unless the new step itself
     happens to fail, which is precisely the failure mode #2896 shipped
     without a test for (flagged by the coordinator while #2896 was in the
     merge queue; #2909 landing a correctly-wrapped step three hours later is
     the known-positive this guard is checked against). Checked: `actions/
     checkout@*` is exempt from both; a `uses:`-only step (Setup Go/Python/
     Rust -- nothing to wrap) needs `if: always()` only; "Aggregate guard
     results" must exist, be the job's LAST step, carry `if: always()`, and is
     the one step exempt from the wrapper (it IS the thing the wrapper
     reports to); every other step needs `if: always()`-or-`always() &&`-form
     AND its `run:` wrapped in `bash -e <<'DELIM' ... DELIM || echo "<name>"
     >> "$LINT_FAILURES_FILE"`, where `<name>` must equal that step's own
     `name:` verbatim -- a mismatched name would misattribute which guard
     failed to the next reader.
  10. Every MySQL `services:` container declares a `--health-start-period`.  A
     start period is the only health option that stops boot-time failures
     counting at all; retries merely lengthen the window a boot must finish
     inside.  `mysql:8.4` starts a server twice (initialize, then run) and took
     55s to be ready AFTER ITS CONTAINER STARTED -- 68s from creation, which is
     the number a job log shows first -- against a 50s budget counted from that
     same start, which failed a required Tier-1 job in "Initialize containers"
     with no test
     run (cleat#3936).  The guard requires the start period and a 60s floor; it
     does not police the retry count, because 60s plus the existing retries
     already exceeds the measured boot.
  11. The skip scripts that JUDGE a run are the BASE commit's, not the PR's
     (cleat#5345). check-skip-budget.sh and check-skips.sh read their ledger
     and baseline from their own location, so a PR that loosened either would
     pass its own check. Every job that runs one stages the base commit's copy
     over the PR's path first (a composite action, or an in-step copy where the
     job already holds a `trusted` checkout), with the `if` of the step it
     serves and a fail-closed order; the action itself is checked too. The
     `--self-test` runs stay on the PR's copy: that is what tests a change.

Design note, since it is the whole point of the exercise: this script FAILS on
anything it cannot analyse rather than passing.  A matrix it cannot expand, an
expression it cannot resolve, a workflow it cannot parse -- all are errors.  A
guard that quietly skips the case it does not understand is the thing it was
written to prevent.

Usage:
    scripts/check-workflow-guards.py                       # all ten guards
    scripts/check-workflow-guards.py --verify-against-api  # needs an admin token
    scripts/check-workflow-guards.py --self-test            # known-positive/negative pairs
"""

from __future__ import annotations

import argparse
import ast
import glob
import itertools
import json
import os
import re
import subprocess
import sys

import yaml

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "lib"))
from workflow_on import triggers_from_doc  # noqa: E402

WORKFLOW_GLOB = (".github/workflows/*.yml", ".github/workflows/*.yaml")
REQUIRED_CHECKS_FILE = ".github/required-checks.txt"
BRANCH = "develop"

# `${{ matrix.go-version }}` or `${{ matrix.package.name }}`
MATRIX_REF = re.compile(r"\$\{\{\s*matrix\.([A-Za-z0-9_.\-]+)\s*\}\}")
ANY_EXPRESSION = re.compile(r"\$\{\{")
# `ancestor=foo`, `ancestor=foo"`, `ancestor=foo'`, `ancestor=foo)`
ANCESTOR_REF = re.compile(r"ancestor=([^\s\"')]+)")


class Unexpandable(Exception):
    """A job name that cannot be resolved to concrete strings."""


def workflow_files() -> list[str]:
    files: list[str] = []
    for pattern in WORKFLOW_GLOB:
        files.extend(glob.glob(pattern))
    return sorted(files)


def load(path: str) -> dict:
    with open(path) as handle:
        doc = yaml.safe_load(handle)
    if not isinstance(doc, dict) or "jobs" not in doc:
        raise Unexpandable(f"{path}: parsed but has no top-level 'jobs:' key")
    return doc


def matrix_combinations(matrix: object, where: str) -> list[dict]:
    """Every concrete matrix combination, or raise if that cannot be known."""
    if matrix is None:
        return [{}]
    if not isinstance(matrix, dict):
        raise Unexpandable(f"{where}: strategy.matrix is not a mapping")
    for key in ("include", "exclude"):
        if key in matrix:
            raise Unexpandable(
                f"{where}: strategy.matrix uses '{key}', which this guard does "
                f"not expand. Teach it, or the guard is weaker than it looks."
            )
    keys = sorted(matrix)
    value_lists = []
    for key in keys:
        values = matrix[key]
        if not isinstance(values, list):
            raise Unexpandable(f"{where}: strategy.matrix.{key} is not a list")
        if ANY_EXPRESSION.search(str(values)):
            raise Unexpandable(
                f"{where}: strategy.matrix.{key} contains an expression, so the "
                f"job names it produces are not knowable from the file alone."
            )
        value_lists.append(values)
    return [dict(zip(keys, combo)) for combo in itertools.product(*value_lists)]


def substitute(name: str, combo: dict, where: str) -> str:
    def replace(match: re.Match) -> str:
        path = match.group(1).split(".")
        value = combo
        for part in path:
            if not isinstance(value, dict) or part not in value:
                raise Unexpandable(
                    f"{where}: name references matrix.{match.group(1)}, which "
                    f"the matrix does not define"
                )
            value = value[part]
        return str(value)

    resolved = MATRIX_REF.sub(replace, name)
    if ANY_EXPRESSION.search(resolved):
        raise Unexpandable(
            f"{where}: job name {name!r} still contains an expression after "
            f"matrix expansion, so this guard cannot tell what it is called"
        )
    return resolved


def job_display_names(path: str, job_id: str, job: dict) -> list[str]:
    """The concrete check-run names a job produces."""
    where = f"{path}:{job_id}"
    if not isinstance(job, dict):
        raise Unexpandable(f"{where}: job is not a mapping")
    name = job.get("name", job_id)
    matrix = (job.get("strategy") or {}).get("matrix")
    return [substitute(str(name), combo, where) for combo in matrix_combinations(matrix, where)]


def collect_jobs(errors: list[str]) -> dict[str, tuple[str, str, dict]]:
    """display name -> (workflow path, job id, job body)."""
    jobs: dict[str, tuple[str, str, dict]] = {}
    for path in workflow_files():
        try:
            doc = load(path)
        except Unexpandable as exc:
            errors.append(str(exc))
            continue
        except yaml.YAMLError as exc:
            errors.append(f"{path}: unparseable: {exc}")
            continue
        for job_id, job in (doc.get("jobs") or {}).items():
            try:
                names = job_display_names(path, job_id, job)
            except Unexpandable as exc:
                errors.append(str(exc))
                continue
            for name in names:
                jobs[name] = (path, job_id, job)
    return jobs


# cleat#2696. A required context matching `context=` in a `run:` step that
# also hits the classic Statuses API (`/statuses/`) -- anchored on BOTH,
# not on `context=` alone, because a bare `context=` can appear in
# unrelated shell text and the API path is what ties it to a status this
# repo's branch protection can actually see.
#
# THREE ALTERNATIVES, not one bare token pattern: a context name is a
# human-readable string and can carry spaces ("Closing References"), which
# a `[^"'\s]+` token class silently truncates at the first one -- caught
# writing this guard, against its own fixture, before it shipped truncating
# "Closing References" down to "Closing" and reporting a context that was
# never required as the one that failed to resolve.
STATUS_CONTEXT_RE = re.compile(r'''context=(?:"([^"]+)"|'([^']+)'|(\S+))''')


def collect_status_contexts(errors: list[str]) -> dict[str, tuple[str, str, dict]]:
    """display name -> (workflow path, job id, job body), for a required
    context posted as a classic commit STATUS rather than produced as a
    check-run under a job's own display name.

    cleat#2696: `Closing References` stopped being a job name on purpose --
    a required CHECK-RUN does not supersede an earlier one of the same name
    on one SHA (GitHub's aggregate rollup does not dedupe by name before
    computing `state`), so a body-fix `edited` re-run left a stale FAILURE
    standing beside a later SUCCESS. A classic status has no such
    aggregate: each POST to one `context` on one SHA simply *is* that
    context's status. `guard_required_contexts_resolve` needs to accept
    this as a second, equally legitimate way a required context resolves,
    or it reports a bug that no longer exists as if it still did.

    Returned in `collect_jobs`'s own shape, keyed by the JOB that posts the
    status rather than by the context string's workflow location, so
    `guard_no_continue_on_error` can still check the right job's
    `continue-on-error` -- the posting job, not a context with no job of
    its own to inspect.
    """
    contexts: dict[str, tuple[str, str, dict]] = {}
    for path in workflow_files():
        try:
            doc = load(path)
        except (Unexpandable, yaml.YAMLError) as exc:
            errors.append(f"{path}: {exc}")
            continue
        for job_id, job in (doc.get("jobs") or {}).items():
            if not isinstance(job, dict):
                continue
            for step in job.get("steps") or []:
                if not isinstance(step, dict):
                    continue
                run = step.get("run")
                if not isinstance(run, str) or "/statuses/" not in run:
                    continue
                for match in STATUS_CONTEXT_RE.finditer(run):
                    name = match.group(1) or match.group(2) or match.group(3)
                    contexts[name] = (path, job_id, job)
    return contexts


def read_required() -> list[str]:
    contexts = []
    with open(REQUIRED_CHECKS_FILE) as handle:
        for line in handle:
            line = line.strip()
            if line and not line.startswith("#"):
                contexts.append(line)
    return contexts


def service_images() -> dict[str, set[str]]:
    """workflow path -> the set of `services.*.image` values in it."""
    images: dict[str, set[str]] = {}
    for path in workflow_files():
        found: set[str] = set()
        try:
            doc = load(path)
        except (Unexpandable, yaml.YAMLError):
            continue  # already reported by collect_jobs
        for job in (doc.get("jobs") or {}).values():
            if not isinstance(job, dict):
                continue
            for service in (job.get("services") or {}).values():
                if isinstance(service, dict) and service.get("image"):
                    found.add(str(service["image"]))
        images[path] = found
    return images


def is_floating(ref: str) -> str | None:
    """Return the reason `ref` is a floating reference, or None if it is pinned.

    A DIGEST IS NOW THE ONLY THING THAT COUNTS AS PINNED, and that is a
    tightening made on 2026-08-08 after this function missed a real one.

    It used to reject `:latest` and tags ending in `-latest` and accept
    everything else. So `postgres:16` and `mysql:8.4` both passed it -- and
    both move. `postgres:16` walked from 16.0 to 16.14 over the life of this
    repo while every required check that touches a database resolved whatever
    the registry served that morning. That is the same defect the guard was
    written for (#377, a `2022-latest` SQL Server tag), one level less obvious:
    a major-only tag is a moving tag that happens not to say so in its name.

    Enumerating the moving-tag *spellings* was always the wrong shape. There is
    no rule over tag text that separates `8.4` (moves) from `8.4.11` (does
    not) without knowing the upstream's versioning policy, and even a full
    `16.14` is only immutable by the publisher's convention -- Docker Hub tags
    are mutable by design and can be repointed. The property actually wanted is
    "this resolves to the same bytes every time", and only a digest gives it.

    Every `services:` image in this repo satisfies this today, so the rule
    costs nothing to hold. The readable `name:tag@sha256:...` form is
    encouraged -- Docker resolves by digest and ignores the tag, so the tag is
    there for the reader -- but the digest is what is checked.
    """
    if "@sha256:" in ref:
        return None
    last = ref.rsplit("/", 1)[-1]  # so a registry:port prefix is not read as a tag
    if ":" not in last:
        return "no tag at all, which Docker resolves as :latest"
    tag = last.rsplit(":", 1)[1]
    return (
        f"tag {tag!r} is not a digest. Docker Hub tags are mutable, so a tag "
        f"pins nothing -- `postgres:16` moved from 16.0 to 16.14 under this "
        f"repo's required checks. Pin it: "
        f"`docker buildx imagetools inspect <ref>` prints the digest, and "
        f"`<name>:<version>@sha256:<digest>` keeps it readable"
    )


def guard_required_contexts_resolve(jobs, required, errors) -> None:
    known = set(jobs)
    for context in required:
        if context not in known:
            errors.append(
                f"{REQUIRED_CHECKS_FILE}: required context {context!r} does not "
                f"match any job in .github/workflows/. A required context naming "
                f"a job that does not exist blocks every PR forever."
            )


def guard_no_continue_on_error(jobs, required, errors) -> None:
    """Neither the job nor any of its steps may waive failure.

    Job level is #370's shape. Step level is the same defect one level down,
    and it is not hypothetical: when this guard was written, the required
    `Lint` job ran Ruff and ShellCheck with `continue-on-error: true`, so
    neither could ever fail a build. Both were passing, so the waiver was
    buying nothing except the inability to report.
    """
    for context in required:
        if context not in jobs:
            continue  # already reported by guard 1
        path, job_id, job = jobs[context]
        value = job.get("continue-on-error")
        if value not in (None, False):
            errors.append(
                f"{path}: job {job_id!r} ({context!r}) is a required status check "
                f"and sets continue-on-error: {value!r}. A required check that "
                f"cannot report failure is not a check."
            )
        for index, step in enumerate(job.get("steps") or []):
            if not isinstance(step, dict):
                continue
            value = step.get("continue-on-error")
            if value not in (None, False):
                label = step.get("name") or step.get("uses") or f"step {index}"
                errors.append(
                    f"{path}: step {label!r} of required job {context!r} sets "
                    f"continue-on-error: {value!r}, so it cannot fail the check "
                    f"it appears to be part of. Either let it fail, or move it "
                    f"to a job that is not required."
                )


def guard_no_floating_service_images(errors) -> None:
    for path, images in service_images().items():
        for ref in sorted(images):
            reason = is_floating(ref)
            if reason:
                errors.append(
                    f"{path}: service image {ref!r} is not pinned -- {reason}. "
                    f"Pin it by digest; see tier1-gate.yml's mssql service."
                )


def run_scripts(doc: dict):
    """Every `run:` body in a workflow, so prose in YAML comments is not scanned.

    Scanning the raw file text instead would flag the worked example inside
    tier1-gate.yml's own comment explaining this guard, which is a good
    illustration of why a text-level check is the wrong tool here.
    """
    for job in (doc.get("jobs") or {}).values():
        if not isinstance(job, dict):
            continue
        for step in job.get("steps") or []:
            if isinstance(step, dict) and isinstance(step.get("run"), str):
                yield step["run"]


def guard_ancestor_filters_match_images(errors) -> None:
    images = service_images()
    for path in workflow_files():
        try:
            doc = load(path)
        except (Unexpandable, yaml.YAMLError):
            continue  # already reported by collect_jobs
        refs: set[str] = set()
        for script in run_scripts(doc):
            refs.update(ANCESTOR_REF.findall(script))
        for ref in sorted(refs):
            if ref not in images.get(path, set()):
                errors.append(
                    f"{path}: `--filter ancestor={ref}` names a reference that is "
                    f"not a services.*.image in this file. That filter matches on "
                    f"the pull reference, so the lookup will find nothing and "
                    f"`docker exec` will get an empty container ID."
                )


MYSQL_IMAGE = re.compile(r"(^|/)mysql(:|@|$)")
HEALTH_START_PERIOD = re.compile(r"--health-start-period(?:=|\s+)(\S+)")
DURATION_PART = re.compile(r"(\d+(?:\.\d+)?)(ms|s|m|h)")
DURATION_UNITS = {"ms": 0.001, "s": 1.0, "m": 60.0, "h": 3600.0}
# mysql:8.4's measured boot, 2026-11-16: 55s from container START to "ready for
# connections" on a loaded runner -- 68s from creation, the number the job log
# shows first and the wrong one to compare this against, because Docker's health
# clock starts at container start. 60s covers the measured boot with a few
# seconds of margin; a boot slower than that is caught by the retries, not here.
# A start period shorter than the boot it is meant to cover is a decoration.
MYSQL_MIN_START_PERIOD_SECONDS = 60.0


def parse_docker_duration(text: str) -> float | None:
    """Seconds in a Docker/Go duration such as `60s` or `1m30s`; None if unreadable."""
    position = 0
    total = 0.0
    for match in DURATION_PART.finditer(text):
        if match.start() != position:
            return None
        total += float(match.group(1)) * DURATION_UNITS[match.group(2)]
        position = match.end()
    if position != len(text) or position == 0:
        return None
    return total


def mysql_services(path: str, doc: dict):
    """(job id, service id, image, options) for every MySQL service in one workflow.

    Matches on the repository name, so `mirror.gcr.io/library/mysql:8.4.11@sha256:...`
    and `mysql:8.4` are both recognised -- the digest suffix is stripped before matching.
    """
    for job_id, job in (doc.get("jobs") or {}).items():
        if not isinstance(job, dict):
            continue
        for service_id, service in (job.get("services") or {}).items():
            if not isinstance(service, dict):
                continue
            image = service.get("image")
            if not isinstance(image, str):
                continue
            if MYSQL_IMAGE.search(image.split("@", 1)[0]):
                yield job_id, service_id, image, service.get("options")


def mysql_health_start_period_violation(path: str, job_id: str, service_id: str,
                                        image: str, options) -> str | None:
    """Why this MySQL service is not protected from boot-time health failures, or None."""
    where = f"{path}: job {job_id!r} service {service_id!r} ({image})"
    text = options if isinstance(options, str) else ""
    match = HEALTH_START_PERIOD.search(text)
    if match is None:
        return (
            f"{where} sets no --health-start-period, so every health failure counts "
            f"from container start. mysql:8.4 starts a server twice and took 55s to be "
            f"ready after its container started (cleat#3936). Add "
            f"`--health-start-period 60s` "
            f"beside --health-retries, as multi-db-ci.yml does."
        )
    seconds = parse_docker_duration(match.group(1))
    if seconds is None:
        return (
            f"{where} has --health-start-period {match.group(1)!r}, which this guard "
            f"cannot read as a duration. It fails closed rather than assuming the value "
            f"is long enough: write `60s` or `1m`."
        )
    if seconds < MYSQL_MIN_START_PERIOD_SECONDS:
        return (
            f"{where} has --health-start-period {match.group(1)!r}, under the "
            f"{MYSQL_MIN_START_PERIOD_SECONDS:.0f}s required for mysql:8.4's two-phase "
            f"boot (cleat#3936)."
        )
    return None


def guard_mysql_health_start_period(errors) -> None:
    """Every MySQL service must let its boot finish before health failures count.

    Measured 2026-11-16 (cleat#3936). The shared block set
    `--health-interval 10s --health-retries 5` and no start period, so the budget
    was 50s counted from CONTAINER START. mysql:8.4's entrypoint runs
    `mysqld --initialize-insecure`, shuts that server down, and starts a second
    one; on a loaded runner `Tier 1 Gate -- rest shard 3/4` reached "ready for
    connections" 55s after start and was declared unhealthy 0.34s later. The
    job failed in "Initialize containers" and no test ran.

    TWO CLOCKS, and mixing them makes these numbers look inconsistent: creation
    to ready was 68s, start to ready was 55s, and the 50s budget is measured on
    the second. An earlier draft of this comment anchored the budget to creation
    and cleat-review caught it in review of #3937 -- 5 x 10s from creation would
    have expired 18s BEFORE the server was ready, yet nothing was declared
    unhealthy then.

    Retries alone do not fix this -- they lengthen the window the boot must
    finish inside while every failure still counts. The start period is the
    load-bearing half: failures during it are not counted at all. That is why
    this guard requires a start period and does not police the retry count.

    Scoped to MySQL deliberately. PostgreSQL was healthy in the same window on
    the same runner, and the SQL Server sites that gate required contexts already
    carry a start period; a guard over every image would flag services with no
    measured defect.
    """
    found = 0
    for path in workflow_files():
        try:
            doc = load(path)
        except (Unexpandable, yaml.YAMLError):
            continue  # already reported by collect_jobs
        for job_id, service_id, image, options in mysql_services(path, doc):
            found += 1
            violation = mysql_health_start_period_violation(
                path, job_id, service_id, image, options)
            if violation:
                errors.append(violation)
    if found == 0:
        errors.append(
            "no MySQL service container was found in .github/workflows/, so the "
            "health-start-period guard would pass vacuously. If MySQL was really "
            "removed, delete the guard; if not, this parser is broken."
        )


MSSQL_IMAGE_MARKER = "mssql/server"


def guard_mssql_services_have_memory_cap(errors) -> None:
    """Every `mssql/server` service sets `MSSQL_MEMORY_LIMIT_MB`.

    SQL Server on Linux sizes its buffer pool to 80% of VISIBLE host memory by
    default, with no awareness that it is one of several DB containers a job
    starts on a shared runner (cleat#2101). A service missing the cap is not
    one that fails loudly: it runs fine alone in isolation and only contends
    for memory once the runner is under load from everything else in the job.
    """
    for path in workflow_files():
        try:
            doc = load(path)
        except (Unexpandable, yaml.YAMLError):
            continue  # already reported by collect_jobs
        for job_id, job in (doc.get("jobs") or {}).items():
            if not isinstance(job, dict):
                continue
            for service_id, service in (job.get("services") or {}).items():
                if not isinstance(service, dict):
                    continue
                image = str(service.get("image") or "")
                if MSSQL_IMAGE_MARKER not in image:
                    continue
                env = service.get("env")
                if not isinstance(env, dict) or "MSSQL_MEMORY_LIMIT_MB" not in env:
                    errors.append(
                        f"{path}: job {job_id!r} service {service_id!r} "
                        f"({image}) has no MSSQL_MEMORY_LIMIT_MB. SQL Server "
                        f"sizes its buffer pool to 80% of visible host memory "
                        f"by default, which contends with every other "
                        f"service on a shared runner (cleat#2101)."
                    )


# cleat#2310. Every one of these triggers can execute in the base
# repository's context -- with its secrets and its write token -- on content
# authored by someone who is not a committer: workflow_run and
# pull_request_target for a fork's pull request; issue_comment, issues,
# pull_request_review and pull_request_review_comment for a comment, issue or
# review body anyone with read access can write; discussion and
# discussion_comment the same way, if discussions are enabled. A plain
# `pull_request` workflow from a fork gets a read-only token and no secrets,
# so the same splice there is a much smaller hole; this guard is deliberately
# scoped to the triggers where it is a real one.
#
# cleat-review found the first version of this set too narrow (workflow_run
# and pull_request_target only) reviewing cleat#2310's own PR: cla-assistant.yml
# runs on issue_comment today and was entirely unscanned. discussion,
# discussion_comment and pull_request_review are not used by anything in this
# repo yet, added anyway on the same reasoning -- the identical trust shape,
# at zero cost against the real tree, closes the hole before it needs finding
# twice.
PRIVILEGED_TRIGGERS = {
    "workflow_run",
    "pull_request_target",
    "issue_comment",
    "issues",
    "pull_request_review",
    "pull_request_review_comment",
    "discussion",
    "discussion_comment",
}

# Every `${{ ... }}` in a `run:` or `actions/github-script` `script:` body, not
# anchored to the start -- an untrusted reference wrapped in `fromJSON(...)` or
# combined with `&&`/`||` is exactly as dangerous, and anchoring would miss it
# the same way a call-site-only SQL scan missed queries reached through a
# struct literal (CLAUDE.md's "pair first, filter after").
EXPRESSION_BODY = re.compile(r"\$\{\{(.*?)\}\}", re.DOTALL)

# ALLOWLIST, NOT A DENYLIST -- an expression in a privileged run:/script: body
# is a violation unless its ENTIRE body (after stripping whitespace) is one of
# these, matched exactly rather than by substring.
#
# This file's first version denied four named patterns
# (github.event.*/github.head_ref/steps.*.outputs.*/needs.*.outputs.*) and let
# everything else through. cleat-review broke it on cleat#2310's own PR with
# four cases that pattern could not see, none of them exotic:
#
#   - the env: HOP: `env: {B: ${{ github.event.workflow_run.head_branch }}}`
#     then `run: echo ${{ env.B }}` -- the untrusted value is one indirection
#     away from the pattern, but `${{ env.B }}` is STILL a YAML-level splice
#     into the run: TEXT, happening before the shell ever sees it, so it is
#     exactly the same injection with an extra hop -- and it is the shape
#     someone reaches for FIRST trying to satisfy a denylisted guard, since it
#     looks like the fix (env:) without being one (the value must be read as
#     $B, a real shell/env variable, never as ${{ env.B }}, which is still an
#     Actions-level substitution);
#   - `${{ toJSON(github.event) }}` -- no trailing dot after `github.event`,
#     so `github\.event\.` does not match it, and it dumps the entire event
#     payload;
#   - `${{ github['event']['workflow_run']['head_branch'] }}` -- Actions
#     expressions support index syntax as an alternative to dot notation, and
#     none of the four patterns matched a bracket;
#   - `${{ github.event.comment.body }}` on an issue_comment-triggered
#     workflow WOULD have matched `github\.event\.` -- the miss there was in
#     PRIVILEGED_TRIGGERS, not the expression pattern, and is fixed above.
#
# A denylist has to name every shape an attacker can reach the same value
# through, and expression languages have more than one grammar for "read a
# nested field" -- this is the same trap CLAUDE.md's "Build" section names for
# a text search generally: enumerating what is UNSAFE is an open set; what is
# SAFE, for what this guard needs, is short and closed. Nothing in either real
# privileged workflow needs anything beyond this list -- both already route
# everything else through `env:`.
SAFE_EXPRESSION_BODIES = {
    "github.sha",
    "github.run_id",
    "github.run_attempt",
    "github.repository",
    "github.workflow",
}
SAFE_RUNNER_PROPERTY = re.compile(r"^runner\.[A-Za-z_]+$")


def is_safe_expression(body: str) -> bool:
    body = body.strip()
    return body in SAFE_EXPRESSION_BODIES or bool(SAFE_RUNNER_PROPERTY.match(body))


# (workflow path, job id, expression body) -> reason a human has read the
# spliced expression and judged it safe despite not being on the list above.
# Empty today: neither privileged workflow in this repo needs one (see the
# guard's own audit, cleat#2310's acceptance criteria). Add an entry only
# after reading the specific expression, the same discipline as
# eventHistoryInsertSites in the encoder-routing guard this docstring
# references -- a name and a reason next to the site, not a blanket waiver.
#
# Keyed on the expression's own text, not on step INDEX (cleat#2797). A step
# index is a position, and inserting, removing or reordering an unrelated
# step in the same job shifts it -- so a grant recorded at index 2 would
# silently start covering whatever expression a later, unrelated edit moved
# into index 2, never having been read by anyone. The expression body is the
# thing a human actually reads before granting an entry, so it is the key
# that stays attached to the grant regardless of what else in the job
# changes; two structurally identical steps in one job sharing the same
# expression text also share the same judgment, which is correct rather than
# a collision.
EXPRESSION_ALLOWLIST: dict[tuple[str, str, str], str] = {}


def workflow_triggers(doc: dict) -> set[str]:
    """The top-level `on:` trigger names, in whichever of its three YAML
    shapes this file uses: a bare string, a list of strings, or a mapping.

    PyYAML's default (YAML 1.1) resolver reads the bare scalar `on` as the
    boolean True, not the string "on" -- confirmed against every real
    workflow file in this repo, where the key is always spelled bare. So a
    naive `doc.get("on")` is None on every one of them, and this guard would
    pass vacuously everywhere -- caught by this file's own self-test before
    it ever ran against a real workflow (its first two cases both came back
    empty). scripts/lib/workflow_on.py's triggers_from_doc() is where that
    True-key handling actually lives (cleat#2737/cleat-review on #2893: this
    function used to carry its own copy, predating #2737's filing and missed
    by it -- a third instance of exactly the duplication that issue exists
    to prevent).
    """
    return set(triggers_from_doc(doc))


def privileged_scripts(doc: dict):
    """(job_id, step_index, kind, text) for every `run:` or github-script
    `script:` body in doc, kind being "run" or "script" for the message."""
    for job_id, job in (doc.get("jobs") or {}).items():
        if not isinstance(job, dict):
            continue
        for index, step in enumerate(job.get("steps") or []):
            if not isinstance(step, dict):
                continue
            run = step.get("run")
            if isinstance(run, str):
                yield job_id, index, "run", run
            uses = str(step.get("uses") or "").split("@", 1)[0]
            if uses == "actions/github-script":
                script = (step.get("with") or {}).get("script")
                if isinstance(script, str):
                    yield job_id, index, "script", script


def find_privileged_expression_violations(path: str, doc: dict) -> list[str]:
    """The testable core of guard 6: given one workflow's parsed YAML, return
    one violation string per `${{ }}` expression spliced into a run:/script:
    body of a privileged (PRIVILEGED_TRIGGERS) workflow, unless the whole
    expression is on SAFE_EXPRESSION_BODIES or the site is on
    EXPRESSION_ALLOWLIST."""
    triggers = workflow_triggers(doc) & PRIVILEGED_TRIGGERS
    if not triggers:
        return []
    violations = []
    for job_id, index, kind, text in privileged_scripts(doc):
        for match in EXPRESSION_BODY.finditer(text):
            body = match.group(1).strip()
            if is_safe_expression(body):
                continue
            reason = EXPRESSION_ALLOWLIST.get((path, job_id, body))
            if reason is not None:
                continue
            violations.append(
                f"{path}: job {job_id!r} step {index} ({kind}) splices "
                f"`${{{{ {body} }}}}` directly into its {kind} text. This "
                f"workflow is triggered by {'/'.join(sorted(triggers))}, "
                f"which runs in the base repository's trusted context on "
                f"content someone other than a committer can write, so any "
                f"expression spliced here becomes part of the "
                f"{'shell' if kind == 'run' else 'script'} TEXT itself before "
                f"anything parses it -- not data handed to an already-running "
                f"program. Only a short list of provably constant-per-run "
                f"values (SAFE_EXPRESSION_BODIES: github.sha, github.run_id, "
                f"github.run_attempt, github.repository, github.workflow, "
                f"runner.*) may appear here directly; everything else, "
                f"INCLUDING an env: value that itself came from the event "
                f"(`${{{{ env.X }}}}` is still an Actions-level splice into "
                f"this text, not a shell variable read), must be assigned to "
                f"`env:` and read back as a real shell/env variable ($X, or "
                f"`process.env.X`/`context.*` inside a github-script step) -- "
                f"see .github/workflows/tier1-push-failure-notifier.yml's "
                f"'Quiet on green' step. If this specific splice has been "
                f"read and judged safe, add "
                f"({path!r}, {job_id!r}, {body!r}) to EXPRESSION_ALLOWLIST "
                f"with a reason."
            )
    return violations


def guard_no_untrusted_expressions_in_privileged_workflows(errors) -> None:
    for path in workflow_files():
        try:
            doc = load(path)
        except (Unexpandable, yaml.YAMLError):
            continue  # already reported by collect_jobs
        errors.extend(find_privileged_expression_violations(path, doc))


# ---------------------------------------------------------------------------
# Guard 7: a gated PyPI publish must pause with the artifact already built.
# ---------------------------------------------------------------------------

PYPI_PUBLISH_ACTION = "pypa/gh-action-pypi-publish"
TAG_GUARD_STEP = "Verify the tag matches"


def find_publish_approval_order_violations(path: str, doc: dict) -> list[str]:
    """`environment:` with required reviewers gates a JOB, not a step.

    If the job carrying it also builds, the pause sits BEFORE checkout:
    approving means "run the build and publish", and there is no instant at
    which a built artifact exists and the upload has not happened -- so there is
    nothing to test before approving. Measured on publish-pypi.yml on
    2026-09-26: one job, `environment: pypi` at job level, `python -m build` at
    step 3 of 4, and the reviewer's approval was the first thing to happen.

    The shape this requires is a `build` job that produces and uploads the
    distributions and a `publish` job that `needs:` it, downloads them and
    carries `environment: pypi`. The tag-vs-pyproject guard must stay in a job
    with no environment, so it still refuses before the approval and before any
    upload (cleat#2127's acceptance).
    """
    problems: list[str] = []
    jobs = doc.get("jobs") or {}
    workflow_permissions = doc.get("permissions") or {}

    if doc.get("environment"):
        problems.append(
            f"{path}: workflow-level `environment:` gates EVERY job. Required "
            f"reviewers gate a job, so this pauses the build too and the "
            f"approval lands before the artifact exists"
        )

    publishers = [
        (job_id, job)
        for job_id, job in jobs.items()
        if isinstance(job, dict)
        and any(
            PYPI_PUBLISH_ACTION in str(step.get("uses", ""))
            for step in (job.get("steps") or [])
            if isinstance(step, dict)
        )
    ]
    if not publishers:
        return problems  # not a publishing workflow; guards 1-6 still apply

    uploads = {
        (step.get("with") or {}).get("name")
        for job in jobs.values()
        if isinstance(job, dict)
        for step in (job.get("steps") or [])
        if isinstance(step, dict) and "upload-artifact" in str(step.get("uses", ""))
    }
    uploads.discard(None)

    for job_id, job in publishers:
        at = f"{path}: job {job_id!r} publishing to PyPI"

        if job.get("environment") != "pypi":
            problems.append(
                f"{at} has environment {job.get('environment')!r}, not 'pypi'. "
                f"PyPI's trusted-publisher OIDC claim is scoped to that "
                f"environment, so a job outside it cannot authenticate however "
                f"permissions: is set"
            )

        job_permissions = job.get("permissions") or {}
        effective = job_permissions.get("id-token") or workflow_permissions.get("id-token")
        if effective != "write":
            problems.append(
                f"{at} has no effective id-token: write (job={job_permissions!r}, "
                f"workflow={workflow_permissions!r})"
            )
        if workflow_permissions.get("id-token") == "write":
            for other, other_job in jobs.items():
                if other == job_id or not isinstance(other_job, dict):
                    continue
                if (other_job.get("permissions") or {}).get("id-token") != "read":
                    problems.append(
                        f"{path}: workflow-level id-token: write also reaches job "
                        f"{other!r}, which does not need a token-minting capability"
                    )

        if not job.get("needs"):
            problems.append(
                f"{at} does not `needs:` anything, so it does not wait for a "
                f"build -- required reviewers would pause it with nothing built"
            )

        steps = [step for step in (job.get("steps") or []) if isinstance(step, dict)]
        downloads = [s for s in steps if "download-artifact" in str(s.get("uses", ""))]
        if not downloads:
            problems.append(
                f"{at} downloads no artifact, so approving it is not approving "
                f"a built artifact"
            )
        for step in downloads:
            name = (step.get("with") or {}).get("name")
            if name not in uploads:
                problems.append(
                    f"{at} downloads artifact {name!r}, which no upload-artifact "
                    f"in this workflow produces (uploads: {sorted(uploads)})"
                )
        for step in steps:
            if PYPI_PUBLISH_ACTION in str(step.get("uses", "")):
                if "packages-dir" not in str(step.get("with") or {}):
                    problems.append(f"{at}: the publish step sets no packages-dir")

    guard_jobs = [
        (job_id, job)
        for job_id, job in jobs.items()
        if isinstance(job, dict)
        and any(
            TAG_GUARD_STEP in str(step.get("name", ""))
            for step in (job.get("steps") or [])
            if isinstance(step, dict)
        )
    ]
    if not guard_jobs:
        problems.append(
            f"{path}: no step matching {TAG_GUARD_STEP!r} -- the tag-vs-pyproject "
            f"check that refuses a mismatched release is gone"
        )
    for job_id, job in guard_jobs:
        if job.get("environment"):
            problems.append(
                f"{path}: job {job_id!r} carries the tag guard AND an "
                f"environment:, so the tag check runs AFTER the approval instead "
                f"of before it (cleat#2127)"
            )
        if job.get("needs"):
            problems.append(
                f"{path}: job {job_id!r} carries the tag guard and `needs:` "
                f"something, so it may not be the first thing to run"
            )
    return problems


def guard_publish_approval_order(errors: list[str]) -> None:
    for path in workflow_files():
        try:
            doc = load(path)
        except (Unexpandable, yaml.YAMLError):
            continue  # already reported by collect_jobs
        errors.extend(find_publish_approval_order_violations(path, doc))


# cleat#3487: every image a workflow PUSHES (or loads, to inspect) takes its
# OCI labels from scripts/oci_image_labels.py. v0.4.0 and v0.5.0 were published
# with no labels at all because release.yml's build step simply had no
# `labels:` input, which does not fail -- it yields `null`. The rc-* path had its
# own inline copy and so did carry them. One definition, wired the same way
# everywhere, is only a fix while nobody drops the wiring, so this checks it.
#
# THE BOUNDARY, since a guard's blind spot is part of what it says: this sees
# `docker/build-push-action` steps and nothing else. A future `run:` step that
# calls `docker push`, `docker buildx build --push` or `docker buildx bake`, or
# a composite action wrapping the build, publishes an image this does not look
# at. Measured 2026-10-27: none of those exists anywhere under .github/, so
# every push path in the tree is in scope today.
LABELS_SCRIPT = "scripts/oci_image_labels.py"
LABELS_OUTPUT_RE = re.compile(r"\$\{\{\s*steps\.([A-Za-z0-9_-]+)\.outputs\.labels\s*\}\}")
# Workflows that must each contain at least one examined build, so the guard
# cannot pass vacuously because a rename took a build out of its sight.
LABELLED_BUILD_WORKFLOWS = (
    ".github/workflows/release.yml",
    ".github/workflows/develop-image.yml",
    ".github/workflows/ci.yml",
)


def _is_false(value: object) -> bool:
    return str(value).strip().lower() == "false"


def find_image_label_violations(path: str, doc: dict) -> tuple[list[str], int]:
    """Returns (violations, number of image builds examined)."""
    out: list[str] = []
    examined = 0
    for job_id, job in (doc.get("jobs") or {}).items():
        steps = job.get("steps") if isinstance(job, dict) else None
        for i, step in enumerate(steps or []):
            if not isinstance(step, dict) or not str(step.get("uses", "")).startswith("docker/build-push-action@"):
                continue
            w = step.get("with") or {}
            pushes = not _is_false(w.get("push", "false"))
            loads = str(w.get("load", "false")).strip().lower() == "true"
            if not (pushes or loads):
                continue
            examined += 1
            where = f"{path}: job '{job_id}' step {step.get('name', i)!r}"
            kind = "pushes" if pushes else "loads"
            m = LABELS_OUTPUT_RE.search(str(w.get("labels", "")))
            if not m:
                out.append(
                    f"{where} {kind} an image but its `labels:` is not "
                    "${{ steps.<id>.outputs.labels }} from " + LABELS_SCRIPT + " emit (cleat#3487: an image built "
                    "with no labels is `null`, not an error)"
                )
                continue
            producers = [s for s in steps[:i] if isinstance(s, dict) and s.get("id") == m.group(1)]
            if not producers or f"{LABELS_SCRIPT} emit" not in str(producers[-1].get("run", "")):
                out.append(
                    f"{where} takes `labels:` from step '{m.group(1)}', which is not an earlier step "
                    f"that runs `{LABELS_SCRIPT} emit` (cleat#3487)"
                )
            if loads and not any(
                isinstance(s, dict) and f"{LABELS_SCRIPT} check" in str(s.get("run", "")) for s in steps[i + 1 :]
            ):
                out.append(
                    f"{where} loads an image but no later step in the job runs `{LABELS_SCRIPT} check` "
                    "against it (cleat#3487)"
                )
    return out, examined


def guard_image_labels_come_from_the_shared_script(errors: list[str]) -> None:
    examined_by_file: dict[str, int] = {}
    for path in workflow_files():
        try:
            doc = load(path)
        except (Unexpandable, yaml.YAMLError):
            continue  # already reported by collect_jobs
        found, examined = find_image_label_violations(path, doc)
        errors.extend(found)
        examined_by_file[path] = examined
    for path in LABELLED_BUILD_WORKFLOWS:
        if examined_by_file.get(path, 0) == 0:
            errors.append(
                f"{path}: guard 9 examined no image build here, so it checked nothing -- either the build "
                "moved (update LABELLED_BUILD_WORKFLOWS) or it lost its push/load (cleat#3487)"
            )


# cleat#2895/#2902: the fail-fast-safe shape #2896 gave ci.yml's `lint` job.
# The `|| echo ... >> "$LINT_FAILURES_FILE"` is bash syntax attached to the
# OPENING heredoc line (`bash -e <<'DELIM' || echo ...`) -- it applies to
# the whole `bash -e <<'DELIM' ... DELIM` compound command, not to the bare
# closing delimiter line, which carries nothing after it.
AGGREGATOR_STEP_NAME = "Aggregate guard results"
CHECKOUT_USES_PREFIX = "actions/checkout@"
HEREDOC_OPEN_AND_RECORD_RE = re.compile(
    r"bash -e <<'([A-Za-z0-9_]+)'\s*\|\|\s*echo\s+\"([^\"]*)\"\s*>>\s*\"\$LINT_FAILURES_FILE\""
)
ALWAYS_IF_RE = re.compile(r"^\s*always\(\)\s*(&&.*)?$", re.S)


def _lint_step_label(job_key: str, index: int, step: dict) -> str:
    name = step.get("name")
    return f"job '{job_key}' step {index} ({name!r})" if name else f"job '{job_key}' step {index} (unnamed)"


def find_lint_step_wrapper_violations(path: str, doc: dict) -> list[str]:
    """Every step in the `lint` job must carry the shape #2896 gave it:
    `if: always()` (or `always() && (...)`) so a step is skipped only by its
    OWN condition, and (except checkout, a bare `uses:` step, and the final
    aggregator) a `run:` wrapped in `bash -e <<'DELIM' ... DELIM || echo
    "<this step's own name>" >> "$LINT_FAILURES_FILE"`. Returns [] for any
    workflow with no `lint` job -- this guard is specific to ci.yml, but
    stays doc-driven rather than path-driven so a self-test fixture needs no
    real filename.

    Checked against a step by POSITION, not name, because the defect this
    guards against is a NEW step someone adds without copying the shape --
    keying on name would require predicting that step's name in advance.
    """
    jobs = doc.get("jobs")
    if not isinstance(jobs, dict) or "lint" not in jobs:
        return []
    job = jobs["lint"]
    steps = job.get("steps")
    if not isinstance(steps, list) or not steps:
        return [f"{path}: job 'lint' has no steps -- cannot be the job #2896 built"]

    violations: list[str] = []
    last_index = len(steps) - 1
    aggregator_seen_at: int | None = None

    for i, step in enumerate(steps):
        if not isinstance(step, dict):
            violations.append(f"{path}: job 'lint' step {i} is not a mapping -- cannot be checked")
            continue
        label = f"{path}: {_lint_step_label('lint', i, step)}"
        name = step.get("name")
        uses = step.get("uses")
        run = step.get("run")

        if i == 0 and isinstance(uses, str) and uses.startswith(CHECKOUT_USES_PREFIX):
            continue  # the one step exempt from everything

        if name == AGGREGATOR_STEP_NAME:
            aggregator_seen_at = i
            if i != last_index:
                violations.append(
                    f"{label}: '{AGGREGATOR_STEP_NAME}' must be the LAST step in the job -- "
                    f"a step after it would never have its own failure folded into the "
                    f"aggregate it reports"
                )
            iff = step.get("if")
            if not isinstance(iff, str) or not ALWAYS_IF_RE.match(iff):
                violations.append(
                    f"{label}: '{AGGREGATOR_STEP_NAME}' needs `if: always()` like every "
                    f"other step -- an earlier guard's failure must not skip it"
                )
            continue  # exempt from the wrapper requirement -- it IS the aggregator

        iff = step.get("if")
        if not isinstance(iff, str) or not ALWAYS_IF_RE.match(iff):
            violations.append(
                f"{label}: missing `if: always()` (or `always() && (...)`) -- an earlier "
                f"guard step's failure would skip this one, reintroducing cleat#2895"
            )

        if run is None:
            # A `uses:`-only step (Setup Go/Python/Rust): nothing to wrap.
            if not isinstance(uses, str):
                violations.append(f"{label}: has neither `run:` nor `uses:` -- cannot be checked")
            continue

        if not isinstance(run, str):
            violations.append(f"{label}: `run:` is not a string -- cannot be checked")
            continue

        open_match = HEREDOC_OPEN_AND_RECORD_RE.search(run)
        if not open_match:
            violations.append(
                f"{label}: `run:` does not open with "
                f"`bash -e <<'DELIM' || echo \"<name>\" >> \"$LINT_FAILURES_FILE\"` -- this "
                f"step's own failure would either fail the JOB directly or not be recorded "
                f"at all, reintroducing cleat#2895 for every step after it"
            )
            continue

        delim, echoed = open_match.group(1), open_match.group(2)
        if not re.search(r"^\s*" + re.escape(delim) + r"\s*$", run, re.M):
            violations.append(
                f"{label}: opens the `{delim}` heredoc but there is no bare `{delim}` line "
                f"closing it -- the heredoc is malformed and this step's content is not what "
                f"it looks like"
            )
            continue

        if echoed != name:
            violations.append(
                f"{label}: the wrapper records this failure under {echoed!r}, not this "
                f"step's own name {name!r} -- a reader would be sent to the wrong guard"
            )

    if aggregator_seen_at is None:
        violations.append(
            f"{path}: job 'lint' has no '{AGGREGATOR_STEP_NAME}' step -- nothing in this job "
            f"can ever fail it, so every guard above is decoration"
        )

    return violations


def guard_lint_step_wrapper(errors: list[str]) -> None:
    for path in workflow_files():
        try:
            doc = load(path)
        except (Unexpandable, yaml.YAMLError):
            continue  # already reported by collect_jobs
        errors.extend(find_lint_step_wrapper_violations(path, doc))


SETUP_GO_USES_PREFIX = "actions/setup-go"


def find_wasmtime_prepare_violations(path: str, doc: dict) -> list[str]:
    """Every `actions/setup-go` step must be followed, as the very next step of
    its job, by a step that runs `scripts/wasmtime-archive.sh prepare` under the
    SAME `if:`.

    The wasmtime library cleat links is not the one go.mod names: go.work
    replaces the wasmtime-go module with `.wasmtime/wasmtime-go`, a copy that
    scripts/wasmtime-archive.sh builds (cleat#3701). With that directory absent,
    a go command that imports wasmtime fails, and one that does not import it
    succeeds -- so a job that forgot the step fails only if it happens to build
    the engine, which is the shape that survives review. Keying on setup-go
    rather than on what the job builds is deliberate: a job that does not build
    the engine today may start to, and the step costs seconds.

    "The very next step" and "the same if:" are both load-bearing. A step that
    comes later leaves the steps between them without the library; a different
    `if:` runs the setup on a body edit the Go step skipped, or the reverse
    (cleat#3958's edit gate reports a required context only if every step
    follows the same condition).
    """
    jobs = doc.get("jobs")
    if not isinstance(jobs, dict):
        return []
    violations: list[str] = []
    for job_key, job in jobs.items():
        steps = job.get("steps") if isinstance(job, dict) else None
        if not isinstance(steps, list):
            continue
        for i, step in enumerate(steps):
            uses = step.get("uses") if isinstance(step, dict) else None
            if not (isinstance(uses, str) and uses.startswith(SETUP_GO_USES_PREFIX)):
                continue
            where = f"{path}: job '{job_key}' step {i} ({uses})"
            nxt = steps[i + 1] if i + 1 < len(steps) else None
            run = nxt.get("run") if isinstance(nxt, dict) else None
            if not (isinstance(run, str) and re.search(r"wasmtime-archive\.sh[\"']?\s+prepare\b", run)):
                violations.append(
                    f"{where} is not followed by a step that runs `scripts/wasmtime-archive.sh prepare`. "
                    f"go.work replaces the wasmtime-go module with a directory that script builds; without it "
                    f"every go command that imports wasmtime fails in this job"
                )
            elif nxt.get("if") != step.get("if"):
                violations.append(
                    f"{where} and the prepare step after it have different `if:` conditions "
                    f"({step.get('if')!r} against {nxt.get('if')!r}); they must match, or the setup runs where Go does not (or the reverse)"
                )
    return violations


# build|install|test|vet|run compile the checkout; list, generate and `mod download|graph|verify` only LOAD it, and loading is enough: with go.work in force
# go cannot load a package that imports the replaced module while the prepared directory is missing. (`go list` in ci.yml's commands summary job was the one real
# instance, and the rule did not see it until cleat-review ran it: it is `GOWORK=off go list` now.) Measured 2026-11-29 in a clean checkout without .wasmtime, by
# go subcommand: `mod tidy`, `mod why`, `mod edit`, `env` and `list -m` exit 0 and are NOT here; `mod download`, `mod graph`, `mod verify` and `list -m all`
# exit 1 and are. This comment first said `go mod` as a whole ignores go.work, which was false for three of its subcommands.
# The command may start the line or follow `&&`, `||`, `;`, `|`, `(` or a backtick, so `cd x && go build` and `v=$(go list ./...)` are seen; prose that merely
# contains the words (`echo "go build"`) is not, because a quote does not precede them.
#
# cleat#4598 closed two permissive gaps in this pattern, both measured against the pre-fix regex: (1) `(?!.*@)` scanned to the END of the line, so
# `go build ./... && go install x@v1` read the build as a by-version install and hid it; it now stops at the next command separator (`[^;&|]*@`), so an `@` in a
# LATER command no longer exempts this one. (2) An `env` or `sudo` word before the variable assignments hid the command (`env FOO=1 go build ./...` was not seen);
# the prefix is now any run of `env`/`sudo` words (with their flags) and assignments, in any order, and all of it is the `env` group GOWORK=off is looked for in.
# What it still does not model, measured with line_needs_prepared_library (each reads False): a command behind any other wrapper word (`timeout 20m go test`, `time go build`,
# `nice go build`), a flag that takes a separate argument (`env -u FOO go build`), a command wrapped in `bash -c "..."`, and an `@` that is part of a quoted flag value on the
# same command (that one still reads as a by-version install, which errs toward a missed violation, not a false one). None of the first four is on the tree today (0 in the
# workflows); the self-test pins the first two as KNOWN LIMITS so a fix has to update this list.
GO_BUILD_LINE_RE = re.compile(
    r"(?:^|&&|\|\||[;|(`])\s*(?P<env>(?:(?:env|sudo)\s+(?:-\S+\s+)*|[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*)go\s+"
    r"(?:build|install|test|vet|run|list|generate|mod\s+(?:download|graph|verify))\b(?![^;&|]*@)"
)
# A COMMAND that turns the workspace off does not need the prepared directory: it does not read go.work, so it never sees the replace. The exemption belongs to
# the command whose own environment prefix says so, not to the line: `GOWORK=off go list ./a && go build ./b` is one line and the build is not exempt (cleat-review
# measured the whole-line version as over-broad on #4569). A bare `export GOWORK=off` on an earlier line exempts nothing, which errs toward a violation.
GOWORK_OFF_RE = re.compile(r"(?:^|\s)GOWORK=off\s")


def line_needs_prepared_library(line: str) -> bool:
    """True when some command on this line loads the checkout without turning the workspace off for itself."""
    if line.lstrip().startswith("#"):
        return False
    return any(not GOWORK_OFF_RE.search(m.group("env")) for m in GO_BUILD_LINE_RE.finditer(line))


def find_unprepared_go_jobs(path: str, doc: dict) -> list[str]:
    """A job that runs `go build|install|test|vet|run|list|generate|mod download|graph|verify` on the checkout must run
    `scripts/wasmtime-archive.sh prepare` somewhere, whether or not it has a
    setup-go step.

    find_wasmtime_prepare_violations keys on setup-go, so a job that uses the
    runner's own Go slips past it. Measured on this tree: ecosystem-ci.yml's
    python-sdk job runs `CGO_ENABLED=0 go install ./cmd/cleat` with no setup-go,
    and that command fails without the prepared directory EVEN WITH CGO OFF,
    because go must load the wasmtime-go package's module to resolve the import
    before the build tag removes it. A line that installs a tool by version
    (`go install pkg@v1`) is not a build of the checkout and is skipped; comment
    lines are skipped, so prose about `go build` is not read as an invocation.
    """
    jobs = doc.get("jobs")
    if not isinstance(jobs, dict):
        return []
    violations: list[str] = []
    for job_key, job in jobs.items():
        steps = job.get("steps") if isinstance(job, dict) else None
        if not isinstance(steps, list):
            continue
        hits = []
        prepared = False
        for step in steps:
            run = step.get("run") if isinstance(step, dict) else None
            if not isinstance(run, str):
                continue
            if re.search(r"wasmtime-archive\.sh[\"']?\s+prepare\b", run):
                prepared = True
            for line in run.split("\n"):
                if line_needs_prepared_library(line):
                    hits.append(line.strip())
        if hits and not prepared:
            violations.append(
                f"{path}: job '{job_key}' runs `{hits[0][:80]}` but never runs `scripts/wasmtime-archive.sh prepare`. "
                f"go.work replaces the wasmtime-go module with a directory that script builds, and go cannot load a "
                f"package that imports it while the directory is missing, with or without CGO"
            )
    return violations


def guard_wasmtime_prepare_follows_setup_go(errors: list[str]) -> None:
    for path in workflow_files():
        try:
            doc = load(path)
        except (Unexpandable, yaml.YAMLError):
            continue  # already reported by collect_jobs
        errors.extend(find_wasmtime_prepare_violations(path, doc))
        errors.extend(find_unprepared_go_jobs(path, doc))


# `scripts/fetch-wasm-tools.sh` refuses to fetch without BOTH halves of its pin: it exits on
# `: "${WASM_TOOLS_VERSION:?…}"` before any network call. That is the right behaviour for a pin,
# and it is exactly why a step that forgets one half is a red required check rather than a skip --
# the hostcalls.yml Python leg failed its first CI run on this (cleat#4193 S7a, cleat#5154's fix
# range), because the copied step brought wasm-tools' download without the two env lines above it.
#
# The halves count from anywhere a step can see them: the step's own `env:`, its job's `env:`, or
# the workflow's top-level `env:`. tier1-gate.yml sets them once at the top level for two steps;
# chaos.yml sets them per job; hostcalls.yml, engine-stack-move.yml and e2e-cross-language.yml set
# them on the step. All four are correct, so the guard asks the effective question rather than
# demanding one shape.
#
# ANCHORED AT A COMMAND POSITION, over comment-stripped lines, for the reason CLAUDE.md gives for
# every question about a shell command in a workflow: a text search cannot tell a command from a
# sentence about one. Measured on this tree, 2026-12-19: ci.yml's actionlint step has a comment
# reading "scripts/fetch-wasm-tools.sh exists because exactly that happened", and a bare substring
# search reports it as an unpinned fetch. The first version of this guard did exactly that.
FETCH_WASM_TOOLS_INVOCATION_RE = re.compile(
    r"(?:^|&&|\|\||[;|(])\s*"
    r"(?:(?:sudo|env|nohup|exec|bash|sh)\s+|-[A-Za-z]\S*\s+|[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*"
    # `./`-spelled is a real command form, not prose: it is what a step copied by hand often
    # carries, and the first version of this pattern missed it (measured 2026-12-19).
    r"(?:\./)?scripts/fetch-wasm-tools\.sh(?:\s|$)"
)
# `--self-test` needs no pin: it serves itself a synthetic release over file://, and ci.yml's Lint
# job runs exactly that with no env at all.
WASM_TOOLS_SELF_TEST_RE = re.compile(r"scripts/fetch-wasm-tools\.sh\s+--self-test\b")
WASM_TOOLS_PIN_VARS = ("WASM_TOOLS_VERSION", "WASM_TOOLS_SHA256")


def shell_command_lines(run: str) -> list[str]:
    """The run body's lines with shell comments dropped and `\\`-continuations joined.

    Not a shell parser: it is the two narrow readings CLAUDE.md names, so a command is not
    confused with prose about one. A line whose first non-space character is `#` is dropped
    whole; anything after an unquoted ` #` is dropped from the line. A trailing `\\` joins the
    next line to this one, so a command split across lines is still one command.
    """
    joined: list[str] = []
    pending = ""
    for raw in run.split("\n"):
        line = raw
        if line.lstrip().startswith("#"):
            continue
        if " #" in line:
            line = line.split(" #", 1)[0]
        stripped = line.rstrip()
        if stripped.endswith("\\"):
            pending += stripped[:-1] + " "
            continue
        joined.append(pending + line)
        pending = ""
    if pending:
        joined.append(pending)
    return joined


def find_unpinned_wasm_tools_fetches(path: str, doc: dict) -> list[str]:
    """Every step that fetches wasm-tools must be able to see both halves of its pin.

    Measured on this tree, 2026-12-19: fetch invocations in tier1-gate.yml (twice), chaos.yml,
    engine-stack-move.yml, e2e-cross-language.yml and hostcalls.yml, and one `--self-test` in
    ci.yml. Nothing checked any of them before this, which is how hostcalls.yml's first version
    reached CI without the pin and failed the required Python leg.
    """
    jobs = doc.get("jobs")
    if not isinstance(jobs, dict):
        return []
    workflow_env = doc.get("env") if isinstance(doc.get("env"), dict) else {}
    violations: list[str] = []
    for job_key, job in jobs.items():
        if not isinstance(job, dict):
            continue
        job_env = job.get("env") if isinstance(job.get("env"), dict) else {}
        for i, step in enumerate(job.get("steps") or []):
            run = step.get("run") if isinstance(step, dict) else None
            if not isinstance(run, str):
                continue
            invocations = [
                line for line in shell_command_lines(run)
                if FETCH_WASM_TOOLS_INVOCATION_RE.search(line) and not WASM_TOOLS_SELF_TEST_RE.search(line)
            ]
            if not invocations:
                continue
            step_env = step.get("env") if isinstance(step.get("env"), dict) else {}
            visible = {**workflow_env, **job_env, **step_env}
            missing = [name for name in WASM_TOOLS_PIN_VARS if name not in visible]
            if missing:
                violations.append(
                    f"{path}: job '{job_key}' step {i} runs `scripts/fetch-wasm-tools.sh` without "
                    f"{' and '.join(missing)} in scope (step, job or workflow env). The script refuses to "
                    f"fetch without both halves, so this step fails rather than skipping -- the shape that "
                    f"failed hostcalls.yml's first Python leg"
                )
    return violations


def guard_fetch_wasm_tools_is_pinned(errors: list[str]) -> None:
    for path in workflow_files():
        try:
            doc = load(path)
        except (Unexpandable, yaml.YAMLError):
            continue  # already reported by collect_jobs
        errors.extend(find_unpinned_wasm_tools_fetches(path, doc))


def self_test() -> int:
    """Known-positive/known-negative pairs for guard 6 -- see CLAUDE.md's
    known-positive discipline: a check that has never been shown capable of
    failing is not yet a check."""
    failures: list[str] = []
    cases = 0

    def check(label: str, yaml_text: str, want: list[str]):
        nonlocal cases
        cases += 1
        doc = yaml.safe_load(yaml_text)
        got = find_privileged_expression_violations("workflow.yml", doc)
        stripped = [g.split(". This workflow is triggered by")[0] for g in got]  # ignore the boilerplate
        if stripped != want:
            failures.append(f"{label}: got {stripped}, want {want}")

    # KNOWN-POSITIVE: cleat#2310's own acceptance criterion -- the exact shape
    # cleat#2150 found in review of #2309, before it ever ran.
    check(
        "planted github.event.workflow_run.head_branch in run:, workflow_run trigger",
        """
        on:
          workflow_run:
            workflows: ["Tier 1 Gate"]
            types: [completed]
        jobs:
          notify:
            runs-on: ubuntu-latest
            steps:
              - run: echo "${{ github.event.workflow_run.head_branch }}"
        """,
        ["workflow.yml: job 'notify' step 0 (run) splices "
         "`${{ github.event.workflow_run.head_branch }}` directly into its run text"],
    )

    # KNOWN-NEGATIVE: the fix for the case above -- the value goes through
    # env: and the run: body only ever refers to the shell variable it names.
    # This is cleat#2310's other acceptance criterion, and it is the actual
    # shape of tier1-push-failure-notifier.yml's "Quiet on green" step today.
    check(
        "same value routed through env: and read as a shell variable, workflow_run trigger",
        """
        on:
          workflow_run:
            workflows: ["Tier 1 Gate"]
            types: [completed]
        jobs:
          notify:
            runs-on: ubuntu-latest
            steps:
              - env:
                  HEAD_BRANCH: ${{ github.event.workflow_run.head_branch }}
                run: echo "$HEAD_BRANCH"
        """,
        [],
    )

    # KNOWN-NEGATIVE: the identical splice, but the workflow has no privileged
    # trigger. A `pull_request` workflow from a fork gets a read-only token
    # and no secrets, so this is a much smaller hole and out of this guard's
    # stated scope -- proves the guard is trigger-conditioned, not a blanket
    # ban on `${{ github.event.* }}` in run: everywhere.
    check(
        "same splice, pull_request trigger only -- not privileged",
        """
        on: pull_request
        jobs:
          build:
            runs-on: ubuntu-latest
            steps:
              - run: echo "${{ github.event.pull_request.title }}"
        """,
        [],
    )

    # KNOWN-POSITIVE: needs.*.outputs.*, inside an actions/github-script
    # script: rather than run:, and pull_request_target rather than
    # workflow_run -- both listed in the issue, neither exercised above.
    check(
        "needs.*.outputs.* in an actions/github-script script:, pull_request_target trigger",
        """
        on:
          pull_request_target:
            types: [opened]
        jobs:
          comment:
            runs-on: ubuntu-latest
            steps:
              - uses: actions/github-script@v9
                with:
                  script: |
                    core.notice("${{ needs.build.outputs.summary }}");
        """,
        ["workflow.yml: job 'comment' step 0 (script) splices "
         "`${{ needs.build.outputs.summary }}` directly into its script text"],
    )

    # KNOWN-POSITIVE: steps.*.outputs.*, wrapped in fromJSON() to confirm the
    # body scan is not anchored to the start of the expression
    # (EXPRESSION_BODY's own doc comment).
    check(
        "steps.*.outputs.* wrapped in fromJSON(), workflow_run trigger",
        """
        on:
          workflow_run:
            workflows: ["Tier 1 Gate"]
            types: [completed]
        jobs:
          notify:
            runs-on: ubuntu-latest
            steps:
              - id: resolve
                run: echo done
              - run: echo "${{ fromJSON(steps.resolve.outputs.payload).branch }}"
        """,
        ["workflow.yml: job 'notify' step 1 (run) splices "
         "`${{ fromJSON(steps.resolve.outputs.payload).branch }}` directly into its run text"],
    )

    # KNOWN-POSITIVE (cleat-review, reviewing this guard's first version on
    # cleat#2310's own PR): the env: HOP. B is assigned from event data one
    # step earlier, then read back as `${{ env.B }}` rather than `$B` -- still
    # an Actions-level splice into the run: text, not a shell variable read,
    # and it is the shape someone reaches for FIRST trying to satisfy a
    # denylisted version of this guard, because it looks like the fix.
    check(
        "env: hop -- env value itself set from event data, then spliced as ${{ env.X }}",
        """
        on:
          workflow_run:
            workflows: ["Tier 1 Gate"]
            types: [completed]
        jobs:
          notify:
            runs-on: ubuntu-latest
            steps:
              - env:
                  B: ${{ github.event.workflow_run.head_branch }}
                run: echo ${{ env.B }}
        """,
        ["workflow.yml: job 'notify' step 0 (run) splices `${{ env.B }}` directly into its run text"],
    )

    # KNOWN-POSITIVE (cleat-review): toJSON(github.event) has no trailing dot
    # after `github.event`, so a denylist pattern anchored on `github\.event\.`
    # cannot see it -- and it dumps the entire event payload, comment bodies
    # and all.
    check(
        "toJSON(github.event) -- no trailing dot, dumps the whole payload",
        """
        on:
          pull_request_target:
            types: [opened]
        jobs:
          build:
            runs-on: ubuntu-latest
            steps:
              - run: echo '${{ toJSON(github.event) }}'
        """,
        ["workflow.yml: job 'build' step 0 (run) splices "
         "`${{ toJSON(github.event) }}` directly into its run text"],
    )

    # KNOWN-POSITIVE (cleat-review): Actions expressions support index syntax
    # as an alternative to dot notation for the identical field.
    check(
        "bracket/index syntax for the same field a dot-notation denylist would have caught",
        """
        on:
          workflow_run:
            workflows: ["Tier 1 Gate"]
            types: [completed]
        jobs:
          notify:
            runs-on: ubuntu-latest
            steps:
              - run: echo "${{ github['event']['workflow_run']['head_branch'] }}"
        """,
        ["workflow.yml: job 'notify' step 0 (run) splices "
         "`${{ github['event']['workflow_run']['head_branch'] }}` directly into its run text"],
    )

    # KNOWN-POSITIVE (cleat-review and coordinator): issue_comment is
    # privileged too -- a comment body is authored by anyone with read access,
    # and the workflow runs with the base repo's write token. This is
    # cla-assistant.yml's own trigger, unscanned by this guard's first
    # version because PRIVILEGED_TRIGGERS only named workflow_run and
    # pull_request_target.
    check(
        "github.event.comment.body on an issue_comment trigger",
        """
        on:
          issue_comment:
            types: [created]
        jobs:
          react:
            runs-on: ubuntu-latest
            steps:
              - run: echo "${{ github.event.comment.body }}"
        """,
        ["workflow.yml: job 'react' step 0 (run) splices "
         "`${{ github.event.comment.body }}` directly into its run text"],
    )

    # KNOWN-NEGATIVE: SAFE_EXPRESSION_BODIES and runner.* are the only
    # expressions this guard allows directly in a privileged run:/script:, and
    # they must not be flagged or this guard would fail on ordinary, safe
    # workflows and nobody would keep it green. secrets.* is NOT on that
    # list -- it goes through env: like everything else, which is also
    # exercised here.
    check(
        "SAFE_EXPRESSION_BODIES, runner.*, and secrets.* via env: are not flagged",
        """
        on:
          workflow_run:
            workflows: ["Tier 1 Gate"]
            types: [completed]
        jobs:
          build:
            runs-on: ubuntu-latest
            steps:
              - env:
                  TOKEN: ${{ secrets.GITHUB_TOKEN }}
                run: >-
                  echo "${{ github.sha }} ${{ github.run_id }} ${{ github.run_attempt }}
                  ${{ github.repository }} ${{ github.workflow }} ${{ runner.os }}"
        """,
        [],
    )

    # KNOWN-NEGATIVE: a trusted expression used OUTSIDE run:/script: -- in an
    # `if:` condition -- is never spliced into shell or script text at all; it
    # is evaluated by the Actions runner itself. Proves this guard is scoped
    # to the two vectors named in cleat#2310, not a blanket ban on
    # `${{ github.event.* }}` anywhere in a privileged workflow.
    check(
        "github.event.* in an if: condition is out of scope, not a run:/script: splice",
        """
        on:
          pull_request_target:
            types: [opened]
        jobs:
          build:
            runs-on: ubuntu-latest
            steps:
              - if: github.event.pull_request.draft == false
                run: echo ok
        """,
        [],
    )

    # KNOWN-POSITIVE/NEGATIVE pair for EXPRESSION_ALLOWLIST itself (cleat#2797):
    # the grant must follow the expression's TEXT, not the step's POSITION.
    # Two steps, two distinct untrusted splices, one workflow. A grant for
    # step 0's exact expression must suppress only that one -- and must keep
    # suppressing it after the two steps swap places, proving the key is not
    # secretly the index a naive implementation would use instead.
    ALLOWLIST_YAML = """
        on:
          workflow_run:
            workflows: ["Tier 1 Gate"]
            types: [completed]
        jobs:
          notify:
            runs-on: ubuntu-latest
            steps:
              - run: echo "${{ github.event.workflow_run.head_branch }}"
              - run: echo "${{ github.event.workflow_run.head_sha }}"
        """
    GRANTED_BODY = "github.event.workflow_run.head_branch"
    UNGRANTED_VIOLATION = (
        "workflow.yml: job 'notify' step 1 (run) splices "
        "`${{ github.event.workflow_run.head_sha }}` directly into its run text"
    )
    EXPRESSION_ALLOWLIST[("workflow.yml", "notify", GRANTED_BODY)] = (
        "cleat#2797 self-test fixture, not a real grant"
    )
    try:
        check(
            "EXPRESSION_ALLOWLIST grants by expression text: the granted "
            "splice is suppressed, the other one is not",
            ALLOWLIST_YAML,
            [UNGRANTED_VIOLATION],
        )

        # Same two expressions, steps swapped -- the granted one is now at
        # index 1, the ungranted one at index 0. An index-keyed allowlist
        # would silently start granting the WRONG expression here; a
        # text-keyed one keeps suppressing the same one it was actually
        # granted for, at whichever position it now sits.
        SWAPPED_YAML = """
            on:
              workflow_run:
                workflows: ["Tier 1 Gate"]
                types: [completed]
            jobs:
              notify:
                runs-on: ubuntu-latest
                steps:
                  - run: echo "${{ github.event.workflow_run.head_sha }}"
                  - run: echo "${{ github.event.workflow_run.head_branch }}"
            """
        SWAPPED_UNGRANTED_VIOLATION = (
            "workflow.yml: job 'notify' step 0 (run) splices "
            "`${{ github.event.workflow_run.head_sha }}` directly into its run text"
        )
        check(
            "EXPRESSION_ALLOWLIST survives the granted expression moving to "
            "a different step index",
            SWAPPED_YAML,
            [SWAPPED_UNGRANTED_VIOLATION],
        )

        # The SAME expression text, spliced in a DIFFERENT job of the same
        # workflow. A grant for job "notify" must not leak into job "other" --
        # job_id is part of the key precisely so a body-only lookup (which
        # would pass every case above just as well) cannot creep in unnoticed
        # (cleat-review, N1 on this PR).
        OTHER_JOB_YAML = """
            on:
              workflow_run:
                workflows: ["Tier 1 Gate"]
                types: [completed]
            jobs:
              other:
                runs-on: ubuntu-latest
                steps:
                  - run: echo "${{ github.event.workflow_run.head_branch }}"
            """
        OTHER_JOB_VIOLATION = (
            "workflow.yml: job 'other' step 0 (run) splices "
            "`${{ github.event.workflow_run.head_branch }}` directly into its run text"
        )
        check(
            "EXPRESSION_ALLOWLIST does not leak a grant across job_id, "
            "even for the identical expression text",
            OTHER_JOB_YAML,
            [OTHER_JOB_VIOLATION],
        )
    finally:
        del EXPRESSION_ALLOWLIST[("workflow.yml", "notify", GRANTED_BODY)]

    # --- guard 7: the PyPI approval must land AFTER the build ---------------
    def check_publish(label: str, yaml_text: str, want_count: int, want_substrings: list[str]):
        nonlocal cases
        cases += 1
        got = find_publish_approval_order_violations("workflow.yml", yaml.safe_load(yaml_text))
        missing = [w for w in want_substrings if not any(w in g for g in got)]
        if missing or len(got) != want_count:
            failures.append(
                f"{label}: {len(got)} problems, want {want_count}; missing {missing}; got {got}"
            )

    GOOD_PUBLISH = """
        on:
          push:
            tags: ["v*"]
        permissions:
          contents: read
        jobs:
          build:
            runs-on: ubuntu-latest
            steps:
              - uses: actions/checkout@v7
              - name: Verify the tag matches pyproject.toml's version
                run: ./check.sh
              - run: python -m build
              - uses: actions/upload-artifact@v7
                with:
                  name: python-sdk-dist
                  path: python-sdk/dist/
          publish:
            needs: build
            runs-on: ubuntu-latest
            environment: pypi
            permissions:
              id-token: write
              actions: read
            steps:
              - uses: actions/download-artifact@v7
                with:
                  name: python-sdk-dist
                  path: python-sdk/dist/
              - uses: pypa/gh-action-pypi-publish@release/v1
                with:
                  packages-dir: python-sdk/dist/
        """

    # KNOWN-NEGATIVE: the split. The gate pauses in `publish`, with the
    # distributions already built and downloadable.
    check_publish("split build/publish, environment on the publisher", GOOD_PUBLISH, 0, [])

    # KNOWN-POSITIVE, and this is the shape the guard was written for: ONE job
    # carrying both the environment and the build. It is publish-pypi.yml before
    # the split, measured 2026-09-26, and its tag guard therefore ran AFTER the
    # approval -- which is the thing the owner could not see.
    check_publish(
        "single job, environment on the builder (the pre-split shape)",
        """
        on:
          push:
            tags: ["v*"]
        jobs:
          publish:
            runs-on: ubuntu-latest
            environment: pypi
            steps:
              - uses: actions/checkout@v7
              - name: Verify the tag matches pyproject.toml's version
                run: ./check.sh
              - run: python -m build
              - uses: pypa/gh-action-pypi-publish@release/v1
                with:
                  packages-dir: python-sdk/dist/
        """,
        4,
        [
            "carries the tag guard AND an environment",
            "downloads no artifact",
            "does not `needs:` anything",
            "has no effective id-token: write",
        ],
    )

    # KNOWN-POSITIVE: the plausible regression -- `environment:` lifted to the
    # workflow, where it gates EVERY job and the approval lands before `build`
    # has run. It still publishes correctly, and it is silent until a real tag
    # unless something like this guard is watching.
    # NOTE ON THE ANCHORS: they are indented to GOOD_PUBLISH's own base (8
    # spaces), NOT to publish-pypi.yml's. A first draft copied the real file's
    # 4-space shape, which injected a line at the wrong depth and made the
    # mutation unparseable -- a self-test that fails to build its own fixture
    # reports the fixture, not the guard.
    check_publish(
        "environment lifted to workflow level",
        GOOD_PUBLISH.replace(
            "        permissions:\n          contents: read\n",
            "        environment: pypi\n        permissions:\n          contents: read\n",
            1,
        ),
        1,
        ["workflow-level `environment:` gates EVERY job"],
    )

    # KNOWN-POSITIVE: id-token moved back to workflow level, where the build job
    # -- which runs `pip install build` and `python -m build`, i.e. code fetched
    # from PyPI -- also holds a token-minting capability.
    check_publish(
        "id-token: write left at workflow level",
        GOOD_PUBLISH.replace(
            "        permissions:\n          contents: read\n",
            "        permissions:\n          contents: read\n          id-token: write\n",
            1,
        ).replace(
            "            permissions:\n              id-token: write\n              actions: read\n",
            "",
            1,
        ),
        1,
        ["also reaches job 'build'"],
    )

    # KNOWN-POSITIVE: the publisher does not wait for the build.
    check_publish(
        "publisher does not need: the build",
        GOOD_PUBLISH.replace("            needs: build\n", "", 1),
        1,
        ["does not `needs:` anything"],
    )

    # ---- guard 8: lint-step wrapper (cleat#2895/#2902) --------------------
    # Built as a Python dict directly, not YAML text -- the thing under test
    # is the shape of a `run:` STRING, which is identical whether it arrived
    # via a block scalar or a quoted one-liner, and a dict skips a second
    # layer of string-escaping bugs in the fixture itself.

    def wrapped_step(name: str, content: str = "true") -> dict:
        return {
            "name": name,
            "if": "always()",
            "run": f"bash -e <<'LINT_GUARD_EOF' || echo \"{name}\" >> \"$LINT_FAILURES_FILE\"\n{content}\nLINT_GUARD_EOF\n",
        }

    checkout_step = {"uses": "actions/checkout@v7"}
    setup_step = {"name": "Setup Go", "uses": "actions/setup-go@v7", "if": "always()"}
    aggregator_step = {
        "name": AGGREGATOR_STEP_NAME,
        "if": "always()",
        "run": 'if [ -s "$LINT_FAILURES_FILE" ]; then exit 1; fi\n',
    }

    def good_steps() -> list:
        return [checkout_step, wrapped_step("Guard A"), setup_step, wrapped_step("Guard B"), aggregator_step]

    def check_lint(label: str, steps: list, want) -> None:
        nonlocal cases
        cases += 1
        got = find_lint_step_wrapper_violations("ci.yml", {"jobs": {"lint": {"steps": steps}}})
        if want is None:
            if got:
                failures.append(f"{label}: expected no violations, got {got}")
        elif not any(want in g for g in got):
            failures.append(f"{label}: expected a violation containing {want!r}, got {got}")

    # KNOWN-NEGATIVE: the correct shape -- checkout, a wrapped guard, a bare
    # `uses:` setup step, another wrapped guard, the aggregator last. This is
    # the shape #2896 shipped and #2909 landed a second instance of three
    # hours later; both are this guard's real-world known-positives, checked
    # separately by running the whole script clean against the real tree.
    check_lint("correct shape", good_steps(), None)

    # KNOWN-NEGATIVE: `always() && (...)` form, used by "Doc-comment
    # reattachment guard" for its narrower pre-existing condition.
    guarded = good_steps()
    guarded[1]["if"] = "always() && (github.event_name == 'pull_request')"
    check_lint("always() && (...) form accepted", guarded, None)

    # KNOWN-POSITIVE: a run: step missing if: always() entirely -- the exact
    # cascade #2895 was filed over.
    missing_if = good_steps()
    del missing_if[1]["if"]
    check_lint("run: step missing if: always()", missing_if, "missing `if: always()`")

    # KNOWN-POSITIVE: a bare `uses:` step (Setup Go/Python/Rust) missing
    # if: always() -- the same requirement applies even with nothing to wrap.
    setup_missing_if = good_steps()
    del setup_missing_if[2]["if"]
    check_lint("uses:-only step missing if: always()", setup_missing_if, "missing `if: always()`")

    # KNOWN-POSITIVE: if: always() present, but the run: content was never
    # wrapped at all -- a plain `run: echo hi`. This is the actual failure
    # mode #2902 was filed for: a third party who remembers if: always() but
    # not the wrapper.
    unwrapped = good_steps()
    unwrapped[1]["run"] = "echo hi\n"
    check_lint("if: always() present but run: not wrapped", unwrapped, "does not open with")

    # KNOWN-POSITIVE: wrapped, but the echoed name doesn't match the step's
    # own `name:` -- a copy-paste from a neighboring step that would
    # misattribute a failure to the wrong guard in the aggregator's report.
    wrong_name = good_steps()
    wrong_name[1]["run"] = wrapped_step("Guard A")["run"].replace('"Guard A"', '"Guard Z"')
    check_lint("wrapper echoes the wrong step name", wrong_name, "records this failure under")

    # KNOWN-POSITIVE: the heredoc opens (and the `|| echo ...` is present)
    # but there is no bare closing delimiter line -- a malformed heredoc
    # whose body silently swallows the rest of the step.
    malformed = good_steps()
    malformed[1]["run"] = (
        'bash -e <<\'LINT_GUARD_EOF\' || echo "Guard A" >> "$LINT_FAILURES_FILE"\ntrue\n'
    )
    check_lint("heredoc opens but never closes", malformed, "no bare")

    # KNOWN-POSITIVE: the aggregator step itself missing if: always().
    agg_missing_if = good_steps()
    del agg_missing_if[-1]["if"]
    check_lint("aggregator missing if: always()", agg_missing_if, f"'{AGGREGATOR_STEP_NAME}' needs")

    # KNOWN-POSITIVE: a step added AFTER the aggregator -- it would never
    # have its own failure folded into what the aggregator already reported.
    agg_not_last = good_steps()
    agg_not_last.append(wrapped_step("Guard C"))
    check_lint("aggregator is not the last step", agg_not_last, "must be the LAST step")

    # KNOWN-POSITIVE: no aggregator step at all -- nothing in the job can
    # ever fail it, so every `if: always()`-wrapped guard above is decoration.
    agg_absent = good_steps()[:-1]
    check_lint("no aggregator step at all", agg_absent, f"has no '{AGGREGATOR_STEP_NAME}' step")

    # KNOWN-NEGATIVE: a workflow with no `lint` job at all is out of scope,
    # not a violation -- this guard is specific to ci.yml's job by that name.
    got_no_lint = find_lint_step_wrapper_violations("other.yml", {"jobs": {"build": {"steps": []}}})
    cases += 1
    if got_no_lint:
        failures.append(f"no 'lint' job present: expected [], got {got_no_lint}")

    # --- guard 9: published/loaded images take their labels from the script --
    def check_labels(label: str, yaml_text: str, want_count: int, want_substrings: list[str], want_examined: int):
        nonlocal cases
        cases += 1
        got, examined = find_image_label_violations("workflow.yml", yaml.safe_load(yaml_text))
        missing = [w for w in want_substrings if not any(w in g for g in got)]
        if missing or len(got) != want_count or examined != want_examined:
            failures.append(
                f"{label}: {len(got)} problems (want {want_count}), examined {examined} (want {want_examined}); "
                f"missing {missing}; got {got}"
            )

    def labels_job(build_with: str, extra_steps: str = "", producer: str = None) -> str:
        producer = producer or "python3 scripts/oci_image_labels.py emit --repo r/r --ref x --sha y >> \"$GITHUB_OUTPUT\""
        return f"""
        jobs:
          image:
            runs-on: ubuntu-latest
            steps:
              - uses: actions/checkout@v7
              - id: labels
                run: {producer}
              - uses: docker/build-push-action@v7
                with:
{build_with}
{extra_steps}
        """

    GOOD_PUSH = "                  push: true\n                  labels: ${{ steps.labels.outputs.labels }}"
    check_labels("good: push with labels from the script", labels_job(GOOD_PUSH), 0, [], 1)
    # KNOWN-POSITIVE: release.yml as it was at v0.5.0 -- a pushing build with no labels.
    check_labels("KNOWN-POSITIVE: push with no labels (v0.5.0)", labels_job("                  push: true"), 1,
                 ["is not ${{ steps.<id>.outputs.labels }}"], 1)
    # KNOWN-POSITIVE: the rc path's shape -- a copy of the labels inline.
    check_labels("KNOWN-POSITIVE: inline copy of the labels", labels_job(
        "                  push: true\n                  labels: |\n                    org.opencontainers.image.revision=${{ github.sha }}"),
        1, ["is not ${{ steps.<id>.outputs.labels }}"], 1)
    check_labels("KNOWN-POSITIVE: labels from a step that does not run emit", labels_job(GOOD_PUSH, producer="echo hi"), 1,
                 ["not an earlier step that runs"], 1)
    LOADED = "                  push: false\n                  load: true\n                  labels: ${{ steps.labels.outputs.labels }}"
    check_labels("KNOWN-POSITIVE: loaded image never checked", labels_job(LOADED), 1,
                 ["no later step in the job runs"], 1)
    check_labels("good: loaded image checked", labels_job(
        LOADED, "              - run: python3 scripts/oci_image_labels.py check --image i --repo r/r --ref x --sha y"), 0, [], 1)
    # KNOWN-NEGATIVE: a build that neither pushes nor loads is out of scope.
    check_labels("KNOWN-NEGATIVE: push false, no load", labels_job("                  push: false"), 0, [], 0)
    # A workflow with no build at all examines nothing; the real-tree wrapper reports that.
    check_labels("no build at all examines nothing", "jobs:\n  a:\n    runs-on: x\n    steps:\n      - run: true\n", 0, [], 0)


    # Guard 10 -- MySQL health start period (cleat#3936). Synthetic pairs for the
    # rule; the real tree is the known-positive that shipped without them.
    MYSQL_DIGEST = ("mirror.gcr.io/library/mysql:8.4.11@sha256:"
                    "b3b90af2a6552ae30c266fdb7d5dd55f3afb72404bb78d37fe8a23eb857fd3fb")

    def mysql_job(options: str, service: str = "mysql", image: str = MYSQL_DIGEST) -> str:
        body = "".join(f"          {line}\n" for line in options.split("\n") if line)
        return ("jobs:\n  t:\n    runs-on: ubuntu-latest\n    services:\n"
                f"      {service}:\n        image: {image}\n        options: >-\n" + body)

    def check_mysql(label: str, yaml_text: str, want: int, phrase: str = ""):
        nonlocal cases
        cases += 1
        doc = yaml.safe_load(yaml_text)
        got = []
        for job_id, service_id, image, options in mysql_services("workflow.yml", doc):
            violation = mysql_health_start_period_violation(
                "workflow.yml", job_id, service_id, image, options)
            if violation:
                got.append(violation)
        if len(got) != want:
            failures.append(f"{label}: got {got}, want {want} problem(s)")
        elif phrase and phrase not in got[0]:
            failures.append(f"{label}: got {got[0]!r}, want it to name {phrase!r}")

    # KNOWN-POSITIVE: the shape that failed a required job on 2026-11-16.
    check_mysql("KNOWN-POSITIVE: mysql with no start period",
                mysql_job("--health-interval 10s\n--health-retries 5"), 1,
                "sets no --health-start-period")
    # KNOWN-NEGATIVE: the fix, exactly as multi-db-ci.yml already had it.
    check_mysql("KNOWN-NEGATIVE: mysql with 60s start period and 15 retries",
                mysql_job("--health-interval 10s\n--health-retries 15\n"
                          "--health-start-period 60s"), 0)
    # KNOWN-POSITIVE: present but shorter than the measured boot -- a decoration.
    check_mysql("KNOWN-POSITIVE: 30s start period is under the 60s floor",
                mysql_job("--health-retries 15\n--health-start-period 30s"), 1,
                "under the 60s")
    # KNOWN-NEGATIVE: the `=` form and a duration written in minutes.
    check_mysql("KNOWN-NEGATIVE: --health-start-period=1m",
                mysql_job("--health-start-period=1m"), 0)
    # KNOWN-POSITIVE: a value this guard cannot read fails closed, not open.
    check_mysql("KNOWN-POSITIVE: unreadable start period",
                mysql_job("--health-start-period boot"), 1,
                "cannot read as a duration")
    # KNOWN-NEGATIVE: scope -- a postgres service with no start period is not
    # this guard's business, and the matcher must not fire on it.
    check_mysql("KNOWN-NEGATIVE: postgres is out of scope",
                mysql_job("--health-interval 10s", service="postgres",
                          image="postgres:16@sha256:" + "0" * 64), 0)
    # KNOWN-NEGATIVE: an unprefixed image is still MySQL -- proves the matcher
    # keys on the repository name rather than on the mirror.gcr.io prefix.
    check_mysql("KNOWN-NEGATIVE: unprefixed mysql image with a start period",
                mysql_job("--health-start-period 60s",
                          image="mysql:8.4.11@sha256:" + "0" * 64), 0)

    # WASMTIME PREPARE (cleat#3701). Known-positives first: each one is a way the real tree could lose the step and keep passing every other check.
    def prep(label: str, steps: list, want: int, text: str = ""):
        nonlocal cases
        cases += 1
        got = find_wasmtime_prepare_violations("w.yml", {"jobs": {"j": {"steps": steps}}})
        if len(got) != want or (text and not any(text in g for g in got)):
            failures.append(f"wasmtime prepare / {label}: want {want} violation(s) containing {text!r}, got {got}")

    go = {"uses": "actions/setup-go@v7", "if": "always()"}
    good = {"name": "Prepare", "if": "always()", "run": 'bash "$GITHUB_WORKSPACE/scripts/wasmtime-archive.sh" prepare'}
    prep("KNOWN-NEGATIVE: setup-go then the prepare step with the same if", [go, good], 0)
    prep("KNOWN-NEGATIVE: the Lint job's wrapped form", [go, {"if": "always()", "run": "bash -e <<'X' || echo n >> f\nbash scripts/wasmtime-archive.sh prepare\nX"}], 0)
    prep("KNOWN-NEGATIVE: a job with no setup-go needs nothing", [{"run": "echo hi"}], 0)
    prep("KNOWN-POSITIVE: setup-go is the last step", [go], 1, "is not followed")
    prep("KNOWN-POSITIVE: the prepare step is two steps later", [go, {"run": "echo between"}, good], 1, "is not followed")
    prep("KNOWN-POSITIVE: the next step runs the script but not `prepare`", [go, {"if": "always()", "run": "bash scripts/wasmtime-archive.sh self-test"}], 1, "is not followed")
    prep("KNOWN-POSITIVE: the next step only mentions the script in a comment-free echo", [go, {"if": "always()", "run": "echo wasmtime-archive.sh"}], 1, "is not followed")
    prep("KNOWN-POSITIVE: the if conditions differ", [go, dict(good, **{"if": "success()"})], 1, "different `if:`")
    prep("KNOWN-POSITIVE: the prepare step has no if where setup-go has one", [go, {"run": good["run"]}], 1, "different `if:`")
    prep("KNOWN-POSITIVE: two setup-go steps, only the first followed", [go, good, go], 1, "step 2")

    def unprep(label: str, steps: list, want: int):
        nonlocal cases
        cases += 1
        got = find_unprepared_go_jobs("w.yml", {"jobs": {"j": {"steps": steps}}})
        if len(got) != want:
            failures.append(f"unprepared go job / {label}: want {want}, got {got}")

    unprep("KNOWN-POSITIVE: go install of the checkout with no setup-go and no prepare", [{"run": "CGO_ENABLED=0 go install ./cmd/cleat"}], 1)
    unprep("KNOWN-POSITIVE: a go test on a continuation of a multi-line run", [{"run": "set -e\ncd x\ngo test ./engine/"}], 1)
    unprep("KNOWN-NEGATIVE: the same job with the prepare step", [{"run": "bash scripts/wasmtime-archive.sh prepare"}, {"run": "CGO_ENABLED=0 go install ./cmd/cleat"}], 0)
    unprep("KNOWN-NEGATIVE: a tool installed by version is not a build of the checkout", [{"run": "go install golang.org/x/vuln/cmd/govulncheck@v1.1.4"}], 0)
    unprep("KNOWN-NEGATIVE: prose about go build in a comment", [{"run": "# we used to go build here\necho hi"}], 0)
    unprep("KNOWN-POSITIVE: go list of the checkout with no prepare (the commands summary job's shape)", [{"run": "set -euo pipefail\ngo list ./cmd/cleat/... ./cmd/cleat-worker/... | LC_ALL=C sort > x.txt"}], 1)
    unprep("KNOWN-POSITIVE: go generate of the checkout with no prepare", [{"run": "go generate ./..."}], 1)
    unprep("KNOWN-NEGATIVE: the same go list with the workspace off", [{"run": "set -euo pipefail\nGOWORK=off go list ./cmd/cleat/... | LC_ALL=C sort > x.txt"}], 0)
    unprep("KNOWN-NEGATIVE: go list with the prepare step", [{"run": "bash scripts/wasmtime-archive.sh prepare"}, {"run": "go list ./cmd/cleat/..."}], 0)
    unprep("KNOWN-POSITIVE: go mod download loads the replaced module (exit 1 without the directory)", [{"run": "go mod download"}], 1)
    unprep("KNOWN-POSITIVE: go mod graph", [{"run": "go mod graph | head"}], 1)
    unprep("KNOWN-POSITIVE: go mod verify", [{"run": "go mod verify"}], 1)
    unprep("KNOWN-POSITIVE: the command follows a cd and &&", [{"run": "cd x && go build ./..."}], 1)
    unprep("KNOWN-POSITIVE: the command is inside $( )", [{"run": "pkgs=$(go list ./cmd/...)"}], 1)
    unprep("KNOWN-POSITIVE: the command follows a pipe", [{"run": "echo x | go test ./engine/"}], 1)
    unprep("KNOWN-POSITIVE: GOWORK=off covers its own command only, not a build later on the same line", [{"run": "GOWORK=off go list ./a && go build ./b"}], 1)
    unprep("KNOWN-POSITIVE: GOWORK=off written elsewhere on the line exempts nothing", [{"run": "echo GOWORK=off ; go build ./b"}], 1)
    unprep("KNOWN-NEGATIVE: GOWORK=off on the command itself, after a cd", [{"run": "cd x && GOWORK=off go list ./a"}], 0)
    unprep("KNOWN-NEGATIVE: two GOWORK=off commands on one line", [{"run": "GOWORK=off go list ./a && GOWORK=off go mod download"}], 0)
    unprep("KNOWN-NEGATIVE: the words inside an echo are prose", [{"run": 'echo "go build is slow"'}], 0)
    unprep("KNOWN-NEGATIVE: go mod edit does not load packages", [{"run": "go mod edit -json"}], 0)
    unprep("KNOWN-NEGATIVE: GOWORK=off go mod download", [{"run": "GOWORK=off go mod download"}], 0)
    unprep("KNOWN-NEGATIVE: go mod tidy loads but does not read go.work (exit 0 measured)", [{"run": "go mod tidy"}], 0)
    unprep("KNOWN-NEGATIVE: no go at all", [{"run": "make tla"}], 0)
    # cleat#4598: two permissive gaps, each a command the rule is meant to see and did not. Every one of these was measured against the pre-fix regex
    # first (it reported 0 for each positive) and then against the fixed one.
    unprep("KNOWN-POSITIVE (cleat#4598): a build before an && is not hidden by a by-version install after it", [{"run": "go build ./... && go install golang.org/x/vuln/cmd/govulncheck@v1.1.4"}], 1)
    unprep("KNOWN-POSITIVE (cleat#4598): a build before a ; is not hidden by an @ later on the line", [{"run": "go test ./engine/ ; echo done user@host"}], 1)
    unprep("KNOWN-POSITIVE (cleat#4598): an env word before the assignments", [{"run": "env FOO=1 go build ./..."}], 1)
    unprep("KNOWN-POSITIVE (cleat#4598): env with a flag and no assignment", [{"run": "env -i go build ./..."}], 1)
    unprep("KNOWN-POSITIVE (cleat#4598): sudo before the assignments", [{"run": "sudo FOO=1 go build ./..."}], 1)
    unprep("KNOWN-POSITIVE (cleat#4598): env after a cd and &&", [{"run": "cd x && env CGO_ENABLED=0 go install ./cmd/cleat"}], 1)
    unprep("KNOWN-NEGATIVE (cleat#4598): two by-version installs on one line are both not builds of the checkout", [{"run": "go install a.example/x@v1 && go install b.example/y@v2"}], 0)
    unprep("KNOWN-NEGATIVE (cleat#4598): a by-version install behind env is still not a build of the checkout", [{"run": "env GOBIN=/tmp go install golang.org/x/vuln/cmd/govulncheck@v1.1.4"}], 0)
    unprep("KNOWN-NEGATIVE (cleat#4598): env GOWORK=off exempts its own command", [{"run": "env GOWORK=off go build ./..."}], 0)
    unprep("KNOWN-NEGATIVE (cleat#4598): sudo GOWORK=off exempts its own command", [{"run": "sudo GOWORK=off go list ./..."}], 0)
    unprep("KNOWN LIMIT (cleat#4598): a timeout wrapper hides the command; listed in the comment above GO_BUILD_LINE_RE, flip this to 1 when it is modelled", [{"run": "timeout 20m go test ./engine/"}], 0)
    unprep("KNOWN LIMIT (cleat#4598): a time wrapper hides the command; listed in the comment above GO_BUILD_LINE_RE, flip this to 1 when it is modelled", [{"run": "time go build ./..."}], 0)
    unprep("KNOWN-POSITIVE (cleat#4598): env GOWORK=off exempts only its own command, not a later build", [{"run": "env GOWORK=off go list ./a && env FOO=1 go build ./b"}], 1)

    # --- the PR-edit gate's job shapes (cleat#4193 S7a) ---------------------
    # A NON-required job that must not report `skipped` (the host-call
    # aggregate) carries the required jobs' step-guarded shape. Three cases,
    # because the shape can be right, half-applied, or absent, and the middle
    # one is the one a later edit produces by deleting a single `if:`.
    def edit_gate(label: str, jobs_yaml: str, want: int):
        nonlocal cases
        cases += 1
        doc = yaml.safe_load("jobs:\n  edit-gate:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo gate\n" + jobs_yaml)
        got = find_edit_gate_violations("workflow.yml", doc, required=["Some Required Context"])
        if len(got) != want:
            failures.append(f"{label}: got {len(got)} problems, want {want}; got {got}")

    edit_gate(
        "KNOWN-NEGATIVE: a non-required job with the sentinel + guarded-step shape",
        """
  aggregate:
    name: aggregate
    needs: [edit-gate]
    if: ${{ always() }}
    runs-on: ubuntu-latest
    steps:
      - name: Nothing to do -- this head already passed
        if: ${{ needs.edit-gate.outputs.skip == 'true' }}
        run: echo done
      - name: Aggregate
        if: ${{ needs.edit-gate.outputs.skip != 'true' }}
        run: echo aggregate
        """,
        0,
    )
    edit_gate(
        "KNOWN-POSITIVE: the same shape with the last step's `if:` removed",
        """
  aggregate:
    name: aggregate
    needs: [edit-gate]
    if: ${{ always() }}
    runs-on: ubuntu-latest
    steps:
      - name: Nothing to do -- this head already passed
        if: ${{ needs.edit-gate.outputs.skip == 'true' }}
        run: echo done
      - name: Aggregate
        run: echo aggregate
        """,
        1,
    )
    edit_gate(
        "KNOWN-POSITIVE: neither shape -- no skip output anywhere",
        """
  aggregate:
    name: aggregate
    needs: [edit-gate]
    if: ${{ always() }}
    runs-on: ubuntu-latest
    steps:
      - run: echo aggregate
        """,
        1,
    )

    # --- wasm-tools fetch pin (cleat#4193 S7a; the class cleat#5154's fix range hit) ---------
    # Every invocation on this tree supplies both halves, from one of three scopes: the step's env
    # (hostcalls.yml, engine-stack-move.yml, e2e-cross-language.yml), the job's env (chaos.yml) and
    # the workflow's top-level env (tier1-gate.yml). Each shape is a negative control below, and the
    # positive is the shape hostcalls.yml shipped first: the script's body copied without the two env
    # lines above it. Deliberately no count here: the population grows, and a census in a comment is
    # wrong the next time a workflow is added (CLAUDE.md, "a count of a growing population is
    # guaranteed to be wrong"). Re-derive the population with
    # `grep -rn 'fetch-wasm-tools\.sh' .github/workflows/`.
    def wasmfetch(label: str, steps: list, want: int, job_env: dict | None = None, top_env: dict | None = None):
        nonlocal cases
        cases += 1
        job = {"runs-on": "ubuntu-latest", "steps": steps}
        if job_env is not None:
            job["env"] = job_env
        doc: dict = {"jobs": {"j": job}}
        if top_env is not None:
            doc["env"] = top_env
        got = find_unpinned_wasm_tools_fetches("w.yml", doc)
        if len(got) != want:
            failures.append(f"wasm-tools pin / {label}: want {want}, got {got}")

    pin = {"WASM_TOOLS_VERSION": "1.255.0", "WASM_TOOLS_SHA256": "a" * 64}
    fetch = "bash scripts/fetch-wasm-tools.sh \"${RUNNER_TEMP}/wasm-tools.tar.gz\""
    wasmfetch("KNOWN-POSITIVE: the fetch with no pin anywhere (hostcalls.yml's first shape)", [{"run": fetch}], 1)
    wasmfetch("KNOWN-POSITIVE: only the version half", [{"run": fetch, "env": {"WASM_TOOLS_VERSION": "1.255.0"}}], 1)
    wasmfetch("KNOWN-POSITIVE: only the digest half", [{"run": fetch, "env": {"WASM_TOOLS_SHA256": "a" * 64}}], 1)
    wasmfetch("KNOWN-NEGATIVE: both halves on the step (hostcalls.yml today)", [{"run": fetch, "env": pin}], 0)
    wasmfetch("KNOWN-NEGATIVE: both halves on the job (chaos.yml today)", [{"run": fetch}], 0, job_env=pin)
    wasmfetch("KNOWN-NEGATIVE: both halves at the workflow top level (tier1-gate.yml today)", [{"run": fetch}], 0, top_env=pin)
    wasmfetch("KNOWN-NEGATIVE: `--self-test` needs no pin (ci.yml's Lint step)", [{"run": "scripts/fetch-wasm-tools.sh --self-test"}], 0)
    wasmfetch("KNOWN-NEGATIVE: a step that only mentions the script in prose", [{"run": "echo scripts/fetch-wasm-tools.sh"}], 0)
    # The real false positive this guard produced on its first run: ci.yml's actionlint step names
    # the script in a shell comment. Measured 2026-12-19 -- the unanchored version flagged it.
    wasmfetch("KNOWN-NEGATIVE: a shell comment naming the script (ci.yml's actionlint step)",
              [{"run": "# scripts/fetch-wasm-tools.sh exists because exactly that happened\necho hi"}], 0)
    wasmfetch("KNOWN-NEGATIVE: a trailing comment after a real command",
              [{"run": "echo hi  # scripts/fetch-wasm-tools.sh is elsewhere"}], 0)
    wasmfetch("KNOWN-POSITIVE: the fetch is a line in a multi-line run, as the real ones are",
              [{"run": "set -euo pipefail\n" + fetch + "\nwasm-tools --version"}], 1)
    wasmfetch("KNOWN-POSITIVE: the fetch after a && on the same line",
              [{"run": "mkdir -p x && " + fetch}], 1)
    wasmfetch("KNOWN-POSITIVE: a backslash-continued fetch", [{"run": "bash scripts/fetch-wasm-tools.sh \\\n  \"${RUNNER_TEMP}/w.tar.gz\""}], 1)
    wasmfetch("KNOWN-POSITIVE: behind sudo", [{"run": "sudo bash scripts/fetch-wasm-tools.sh /tmp/w.tgz"}], 1)
    wasmfetch("KNOWN-POSITIVE: behind env with assignments", [{"run": "env FOO=1 bash scripts/fetch-wasm-tools.sh /tmp/w.tgz"}], 1)
    # `./`-spelled. Measured 2026-12-19 on the pattern as first shipped: it matched none of these,
    # so a step copied by hand with a `./` prefix would have fetched unpinned with the guard green.
    wasmfetch("KNOWN-POSITIVE: `./`-spelled with no pin", [{"run": "./scripts/fetch-wasm-tools.sh /tmp/w.tgz"}], 1)
    wasmfetch("KNOWN-POSITIVE: `bash ./`-spelled with only the version half",
              [{"run": "bash ./scripts/fetch-wasm-tools.sh /tmp/w.tgz", "env": {"WASM_TOOLS_VERSION": "1.255.0"}}], 1)
    wasmfetch("KNOWN-NEGATIVE: `bash ./`-spelled with both halves",
              [{"run": "bash ./scripts/fetch-wasm-tools.sh /tmp/w.tgz", "env": pin}], 0)
    wasmfetch("KNOWN-NEGATIVE: `./`-spelled `--self-test` needs no pin",
              [{"run": "./scripts/fetch-wasm-tools.sh --self-test"}], 0)
    wasmfetch("KNOWN-NEGATIVE: prose naming the `./`-spelled script",
              [{"run": "echo 'see ./scripts/fetch-wasm-tools.sh'"}], 0)
    # KNOWN LIMIT, listed rather than left to be discovered: a command behind a shell keyword (`if`,
    # `then`, `while`) is not seen. Nothing on the tree invokes the script that way, and the miss errs
    # toward a violation NOT reported, never toward a false one. Flip this to 1 when it is modelled.
    wasmfetch("KNOWN LIMIT: behind an `if` keyword", [{"run": "if bash scripts/fetch-wasm-tools.sh /tmp/w.tgz; then echo ok; fi"}], 0)

    # --- which copy of a gate script runs (cleat#5254, G1-G5) ---------------
    # Each rule gets a known-positive that must name it, and one known-negative -- the shape the tree ships.
    # The text is asserted, not only the count: a second, correct rule could otherwise supply the finding.
    good_gate = """
jobs:
  edit-gate:
    runs-on: ubuntu-latest
    if: github.event_name == 'pull_request' && github.event.action == 'edited' && !github.event.changes.base
    steps:
      - uses: actions/checkout@v7
        with:
          ref: ${{ github.event.pull_request.base.sha }}
          sparse-checkout: scripts
      - uses: actions/checkout@v7
        with:
          path: pr-data
      - id: gate
        run: |
          names=$(python3 scripts/tier1-verdict.py --print-required \\
                    .github/workflows/tier1-gate.yml \\
                    pr-data/.github/workflows/tier1-gate.yml) || rc=$?
          # python3 pr-data/x.py would be refused, but a comment is not a command
          python3 scripts/pr-edit-already-green.py --repo r "${required[@]}"
"""

    def trust(label: str, fname: str, text: str, want: list[str]):
        nonlocal cases
        cases += 1
        got = find_edit_gate_trust_violations(".github/workflows/" + fname, yaml.safe_load(text))
        joined = "\n".join(got)
        if want:
            missing = [w for w in want if w not in joined]
            if not got or missing:
                failures.append(f"{label}: want a finding naming {want}; got {got}")
        elif got:
            failures.append(f"{label}: want no finding; got {got}")

    trust("KNOWN-NEGATIVE (G1-G4): the shape tier1-gate.yml ships", "tier1-gate.yml", good_gate, [])
    trust("KNOWN-POSITIVE G1: the gate's `if` loses `edited`", "tier1-gate.yml",
          good_gate.replace(" && github.event.action == 'edited'", ""), ["G1", "edited"])
    trust("KNOWN-POSITIVE G1: the gate's `if` loses the base-change clause", "tier1-gate.yml",
          good_gate.replace(" && !github.event.changes.base", ""), ["G1", "changes.base"])
    trust("KNOWN-POSITIVE G2: the first checkout has no ref (the PR's own merge commit)", "tier1-gate.yml",
          good_gate.replace("          ref: ${{ github.event.pull_request.base.sha }}\n", ""), ["G2", "first checkout"])
    trust("KNOWN-POSITIVE G2: the first checkout is `github.sha`", "tier1-gate.yml",
          good_gate.replace("github.event.pull_request.base.sha", "github.sha", 1), ["G2"])
    trust("KNOWN-POSITIVE G3: a data checkout at the workspace root", "tier1-gate.yml",
          good_gate.replace("          path: pr-data\n", "          sparse-checkout: x\n"), ["G3", "workspace root"])
    trust("KNOWN-POSITIVE G3: a script run out of the data checkout", "tier1-gate.yml",
          good_gate.replace("python3 scripts/pr-edit-already-green.py", "python3 pr-data/scripts/pr-edit-already-green.py"),
          ["G3", "pr-data/scripts/pr-edit-already-green.py"])
    trust("KNOWN-POSITIVE G3: `python3 -c`", "tier1-gate.yml",
          good_gate.replace("python3 scripts/pr-edit-already-green.py", "python3 -c 'print(1)'"), ["G3", "inline"])
    trust("KNOWN-POSITIVE G3: `python3 -m`", "tier1-gate.yml",
          good_gate.replace("python3 scripts/pr-edit-already-green.py", "python3 -m json.tool"), ["G3"])
    trust("KNOWN-POSITIVE G3: `source` of a data file", "tier1-gate.yml",
          good_gate.replace("python3 scripts/pr-edit-already-green.py", "source pr-data/env.sh;\n          python3 scripts/pr-edit-already-green.py"),
          ["G3", "pr-data/env.sh"])
    trust("KNOWN-POSITIVE G3: a bare `.` of a data file", "tier1-gate.yml",
          good_gate.replace("python3 scripts/pr-edit-already-green.py", ". pr-data/env.sh\n          python3 scripts/pr-edit-already-green.py"),
          ["G3", "pr-data/env.sh"])
    trust("KNOWN-POSITIVE G3: ./x by path", "tier1-gate.yml",
          good_gate.replace("python3 scripts/pr-edit-already-green.py", "./pr-data/run.sh"), ["G3", "by path"])
    trust("KNOWN-POSITIVE G3: the call is inside `$(` and spans a continuation, as the real gate step's does",
          "tier1-gate.yml", good_gate.replace("python3 scripts/tier1-verdict.py", "python3 pr-data/scripts/tier1-verdict.py"),
          ["G3", "pr-data/scripts/tier1-verdict.py"])
    trust("KNOWN-POSITIVE G4: the tier1 gate step without its --print-required", "tier1-gate.yml",
          good_gate.replace("--print-required", "--list"), ["G4", "--print-required"])
    trust("KNOWN-POSITIVE G4: the tier1 gate step without `\"${required[@]}\"`", "tier1-gate.yml",
          good_gate.replace('"${required[@]}"', ""), ["G4", "required[@]"])
    trust("KNOWN-POSITIVE G4: the hostcalls gate step without the PR's inventory", "hostcalls.yml",
          good_gate.replace("print-required", "x"), ["G4", "pr-data/tests/hostcalls/inventory.json"])
    trust("KNOWN-NEGATIVE G4: a workflow with no table entry is not asked for a derivation", "ci.yml", good_gate, [])
    umbrella = """
jobs:
  tier1:
    steps:
      - uses: actions/checkout@v7
        with:
          ref: ${{ github.event.pull_request.base.sha || github.event.merge_group.base_sha || github.sha }}
          path: trusted
      - run: python3 trusted/scripts/tier1-verdict.py --repo r
"""
    trust("KNOWN-NEGATIVE G5: the umbrella runs the base commit's verdict", "tier1-gate.yml", umbrella, [])
    trust("KNOWN-POSITIVE G5: the umbrella runs the PR's own verdict script", "tier1-gate.yml",
          umbrella.replace("python3 trusted/scripts", "python3 scripts"), ["G5", "scripts/tier1-verdict.py"])
    trust("KNOWN-POSITIVE G5: the trusted checkout's ref is the PR's own commit", "tier1-gate.yml",
          umbrella.replace("pull_request.base.sha || github.event.merge_group.base_sha || github.sha", "sha"), ["G5"])
    trust("KNOWN-POSITIVE G5: no trusted checkout at all", "tier1-gate.yml",
          umbrella.replace("path: trusted", "path: other"), ["G5"])

    # --- which copy of a skip script judges (cleat#5345, S1-S4) ---------------
    # Each rule gets a known-positive that must name it and a known-negative of the shape the tree ships. The finding
    # TEXT is asserted: a second, correct rule could otherwise supply the finding that makes a case pass.
    good_skip = """
jobs:
  a:
    steps:
      - uses: actions/checkout@v7
      - name: Stage
        if: always() && (needs.edit-gate.outputs.skip != 'true')
        uses: ./.github/actions/skip-budget-from-base
      - name: Skip budget
        if: always() && (needs.edit-gate.outputs.skip != 'true')
        run: scripts/check-skip-budget.sh a a.json
      - name: Skip budget two
        if: always() && (needs.edit-gate.outputs.skip != 'true')
        run: |
          echo hi
          bash scripts/check-skip-budget.sh a2 b.json
  b:
    steps:
      - uses: actions/checkout@v7
      - name: Stage
        uses: ./.github/actions/skip-budget-from-base
      - name: Skip budget
        working-directory: sub
        run: ${{ github.workspace }}/scripts/check-skip-budget.sh b b.json
      - name: Self-test is not judged and names the script without running it
        run: |
          # scripts/check-skip-budget.sh x.json would be refused, but a comment is not a command
          echo "see scripts/check-skip-budget.sh"
          cp trusted/scripts/x scripts/check-skip-budget.sh
"""
    good_tier1 = """
jobs:
  tier1:
    steps:
      - uses: actions/checkout@v7
      - uses: actions/checkout@v7
        with:
          ref: ${{ github.event.pull_request.base.sha || github.event.merge_group.base_sha || github.sha }}
          path: trusted
      - name: Skip budget
        run: |
          set -uo pipefail
          rm -f scripts/check-skip-budget.sh
          install -m 0755 trusted/scripts/check-skip-budget.sh scripts/check-skip-budget.sh || {
            echo "::error::x"
            exit 2
          }
          scripts/check-skip-budget.sh t t.json
"""
    good_lint = """
jobs:
  lint:
    steps:
      - uses: actions/checkout@v7
      - uses: actions/checkout@v7
        with:
          ref: ${{ github.event.pull_request.base.sha || github.event.merge_group.base_sha || github.sha }}
          path: trusted
      - name: Conditional-skip guard
        run: |
          bash -e <<'EOF' || echo "x" >> "$F"
          scripts/check-skips.sh --self-test
          staged=(scripts/check-skips.sh scripts/check-skip-ledger-engine-coverage.py)
          trap 'git checkout HEAD -- "${staged[@]}"; git diff --quiet HEAD -- "${staged[@]}" || exit 1' EXIT
          for f in "${staged[@]}"; do
            cp -p "trusted/$f" "$f"
          done
          scripts/check-skips.sh
          EOF
"""
    good_action = """
runs:
  using: composite
  steps:
    - shell: bash
      run: |
        cat > "$GITHUB_WORKSPACE/scripts/check-skip-budget.sh" <<'STUB'
        exit 2
        STUB
    - uses: actions/checkout@v7
      with:
        ref: ${{ github.event.pull_request.base.sha || github.event.merge_group.base_sha || github.sha }}
        path: trusted
        persist-credentials: false
        sparse-checkout: scripts
    - shell: bash
      run: install -m 0755 "$GITHUB_WORKSPACE/trusted/scripts/check-skip-budget.sh" "$GITHUB_WORKSPACE/scripts/check-skip-budget.sh"
"""

    def skipjudge(label: str, text: str, want: list[str]):
        nonlocal cases
        cases += 1
        got = find_skip_script_violations(".github/workflows/x.yml", yaml.safe_load(text))
        joined = "\n".join(got)
        if want:
            missing = [w for w in want if w not in joined]
            if not got or missing:
                failures.append(f"{label}: want a finding naming {want}; got {got}")
        elif got:
            failures.append(f"{label}: want no finding; got {got}")

    def skipaction(label: str, text: str, want: list[str]):
        nonlocal cases
        cases += 1
        got = find_skip_action_violations(yaml.safe_load(text))
        joined = "\n".join(got)
        if want:
            missing = [w for w in want if w not in joined]
            if not got or missing:
                failures.append(f"{label}: want a finding naming {want}; got {got}")
        elif got:
            failures.append(f"{label}: want no finding; got {got}")

    skipjudge("KNOWN-NEGATIVE (S1): action jobs, with and without an `if`, three call forms", good_skip, [])
    skipjudge("KNOWN-NEGATIVE (S1): the in-step form the tier1 umbrella ships", good_tier1, [])
    skipjudge("KNOWN-NEGATIVE (S2): the form the Lint job ships", good_lint, [])
    skipjudge("KNOWN-POSITIVE S1: a job with a budget step and no stage step", good_skip.replace(
        "      - name: Stage\n        uses: ./.github/actions/skip-budget-from-base\n", ""), ["S1", "job 'b'", "nothing before it"])
    skipjudge("KNOWN-POSITIVE S1: the stage step's `if` differs", good_skip.replace(
        "      - name: Stage\n        uses:", "      - name: Stage\n        if: always()\n        uses:"), ["S1", "job 'b'", "must match"])
    skipjudge("KNOWN-POSITIVE S1: a root checkout between the stage and the budget", good_skip.replace(
        "      - name: Skip budget\n        working-directory: sub",
        "      - uses: actions/checkout@v7\n      - name: Skip budget\n        working-directory: sub"), ["S1", "job 'b'", "workspace root"])
    skipjudge("KNOWN-POSITIVE S1: `bash scripts/...` with no stage", good_skip.replace(
        "        uses: ./.github/actions/skip-budget-from-base\n      - name: Skip budget\n        if: always() && (needs.edit-gate.outputs.skip != 'true')\n        run: scripts",
        "        run: echo\n      - name: Skip budget\n        if: always() && (needs.edit-gate.outputs.skip != 'true')\n        run: scripts"),
        ["S1", "job 'a'"])
    skipjudge("KNOWN-POSITIVE S1: the `${{ github.workspace }}` form with no stage", good_skip.replace(
        "      - name: Stage\n        uses: ./.github/actions/skip-budget-from-base\n", ""), ["S1", "job 'b'"])
    skipjudge("KNOWN-POSITIVE S1: the in-step copy has no `|| ... exit`", good_tier1.replace(
        " || {\n            echo \"::error::x\"\n            exit 2\n          }", ""), ["S1", "exit 2"])
    skipjudge("KNOWN-POSITIVE S1: the in-step copy without a trusted checkout", good_tier1.replace("path: trusted", "path: other"), ["S1"])
    skipjudge("KNOWN-POSITIVE S2: the copy runs before the --self-test", good_lint.replace(
        "          scripts/check-skips.sh --self-test\n", "").replace(
        "          scripts/check-skips.sh\n", "          scripts/check-skips.sh --self-test\n          scripts/check-skips.sh\n"),
        ["S2", "--self-test runs after the copy"])
    skipjudge("KNOWN-POSITIVE S2: no restore verification", good_lint.replace("git diff --quiet HEAD --", "true"), ["S2", "restored"])
    skipjudge("KNOWN-POSITIVE S2: only check-skips.sh is staged", good_lint.replace(
        "staged=(scripts/check-skips.sh scripts/check-skip-ledger-engine-coverage.py)", "staged=(scripts/check-skips.sh)"),
        ["S2", "check-skip-ledger-engine-coverage.py"])
    skipjudge("KNOWN-POSITIVE S2: no trusted checkout", good_lint.replace("path: trusted", "path: other"), ["S2", "trusted"])
    skipjudge("KNOWN-POSITIVE S4: the action in a job with its own trusted checkout", good_skip.replace(
        "  b:\n    steps:\n      - uses: actions/checkout@v7\n",
        "  b:\n    steps:\n      - uses: actions/checkout@v7\n        with:\n          path: trusted\n"), ["S4", "empties"])
    skipjudge("KNOWN-POSITIVE S4: the action in a job that self-tests the budget script", good_skip.replace(
        "          echo hi\n", "          scripts/check-skip-budget.sh --self-test\n"), ["S4", "self-tests"])
    # Every way of writing a command position is a run (review round 1): each form below is a budget step with no
    # stage before it, and each must be refused. The first column is what the author typed.
    unstaged = "jobs:\n  j:\n    steps:\n      - uses: actions/checkout@v7\n      - name: Skip budget\n        run: |\n{body}\n"
    for form in ("if scripts/check-skip-budget.sh k r.json; then echo ok; fi",
                 "./scripts/check-skip-budget.sh k r.json",
                 "FOO=1 scripts/check-skip-budget.sh k r.json",
                 'FOO="a b" scripts/check-skip-budget.sh k r.json',
                 '"$GITHUB_WORKSPACE/scripts/check-skip-budget.sh" k r.json',
                 "${GITHUB_WORKSPACE}/scripts/check-skip-budget.sh k r.json",
                 "timeout 600 scripts/check-skip-budget.sh k r.json",
                 "sh scripts/check-skip-budget.sh k r.json",
                 "bash -e scripts/check-skip-budget.sh k r.json",
                 "! scripts/check-skip-budget.sh k r.json",
                 "(scripts/check-skip-budget.sh k r.json)",
                 "time scripts/check-skip-budget.sh k r.json",
                 "echo x && scripts/check-skip-budget.sh k r.json",
                 "if true\n          then\n            scripts/check-skip-budget.sh k r.json\n          fi"):
        skipjudge(f"KNOWN-POSITIVE S1: unstaged, written as `{form.splitlines()[0]}`",
                  unstaged.replace("{body}", "          " + form), ["S1", "nothing before it"])
    for form in ("[ -f scripts/check-skip-budget.sh ] && echo here",
                 "git diff --quiet HEAD -- scripts/check-skip-budget.sh",
                 "staged=(scripts/check-skip-budget.sh scripts/other)",
                 "staged=(a scripts/check-skip-budget.sh)",
                 "SCRIPT=scripts/check-skip-budget.sh",
                 "scripts/check-skip-budget.sh --self-test",
                 'echo "run scripts/check-skip-budget.sh next"'):
        skipjudge(f"KNOWN-NEGATIVE (S1): names the script without running it, `{form}`",
                  unstaged.replace("{body}", "          " + form), [])
    lint_body = good_lint.split("scripts/check-skips.sh --self-test")[0]
    for form in ("./scripts/check-skips.sh", '"$GITHUB_WORKSPACE/scripts/check-skips.sh"', "if scripts/check-skips.sh; then :; fi",
                 "FOO=1 scripts/check-skips.sh", "timeout 60 scripts/check-skips.sh"):
        skipjudge(f"KNOWN-POSITIVE S2: unjudged by the base copy, written as `{form}`",
                  lint_body.replace("path: trusted", "path: other") + "          " + form + "\n", ["S2", "trusted"])
    skipjudge("KNOWN-POSITIVE S4: the budget self-test written `./scripts/...` in a job that uses the stage", good_skip.replace(
        "          echo hi\n", "          ./scripts/check-skip-budget.sh --self-test\n"), ["S4", "self-tests"])
    skipaction("KNOWN-NEGATIVE (S3): the action as shipped", good_action, [])
    skipaction("KNOWN-POSITIVE S3: the checkout's ref is the run's own commit", good_action.replace(
        "${{ github.event.pull_request.base.sha || github.event.merge_group.base_sha || github.sha }}", "${{ github.sha }}"), ["S3", "stage the PR's own script"])
    skipaction("KNOWN-POSITIVE S3: no stub step", good_action.replace("exit 2", "exit 0"), ["S3", "stub"])
    skipaction("KNOWN-POSITIVE S3: the stub comes after the checkout", yaml.safe_dump(
        {"runs": {"using": "composite", "steps": list(reversed(yaml.safe_load(good_action)["runs"]["steps"][:2])) +
                  yaml.safe_load(good_action)["runs"]["steps"][2:]}}), ["S3", "BEFORE"])
    skipaction("KNOWN-POSITIVE S3: credentials are persisted", good_action.replace("persist-credentials: false", "persist-credentials: true"), ["S3", "persist-credentials"])
    skipaction("KNOWN-POSITIVE S3: a run step with no shell", good_action.replace("    - shell: bash\n      run: install", "    - run: install"), ["S3", "shell"])
    skipaction("KNOWN-POSITIVE S3: the action is unreadable", "runs: {}", ["S3", "readable"])

    # WIRING. Every case above calls the finder helpers directly, so deleting a
    # guard's call from main() leaves this self-test green AND the real-tree run
    # clean with a violation planted -- "a mechanism wired to nothing reads as
    # done", applied to the guard list itself. Measured by cleat-review on #3937:
    # removing guard 10's call passed both checks, and removing guard 7's did
    # too, so it is the harness's property rather than one guard's defect.
    cases += 1
    module = ast.parse(open(__file__, encoding="utf-8").read())
    defined_guards = {
        node.name for node in ast.walk(module)
        if isinstance(node, ast.FunctionDef) and node.name.startswith("guard_")
    }
    main_fn = next(
        node for node in ast.walk(module)
        if isinstance(node, ast.FunctionDef) and node.name == "main"
    )
    called_from_main = {
        node.func.id for node in ast.walk(main_fn)
        if isinstance(node, ast.Call) and isinstance(node.func, ast.Name)
    }
    unwired = sorted(defined_guards - called_from_main)
    if unwired:
        failures.append(
            f"guards defined but never called from main(): {unwired}. A guard "
            f"nobody calls passes every case above and reports nothing on the "
            f"real tree."
        )

    if failures:
        for f in failures:
            print(f"SELF-TEST FAILED: {f}")
        return 1
    print(f"self-test passed: {cases} cases")
    return 0


def verify_against_api() -> int:
    """Compare the checked-in list to branch protection. Needs an admin token."""
    try:
        raw = subprocess.run(
            [
                "gh", "api",
                f"repos/cleat-team/cleat/branches/{BRANCH}/protection/required_status_checks",
                "--jq", ".contexts[]",
            ],
            capture_output=True, text=True, check=True,
        ).stdout
    except (subprocess.CalledProcessError, FileNotFoundError) as exc:
        detail = getattr(exc, "stderr", "") or exc
        print(f"cannot read branch protection (this needs an admin token): {detail}")
        return 1

    live = sorted(line for line in raw.splitlines() if line.strip())
    checked_in = sorted(read_required())
    only_live = sorted(set(live) - set(checked_in))
    only_file = sorted(set(checked_in) - set(live))
    for context in only_live:
        print(f"::error::required on {BRANCH} but missing from {REQUIRED_CHECKS_FILE}: {context!r}")
    for context in only_file:
        print(f"::error::in {REQUIRED_CHECKS_FILE} but not required on {BRANCH}: {context!r}")
    if only_live or only_file:
        return 1
    print(f"{len(live)} required contexts, and {REQUIRED_CHECKS_FILE} matches exactly")
    return 0


def find_edit_gate_violations(path: str, doc: dict, required: list[str]) -> list[str]:
    """The PR-edit gate shapes one workflow's jobs must have.

    Split out of guard_edit_gate_dependents so the self-test can feed it
    synthetic YAML rather than the tree, the same way the other guards here are
    testable. `required` is injected for the same reason.
    """
    status_functions = ("!cancelled()", "cancelled()", "always()", "success()", "failure()")
    sentinel = "ZZMATRIXZZ"
    errors: list[str] = []

    def name_regex(name):
        s = re.sub(r"\$\{\{[^}]*\}\}", sentinel, str(name))
        return re.compile("^" + re.escape(s).replace(sentinel, ".+") + "$")

    def is_required(name):
        rx = name_regex(name)
        return any(rx.fullmatch(r) for r in required)

    jobs = doc.get("jobs") or {}
    if "edit-gate" not in jobs:
        return errors
    for job_id, job in jobs.items():
        if job_id == "edit-gate" or not isinstance(job, dict):
            continue
        needs = job.get("needs") or []
        if isinstance(needs, str):
            needs = [needs]
        # A push-only job can never be woken by a pull_request edit, so the
        # gate has nothing to say about it: tier1-gate.yml's canary and
        # ci.yml's benchmarks are both exempt for that reason.
        if "github.event_name == 'push'" in str(job.get("if") or "") and "pull_request" not in str(job.get("if") or ""):
            continue
        if "edit-gate" not in needs:
            errors.append(
                f"{path}: job {job_id!r} does not depend on `edit-gate`, so it "
                f"re-runs in full on every PR body edit (cleat#3958)."
            )
            continue
        cond = str(job.get("if") or "")
        if not any(fn in cond for fn in status_functions):
            errors.append(
                f"{path}: job {job_id!r} has no status function in its `if:`. A "
                f"job whose `needs` dependency was skipped is skipped too unless "
                f"its `if` uses one, so this job silently skips on every event "
                f"(cleat#3958)."
            )
        if "always()" not in cond:
            for need in needs:
                if need == "edit-gate":
                    continue
                if f"needs.{need}.result == 'success'" not in cond:
                    errors.append(
                        f"{path}: job {job_id!r} depends on {need!r} and its "
                        f"`if:` uses a status function that is not `always()`, "
                        f"so it now runs when {need!r} FAILS -- where it used "
                        f"to be skipped. Add `needs.{need}.result == 'success'` "
                        f"or use `always()` deliberately (cleat#3958)."
                    )
        required_name = is_required(job.get("name", job_id))
        gated_at_job = "needs.edit-gate.outputs.skip" in cond
        steps = job.get("steps") or []
        sentinel_first = bool(
            steps
            and isinstance(steps[0], dict)
            and "needs.edit-gate.outputs.skip == 'true'" in str(steps[0].get("if") or "")
        )
        guarded_rest = bool(steps) and all(
            isinstance(step, dict)
            and "needs.edit-gate.outputs.skip != 'true'" in str(step.get("if") or "")
            for step in steps[1:]
        )
        if required_name:
            if gated_at_job:
                errors.append(
                    f"{path}: job {job_id!r} carries a REQUIRED context and gates "
                    f"at job level. A `skipped` required context beside its "
                    f"`success` twin leaves the PR un-mergeable (measured on "
                    f"#3960). Guard its steps instead (cleat#3958)."
                )
            if not sentinel_first:
                errors.append(
                    f"{path}: required job {job_id!r} has no first step that runs "
                    f"only when the gate says skip, so an edited run reads as a "
                    f"job that mysteriously did nothing (cleat#3958)."
                )
            for n, step in enumerate(steps[1:], 1):
                if not isinstance(step, dict):
                    continue
                if "needs.edit-gate.outputs.skip != 'true'" not in str(step.get("if") or ""):
                    errors.append(
                        f"{path}: job {job_id!r} is a required context but step "
                        f"{n} is not guarded on `needs.edit-gate.outputs.skip != "
                        f"'true'`, so a body edit would run it (cleat#3958)."
                    )
        else:
            # THREE shapes now, and the third was added by cleat#4193's S7a. A
            # non-required job may also carry the REQUIRED jobs' step-guarded
            # shape, with a first step that says so. That is what an aggregate
            # needs when it is not yet a required context but must not report
            # `skipped` either -- and it stays safe for the same reason: the
            # sentinel runs only when the gate said skip, and every other step
            # is guarded on the same value.
            if not gated_at_job and not (sentinel_first and guarded_rest):
                errors.append(
                    f"{path}: job {job_id!r} is not a required context and does "
                    f"not skip at job level, so it re-runs in full on every body "
                    f"edit (cleat#3958)."
                )
    return errors


# cleat#5254: WHICH COPY OF A GATE SCRIPT RUNS. An edit-gate decides whether a body edit may skip a whole
# workflow, and until this guard every one of them checked out the PR's own merge commit and ran the
# PR's copy of the script that decides it. The rules, one finding text each:
#   G1 the job runs only on a `pull_request` `edited` whose base did not change (so on merge_group and push it
#      is skipped and cannot skip anything);
#   G2 its first checkout is the BASE commit, at the root;
#   G3 every other checkout in it sits in a subdirectory (data), and no `run:` executes anything outside
#      `scripts/`: no `python3 -c`/`-m`, and every `python3`/`bash`/`sh`/`source`/`.`/`./` operand starts `scripts/`;
#   G4 a workflow whose gate must carry a required-name derivation says so in the gate step's text;
#   G5 tier1-gate.yml's umbrella computes the verdict with the BASE commit's script (`trusted/`).
EDIT_GATE_BASE_REF = "${{ github.event.pull_request.base.sha }}"
VERDICT_BASE_REF = "${{ github.event.pull_request.base.sha || github.event.merge_group.base_sha || github.sha }}"
EDIT_GATE_REQUIRE = {
    "tier1-gate.yml": [
        "scripts/tier1-verdict.py --print-required .github/workflows/tier1-gate.yml pr-data/.github/workflows/tier1-gate.yml",
        '"${required[@]}"',
    ],
    "hostcalls.yml": [
        "--require-inventory tests/hostcalls/inventory.json",
        "--require-inventory pr-data/tests/hostcalls/inventory.json",
        '--require "hostcalls aggregate"',
    ],
}
# An interpreter (or `source`, or a bare `.`) followed by its operand, after any option words. The lookbehind
# keeps `xpython3` and `a/python3` out; `(`, `` ` `` and `;` before it are command starts.
_INVOKE_RE = re.compile(r"(?<![\w./-])(python3?|bash|sh|source)((?:\s+-[A-Za-z-]+)*)\s+([^\s;|&)`]+)")
_DOT_RE = re.compile(r"(?:^|[;&|(`]\s*)\.\s+([^\s;|&)`]+)", re.M)
_DOTSLASH_RE = re.compile(r"(?<![\w./-])(\./[^\s;|&)`]*)")


def joined_shell(run: str) -> str:
    """A run block as the shell reads it: line continuations joined, comment lines dropped (CLAUDE.md: a question
    about a shell command in a workflow is asked of THIS text, never the raw lines)."""
    kept = [ln for ln in str(run).split("\n") if not ln.lstrip().startswith("#")]
    return re.sub(r"\\\n\s*", " ", "\n".join(kept))


def find_edit_gate_trust_violations(path: str, doc: dict) -> list[str]:
    errors: list[str] = []
    jobs = doc.get("jobs") or {}
    base = os.path.basename(path)
    gate = jobs.get("edit-gate")
    if isinstance(gate, dict):
        cond = str(gate.get("if") or "")
        for want in ("github.event_name == 'pull_request'", "github.event.action == 'edited'",
                     "!github.event.changes.base"):
            if want not in cond:
                errors.append(f"{path}: edit-gate `if:` lacks `{want}`: it must run only for a pull_request body/title "
                              f"edit, so on merge_group and push it is skipped and cannot skip anything (cleat#5254, G1)")
        steps = [st for st in (gate.get("steps") or []) if isinstance(st, dict)]
        checkouts = [st for st in steps if str(st.get("uses") or "").startswith("actions/checkout")]
        if not checkouts:
            errors.append(f"{path}: edit-gate has no actions/checkout, so it has no scripts to run (cleat#5254, G2)")
        else:
            first = checkouts[0].get("with") or {}
            if str(first.get("ref") or "") != EDIT_GATE_BASE_REF:
                errors.append(f"{path}: edit-gate's first checkout has ref {first.get('ref')!r}, not `{EDIT_GATE_BASE_REF}`: "
                              f"the gate script would be the PR's own copy (cleat#5254, G2)")
            if str(first.get("path") or "") not in ("", "."):
                errors.append(f"{path}: edit-gate's first checkout sets path {first.get('path')!r}; the scripts must be at "
                              f"the root, from the base commit (cleat#5254, G2)")
            for extra in checkouts[1:]:
                w = extra.get("with") or {}
                if str(w.get("path") or "") in ("", "."):
                    errors.append(f"{path}: edit-gate has a second checkout at the workspace root: it would overlay the "
                                  f"base commit's scripts with the PR's. Put it in a subdirectory and read it as data (cleat#5254, G3)")
        for st in steps:
            text = joined_shell(st.get("run") or "")
            for m in _INVOKE_RE.finditer(text):
                interp, flags, operand = m.group(1), m.group(2), m.group(3)
                if re.search(r"-[A-Za-z]*[cm]\b", flags):
                    errors.append(f"{path}: edit-gate runs `{m.group(0)[:60]}`: an inline or module invocation is not a "
                                  f"script from the base commit (cleat#5254, G3)")
                elif not operand.startswith("scripts/") and not operand.startswith("-"):
                    errors.append(f"{path}: edit-gate runs `{interp} {operand}`, which is outside scripts/ (cleat#5254, G3)")
            for m in _DOT_RE.finditer(text):
                if not m.group(1).startswith("scripts/"):
                    errors.append(f"{path}: edit-gate sources `{m.group(1)}`, outside scripts/ (cleat#5254, G3)")
            for m in _DOTSLASH_RE.finditer(text):
                errors.append(f"{path}: edit-gate runs `{m.group(1)}` by path (cleat#5254, G3)")
        want_texts = EDIT_GATE_REQUIRE.get(base)
        if want_texts:
            gate_step = next((st for st in steps if st.get("id") == "gate"), None)
            body = " ".join(joined_shell((gate_step or {}).get("run") or "").split())
            for want in want_texts:
                if want not in body:
                    errors.append(f"{path}: edit-gate's `gate` step does not contain `{want}`: its required names would not "
                                  f"come from the base commit's script and both copies of the data (cleat#5254, G4)")
    if base == "tier1-gate.yml" and isinstance(jobs.get("tier1"), dict):
        umbrella = jobs["tier1"]
        usteps = [st for st in (umbrella.get("steps") or []) if isinstance(st, dict)]
        trusted = [st for st in usteps if str(st.get("uses") or "").startswith("actions/checkout")
                   and (st.get("with") or {}).get("path") == "trusted"]
        if not trusted or any(str((st.get("with") or {}).get("ref") or "") != VERDICT_BASE_REF for st in trusted):
            errors.append(f"{path}: the `tier1` umbrella has no checkout at path `trusted` of `{VERDICT_BASE_REF}`: the verdict "
                          f"would be computed by the PR's own script (cleat#5254, G5)")
        for st in usteps:
            text = joined_shell(st.get("run") or "")
            for m in _INVOKE_RE.finditer(text):
                if m.group(3).endswith("tier1-verdict.py") and not m.group(3).startswith("trusted/"):
                    errors.append(f"{path}: the `tier1` umbrella runs `{m.group(3)}`, not `trusted/scripts/tier1-verdict.py` "
                                  f"(cleat#5254, G5)")
    return errors


def guard_edit_gate_trust(errors) -> None:
    """Every edit-gate runs the BASE commit's scripts, and the tier1 umbrella its base verdict (cleat#5254)."""
    for path in workflow_files():
        try:
            doc = load(path)
        except (Unexpandable, yaml.YAMLError):
            continue  # already reported by another guard
        errors.extend(find_edit_gate_trust_violations(path, doc))


# cleat#5345: WHICH COPY OF A SKIP SCRIPT JUDGES. check-skip-budget.sh and check-skips.sh find their ledger and
# baseline from their OWN location, so the base commit's code can only read the PR's data from the PR's path:
# the judging step is preceded by a stage that copies the base copy there. The rules, one finding text each:
#   S1 every judged check-skip-budget.sh call is covered by an earlier step in the same job that uses the stage
#      action with the same `if`, with no checkout at the workspace root between them (it would put the PR's script
#      back); or by an in-step copy from a `trusted` checkout of VERDICT_BASE_REF with `|| ... exit` on the copy
#      (a `run:` without `-e` would otherwise fall through to the PR's script);
#   S2 every judged check-skips.sh call copies BOTH it and its helper from a `trusted` checkout first, restores
#      the PR's copies (`git diff --quiet HEAD --`), and keeps its own --self-test BEFORE the copy;
#   S3 the stage action is stub, then base checkout (VERDICT_BASE_REF, `trusted`, no credentials, sparse
#      `scripts`), then copy -- so a failed checkout leaves the stub, which exits 2;
#   S4 the stage action is not used in a job that has its own `trusted` checkout (it empties it) or that
#      self-tests the budget script (the self-test belongs on the PR's copy, which the stage replaces).
SKIP_STAGE_ACTION = "./.github/actions/skip-budget-from-base"
SKIP_STAGE_ACTION_FILE = ".github/actions/skip-budget-from-base/action.yml"
# WHERE A SKIP SCRIPT IS RUN (cleat#5345, review round 1). A matcher that lists the command positions it knows --
# line start, after `;`, after `bash` -- passes every position it does not list: `if scripts/x; then`, `./scripts/x`,
# `FOO=1 scripts/x`, `"$GITHUB_WORKSPACE/scripts/x"`, `timeout 600 scripts/x`, `sh scripts/x`. So the question is
# inverted: EVERY occurrence of the path is a run, unless the command it is an operand of is one that cannot execute
# it (`cp`, `rm`, `echo`, `[`, `git diff -- ...`), or the occurrence is data (`staged=(scripts/x ...)`). A command
# this does not know is therefore a run, and a false finding is the cheap direction.
_SKIP_NONEXEC = frozenset({
    "cp", "install", "rm", "mv", "ln", "chmod", "echo", "printf", "cat", "diff", "cmp", "ls", "stat", "test", "[", "[[",
    "grep", "git", "sha256sum", "shasum", "wc", "head", "tail", "touch", "mkdir", "for", "export", "local", "declare",
    "readonly"})
_SKIP_LEAD = frozenset({"if", "then", "do", "else", "elif", "while", "until", "!", "time", "exec", "command"})
_SKIP_SEP_RE = re.compile(r"[;&|\n`)]|\$\(|(?<!\$)\{|(?<!=)\(")
_SKIP_EXPR_RE = re.compile(r"\$\{\{.*?\}\}", re.S)


def _skip_is_run(text: str, pos: int) -> bool:
    """Is the occurrence of a skip script's path at `text[pos:]` the command word of a simple command, or an operand
    of one that may run it? `text` has its `${{ }}` expressions blanked to underscores, offsets preserved."""
    start = 0
    for sep in _SKIP_SEP_RE.finditer(text, 0, pos):
        start = sep.end()
    seg = text[start:pos]
    tokens = seg.split()
    if seg and not seg[-1].isspace() and tokens:
        if re.match(r"\w+=\(?", tokens.pop()):
            return False  # `X=scripts/...` / `X=(scripts/...`: the path is a value
    while tokens and (tokens[0] in _SKIP_LEAD or re.match(r"\w+=", tokens[0])):
        if re.match(r"\w+=\(", tokens[0]):
            return False  # an array assignment still open at the occurrence: the path is an element
        tokens.pop(0)
    if not tokens:
        return True
    return tokens[0].strip("\"'").rsplit("/", 1)[-1] not in _SKIP_NONEXEC


def _skip_script_calls(text: str, script: str, *, flag: str | None = None, ignore: tuple[str, ...] = ()) -> list[int]:
    """Offsets of every run of `script` in a shell text: those followed by `flag`, or (no `flag`) those NOT followed
    by any of `ignore`. The offset is the start of the path, so `text[:offset]` is what ran before it."""
    blanked = _SKIP_EXPR_RE.sub(lambda m: "_" * len(m.group()), text)
    found: list[int] = []
    for m in re.finditer(re.escape(script) + r"(?![\w-])", blanked):
        nxt = re.match(r"[\"']?[ \t]+(--[a-z-]+)", blanked[m.end():])
        got = nxt.group(1) if nxt else None
        if (got == flag if flag else got not in ignore) and _skip_is_run(blanked, m.start()):
            found.append(m.start())
    return found


_SKIP_COPY_RE = re.compile(r"\b(?:cp|install)\b[^\n]*\btrusted/")
_SKIP_BUDGET_COPY_RE = re.compile(
    r"\b(?:cp|install)\b[^\n]*\btrusted/scripts/check-skip-budget\.sh\s+scripts/check-skip-budget\.sh\s*\|\|\s*\{[^}]*\bexit\b")
SKIP_STAGED_FILES = ("scripts/check-skips.sh", "scripts/check-skip-ledger-engine-coverage.py")


def _norm_if(step: dict) -> str:
    return " ".join(str(step.get("if") if step.get("if") is not None else "").split())


def _is_checkout(step: dict) -> bool:
    return str(step.get("uses") or "").startswith("actions/checkout")


def _checkout_path(step: dict) -> str:
    return str((step.get("with") or {}).get("path") or "")


def _has_trusted_base_checkout(steps: list, k: int) -> bool:
    return any(_is_checkout(st) and _checkout_path(st) == "trusted"
               and str((st.get("with") or {}).get("ref") or "") == VERDICT_BASE_REF for st in steps[:k])


def find_skip_script_violations(path: str, doc: dict) -> list[str]:
    errors: list[str] = []
    for job_id, job in (doc.get("jobs") or {}).items():
        if not isinstance(job, dict):
            continue
        steps = [st if isinstance(st, dict) else {} for st in (job.get("steps") or [])]
        texts = [joined_shell(st.get("run") or "") for st in steps]
        for k, st in enumerate(steps):
            where = f"{path}: job '{job_id}' step {k} ({st.get('name') or 'unnamed'})"
            text = texts[k]
            budget_calls = _skip_script_calls(text, "scripts/check-skip-budget.sh", ignore=("--self-test",))
            if budget_calls:
                at = budget_calls[0]
                covered, why = False, "nothing before it stages the base commit's script"
                for i in range(k):
                    if steps[i].get("uses") != SKIP_STAGE_ACTION:
                        continue
                    if _norm_if(steps[i]) != _norm_if(st):
                        why = (f"the stage step {i} has `if: {_norm_if(steps[i])}` but this step has "
                               f"`if: {_norm_if(st)}`: the two must match, or this one can run unstaged")
                    elif any(_is_checkout(x) and _checkout_path(x) in ("", ".") for x in steps[i + 1:k + 1]):
                        why = f"a checkout at the workspace root between the stage step {i} and this one puts the PR's script back"
                    else:
                        covered = True
                        break
                if not covered and _SKIP_BUDGET_COPY_RE.search(text[:at]) and _has_trusted_base_checkout(steps, k):
                    covered = True
                if not covered:
                    errors.append(f"{where} runs the skip-budget script from the PR's tree: {why}. Judge with the base "
                                  f"commit's copy: `uses: {SKIP_STAGE_ACTION}` before it with the same `if`, or, in a job "
                                  f"holding a `trusted` checkout of the base, a copy into scripts/ ending `|| {{ ...; exit 2; }}` (cleat#5345, S1)")
            skips_calls = _skip_script_calls(text, "scripts/check-skips.sh", ignore=("--self-test", "--list", "--update"))
            if skips_calls:
                before = text[:skips_calls[0]]
                problems = []
                if not _has_trusted_base_checkout(steps, k):
                    problems.append("no earlier checkout at path `trusted` of the base commit")
                copy = _SKIP_COPY_RE.search(before)
                if not copy:
                    problems.append("no copy from `trusted/` before the call")
                for f in SKIP_STAGED_FILES:
                    if f not in before:
                        problems.append(f"{f} is not among the files copied before the call")
                if "git diff --quiet HEAD --" not in text:
                    problems.append("nothing verifies the PR's copies were restored (`git diff --quiet HEAD --`)")
                for st_at in _skip_script_calls(text, "scripts/check-skips.sh", flag="--self-test"):
                    if not copy or st_at > copy.start():
                        problems.append("its --self-test runs after the copy, so it tests the base commit's script, not the PR's")
                if problems:
                    errors.append(f"{where} runs check-skips.sh without judging by the base commit's copy: "
                                  f"{'; '.join(problems)} (cleat#5345, S2)")
        if any(st.get("uses") == SKIP_STAGE_ACTION for st in steps):
            for k, st in enumerate(steps):
                if _is_checkout(st) and _checkout_path(st) == "trusted":
                    errors.append(f"{path}: job '{job_id}' uses the skip-budget stage action and has its own `trusted` "
                                  f"checkout at step {k}: the action empties that directory (cleat#5345, S4)")
                if _skip_script_calls(texts[k], "scripts/check-skip-budget.sh", flag="--self-test"):
                    errors.append(f"{path}: job '{job_id}' uses the skip-budget stage action and self-tests the budget "
                                  f"script at step {k}: the stage replaces the PR's copy that self-test is for (cleat#5345, S4)")
    return errors


def find_skip_action_violations(action: object) -> list[str]:
    """S3: the stage action's shape, from its parsed YAML. Anything it cannot read is a finding (fail closed)."""
    f = SKIP_STAGE_ACTION_FILE
    steps = ((action or {}).get("runs") or {}).get("steps") if isinstance(action, dict) else None
    if not isinstance(steps, list) or not steps or not all(isinstance(s, dict) for s in steps):
        return [f"{f}: has no readable `runs.steps`, so the stage cannot be checked (cleat#5345, S3)"]
    out: list[str] = []
    stub = next((i for i, s in enumerate(steps) if "scripts/check-skip-budget.sh" in str(s.get("run") or "")
                 and re.search(r"\bexit 2\b", str(s.get("run") or "")) and "trusted/" not in str(s.get("run") or "")), None)
    co = next((i for i, s in enumerate(steps) if _is_checkout(s)), None)
    cp = next((i for i, s in enumerate(steps) if re.search(r"\b(?:cp|install)\b", joined_shell(s.get("run") or ""))
               and "trusted/scripts/check-skip-budget.sh" in joined_shell(s.get("run") or "")), None)
    if stub is None:
        out.append(f"{f}: no step overwrites the PR's script with a stub that exits 2, so a failed checkout would judge with the PR's copy (cleat#5345, S3)")
    if co is None:
        out.append(f"{f}: no checkout step (cleat#5345, S3)")
    else:
        w = steps[co].get("with") or {}
        if str(w.get("ref") or "") != VERDICT_BASE_REF:
            out.append(f"{f}: the checkout's ref is {w.get('ref')!r}, not `{VERDICT_BASE_REF}`: it would stage the PR's own script (cleat#5345, S3)")
        if str(w.get("path") or "") != "trusted":
            out.append(f"{f}: the checkout's path is {w.get('path')!r}, not `trusted` (cleat#5345, S3)")
        if w.get("persist-credentials") not in (False, "false"):
            out.append(f"{f}: the checkout does not set `persist-credentials: false` (cleat#5345, S3)")
        if str(w.get("sparse-checkout") or "").split() != ["scripts"]:
            out.append(f"{f}: the checkout's sparse-checkout is {w.get('sparse-checkout')!r}, not `scripts` (cleat#5345, S3)")
    if cp is None:
        out.append(f"{f}: no step copies trusted/scripts/check-skip-budget.sh into place (cleat#5345, S3)")
    if stub is not None and co is not None and not stub < co:
        out.append(f"{f}: the stub step must come BEFORE the checkout, or a failed checkout leaves the PR's copy (cleat#5345, S3)")
    if co is not None and cp is not None and not co < cp:
        out.append(f"{f}: the copy must come after the checkout (cleat#5345, S3)")
    for i, s in enumerate(steps):
        if s.get("run") is not None and not s.get("shell"):
            out.append(f"{f}: step {i} has `run:` and no `shell:`, which GitHub rejects in a composite action (cleat#5345, S3)")
    return out


def guard_skip_scripts_from_base(errors) -> None:
    """The skip scripts that judge a run are the BASE commit's (cleat#5345), and the action that stages one is sound."""
    used = False
    for path in workflow_files():
        try:
            doc = load(path)
        except (Unexpandable, yaml.YAMLError):
            continue  # already reported by another guard
        errors.extend(find_skip_script_violations(path, doc))
        used = used or any(isinstance(st, dict) and st.get("uses") == SKIP_STAGE_ACTION
                           for job in (doc.get("jobs") or {}).values() if isinstance(job, dict)
                           for st in (job.get("steps") or []))
    if used:
        try:
            with open(SKIP_STAGE_ACTION_FILE, encoding="utf-8") as handle:
                action = yaml.safe_load(handle)
        except (OSError, yaml.YAMLError) as exc:
            errors.append(f"{SKIP_STAGE_ACTION_FILE}: workflows use it and it cannot be read: {exc} (cleat#5345, S3)")
            return
        errors.extend(find_skip_action_violations(action))


def guard_edit_gate_dependents(errors) -> None:
    """A workflow's jobs must implement the PR-edit gate the same way twice.

    cleat#3958 gave the six workflows that run on `edited` an `edit-gate` job.
    Two shapes, and which one a job needs is decided by ONE thing: whether its
    name is a required context.

    * A NON-required job skips at job level (`needs.edit-gate.outputs.skip`).
      Nothing evaluates its check-run, so `skipped` is fine and free.

    * A REQUIRED context must **run and report success** on a body edit. It may
      not gate at job level: measured on #3960, the same sha read CLEAN at
      14:27 and BLOCKED at 14:28 once the edited run registered 20 required
      contexts as `skipped` beside their `success` twins. So its steps are
      guarded instead, with one step that runs only when the gate says skip, to
      say so out loud.

    cleat#4193's S7a added a THIRD shape, for a non-required job that must not
    report `skipped` (the host-call aggregate, which section 8 asks to make a
    required context but which no PR can put in branch protection): the same
    step-guarded shape, sentinel first. It is accepted only when EVERY later
    step is guarded, so a half-applied edit is still refused.

    Both shapes need a status function in the job's `if:`: a job whose `needs`
    dependency was SKIPPED is itself skipped unless its `if` uses one --
    measured on cleat#3959, and the bug that made Tier 1 red on #3960's first
    run. A job using one other than `always()` must also check every non-gate
    dependency for success, or it starts when that dependency failed.
    """
    required = read_required()
    for path in workflow_files():
        try:
            doc = load(path)
        except (Unexpandable, yaml.YAMLError):
            continue  # already reported by another guard
        errors.extend(find_edit_gate_violations(path, doc, required))


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--verify-against-api",
        action="store_true",
        help="compare .github/required-checks.txt to live branch protection (needs admin)",
    )
    parser.add_argument(
        "--self-test",
        action="store_true",
        help="run known-positive/known-negative cases for guards 6-10 against synthetic YAML, not the real tree",
    )
    args = parser.parse_args()

    if args.self_test:
        return self_test()

    if args.verify_against_api:
        return verify_against_api()

    files = workflow_files()
    if not files:
        print("::error::no workflow files found -- this guard would pass vacuously")
        return 1

    errors: list[str] = []
    jobs = collect_jobs(errors)
    status_contexts = collect_status_contexts(errors)
    required = read_required()
    if not required:
        print(f"::error::{REQUIRED_CHECKS_FILE} lists no contexts -- guards 1 and 2 would pass vacuously")
        return 1

    # A required context resolves either way: a job's own display name
    # (the ordinary case), or a classic status a job posts explicitly
    # (cleat#2696). Kept separate from `jobs` up to here so the summary
    # line below still counts actual job names, not a mix of the two.
    resolvable = {**jobs, **status_contexts}
    guard_required_contexts_resolve(resolvable, required, errors)
    guard_no_continue_on_error(resolvable, required, errors)
    guard_no_floating_service_images(errors)
    guard_ancestor_filters_match_images(errors)
    guard_mssql_services_have_memory_cap(errors)
    guard_no_untrusted_expressions_in_privileged_workflows(errors)
    guard_publish_approval_order(errors)
    guard_lint_step_wrapper(errors)
    guard_image_labels_come_from_the_shared_script(errors)
    guard_mysql_health_start_period(errors)
    guard_edit_gate_dependents(errors)
    guard_edit_gate_trust(errors)
    guard_skip_scripts_from_base(errors)
    guard_wasmtime_prepare_follows_setup_go(errors)
    guard_fetch_wasm_tools_is_pinned(errors)

    for error in errors:
        print(f"::error title=Workflow integrity::{error}")

    print(
        f"checked {len(files)} workflow files, {len(jobs)} distinct job names, "
        f"{len(required)} required contexts, {len(errors)} problems"
    )
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main())
