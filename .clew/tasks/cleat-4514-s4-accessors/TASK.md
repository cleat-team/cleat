cleat#4514 S4: the caller accessor in the Rust, Java, TypeScript and C# SDKs — one field and one accessor each, after the merged Go and Python halves

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `crates/cleat-sdk/src/updates.rs` (the decode and the Rust accessor, with the search hazard noted), `crates/cleat-java/src/main/java/cleat/HostCalls.java` (the field and the accessor), `crates/cleat-js-plugin/src/groups/updates.rs` (the decode) and `packages/cleat-ts/groups/updates.ts` (the wrapper accessor), `packages/cleat-csharp/src/Runtime/UpdateDispatch.cs` (the field and the accessor), each SDK's own tests beside those files, one `changelog.d/` fragment, and `docs/reference/sdk-api.md` only if it already documents the Go/Python accessor and the four should be named beside it (say what you found). It must not run beside another task or pull request that changes any of those files or the SDK crates' shared decode: if you find one open when you start, stop and say so in your result. It changes no host call, no ABI and no migration.**

## Why this task exists

`docs/design/attested-actor.md` §6 and §8 (READ at `origin/develop` `9f2e37af`) settle that a workflow reads the caller through a **hand-written accessor per SDK**, over an `caller` key added to the update envelope (additive in `ABI.md` §2.26a; every decoder ignores or passes an unknown key). S2 (#4790, merged) built the envelope and the Go (`h.UpdateCaller() (subject, document string, ok bool)`, `cleat/runtime_updates.go:194`) and Python (`h.update_caller() -> tuple[str, str] | None`, `python-sdk/cleat_sdk/host_calls.py:3224`) halves. S4 is the remaining four: Rust, Java, TypeScript and C#, each **one field and one accessor**, in the files named by design §6's table. **No signal accessor in v1.**

**Read at your head, and say in the PR what differs:** design §6 (the per-SDK table and the determinism rule) and §8's S4 row; the merged Go and Python implementations as the template (what the accessor returns, what "no caller" looks like, how the envelope is decoded and how the value is built on replay from the history event); `ABI.md` §2.26a; each SDK's decode site — `crates/cleat-sdk/src/updates.rs` (READ: the Rust decoder has a documented search hazard in §2.5 of the wait/update-delivery spike; parse with care), `crates/cleat-java/src/main/java/cleat/HostCalls.java`, `crates/cleat-js-plugin/src/groups/updates.rs` and the wrapper at `packages/cleat-ts/groups/updates.ts`, `packages/cleat-csharp/src/Runtime/UpdateDispatch.cs`; and each SDK's own test target and how it is invoked (write it down; a target you could not find is UNMEASURED, not skipped silently).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4514` on a line of its own, whose body says "Closes nothing."**

**What to build:**
1. **One field and one accessor in each of the four SDKs**, mirroring the Go/Python shape: the subject and the opaque document text, and `ok`/null when there is no caller; the caller is read from the envelope for a live update and from the history event on replay (never from the store); the guest never re-marshals the document. Name each accessor and its file in the PR.
2. **The TypeScript half is two files** (the decode in the Rust/plugin crate and the accessor in the TS wrapper). Say how the object crosses and that the wrapper does not re-encode it.
3. **Do not add a new host call** and do not change `ABI.md`; the envelope key is already there and every decoder's unknown-key behaviour is what makes this additive.
4. **Tests, per SDK**: a replay of a history whose event carries a caller gives the same value with no store read (the design's proposed test), and a no-caller event gives the absent answer. Mutant: read the value from the request row on replay (a test that edits the row after the event goes red); a second mutant: drop the field so the accessor is always absent (red).
5. **One `changelog.d/` fragment** (`added:`) naming the four SDKs.
6. **Docs:** only if `docs/reference/sdk-api.md` already documents the Go/Python accessor, name the four beside it in the same style; otherwise leave it and say so (cleat#4515 S7 owns the SDK documentation this cycle — do not add a README section).

**Not for this task:** S3 (the grant and verifier — separate text); the Go and Python halves (already merged: do not re-do or change them); a signal accessor; any host call or ABI change; any SDK README; any migration.

## Acceptance

- Four accessors, one per SDK, each tested in its own SDK's test target, with the target and its result line shown; a target you could not run is UNMEASURED and named.
- The replay and no-caller cases pass in each SDK; both mutants are red in each SDK that the mutant can be applied to, and the PR says exactly which mutants were applied where.
- No host call, ABI or store change.

CONTRACT.md is binding and wins where this file and it disagree.
