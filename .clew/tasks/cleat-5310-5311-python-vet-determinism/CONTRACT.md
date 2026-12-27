cleat#5310 + cleat#5311: PY016 as an error; determinism.md TypeScript row

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`python-sdk/cleat_sdk/vet.py`, `python-sdk/tests/test_vet_monotonic_clock.py`, `docs/determinism.md`, `changelog.d/5310-py016-error.md`. Anything else it needs (a build test for the refusal, another test referencing PY016 as a warning), name it in the PR body.

## Tests and safety

Run the Python vet tests, the `cmd/cleat` build tests that run the vet, docs markdownlint/link checks, `gofmt -l` on touched Go files, `go vet ./...`, `go build ./...`, the repo's tree-scanning guards. Mutants where practical, red before and restored. Shared machine rules: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print or copy a credential; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Closes #5310`, `Closes #5311` on their own lines; body Summary, Verification (each command with its result line), Deviations (or none), Not done; every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-5310-5311-python-vet-determinism`; merge is by the agent; never merge on red.
