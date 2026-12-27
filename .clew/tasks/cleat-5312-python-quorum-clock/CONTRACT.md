cleat#5312: python-sdk quorum wait deadline from the durable clock

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`python-sdk/cleat_sdk/host_calls.py`, `python-sdk/cleat_sdk/local_host.py`, the new and existing python-sdk tests (name the new file in the PR), the replay/request-identity test only if the measurement shows the comparison belongs there (name it), `changelog.d/5312-python-quorum-clock.md`. Anything else it needs, name it in the PR body.

## Tests and safety

Run the python-sdk tests, the replay/request-identity tests, any fixture the SDK suite runs, `gofmt -l` on touched Go files if any, `go vet ./...`, `go build ./...`, the repo's tree-scanning guards. Mutants where practical, red before and restored. Shared machine rules: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print or copy a credential; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Closes #5312` on its own line; `Refs #5310`; body Summary, Verification (each command with its result line, including the measurement), Deviations (or none), Not done; every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-5312-python-quorum-clock`; merge is by the agent; never merge on red.
