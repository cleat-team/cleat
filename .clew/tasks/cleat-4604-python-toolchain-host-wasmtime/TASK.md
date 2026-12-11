cleat#4604: the python-toolchain container recipe must not mount the host's .wasmtime (a macOS library) into Linux

**Only the part under "For this task" is yours. Scope, first line: `scripts/docker/python-toolchain.Dockerfile` and the docs that quote its recipe. No Go code, no engine, no worker.**

## Why this task exists

Since cleat#4569 a checkout's `go.work` replaces the wasmtime-go module with `.wasmtime/wasmtime-go`. On a Mac, `make wasmtime-archive` puts the **macOS** library there. The documented local recipe in `scripts/docker/python-toolchain.Dockerfile` bind-mounts the checkout as `/src` into a Linux container, so the container builds against a macOS static library: the Go build links a macOS library into a Linux binary, or fails. The failure mode is READ from the recipe and the layout — it was not measured (the issue says this Mac's container host was down when it was filed), so **measure first and do not invent a failure**.

## For this task

1. **Measure first, exactly as the recipe documents.** Build and run it once. Record the command and its output: the failure (build link error, test failure, or something else), or, if the container host is unavailable, exactly what was tried and why it could not run, and mark the failure mode UNMEASURED. Do not claim a failure you did not see.
2. **Fix the recipe so the container never uses the host's `.wasmtime`.** Preferred: have the recipe prepare the archive **inside** the container from the pinned Linux archive (`scripts/wasmtime-archive.sh prepare`, the shape the worker image uses since cleat#4573), into a path the bind mount does not shadow, or mount the checkout so the host `.wasmtime` is not visible. Alternatives only if the measurement rules them out: a read-only mount plus a named volume; or an explicit, tested precondition that the host `.wasmtime` must not exist. **State which you chose and why the measurement supports it.**
3. **Update the recipe's comment/doc and every doc that quotes the recipe** so the documented command is the one that now works.
4. **Changelog:** this is developer tooling that is not shipped; if the repo's policy classifies `scripts/docker` as user-visible use the changelog, otherwise say `no-changelog: developer script; not shipped` and quote the policy line that decides it.

## Acceptance

- The recipe builds and runs the Python SDK tests in the container, **or** the PR states the measured blocker, what was tried, and the recipe is correct by construction with the exact command an operator runs once a container host is available.
- Red-before: the command that fails at the parent commit with its output, or UNMEASURED with what was tried and why.
- Nothing else changes: no production code, no `go.mod`/`go.work`, no `.github/workflows/`.
- Every claim READ / MEASURED / UNMEASURED; nothing promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
