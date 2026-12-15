# Contract: cleat#3552 — the tenant provisioning API design

The base is current `develop`. The PR targets `develop`. Twelfth run after the redrafted `cleat-3552-tenant-api-design`, `-2`, `-3`, `-4`, `-5`, `-6`, `-7`, `-8`, `-9`, `-10` and `-11`.

## Contract revision (coordinator, 2026-12-15, round 11)

Made after the plan_review impasse on run f51bee8c (reviewer 1 PASS with 1 SHOULD_FIX + 4 NITs; reviewer 2 BLOCKER x2 + SHOULD_FIX):

- **Audit export must cover every registered audit schema the drop deletes.** The drop's tombstone uses the first registered schema with `audit_chain_heads`, but the drop deletes tenant rows from every existing registered tenant-scoped table, and the registry permits the same table name across schemas. Before DELETE, enumerate the registered `audit_events` and `audit_chain_heads` relations the drop will delete; require evidence that one exported pair covers the tenant, export each pair holding data, or stop under D-E; apply the same inventory to the no-audit shortcut. Add a second-schema fixture whose first pair matches the tombstone.
- **No silent audit-loss window after the head sample.** The drop's head read takes no chain lock and an already-queued append can commit after the exports agree and the drop reads the head but before DELETE removes audit rows; the tombstone still matches and the post-drop comparison misses the lost row. Require verified writer quiescence through DELETE for D-E's preservation path, or require explicit acceptance of possible audit loss when quiescence cannot be established; describe matching heads as coverage through the sampled head; add a case with an append between the head read and deletion.
- **Schema-qualified export DSN for step 3a.** `cleatctl audit export` reads `audit_chain_heads` unqualified through its own plain `--db` DSN while the plugin tables live in the worker's `--schema`; on any non-`public` schema the `to_regclass` equality is NULL and the procedure stops for every drop. Tell the operator to put `search_path=<the worker's schema>` in the export `--db` DSN and run 3a over that same DSN; add the sentence to step 3a and the break-glass paragraph and a presence check for `search_path`; for SQL Server say `OBJECT_ID` resolves through the login's default schema and give the analogous guidance.
- **Align the READY gate with the prescribed wording.** The plan's gate requires the literal `S5r` at three sites while the prescribed D-H and `UnguardedListings` wording omits it at two; add `S5r` at those sites or check the required rollout and permanent-marking wording directly.

## Contract revision (coordinator, 2026-12-15, round 10)

Made after the plan_review impasse on run 409e41ff (reviewer 1 PASS with 2 SHOULD_FIX + 4 NITs; reviewer 2 BLOCKER + SHOULD_FIX):

- **Fleet-wide coverage cannot be inferred from the listing worker's local validator.** `plugin_db.go` validates one process's flags; repository history does not establish that inspected binaries are the ones serving the deployment. In a mixed fleet the inspected worker can mark an empty listing while an unverified peer holds an enabled schedule in a backend the listing missed. Require enforced fleet-wide coverage before emitting the marker, or withhold it wherever coverage cannot be established. Exercise the inspected listing worker serving both listing legs alongside an unverified peer and assert zero authoritative headers and zero cancels; D-H must not treat such an admission as proof of co-location for deletion.
- **Scope resolution: the registry requirements remain binding; no READY with a pending clarification.** The round-8 registry clauses (ScheduleCoverage handle/role, S5r rollout cost, sharded startup migration behavior) are not superseded by withholding the PostgreSQL marker: carry the binding registry requirements into the design and resolve them there, or state precisely why withholding replaces each one with a guarantee of equal strength. Do not mark the PR READY while a coordinator clarification is pending.
- **Mutation (c8) and the fleet-boundary known-positive must be producible.** `refusesSeparatePluginDBOnMSSQL` hard-codes the `"mssql"` driver so the real validator returns the driver refusal before looking at the URL; `errors.Is(err, errPluginDBRequiresPostgres)` and the mutated `err != nil` agree and the postgres known-positive cannot run. Give the design an injectable validator or driver (`refusesSeparatePluginDBOnMSSQLWith(...)` or similar) so the stand-in validator and postgres known-positive exist, and name the stand-in (c8) uses.
- **Citation/semantic verification uses auditing agents or enough blind plants.** `Explore` agents locate code from excerpts and do not audit; use `general-purpose` agents for the semantic pass (3b) and cite regions, or state why `Explore` is adequate and spread at least three row plants across each region (start, middle, end).

## Contract revision (coordinator, 2026-12-15, round 9)

Made after the implementation-review impasse on run 400abfbc (reviewer 1 PASS with 2 NITs; reviewer 2 BLOCKER + SHOULD_FIX x2):

- **Co-location is a precondition stated before the plain-DELETE procedure and in D-H, for both classes of worker.** A worker missing the scheduler plugin can still point at a separate PostgreSQL plugin database with tenant rows; a successful engine drop can leave plugin data and enabled schedules. Put the co-location requirement before the numbered plain-DELETE steps and apply it to both plugin-less and other unsharded/plugin-db classes in D-H; do not leave any operator instruction prescribing the destructive fallback without that condition.
- **Apply the citation gate before READY.** Verify, narrow or remove unchecked present-day claims before marking the PR ready (or report the deliverable incomplete if a required claim cannot be verified); reflect the result (and any UNMEASURED residual) in the PR body. Do not merely note the audit is incomplete and ask readers to re-derive claims.
- **Apply the agreed case-section cut.** Shorten the case section per plan §6.2 while retaining every normative guard, named case, leg and mutation; record the resulting size and any residual deviation in the PR body.

## Contract revision (coordinator, 2026-12-15, round 8)

Made after the plan_review impasse on run a87e76dc (reviewer 1 PASS with 2 SHOULD_FIX + 4 NITs; reviewer 2 BLOCKER + SHOULD_FIX):

- **Legacy pre-registry sharded workers must be excluded or the marker withheld.** In a mixed-version deployment an unsharded new worker on shard A can see an empty registry and empty local schedules while a released pre-registry worker still polls shard B with an enabled schedule; replication at create is not identical because enable changes apply shard by shard and reads cross shards. Either make S5 release/guarded admission contingent on a mechanism that excludes legacy workers, or withhold the marker where exclusion cannot be established. Add a mixed-version case with an empty registry, a schedule enabled on B, and zero authoritative headers/cancels.
- **Name the handle and role `ScheduleCoverage` reads through.** Name the database handle (the one the capability record and `admin.workers` use) and require both positive-control legs to run under the worker's runtime role, not a superuser, so a read error that fails closed permanently is caught.
- **Account for the S5r rollout narrowing and cost.** A sharded worker started on shards without the new core migration exits 1; state whether that is added to D-I's upgrade-order question with a recommendation, or the worker logs and withholds the header instead of exiting. S5r itself permanently marks every shard touched by a registry-aware sharded worker, including a database later used unsharded; state that cost in Q5 step 1, `UnguardedListings` and D-H, separately from the later `--plugin-db` cost.

## Contract revision (coordinator, 2026-12-15, round 7)

Made after the plan_review impasse on run 6263bd71 (reviewer 1 PASS with 3 SHOULD_FIX + 3 NITs; reviewer 2 BLOCKER x2 + SHOULD_FIX):

- **Manual repair needs an enforced incarnation guard covering the write.** A separate `drop-plan` check followed by an unguarded enable is a TOCTOU: I1 can be dropped and reused before the enable executes, and the core enable takes only a schedule name with no incarnation comparison. Remove the unsafe repair instruction or require an enforced incarnation guard that covers the entire write including retries; add a repair case that replaces I1 after the check and asserts zero writes to I2.
- **The guarded listing marker requires complete backend coverage and successful enumeration.** A marked worker can list an empty engine database while another backend/plugin database holds an enabled schedule, and the plugin `handleList` skips scan-failure rows with `continue` and returns 200. Require evidence of complete coverage across active backends and set the marker only after successful full enumeration; in the plugin handler answer `500` on a scan error instead of skipping (with a leg and a mutation restoring `continue`), or label the gap UNMEASURED beside the header rule. Add cases for a marked worker with a second active plugin database and for a partial enumeration that would otherwise look empty; both yield zero cancels.
- **State the real cost of rule 2(b) and name the route for unsupported topologies.** On sharded core lists and `--plugin-db` plugin lists the listing is non-authoritative, so Phase A can never start for any tenant, including one with no schedules; say so in Q5 step 1 and the `UnguardedListings` text, decide whether the narrowing is a new owner-decision row (the "no new owner decision arises" claim is not established), and name the route those deployments use instead (the plain `DELETE`, which is still reachable, and its guarantee).
- **Operator repair names the credential.** The unguarded enable and the plugin `PUT` are tenant routes and there is no general operator act-as; state whether the app's own operator sends the repair with the tenant key from the app's `KeyStore` (and what a lost key does: the recovery route of step 5, incarnation-bound) and add that key to the repair's first step.
- **No unchecked present-day claim survives to READY.** At the citation cutoff, rewrite or remove any surviving unsupported claim before marking the PR ready, or report the deliverable incomplete if the claim is required; listing it in Not done does not satisfy the citation acceptance criterion.

## Contract revision (coordinator, 2026-12-15, round 6)

Made after the implementation-review impasse on run 3e233252 (reviewer 1 PASS with 1 SHOULD_FIX + 3 NITs; reviewer 2 BLOCKER x2 + SHOULD_FIX x2):

- **A guarded restore `501` is not proof no disable took effect.** `SettledGen == 0` also describes a disable that committed and whose reply was lost (the doc's own lost-reply case). A `501` describes the request that returned it, and each worker decides its `501` at startup. Either state uniform wiring across the deployment as a requirement and what a differently wired worker does, or restrict `NotDisabled` to a reference for which durable proof shows every prior disable attempt was refused; or keep the reference unsettled. Extend (o9) with a committed disable, lost reply/crash before acknowledgment, and guarded `501` on restore: assert the record remains `restoring` and retains the reference.
- **An acknowledgment binds to the latest enabled observation.** Delayed acknowledgment of a guarded `404` can settle a pending generation after another attempt rediscovered an enabled same-name schedule with the same name. Bind acknowledgment to the latest enabled observation or serialize observation and acknowledgment with equivalent guarantees. Extend (o10) to cover rediscovery before the earlier acknowledgment is recorded.
- **Owner decisions go in the requested table.** Put the owner decisions and recommendations in the single table TASK.md asks for; the PR body carries the owner-decision table and slice table.
- **Apply the agreed cut order.** The accepted plan calls for short case clauses with mutations (roughly 600–650 lines for the case section, doc cut order as planned) while retaining every normative guard, case name and mutation. Record any remaining size deviation in the PR body.

## Contract revision (coordinator, 2026-12-15, round 5)

Made after the plan_review impasse on run 16a96b08 (reviewer 1 PASS with 2 SHOULD_FIX + 5 NITs; reviewer 2 BLOCKER x2 + SHOULD_FIX x2):

- **Preview binding survives the audit handoff on an already-suspended tenant.** Persist the preview's incarnation before reporting readiness for deletion and require that binding at the separate drop entry point, so an admin cannot drop I1, clear the tombstone, recreate/suspend I2 during the audit handoff and have step 5 bind I2 under the old DrainID. Add an already-suspended test with a fresh helper after the audit handoff, with and without ID reuse.
- **Schedule restoration authenticates as I1.** Bind credential acquisition and refresh in both restore passes to I1, including any 401 reload, so a replacement tenant's live key published as Current cannot be used by `RestoreSchedules` to enable a replacement schedule with the saved name. Add an (o10) leg where the replacement's live key is already published and a matching disabled core schedule exists; assert zero writes to I2.
- **Guarded `200` without `fence` is a tested, mutated branch.** Add the (o6d) variant where every resume reply in the bound is a guarded `200` lacking `fence` on a `Fenced` record: `ErrBackOutUnsupported{Phase: "resume"}`, three reports with `Guarded` true and `Fence` nil, state `restoring`, `restored` never written, no fourth `Resume` call; a later guarded `200` with `fence` ends `restored`. Accepting a fenceless success turns the leg red.
- **The operator escalation carries the incarnation the drain observed.** Both blocked errors carry `Incarnation` — the drain/preview record's, or the last current read's when the record is unbound — including the already-suspended path; the operator escalation request carries it and the operator-escalation case asserts it. Rule 5(i) says the operator passes that observed incarnation (and for an unbound record, the incarnation read from `drop-plan`), with the server compare as the guard; add the field/sentence to S5(d)/(h) and the (r11) table row.

## Contract revision (coordinator, 2026-12-15, round 4)

Made after the plan_review impasse on run 3d03fb6d (reviewer 1 PASS with SHOULD_FIX x2; reviewer 2 BLOCKER + SHOULD_FIX x2):

- **Stable tenant incarnation.** The drain and its retries are bound to a stable tenant incarnation (tombstone/incarnation id plus fence), not only the tenant ID: after a lost drop reply and admin-authorized ID reuse, a restarted `DropTenantDrained` must not see the replacement as a live row on `drop-plan` and delete it under the old DrainID; and if clock-only deployment stays supported, ID reuse is prevented while an unfenced authorization can still execute so a held request cannot delete the replacement before expiry. Extend S5(o9) and S5d(i) to verify the replacement survives both a restarted helper and a held request in the applicable modes.
- **One dropped-result path.** A 404 during the unfenced wait and a 404 on resume both take the common dropped-result / LastDrop replay path; update (o7) to allow discovery during step 3 without a resume request, and add the clock-only variant of (o9).
- **Explicit route check order.** State the order: lock → clock/deadline (expired) → fence present → fence equal → unsettled. Add the expired-and-fenceless case to S5d(h) expecting `request_expired`. Align S5(o6g) with it: either assert safety, the required wait and the fence bump independently of the reply precedence, or use a clock sequence keeping the fenced request inside its deadline and name the deciding check.
- **Step 4 bounded.** `BackOutDrain`'s "repeat until a 200 carries fence" gets a bound (`StallAfter` or an attempt count) followed by a named error (e.g. `ErrBackOutUnsupported{Phase: "resume"}`) leaving the state `restoring` and raising the operator request; add the (o6d) fake case where every resume reply lacks `fence` for the whole bound and `restored` is never written.

## Files

- `docs/design/tenant-provisioning-api.md` (new), and only that doc.
- **Not** code, tests, `docs/reference/cli.md`, migrations, `.github/workflows/`, `deploy/`, the pin, or `CHANGELOG.md`.

## Scope

- Design only: the provisioning API and its consequences for `cleatctl`, backendkit, credentials, per-tenant setup, deletion and claim fairness. No implementation.
- The 2026-09-15 decision (a grouping grants visibility, never access) is not reopened by this doc; options that would conflict are named as such and left as an owner decision.
- This machine is shared: read the tree, run nothing, start no container. Never read, print or copy a credential.
- The design must close the round-6 implementation findings in TASK.md and keep the plan and earlier ones closed: stable incarnation and ID-reuse prevention; one dropped-result path; explicit check order and (o6g); bounded step 4 with the guarded-200-without-fence case; cancel/suspend lock serialization; provision allow-list; Phase A 409 reply; back-out backward-clock bound/wait; S5(o6)/(o7).

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks each cited `file:line` against the tree, that every one of the six questions has a recommendation, that the round-6 and earlier findings are closed (preview incarnation persisted across the audit handoff on an already-suspended tenant with tests; schedule restoration bound to I1's credential with the (o10) zero-writes-to-I2 leg; guarded-200-without-fence case and mutation; operator escalation carrying the observed incarnation incl. already-suspended; stable incarnation, dropped-result path, check order, bounded step 4, clock bound, cancel/suspend lock serialization, provision allow-list, 409 reply), and labels what cannot be settled UNMEASURED.

## Other

- **`Refs #3552`** on its own line (stays open). READY, not a draft.
- The body carries: the six recommendations, the owner-decision table, the slice table, `no-changelog: docs only`, Deviations (or "none"), Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
