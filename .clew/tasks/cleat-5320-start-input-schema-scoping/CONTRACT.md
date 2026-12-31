# Contract: cleat-5320-start-input-schema-scoping (report-only scope of Rust/Java/C# start-input schema emitters)

The base is current `develop` for READING only. This task opens no branch and no PR.

## Files

None. Read-only: no file in the repository is edited; no branch, no PR, no worktree change shipped. **Not**: any code change, any docs edit, any issue edit other than a comment on cleat#5320, any build, test, container or toolchain run.

- Every claim carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a report or comment.

## Deliverable

- The exact line "No branch expected." is stated in the PR/Deliverable section.
- One report comment on cleat#5320, and the same report saved as the task's report artifact.
- Per SDK (Rust, Java, C#, and anything already feasible): the build metadata that exists (file:line), whether an exact schema is derivable, what an emitter needs, size/risk, and a recommendation (smallest safe next slice or record-as-capability with the doc page named).
- Every `file:line` cite exists at the pushed/read head; no invented flags, files or formats.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- Public wording follows CLAUDE.md rule 4.
- No branch, no PR, no commits. The report is the deliverable.
