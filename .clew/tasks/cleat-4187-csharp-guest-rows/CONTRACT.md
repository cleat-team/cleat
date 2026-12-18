**Parent:** cleat-4187-latency-benchmark

## Scope
1. testdata/chaosscript_cs/: the same interpreter ops the other script guests implement (call, await_signal, sleep, side_effect), entry chaos_script, calling HostCalls.SleepMs / AwaitSignalsMs / SideEffect / Now (packages/cleat-csharp/src/Bindings/HostCalls.cs:75-87, HostCalls.Signals.cs:28-41). Base the csproj on examples/csharp-workflow/Cleat.Example.csproj (arm64-safe host pack; the packages/cleat-csharp/fixture/ copies hardcode linux-x64 and fail on arm64).
2. Build path in tests/chaos/env_test.go via cleat build --target csharp in the digest-pinned SDK image; extend the stamp test (the_script_guest_is_the_language_that_was_asked_for_test.go:22-32) so the built component's cleat.metadata reads back exactly csharp. No SDK change (packages/cleat-csharp/ source is read-only for this child).
3. Rows on all three dialects through cleat-4187-dialect-latency-rows's harness: start, signal (held + suspended), timer, history (K = 0, 10, 100, 500), queries, arms on/off/on2, Go-row gates identical. Raw JSONL under docs/benchmarks/resident-latency/raw/ with provenance naming the arm64 emulation and the pinned SDK digest.

## Harness and measurement protocol (rules 1-4)
- Reuse the harness and the dialect parameterisation from the previous child; delta only. No new instrument design.
- Estimate with derivation: C# compile time is UNMEASURED anywhere in the tree - ASSUMPTION 15-60 min first build under ~15x arm64 emulation plus a few-hundred-MB image pull on first use (toolchain.env:10-14; csharp_build_test.go:18-20). Campaign: three dialects x ~2042 s-equivalent cells ~= 100 min pure cell time (ASSUMPTION: C# cell time similar to Go's on PostgreSQL; no prior C# latency figure exists). Plan 3-6 h wall. Label measured vs assumed in the PR.
- Pre-registered sacrifice order: PostgreSQL rows first (they anchor the per-language charge comparison against Python's committed rows); then SQL Server, then MySQL. At T+3h behind -> drop the on2 arm; at T+4h behind -> publish the remaining dialect's C# rows UNMEASURED with the reason rather than a rushed noisy row. Never cut the history K-spread below K = 0 and 100.
- Gate: the results PR merges only with at least one real measurement cell (PostgreSQL C#, both arms, usable row). Smoke builds do not count.

## Gates and tests
- Toolchain gate: wherever a job runs this arm, declare CLEAT_REQUIRE_TOOLCHAINS (csharp, plus the emulated leg if promised) so a missing toolchain FAILS rather than skips (tests/csharp/csharp_build_test.go:24-33); a skip needs a scripts/skip-baseline.txt entry and a scripts/skip-ledger.d/ fragment in the same commit.
- Stamp known-positive: a deliberately unstamped or Python-stamped component must FAIL the stamp test (that is the mutation), not merely warn.
- Mutate every new guard (red for the stated reason, restore verified by content, unmutated green after); go vet -tags 'chaos bench' green; CGO on; one dialect's DSN at a time; read skip NAMES.

## Host hygiene
Same rules as the dialect child: $CLEW_SESSION-suffixed containers, ephemeral ports, docker rm -f -v on every exit path, low-disk marker before heavy work (the image pull is the big one), no go clean, no credentials.

## Files
testdata/chaosscript_cs/, tests/chaos/ (env_test.go, the stamp test, row plumbing, README), docs/benchmarks/resident-latency/raw/.

## PR
Refs #4187 on its own line; Closes nothing.; READY PR; body with summary, measured rows + provenance (arm64 emulation, pinned digest), verification, Deviations (tests/chaos/ addition to the parent Files list), Not done; no-changelog: measurement; trailers contiguous and last; merge by the agent.

## Not done
The pre-park GC idea from the issue thread (needs a guest-side collect and possibly an SDK change - recommend it as a separate issue in the PR body); the per-wait breakdown; the note; default changes.