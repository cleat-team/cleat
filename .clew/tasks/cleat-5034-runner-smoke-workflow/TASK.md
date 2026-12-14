cleat#5034: a runner-smoke workflow so a new self-hosted runner is validated in one run

**Scope, first line: one workflow_dispatch-only workflow; no PR-triggered job, no required check.**

## Why this task exists

Bringing minis1 up took six failed validation runs, each one missing host facility: gh, xz/gcc, docker compose, stale dockerd/containerd pid after restart, overlay-on-overlay extraction, the frozen docker group. Every gap was found by a real PR's Tier 1 run. One smoke run would have found them all in two minutes.

## For this task

1. Add `.github/workflows/runner-smoke.yml`: `on: workflow_dispatch` with an input `runner` (default `ubuntu-latest`), one job `runs-on: ${{ inputs.runner }}`, steps that exercise: a `services:` postgres with a published port and a `psql`/Go probe; `docker compose version` and a trivial `docker compose up -d` + `down`; `gcc --version` and `ar --version`; `xz --version`; `sudo -n true` (or the exact `sudo mv` pattern the tier-1 install uses); `gh --version`; `jq --version`.
2. No `pull_request`/`push`/`merge_group` trigger — it never runs on a PR and cannot become a required check. It must pass the repository's workflow guards (run them: pr-triggers, concurrency, actionlint, check-workflow-guards).
3. Its header records the six gaps it exists to catch, with the error strings observed on minis1.
4. Run it once against `ubuntu-latest` (dispatch) and once against `cleat-ci` if you can trigger a dispatch; include both run URLs, or say why a dispatch could not be made.

## Acceptance

- `Closes #5034`. `no-changelog: CI smoke workflow`.
- The body carries: the two run URLs (or why missing), guard results, Deviations (or "none"), Not done.

CONTRACT.md is binding and wins where this file and it disagree.
