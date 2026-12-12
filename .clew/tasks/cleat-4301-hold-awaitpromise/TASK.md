cleat#4301: hold an AwaitPromise wait — the admission kind plus a non-consuming promise read on three stores

**Scope, first line: `engine/durablecalls.go`, the residency admission switch and the store read for a promise; tests on PostgreSQL, MySQL and SQL Server. No HTTP/SDK surface change.**

## Why this task exists

`AwaitPromise` already goes through the park helper (`engine/durablecalls.go`, the second caller after the durable sleep), and the residency set refuses it today with reason `kind` (`ResidentRun.Wait` admits only `wakeTimer`). The signal wait gets a store-driven wake source in 2b-i: a pure, non-consuming `Recheck` polled inside ONE hold at the worker's `--poll` interval, after an immediate recheck on admission. A promise wait needs the same mechanism with its own non-consuming read. It is separate because it adds its own correctness surface: the promise sequence comparison on release, on three stores.

## For this task

1. **Admit the kind**: add the promise wait to the residency admission switch with its own kind, keeping `wakeTimer` and the signal refusals unchanged.
2. **A non-consuming promise read** a `Recheck` can call: it must not settle, consume, claim or advance the promise; reading twice answers the same before a resolve. Reuse the store's existing read path; name what you read.
3. **One hold, one poll**: immediate recheck on admission, then the recheck inside the hold at the worker's `--poll` interval; a no-op recheck must not restart the limits segment.
4. **Release comparison**: compare the promise sequence on release (the value the waiter saw when it parked vs on release), on all three stores; a promise resolved after the last recheck and before the send-back must not be lost.
5. **Sweep** for other promise-wait sites that bypass the helper, as the signal work did; list them (or "none").

## Acceptance

- A held run awaiting a promise resumes within one recheck interval of the resolve, on PG, MySQL and SQL Server. Show the red-before: on the parent commit the wait is refused with reason `kind` (or rechecks by polling the full path), and with the change it is held and resumes.
- A promise resolved after the last recheck and before a send-back is delivered exactly once.
- A no-op recheck leaves the limits segment unchanged (test).
- `go build`, `go vet`, `go test` for the touched packages on all three dialects; the repo's tree-scanning guards (targeted runs miss them); the dialect-gated tests run per dialect with only that DSN, and the skip-ledger fragment is added if any skip changes.
- A changelog fragment if a user/operator-visible behaviour changes; say which policy line decides it.

CONTRACT.md is binding and wins where this file and it disagree.
