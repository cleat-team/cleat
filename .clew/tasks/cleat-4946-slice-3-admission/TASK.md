cleat#4946 slice 3: the pool capability record, deploy admission, and the claim-time release with its bound

**Scope, first line: the tier's served capability set becomes an admission gate — one new table and its migration on every dialect, the definition POST's check, and the claiming worker's backstop. The design is settled; this implements it.**

## Why this task exists

Slices 1 and 2 are on `develop`: the registry, the loader with three read modes, `GET /api/admin/capabilities` (the served form), and the validator library with `cleat capability-check`. What is missing is enforcement at the two places the design names (`docs/design/tier-capabilities.md` §9.9, §9.10): a workflow that needs a call no served worker provides is admitted and then fails or loops at claim time instead of being refused at deploy.

Read the design's §6.2, §6.3, §9.9 and §9.10 first; they decide the shapes below. Where this text and the design disagree, the design wins and say so in Deviations.

## For this task

1. **The pool capability record** (§9.9 item 2). One new table per dialect (your next free migration number — check all three dialects at rebase; the numbers only collide at the merge queue): rows `(capability_id, state, disabled_by)`, `state` in `served|disabled`; **the whole tuple is the key**; **insert-if-absent, never deleted**; a `served` and a `disabled` row for one id coexist. Do not upsert on `capability_id` alone — the design explains the restart flip that causes. Each worker writes the `call.*` ids of its served form at registration.
2. **Deploy admission** (definition POST): for each **required** call id, met / `disabled-by-deployment` (naming the source) / `tier-lacks-capability`. A refusal is 422 with the declared body `{error, missing_capabilities:[{id, code, detail}]}`. `allow_missing_capabilities: true` overrides, logged and recorded as the plugin override is. If the record cannot be read while there are ids to check: **fail closed with 501**, as `ErrPluginSourceUnavailable` does.
3. **Unknown required set admits and says so** (§9.10): the response carries `capability_check: {status:"unmeasured", reason}`, a WARN log names the definition, `cleat deploy` prints it, and no database record is written.
4. **Claim-time backstop** (§9.9 item 3): the claiming worker re-derives the run's required ids from the module it loaded (compute once per loaded module and cache; measure the parse cost and report it), checks against **its own** served set, and on a miss **releases the run for another worker**. After a bounded run of consecutive capability-check releases, fail the run with a named capability error. Take the design's recommended counter: **its own counter column** (a migration on every dialect), not the shared plugin-check counter. A component run is exempt until slice 5 — admit and run as today.
5. **Tests**, each with red-before: the record's key semantics (served+disabled coexist; insert-if-absent; a restarting worker cannot flip the outcome); each admission outcome; the 501 fail-closed; the override recorded; the unmeasured path; the claim-time release and the bound (the `pluginCheckExhausted` shape).

## Acceptance

- `go build`, `go vet`, the targeted suites green, plus the repo's tree-scanning guards; each new test's red-before on the parent commit.
- Migrations on **all three dialects**, each run by the per-dialect tests; no skip added without a skip-ledger line.
- One changelog fragment (operator-visible admission behaviour).
- `Refs #4946`, `Refs #4930`.

CONTRACT.md is binding and wins where this file and it disagree.
