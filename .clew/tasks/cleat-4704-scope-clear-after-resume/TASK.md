cleat#4704: a clear made for the first time after a resume releases the held key; only a clear behind the replay frontier forgets it without releasing

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/scope.go` (the `SetScope("", "")` clear branch and the `replayClearScope` contract) and its tests (`engine/a_set_scope_call_in_each_state_test.go` at least), one `changelog.d/` fragment. It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4704, read at `origin/develop` `7f907908` (READ in the issue; nothing run there): `SetScope("", "")` takes the replay branch for as long as the session is in replay mode — `engine/scope.go:28-34`: `replayClearScope()` when `s.isReplay`, else `ClearScope(ctx)`. `replayClearScope` (`scope.go:233-241`) forgets the key and does **not** call `ReleaseConcurrencyKey`; `ClearScope` (`scope.go:106-122`) releases it. The comment justifying that says "the segment that ran the step originally already released it" — true for a clear already behind the recorded history, **false for a clear that is the first call after the resume**: a clear records no event, so it can be new work and still arrive while `isReplay` is true. Then `releaseHeldScopes` (`scope.go:258`) releases only what is still in `heldScopes`, so nothing in the run ever releases the key, and another workflow wanting the same object suspends until this run ends or the 24-hour TTL expires.

The behaviour is pinned: `engine/a_set_scope_call_in_each_state_test.go`, `TestSetScopeBehavesAsMeasuredInEachStopState`, subtest **"a scope cleared at the replay frontier"** holds a scope with `isReplay: true` and an empty history and asserts `wantReleases = 0`. That row has to be flipped on purpose.

**Read at your head, and quote what you find:** `engine/scope.go`'s clear branch (~28), `ClearScope` (~106), `replayClearScope` (~233) and `releaseHeldScopes` (~258); the frontier test the issue names — `canPark` (`engine/park.go:126`) and `AwaitPromise` (`engine/promises.go:135`) both use `s.stepCount < len(s.history)`; the pinned test and its subtests; `ReleaseConcurrencyKey`'s holder match (`engine/db.go:1408`, `WHERE key_hash = … AND workflow_id = $2`).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4704` on a line of its own, whose body says "Closes nothing."**

1. **The fix:** take the replay branch **only when the clear is behind the frontier** — `s.isReplay && s.stepCount < len(s.history)` at `scope.go:28`, the same test `canPark` and `AwaitPromise` use — and otherwise `ClearScope(ctx)`, which releases the key and forgets it. Update `replayClearScope`'s comment to say what is now true (it forgets only a clear the recorded segment already released). Say in the PR what the tree looks like at the frontier and mid-history, with the lines.
2. **Tests, each falsified by a named mutant (red test names in the PR body):**
   - **Flip the frontier row deliberately:** a clear at the replay frontier (`isReplay`, empty history) **releases** — `wantReleases = 1`, and the key leaves `heldScopes`. **Mutant: restore `if s.isReplay` → red for the stated reason.**
   - **Mid-history keeps forgetting:** a history with records after the position, the clear between them → `wantReleases = 0`, nothing released (re-releasing would be a side effect during replay, and can match another workflow's key once re-acquired). **Mutant: drop the frontier condition and always release → red.**
   - **The consequence, on a real store:** one PostgreSQL container; workflow A takes `vo:order:o1`, suspends, is resumed on a replaying session, clears; workflow B then calls `SetScope("order","o1")` and **acquires** (it does not suspend for the TTL). State what the test would have seen before the fix (B suspended) if it can be shown cheaply; otherwise say UNMEASURED and name what would measure it.
3. **Per-dialect:** the consequence test runs over `registeredBackends` — run each dialect with only that DSN, read the skip names, and put the 4-line `scripts/skip-ledger.d/` fragment in the same commit; run `scripts/check-skips.sh` before the first push.
4. **One `changelog.d/` fragment** (`fixed:` — a held scope key is now released by a clear made for the first time after a resume).

**Not for this task:** cleat#4691 (a different call with the same cause, separate fix); `releaseHeldScopes`' own semantics; the TTL; any other stop state or replay path; the store's release SQL.

## Acceptance

- The frontier clear releases and the mid-history clear does not; the pinned test's rows are flipped/added deliberately with the reason; the consequence is shown on a real store or labelled UNMEASURED with what would measure it; both mutants are red and named.
- `gofmt`, `go vet`, `go test ./engine/`, the guards; the per-dialect runs and the skip-ledger fragment.
- What the task asks for is built, or the PR says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
