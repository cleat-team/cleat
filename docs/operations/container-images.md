# cleat-worker container images

The worker image is published to `ghcr.io/cleat-team/cleat-worker` from three
places. They differ in what they promise. **`develop-*` and `rc-*` tags carry no
compatibility promise; `vX.Y.Z` tags are releases.**

| tag | published by | when | promise |
|---|---|---|---|
| `vX.Y.Z` | `release.yml` | a release tag | a release: migrations, upgrade notes and compatibility as documented for that version |
| `X.Y` | `release.yml` | a release tag | moves to the newest `vX.Y.Z` patch |
| `latest` | `release.yml` | a release tag | moves to the newest release |
| `develop-<9-hex sha>` | `develop-image.yml` | every push to `develop` | **none** — see below |
| `develop-<40-hex sha>` | `develop-image.yml` | every push to `develop` | the same image as the 9-hex tag |
| `develop` | `develop-image.yml` | every push to `develop` | **none**, and it moves |
| `rc-<9-hex sha>` | `develop-image.yml` | every push to a `release/**` branch | **none** — a release candidate, see below |
| `rc-<40-hex sha>` | `develop-image.yml` | every push to a `release/**` branch | the same image as the 9-hex tag |

All of them are `linux/amd64` and `linux/arm64`, built from the same
`Dockerfile`. That Dockerfile runs `cleat-worker --verify-backend` for each
architecture during the build, so no tag ships without the wasmtime backend.
Pulling needs no authentication.

## Develop tags carry no compatibility promise

A `develop-*` image is whatever was on `develop` at that commit. Specifically:

- **No migration path between develop images.** `develop` re-baselines its
  migrations from time to time. A database created by one develop image may
  not migrate under the next one. Plan for a fresh database whenever you move
  your pin.
- **No upgrade path to the next release.** Upgrades are tested from the
  previous *release*, not from an arbitrary develop commit.
- **No API or ABI stability.** Breaking changes land on `develop` before they
  are released.

## Release candidates: `rc-*`

A push to a `release/**` branch publishes the head of that branch as
`rc-<9-hex sha>` and `rc-<40-hex sha>`, so the things that validate a release
before its tag (the upgrade test, a consumer's re-run) can pull the candidate
instead of building the worker with CGO from the branch.

- **No moving `rc` tag.** There is no `rc` or `rc-latest`. A release branch is
  re-pushed, and a tag that means "the newest candidate" is the one that gets
  pinned by accident. Pin the sha.
- **Only a protected `release/**` branch publishes.** The job asks the API
  whether the branch is protected or covered by a ruleset and refuses if it is
  neither, or if it cannot tell. "Protected" is the floor, not a review
  guarantee: a rule that only forbids force-push satisfies it. Requiring a pull
  request on `release/**` is a repository ruleset, and it is the owner's to add.
  The check also lives in the workflow file of the pushed ref, so it stops a
  mistake, not a writer who edits it away; that control is the ruleset plus the
  organisation's Actions and package settings.
- **Only a commit that landed the sanctioned way publishes.** The `release/**`
  ruleset has no `creation` rule, so a writer can create `release/x` at any
  commit and the protection check above would pass. A second job therefore asks
  about the commit the tag names. It must be an ancestor of `develop` (a release
  branch is cut at a `develop` commit), or the merge commit of a merged pull
  request whose base is that release branch **and whose first parent has landed
  too**. The walk matters: a fix merged onto a branch that was created at an
  unlanded commit carries that commit with it, and without following first
  parents it would be accepted. Anything else is refused, and the message names
  the commit where the chain broke. Exit status `2` means the check could not
  read something, or the walk ran out of its bound; it says nothing about the
  commit and stops the job all the same. `scripts/check-rc-sha-landed.py` is the
  judge. **"Landed" is a claim about the path, not about a person reading the
  change:** the ruleset requires zero approving reviews, so a merged pull request
  proves it went through the required status checks, not that anyone approved it.
  **This prevents an accidental rc image from an unlanded commit. It is not an
  authorization control:** repository write access already implies the ability
  to publish packages, since any branch a writer pushes can carry a workflow that
  grants itself `packages: write` and pushes to `ghcr.io/cleat-team/cleat-worker`
  under any tag. Trust release tags (`vX.Y.Z`), not `rc-*`, for anything that
  matters.
- **An `rc-<40-hex sha>` tag is written once.** A re-run for a sha that already
  has the tag leaves the existing image alone, so the tag keeps pointing at the
  digest it was first given. To rebuild one on purpose, delete the tag first.
  (`develop-*` tags are re-published by a dispatch, as described below.)
- **An `rc-*` image is not a release.** It has the same lack of promise as a
  `develop-*` image. The release is the `vX.Y.Z` tag that `release.yml`
  publishes after the branch is merged to `main`.
- A release branch is cut at `develop`'s head, so the first `rc-<sha>` is the
  same commit as a `develop-<sha>` image that already exists. They are separate
  builds of one commit.

## Pin the sha, not `develop`

To run a specific develop commit, pin its sha tag:

```bash
docker pull ghcr.io/cleat-team/cleat-worker:develop-34fec6ef7
```

Use the commit you pinned in `go.mod` as well. A Go pseudo-version ends in the
first 12 hex characters of the commit, and the first 9 of those are the image
tag. That keeps the SDK and the worker on the same commit.

The moving `develop` tag is a convenience for trying things out. It is moved
only when its build finishes while that commit is still `develop`'s head, but
two merges seconds apart can still race. Never put it in a deployment or a CI
pin.

The image's `org.opencontainers.image.revision` label carries the full commit
sha:

```bash
docker inspect --format '{{ index .Config.Labels "org.opencontainers.image.revision" }}' \
  ghcr.io/cleat-team/cleat-worker:develop-34fec6ef7
```

A release image (`cleat-worker:vX.Y.Z`) carries the same labels, plus
`org.opencontainers.image.version`, from the first release published after
cleat#3487. The version label drops the leading `v` (`0.5.1`), as GoReleaser's
version and the Helm chart's `appVersion` do; only the image tag keeps it
(`vX.Y.Z`). **v0.4.0 and v0.5.0 carry none** (`null` on both platforms): the
release job set no `labels:` while the rc path did. Their tags are not
re-published, since a released tag's digest should not change. For those two, the
provenance is the digest the tag's own Release run exported (the `Publish the
cleat-worker image` job's log), not a label. All three workflows that push the
image take their labels from `scripts/oci_image_labels.py`, and `Release Dry Run`
fails if a built image does not carry them.

## When a develop or rc tag is missing

`develop-image.yml` runs once per push to `develop` and to a `release/**`
branch, in two jobs. **Verify the commit being published landed through develop or
a pull request** is the landed-sha gate. **Publish cleat-worker image
(linux/amd64, linux/arm64)** runs only if Verify passed. A commit has no image if
it landed before the workflow existed, or if its run failed. **The repair depends
on which job and which step failed**, and one of the two repairs below is
refused outright for one class of failure. Both the job and the step appear in
the run's job list, and in the notifier issue's `Failed jobs:` line as
`<job> (step: <step>)`. The `REFUSED:` or `UNMEASURED:` line that separates the
Verify rows is in the log of the `Judge the commit` step, not in the issue: open
that step's log.

| the run shows | what happened | what repairs it |
|---|---|---|
| Verify succeeded, and Publish failed or timed out in any step not in the last row: `Build and push cleat-worker image (linux/amd64, linux/arm64)`, `Build and push cleat-worker image (retry after a failed attempt)`, `Checkout`, `Set up QEMU for the arm64 image leg`, `Set up Docker Buildx`, `Log in to ghcr.io`, `Compute cleat-worker image labels`, or `Is this rc image already published?` ("could not tell whether … exists", meaning the registry could not be read) | **Case A**: the publish job failed without refusing anything | a re-run of that run (that commit), or a dispatch (the branch's current head). If it fails again for the same reason, see Case A |
| Verify failed in `Judge the commit` with a `REFUSED:` line. Publish was skipped | **Case B**: the gate refused the commit, and nothing was built | **neither a re-run nor a dispatch**, while the commit is refused. See Case B |
| Verify failed in `Judge the commit` with an `UNMEASURED:` line. Publish was skipped | the check could not establish anything about the commit | a re-run, when the API could not be read. Two exceptions: `walked 50 merged PRs … without reaching an ancestor of develop` repeats on a re-run, so see Case B; a `dry_run` input rejection (`dry_run needs check_branch to be a release/* branch`, or `… is not a 40-char hex sha`) means you should correct the input and dispatch again |
| Verify failed in `Self-test the gate`. Publish was skipped | the gate script at that commit fails its own self-test, which uses no network, so a re-run fails the same way | a fix to `scripts/check-rc-sha-landed.py`, landed through a pull request. A later push then runs the fixed script |
| Verify failed in `Checkout the gate script only`, or timed out, with neither `REFUSED:` nor `UNMEASURED:`. Publish was skipped | the check broke before it judged anything | a re-run |
| Publish failed in `Refuse anything but develop and release/**`, `Refuse a release branch that nothing protects`, or `Compute cleat-worker image tags` | a policy refusal about the branch or ref, not a build failure | fix the cause the step's error names. A re-run or dispatch is refused again while it stands. For an unprotected release branch, see "Only a protected `release/**` branch publishes" above. If the log shows the API call itself failing rather than the refusal message, re-run |

A failure in `Move the develop tag if this is still develop's head` comes after
the sha tags are pushed: only `:develop` is stale, and a re-run or the next push
to `develop` moves it. Any other Publish failure that does not refuse is Case A.
A dispatch on any other ref is refused before anything is pushed, and the tag
prefix is chosen from the ref alone.

On a push, Case B can happen only on a `release/**` branch: on any other ref,
`Judge the commit` reports that the gate does not apply and passes. A `dry_run`
dispatch judges the branch and commit it names from any ref, and refusing is its
purpose. (Read 2026-12-07, `develop-image.yml`, step `Judge the commit`.)

A failed or timed-out push run opens, or comments on, a tracking issue labelled
`area/ci` and titled `[develop-image] image publish failed on <branch>`
(`develop-image-failure-notifier.yml`, cleat#3374). It names the commit, the
sha tags (short and full) that may be missing, and the jobs and steps that failed;
a failure in the step that moves `:develop` is reported as that, because the sha tags
are already pushed by then. A failed
`workflow_dispatch` run is not reported: whoever dispatched it is reading it.
Its `Recovery:` line (the dispatch command, which publishes the branch's current
head) is right for Case A only, and it already says that a commit that is not the
head stays without an image. The line is printed for every failure, so a gate
refusal is reported with Verify in `Failed jobs:` (step `Judge the commit`)
followed by the same dispatch line, and the issue does not carry the `REFUSED:`
text. Measured 2026-12-07 on issue cleat#4812's body. For a gate refusal, and for
every row of the table other than Case A, use the table, not the issue's
recovery line. Teaching the notifier to tell the cases apart is a separate
workflow change that has not been made.

### Case A: the publish job failed without refusing

Measured 2026-12-07, run `46674348013` (`develop`, `891418e4`, cleat#4689):
Verify succeeded, and Publish failed in step `Build and push cleat-worker image
(linux/amd64, linux/arm64)` with `… mirror.gcr.io … 429 Too Many Requests`, a
registry throttle. That run predates cleat#4818, which added a retry of a failed
first build attempt in the same job, in `Build and push cleat-worker image (retry
after a failed attempt)` (Read 2026-12-07, `develop-image.yml`), so on a current
run the failing step may be the retry. Setup steps and the registry read in
`Is this rc image already published?` belong here too.

There are two repairs, and they publish different commits:

- `gh run rerun <run-id> --failed` rebuilds **that** commit, with the workflow
  file as it was at that commit; a run from before cleat#4818 gets no retry step.
  GitHub allows a re-run only within 30 days of the run (Read, GitHub's
  re-run documentation; not measured here).
- `gh workflow run develop-image.yml --ref <branch>` publishes the branch's
  **current head** only. If the failed commit is not the head and its run cannot
  be re-run, it stays without an image.

If the same step fails again for the same reason, a re-run or a dispatch will
not help: the cause is in the commit or its inputs (the Dockerfile and what it
pulls, or `scripts/oci_image_labels.py` for the labels step), so fix it and
push. The Dockerfile's inputs also change without a commit (apt packages, the
base image), so a build that fails repeatedly may need a Dockerfile fix even
though the commit did not cause it. A registry throttle like cleat#4689's is the
transient kind.

### Case B: the landed-sha gate refused the commit

Measured 2026-12-07, run `47823560932` (`release/v0.7.0`, `723e2640`,
cleat#4812): Verify failed in step `Judge the commit` with `REFUSED:
723e2640ec302dcc43abba6566391f590a728028 on release/v0.7.0 has not landed
through develop or a pull request.` Publish was skipped. Nothing was built or
pushed.

**While the commit is refused, do not re-run and do not dispatch.** A re-run
judges the same sha by the same rules. A dispatch on that branch judges the
branch's head (Read, `develop-image.yml`, step `Judge the commit`): if the head
is the refused commit it is refused identically, and if the head is a later
merge commit whose first-parent chain runs through the refused commit it is
refused too, with `… is on top of a commit that never landed.` (Measured
2026-12-07, run `47832456822`, `release/v0.7.0` at `652a2f56`.)

What "landed" means is in "Only a commit that landed the sanctioned way
publishes" above, and `scripts/check-rc-sha-landed.py` is the judge. The
operational consequence is that on a branch created at an unlanded commit, no
later merge on that branch lands while that commit is not an ancestor of
`develop`; the route is a new release branch created at a landed commit. See
[the landing rules](../project/release-process.md#the-release-branch-starts-at-a-commit-that-has-landed),
which record the 0.7.0 case.

In practice a refused sha stays without an image, and a later landed head is
published instead. A back-merge that makes it an ancestor of `develop` is a
maintainer's decision about the release, not a recovery step. The judge reads
the repository live, so once the commit is an ancestor of `develop`, a re-run
(within 30 days) or a dispatch while it is still the head publishes it.

`UNMEASURED:` instead of `REFUSED:` (exit status `2`) says nothing about the
commit (Read, the script and `develop-image.yml`). It has three causes: the
check could not read the API, so re-run; the walk ran out of its bound, which a
re-run repeats, so treat it like a refusal until the branch is rebuilt on a
landed base; or a `dry_run` input was rejected, so correct it and dispatch again.

To exercise the landed-sha gate without publishing, dispatch on `develop` with
`dry_run` set and name the branch and commit to judge:

```
gh workflow run develop-image.yml --ref develop -f dry_run=true \
  -f check_branch=release/v0.5.0 -f check_sha=<40-hex sha>
```

Only the `landed` job runs; `publish` is skipped, so nothing is built or
pushed.
