cleat#4882: state that the engine package carries no stability guarantee for embedders

**Scope, first line: a package comment, a short section in the contributor/README docs, and a list of the exported names our own code relies on. Documentation and comments only; no exported symbol changes.**

## Why this task exists

`3eeb74e` made `engine/` a public Go package, so every exported identifier is an implicit compatibility promise. The only known user is our own tooling — breaking changes are acceptable — but that position is nowhere stated (§4930's spine: the supported interfaces are the HTTP API, the WASM ABI and the SDKs).

## For this task

1. Add a package comment to `engine` (a `doc.go` if none exists): it is the implementation of the worker and the CLI; it carries **no stability guarantee** for embedders; the supported interfaces are the HTTP API, the WASM ABI (`ABI.md`) and the SDKs.
2. Add the same statement, briefly, to `CONTRIBUTING.md` (or the README where the package layout is described — pick the one a contributor reads first, say which and why).
3. Check `docs/reference/sdk-api.md` and `ARCHITECTURE.md`: if either presents the engine as a library, correct it to match.
4. Optionally, list the exported engine names this repo's own `cmd/` and examples import, so the self-supported set is discoverable. If you do, generate the list (a grep or a small script), do not hand-pick it, and say how it was generated.

## Acceptance

- The three statements agree word for word where they overlap; no claim that contradicts the others.
- No exported symbol is renamed, removed or added; `go build ./...` green; the docs guards green.
- `Closes #4882`, `Refs #4930`. `no-changelog: a stated position, no behaviour` with the policy line that decides it, or one fragment if the repo's policy says otherwise — state which you applied and why.

CONTRACT.md is binding and wins where this file and it disagree.
