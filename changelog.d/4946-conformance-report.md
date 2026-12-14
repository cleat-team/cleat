---
section: added
---
- **`cleat conformance-report` links a contract-suite run to a capability set (cleat#4946).** Given a `go test -json` run of `tests/contractsuite` and a capability form, it reports each advertised id as `demonstrated`, `failed` or `unmeasured`, and exits 1 on a failed scenario, or 2 under `--require-demonstrated` when an id is unmeasured.
