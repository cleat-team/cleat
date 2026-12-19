cleat#5125 Go guest: resolve the six host-call identities in expected_unsupported

## Why this task exists

cleat#5125 (filed by #4193 slice S1b-1): Go's `tests/hostcalls/inventory.json` declares six host-call
identities in `expected_unsupported` — `core:cleat_uuid`, `core:cleat_json_parse`, `core:cleat_json_stringify`,
`core:cleat_interrupt_requested` (K3), `core:cleat_fetch` (K1) and `core:cleat_defer_phase` (K4) — each
`listed pending` with the issue. The suite's promotion predicate (slice S8 / #4185's tier-1 bar) counts every
`expected_unsupported` entry as blocking, and design §3.4 says the map only shrinks (a stale entry fails the
leg). PR #5139 (S1b-2b: the Go script guest, op table and K3 cases) is merged or landing before this task
starts; read its tree first.

## For this task

Read cleat#5125, `docs/design/cross-sdk-conformance.md` in full (§3.4, §5.2–5.4, §6.6, §8 S1b-1/S1b-2/S8
rows), `tests/hostcalls/inventory.json`, `tests/hostcalls/calls.json`, the Go script guest and op table under
`tests/hostcalls/`, `wasm/hostfunctions_completeness_test.go` (`notDeclaredForGo`), `cleat/runtime_workflow.go`
and `scripts/sdk-host-call-coverage.py` before planning. For each of the six identities, decide in the plan
and record in the PR body:

- either a Go host-call path/binding that reaches the identity, with the Go guest arm, op table, surface
  check and conformance tuples updated so the tuples pass (and the `expected_unsupported` entry, its
  `listed pending:` reason and the issue reference removed; a stale entry is a leg failure);
- or a recorded permanent departure under design §3.4's own vocabulary — state what the design allows today
  (`permanent:` is currently K5-only; do not widen a guard silently) and, if the design rule itself must
  change or an owner decision is needed, say so plainly in the PR body and plan rather than forcing it;
- `core:cleat_uuid` is deliberately derived in Go from workflow id + seed without a host call: decide whether
  reaching `core:cleat_uuid` as a host call is right (it changes Go SDK behaviour — name that) or a recorded
  permanent departure is the answer, and say which.

Keep the suite's own rules intact: `expected_unsupported` must agree with the inventory (`pending:` with the
same issue, or permanent where allowed); `calls.json` rows stay `required` with their whole case files; the
Go leg runs on a fresh invocation with no undeclared unsupported, no stale entry, and no unexpected skip.
Cover each resolution with the applicable §6.2/§8 tests (working binding + tuple passes, or the permanent
record consistent across inventory, `expected_unsupported`, call table/cases and whatever design text the
rule names). If the work is larger than one PR-sized change per the design's split note, say the split in the
plan.

## Not

S2–S8 (Python, C#, Java, Rust, hosts, CI wiring); any other #4193 slice; other SDKs; auto-resolve #915; the
#4184 TypeScript sweep/finish; redesigning the conformance suite.

## Acceptance

- `Refs #5125` and `Refs #4193` on own lines; `Closes nothing.`; READY PR; body with summary, per-identity
  decision table and evidence, verification (full selected Go leg on a fresh invocation, red-before for each
  mutant, guards), Deviations (or none), Not done; changelog fragment per repo policy; trailers contiguous
  and last; merge is by the agent.
- CONTRACT.md is binding.
