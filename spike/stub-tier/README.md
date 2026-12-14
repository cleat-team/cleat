# stub-tier: a second worker behind the contract suite (cleat#5003)

**A spike. Never shipped.** Every Go file carries `//go:build cgo && stubtier`, so
`go build ./...`, `go vet ./...` and `go test ./...` do not compile it. It exists to
answer one question: what does the contract suite in `tests/contractsuite` need that
the contract documents do not say? The answers are in
`docs/design/stub-tier-findings.md`.

**Store.** An in-memory projection plus an append-only JSON-lines write-ahead file
(`<data dir>/journal.jsonl`), one line per transaction, fsynced, with `flock` so the
operator commands the suite runs as separate processes can write while the server
is up. Not SQLite: that adds a dependency and brings SQL semantics back, and the
point is a store that has none.

**Run it.** From the repository root:

    spike/stub-tier/run.sh

It builds the worker, runs the unmodified suite against it
(`CLEAT_CONTRACT_STUB_WORKER=<binary>`), checks that the five in-scope scenarios
passed and the other six were reported unmeasured with their reasons, and fetches
`GET /api/admin/capabilities`. Exit 0 is complete, 1 a finding, 2 unmeasured.
Unit tests: `go test -tags stubtier ./spike/stub-tier`.

**Fate.** The tree, the suite hook (`tests/contractsuite/stub_tier_test.go` and its
three call sites) and the `spike` word in `scripts/check-ci-package-coverage.sh`
are deleted by a follow-up change once the findings have landed. The source stays
reachable through the pull request that added it.
