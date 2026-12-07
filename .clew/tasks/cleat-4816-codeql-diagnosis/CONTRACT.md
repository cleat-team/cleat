# Contract: cleat-4816-codeql-diagnosis: cleat#4816: the CodeQL #20 verdict, read-only

The base is current `develop` (read only). This task makes no branch and no PR.

## Files

- **No file is modified.** You read `engine/mysql_store.go` (around :1153), its callers, and the alert via `gh api`.
- **Every claim carries READ or UNMEASURED.** A claim you cannot place stays out.

## Safety

- Read-only: no `git` writes, no containers, no SSH, no writes outside your own temp dir.
- Never read, print or copy any credential, sealed state or key.
- Never touch the dogfood box or any `ws-cleat-*`, `ws1-*`, `wt*` container.
- **Kill only a process you started, found by its process id.**

## Other

- **The result is the deliverable.** It names the value(s), the path or the proof, the verdict, and the recommended action (fix shape or dismissal text).
- **Not done** is a section, not a failure: say what you could not establish.
