cleat#5365: fix the verified stale doc statements (open-issue audit, attested-actor DB field, empty subagent report, misc dated lines)

Read cleat#5365, then each file at the pushed head under `origin/develop` and the code it describes before editing:
- `docs/audits/open-issue-audit-pass-1.md:179` and `:184-191` (says cleat#3782 and #3792 are open): verify the fixes in code — `git show 460e91416` (PR #5308, #3782: a parent awaiting an already-finished child wakes at once) and `git show 096a8def8` (PR #5281, #3792: the "Replaced the existing definition" line and the quick-start W003 explanation). Update the entries to closed with the commit, keep the dated framing of the audit.
- `docs/design/attested-actor.md:83` lists `plugin.CallContext` as holding `TenantID`, `WorkflowID`, `RunID`, `Step`, `DB` and `TraceID`; read `plugin/host_helpers.go` — `DB` was removed (cleat#4879/#4989). Remove `DB` or add a dated note.
- `docs/subagent-implementation-report.md` — tracked and 0 bytes. Delete it (`git rm`) or fill it; say which and why.
- `docs/how-to/deploy-workflows.md` — a direct Postgres deploy now prints "Replaced the existing definition" (`096a8def8`); add the line where the file describes the deploy output.
- `docs/operations/change-feed.md:15` — "33 migrations": count the migrations at the head and update (or date the number).
- `docs/design/deploy-targets.md:76-82` and `docs/benchmarks/resident-latency-breakdown.md:254` — stale line-number citations: re-point them at the code at the head or drop the numbers.
- `docs/reference/multi-tenancy.md:93` — cites deleted migration `103_...`: remove or re-point.
- `README.md` — the `v0.6.0` image-tag example is dated: check the current tag/version convention and update (do not guess the next tag; name the version that exists).
- `docs/design/stub-tier-findings.md:379` and `docs/design/schedule-coverage-guard.md:81` say `/api/admin/capabilities` is served to "any authenticated key". cleat#5297 (commit `5344171f2`) made it operator-credential-only. Check `git grep -n "capabilities" -- cmd/cleat-worker` for a remaining code path (the stub tier?); fix the sentence or add a dated "SUPERSEDED 2026-12-27 (cleat#5297)" note in the style `docs/design/tier-capabilities.md` uses — state what the code shows.

One PR; docs only. Nothing here is a code change: if a claim turns out still true in code at the head, leave it and say so in the PR (do not "fix" a true sentence).

Verify: for each edit, the code cite at the pushed head; the repo's tree-scanning guards on docs (a deletion of a tracked .md may need a link fixed elsewhere — `git grep -n subagent-implementation-report` and fix a link that pointed at it); no Go change, so no `go test`. Out of scope: other docs, building a link checker, the release fold.

PR: READY; `Closes #5365` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), every file:line true at the pushed head; branch `feature/cleat-5365-stale-docs`; merge by the agent; never merge on red. Docs-only: light merge gate (D58).
