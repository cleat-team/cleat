cleat#4838: MySQL's `LoadCompactionState` overwrites `CompactedStep`, so a run compacted past 10,000 events is refused compaction forever and fails verification — stop the overwrite

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/mysql_ops.go` (`MySQLStore.LoadCompactionState`) and its tests, plus one `changelog.d/` fragment. It must not run beside another task or pull request that changes `engine/mysql_ops.go` or the compaction-state loader: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4838 (MEASURED 2026-12-07 on fresh MySQL 8.4 and PostgreSQL 16): `MySQLStore.LoadCompactionState` replaces the loaded state's `CompactedStep` with the `compaction_step` column. That column holds `keepStep`, the first step the compaction left in `event_history`; once the state is truncated past `DefaultMaxCompactedEvents` (10,000), the state's own `CompactedStep` is `keepStep - truncated` and `Summary.TruncatedCount` carries the difference. `firstRetainedStep()` is `CompactedStep + TruncatedCount`, so the substitution makes it `keepStep + TruncatedCount` — past the first row. `CompactWorkflowHistory` then refuses (`events[0].Step != prev.firstRetainedStep()`) on every tick, and `MySQLStore.VerifyWorkflowEvents` fails ("history starts at step 10015 but its compaction state says the first retained step is 10030"). Measured: MySQL n=10020 → 10015/15/10030 vs first row 10015, verify fails, compaction 2 refused; PostgreSQL and (read from code) SQL Server do not. Below the cap the two values are equal, which is why no existing per-store test sees it. The overwrite came in with cleat#188; neither the commit nor the code states why.

**Read at your head, and quote what you find:** `engine/mysql_ops.go`'s `LoadCompactionState` (the `compactedStep.Valid` block); `engine/compaction.go` (`compactedStep := keepStep`); `engine/event_chain.go` (`firstRetainedStep`); `engine/compaction.go`'s `extractCompactionStateFrom` (the cap block and `TruncatedCount`); the PostgreSQL and SQL Server loaders (the correct shape to match); `git log -S` on the overwrite line and cleat#188 (what it needed, and whether anything still depends on it).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4838` on a line of its own, whose body says "Closes nothing."**

**What to build:**
1. **Remove the overwrite** so MySQL's load matches PostgreSQL's and SQL Server's (do not touch the other two). **Then establish what #188 needed it for** — `git log -S` on the line, the commit's message and any test it added — and say in the PR whether anything still depends on the old behaviour; if something does, stop and report it rather than removing blindly.
2. **The regression test, per-store, no outside edit:** compact a run past the cap (`n` > 10,000), load the state, `VerifyWorkflowEvents`, append, `GetCompactionCandidates`, compact again — MySQL must pass every step (the issue's measured table is the expected shape: 10015/15/10015, verify nil, candidate yes, compaction 2 nil). Run it on MySQL with ONLY the MySQL DSN and a 4-line `scripts/skip-ledger.d/` fragment; the PostgreSQL twin already exists or is added to show the same numbers.
3. **Mutant:** restore the overwrite → the new test goes red with the measured verification message; show it.
4. **State what is NOT measured:** SQL Server (read from code only — say so), and an end-to-end resume of such a run on a worker (the verifier blocks replay is read from code, not run). Do not claim those.
5. **One `changelog.d/` fragment** (`fixed:`).

**Not for this task:** #4318 (the candidate query / refusal agreement — its own task, re-dispatched as #4318-2 behind this one), the compaction algorithm, any other store's loader, any migration.

## Acceptance

- The overwrite is gone and the three loaders agree in shape; #188's purpose is answered with evidence, not assumed.
- The past-the-cap regression passes on MySQL and fails with the mutant; the skip names are read and the ledger fragment is in the same commit.
- SQL Server and the end-to-end resume are named UNMEASURED, not asserted.
- `gofmt`, `go vet`, `go test ./engine/` with the MySQL DSN, the guards.

CONTRACT.md is binding where this file and it disagree.
