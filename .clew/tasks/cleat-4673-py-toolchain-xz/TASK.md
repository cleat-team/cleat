cleat#4673: the `cleat-py-toolchain` image installs `xz-utils`, so `wasmtime-archive.sh prepare` stops failing at its first tool check inside it

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `scripts/docker/python-toolchain.Dockerfile` (the apt-get list) and its build comment if it changes the tag; one `changelog.d/` fragment only if the repo's rules count an image change (say which). It must not run beside another task or pull request changing that file: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4673: the image built from `scripts/docker/python-toolchain.Dockerfile` (`FROM golang:1.27.4-bookworm`, :104) installs `python3 python3-pip python3-venv ca-certificates curl` (:106-108) and **not `xz-utils`**, while `scripts/wasmtime-archive.sh:311` requires `curl tar xz` in `prepare` and unpacks with `tar -xJf` (:348). `need_tools` (:93-98) prints the "not installed: xz" line through `unmeasured` and exits **2** before any download (:85-88). `objcopy` is present (the script's own comment at :93-94 notes the golang image lacks only xz), so one package closes it.

**Read at your head, and quote what you find:** the Dockerfile's install line and build comment; `wasmtime-archive.sh`'s `need_tools`/`prepare` and the `-xJf` extraction; which CI jobs run `prepare` in a golang-based image (`ci.yml` ~:413, :1300, :4645) and whether anything builds or exercises the Python toolchain image today (read; likely nothing — say so).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4673` on a line of its own, whose body says "Closes nothing."**

1. **Add `xz-utils`** to the image's apt-get list (same `--no-install-recommends` line, one word).
2. **Prove it inside the image, not on the host:** build the image with its documented tag, then run `bash scripts/wasmtime-archive.sh prepare` inside it (a bind-mounted checkout, as the issue describes) and show `need_tools` passing and the archive extracting — the command and its result lines. If a full image build is beyond the time box, say UNMEASURED and show the Dockerfile diff plus the tool check that would have failed; do not claim a run you did not make.
3. **Statement of the gap:** name that no CI job builds this image today, and whether closing that is a follow-up (a workflow check would take the owner-push lane — say so, do not edit a workflow here).
4. **Changelog:** `none` unless the repo's rules count an image change; say which.

**Not for this task:** other packages in the image; the script's tool requirements; a CI workflow change; any migration.

## Acceptance

- `xz-utils` is installed and the in-image `prepare` succeeds, with commands and outputs shown (or UNMEASURED with the reason); the CI gap is named; the changelog decision is stated.
- The Dockerfile builds (or the reason it was not built is stated).
- What the task asks for is built, or the PR says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
