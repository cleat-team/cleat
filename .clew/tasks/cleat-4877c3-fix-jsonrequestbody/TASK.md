cleat#4995 fix: the merge commit redeclares `jsonRequestBody` — keep one helper, align its call sites

**Scope, first line: branch `feature/cleat-4877c3-core-admin-wire`. Remove the duplicate helper, align the call sites, push to the existing PR.**

## Why this task exists

PR #4995 (cleat#4877 child c3) is green on its own head but its **merge commit** does not compile: its sibling #4994 (c2) and it each declared `jsonRequestBody` (`wire_workflows.go:306` on develop / `wire_core.go:618` in c3), and the signatures drifted. The merge queue ejects it every time (five add/remove pairs tonight); diagnosed in the PR comment.

```
cmd/cleat-worker/wire_workflows.go:306:6: jsonRequestBody redeclared in this block
	cmd/cleat-worker/wire_core.go:618:6: other declaration of jsonRequestBody
cmd/cleat-worker/routes_workflows.go:97:50: too many arguments in call to jsonRequestBody
… :111, :252, :265, :288, :323, :359
```

## For this task

1. Merge `develop` into the branch (c2 is on develop).
2. Keep **one** `jsonRequestBody` — the one on develop (`wire_workflows.go`) — delete c3's copy in `wire_core.go`, and update every call site in `routes_workflows.go` (and any other c3 file) to the surviving signature.
3. Prove it: `go build ./...` and `go vet ./...` on the **merged** tree (not the branch alone — that is exactly the check that was missing), plus `go test ./cmd/cleat-worker/`.
4. Push to `feature/cleat-4877c3-core-admin-wire`. Do not open a new PR; #4995 stays the PR.

## Acceptance

- The merged tree builds and vets; the PR's checks green on the new head.
- A one-paragraph PR comment states what was duplicated and why only the merge could see it.
- `Refs #4995`, `Refs #4877`. `no-changelog: a compile fix to an unmerged PR` with the policy line.

CONTRACT.md is binding and wins where this file and it disagree.
