cleat#5367: add the public defer_phase (Rust) / deferPhase (Java) HostCalls method to both SDK READMEs

Read cleat#5367, cleat#5242, cleat#5243, `crates/cleat-sdk/README.md` (the "HostCalls API (Key Functions)" tables at ~:155-215), `crates/cleat-sdk/src/host_calls.rs:1206-1226` (`pub fn defer_phase(&self, on: bool)` and its doc comment), `crates/cleat-java/README.md` (the HostCalls list ~:150-200 and the paragraph at ~:300), `crates/cleat-java/src/main/java/cleat/HostCalls.java:140-208` (`public void deferPhase(boolean on)` and its javadoc), and the commit `cf20673e5` (PR #5282) that added both as supported public API. One PR; docs only.

**1. Rust README.** Add a row to the appropriate HostCalls table (the one holding `cleat_defer`, "State, Promises, Handlers, Locks" — or a "Defer" group if the table structure suggests one; say which): `defer_phase(on: bool)` — tells the host that the code running next is, or is no longer, a defer drain; the low-level bracket `defer`'s drain already makes around every deferred function, exposed for programs that bracket it themselves; a supported low-level call, no result, records nothing; pair `defer_phase(true)` with `defer_phase(false)` and suspend nothing between them. Summarise the doc comment in one or two sentences and link to the defer section of the README if one exists.

**2. Java README.** Add `deferPhase(boolean on)` to the HostCalls list/table with the same summary (the javadoc says it delegates to `setDeferPhase` and is swallowed on the JVM with no WASM host).

**3. Consistency.** Check whether either README already mentions `defer_phase`/`deferPhase` in prose elsewhere (grep) and keep the wording consistent; check whether other SDK READMEs (C#, TypeScript, Python) list an equivalent — if one does and the other lacks it, note it in the PR body rather than editing that file.

Verify: the new rows against the code's doc comment and signature at the pushed head; the repo's docs guards that run without a build; a markdown table renders (pipe count/alignment as the table requires); no code change, so no build/test. Out of scope: `crates/cleat-sdk/src/`, `crates/cleat-java/src/`, other READMEs.

PR: READY; `Closes #5367` on its own line; `Refs #5242`; `Refs #5243`; body Summary, Verification (each command with its result line), Deviations (or none), every file:line true at the pushed head; branch `feature/cleat-5367-sdk-readme-defer-phase`; merge by the agent; never merge on red. Docs-only: light merge gate (D58).
