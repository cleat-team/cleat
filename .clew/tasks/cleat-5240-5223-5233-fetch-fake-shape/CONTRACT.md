The fetch reply shape across the conformance suite: TypeScript's 4 `known-failures.json` fetch entries (cleat#5240) and the C# (#5223) / Java (#5233) / Rust `expected_unsupported` fetch declarations come from the runner's fake answering `{}` while those SDKs decode the reply into a typed response requiring `status`. Owner decision 2026-12-23 (on #4185): resolve the 10 TypeScript issues first; this task clears #5240 and, by whichever route, the same-shape C#/Java/Rust fetch gaps. Base: current `develop` (includes #5207/#5244 and #5192/#5238).

## Scope

Choose ONE route: (1) the runner's fetch fake answers the worker's real document shape and `cases/fetch.json` states it, with the decoding SDKs' guests earning the success tuples, and the `expected_unsupported`/`NoArm` fetch entries and TypeScript known-failure rows removed; or (2) each decoding SDK exposes the raw reply beside its typed value and the guests use it, with the same removals. Close the issues the change resolves (#5240, #5223, #5233); clear Rust's `expected_unsupported` fetch reason citing them if the route covers it. Done when: the affected legs and the aggregate pass with the entries gone and the PR is green.

**Not:** #4185, the other TypeScript issues (#5196/#5215/#5216/#5211/#5212/#5213/#5214/#5218/#5241), Go's `permanent:` fetch row, other identities, `CHANGELOG.md`.

## Files

`tests/hostcalls/runner/fakes.go`, `tests/hostcalls/runner/optable.go` (fetch `NoArm` entries only), `tests/hostcalls/runner/*_test.go`, `tests/hostcalls/cases/fetch.json`, `tests/hostcalls/guard/` only if a rule/test needs it (name it), `tests/hostcalls/testdata/guests/{typescript,csharp,java,rust}/` (fetch arms only), `tests/hostcalls/inventory.json` (fetch rows for csharp/java/rust/typescript only), `tests/hostcalls/known-failures.json` (TypeScript fetch rows only), `crates/cleat-sdk/`, `crates/cleat-java/`, `packages/cleat-csharp/`, `packages/cleat-ts/` only if route 2 (name each file in the PR body), `docs/design/cross-sdk-conformance.md` where fetch is described, `changelog.d/`, new test files (name each in the PR body).

## Tests and safety

Run the hostcalls legs and the aggregate as the workflow runs them (every SDK the change touches; report any leg this machine cannot run UNMEASURED with the reason), the guard/runner tests, `go vet ./...`, and the repo's tree-scanning guards before the first push. Every changed rule gets a mutation, shown red for its own reason, restored and verified by content. A known-failure entry is deleted only against a measurement (the tuple must pass; a stale entry fails the guard). No dialect-gated test is expected; if one is added or changed, run per-dialect with only that DSN, read the skips, add the skip-ledger fragment. Shared machine: never `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports removed on exit; never print/copy credentials; check the low-disk marker before heavy work. Reviewers read: the chosen route against #5240/#5223/#5233 and the worker's real fetch document shape; no expectation weakened; the removed declarations and measured legs.

## PR

READY; `Closes #5240`, `Closes #5223`, `Closes #5233` (only those the change resolves), `Refs #4193`, `Refs #4185` on their own lines; body Summary, Verification, Deviations (or none), Not done; commits end with trailers contiguous and last; merge by the agent; never merge on red.
