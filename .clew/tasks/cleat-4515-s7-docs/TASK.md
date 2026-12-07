cleat#4515 S7: document a declared service called through the SDKs' named-call API in `sdk-api.md` and each SDK README only where it already describes a named call; docs only

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `docs/reference/sdk-api.md` (the `DurableCall` section) and only those SDK READMEs that already describe a named call — `python-sdk/README.md` and `crates/cleat-sdk/README.md` (READ at `origin/develop` `9f2e37af`: both mention the call API; `crates/cleat-java/README.md` and `packages/cleat-csharp/README.md` do not, so read them and leave them alone unless one in fact describes a named call, and say what you found). The root `README.md` may be edited only where it describes a named call. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result. It changes no code, no flag and no behaviour, and adds no migration.**

## Why this task exists

`docs/design/declared-services.md` §8 row S7 (READ at `origin/develop` `9f2e37af`) says S7 is documentation only: a declared service is called through **the same** named-call API the SDKs already expose (`DurableCall` and its variants), with pointers to `docs/reference/worker-config.md` and `docs/operations/egress-policy.md`, and the SDKs need no code change because the guest call is unchanged (the host ABI does not change; design fact 22). S1 to S4 built the hardening, the services file, the credentials and identity headers, and the grants. S7 is what an SDK user reads to know a declared service is now the supported way to reach an app, what the file declares, what the grants default to, and what a refusal looks like.

**Read before you write (READ at your head, and say in the PR what differs):** `docs/design/declared-services.md` §8's S7 row and §6–§7 (the semantics you are documenting); `docs/reference/worker-config.md` (the `--services-file` schema: address, `grants`, `path_template`, `operations`, `private`, `loopback`, `ca_file`, `timeout`, `max_response_bytes`; the credential and the secrets allowlist); `docs/operations/egress-policy.md` (the grant default-deny for file entries, the legacy flag's open default, the revocation window); `docs/reference/error-codes.md` (the refusal codes S1–S4 added); `docs/reference/sdk-api.md`'s `DurableCall` section; the four SDK READMEs named above.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4515` on a line of its own, whose body says "Closes nothing." and carries a line `no-changelog:` (docs only, the fragment guard's own escape).**

**What to build:**
1. **`docs/reference/sdk-api.md`:** in the `DurableCall` section, state that a declared service is called through this same API — the service name resolves through the worker's declaration (the `--services-file` entry or the legacy `--service-endpoints` flag), the guest never supplies an address, and the call's result and error shapes are unchanged. Link `worker-config.md` for the schema and `egress-policy.md` for the grants. Name what an operator sees (the boot log's declaration hash and each service's grant mode) and that a refusal is a permanent error recorded in the run's history. **State no host-call count** — `scripts/check-doc-consistency.sh` runs `check-host-call-counts.py` and this document and S7 must not state one (design §8).
2. **Each README that already describes a named call:** add only the declared-service sentence inside that existing description (Python `durable_call`, Rust `cleat_call`), with the same two links. Do not add a new section to a README that does not describe a named call; if Java's or C#'s README already describes one, edit it there, and if not, say so in the PR. The root `README.md` and `crates/cleat-sdk/README.md` also describe the call API at the top level — edit them only where they already do, and list exactly what you edited.
3. **Every documented statement must be READ from the code or a page at your head** (the schema fields from the loader, the default from the grant code, the refusals from `error-codes.md`); mark anything you could not read UNMEASURED rather than assert it. Do not copy the design's proposals as facts — document what shipped (S2's loader, S4's default and `cleatctl service-grant`).

**Not for this task:** any code, flag, migration or test; the caller accessor (cleat#4514 S4); SSE; the per-tenant retention setting; the design document itself (`docs/design/declared-services.md` is not edited by S7); `docs/index.md` unless a page you add there is required to be linked — if it is, name it and change only that line.

## Acceptance

- `scripts/check-doc-consistency.sh` and `scripts/check-plan-references.py` pass; no host-call count is stated.
- Every edited statement's source is named in the PR (page or file, at the head sha).
- The PR lists each README it edited and each it read and left alone, with the reason.
- No non-documentation file changes; the body carries `no-changelog:`.

CONTRACT.md is binding and wins where this file and it disagree.
