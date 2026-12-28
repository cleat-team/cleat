#!/usr/bin/env bash
#
# Enforce tier 1 from tiers.yaml.
#
# Tier 1's contract is "must pass, and a skip is a failure". That second half is the
# point of this script. `go test` reports a skip as neither a pass nor a failure, and
# CI reads it as a pass -- so a suite can go green having executed nothing. This repo
# has already paid for that repeatedly (see scripts/check-skips.sh for four cases), and
# the sharpest version is still live:
#
#   go test ./engine/  with no CLEAT_TEST_* set  -> 3462 passed, 876 skipped, "ok"
#   go test ./engine/  with all three DSNs set   -> 4510 passed,   4 skipped, "ok"
#
# Both print ok. The first one tested no database at all. Measured 2026-09-03; the skipped
# column is the reliable half and is reproducible to the test, while the wall clock that
# used to be quoted here no longer separates the two cases (see CLAUDE.md, "Is this result
# real?"). Nothing in a green result can tell those two runs apart, which is why tier 1
# asserts the connection up front rather than inferring anything from one.
#
# Usage:
#   scripts/tier-gate.sh                    enforce (exit non-zero on failure or skip)
#   scripts/tier-gate.sh --measure          report only, never fail the build
#   scripts/tier-gate.sh --shard I/N        run only shard I of N (1-based; see below)
#   scripts/tier-gate.sh --engine-buckets E with --shard/--list-shard/--verify-shard-coverage:
#                                            of the N total shards, E are ./engine/...
#                                            buckets and the remaining N-E are REST
#                                            buckets (cleat#3301). Default E = N-1 (today's
#                                            shape: every shard but the last is engine, the
#                                            last is the single, unsharded rest shard) --
#                                            omit it and nothing here changes. With more than
#                                            one rest bucket, N-E must equal REST_PIN_BUCKETS,
#                                            the count the rest pins were derived for
#                                            (cleat#4850); any other count exits 2 and says
#                                            what to re-derive.
#   scripts/tier-gate.sh --typescript DIALECT
#                                            run ONLY the TypeScript package
#                                            (./tests/typescript/...) against DIALECT, with the
#                                            TypeScript toolchain precondition enforced
#                                            (cleat#4185). One dialect per run, because the suite
#                                            reads CLEAT_TS_DIALECT once. Provisions and checks
#                                            only DIALECT's database; exclusive with --shard,
#                                            --list-shard, --verify-shard-coverage,
#                                            --engine-buckets and --self-test (exit 2)
#   scripts/tier-gate.sh --verify-shard-coverage N
#                                            no DB needed: confirm the engine buckets union
#                                            to exactly the full ./engine/... test list, and
#                                            (cleat#3301) the rest buckets union to exactly
#                                            the full test list of every tier1 package that is
#                                            neither ./engine/... nor ./tests/typescript/...
#                                            -- no gaps or dupes on either side
#   scripts/tier-gate.sh --list-shard I/N   print what shard I/N would run, then exit
#   scripts/tier-gate.sh --self-test        offline check of the sharding logic, and of
#                                            the classifier for a go test that exits
#                                            non-zero with no failing test (cleat#4419)
#
# Sharding (cleat#2081). Shards 1..N-1 partition ./engine/...'s top-level tests by
# a stable hash of the test name; shard N runs every other tier-1 package (except
# ./tests/typescript/..., which --typescript runs, one dialect per job) plus the
# cleat module, unsharded. N must be >= 2. The hash is sha1, not Python's built-in
# hash() -- hash() is randomised per PROCESS via PYTHONHASHSEED, and this script
# shells out to a fresh python3 on every call, so a hash()-based partition would
# put the same test in a different bucket on every invocation. That would make
# "the shards union to the full list" true by luck on any one run and false as a
# property of the partition -- see --self-test, which asserts two independent
# invocations agree.
#
# tiers.yaml is read with a YAML parser, not with awk (cleat#2085). Until that
# fix each tier1.* list had its own hand-rolled awk, and four of them stopped at
# the first line inside their block that was not a `- ` entry -- which is what a
# comment line is. `packages` therefore found 8 of the declared 12, so
# ./monitoring/..., ./tests/integrity/..., ./tests/upgrade/... and
# ./tests/crash/... ran in NO tier-1 gate, and the two counts that existed to
# catch a short read were the same pattern twice and confirmed it instead.
#
# The parse happens AFTER --self-test and --verify-shard-coverage, because both run
# in the `tier1-coverage` job, which has "No DB, no Python, no wasm-tools" by design
# and exists to fail a broken partition in seconds. Both modes exit before the parse,
# so neither acquires a PyYAML dependency from this change.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TIERS="$REPO_ROOT/tiers.yaml"
MEASURE=0
SHARD_SPEC=""
VERIFY_N=""
LIST_SHARD_SPEC=""
SELF_TEST=0
ENGINE_BUCKETS_OVERRIDE=""
TS_DIALECT=""
while [ $# -gt 0 ]; do
  case "$1" in
    --measure) MEASURE=1; shift ;;
    --shard) SHARD_SPEC="${2:?--shard wants I/N}"; shift 2 ;;
    --verify-shard-coverage) VERIFY_N="${2:?--verify-shard-coverage wants N}"; shift 2 ;;
    --list-shard) LIST_SHARD_SPEC="${2:?--list-shard wants I/N}"; shift 2 ;;
    --engine-buckets) ENGINE_BUCKETS_OVERRIDE="${2:?--engine-buckets wants E}"; shift 2 ;;
    --typescript) TS_DIALECT="${2:?--typescript wants a dialect (postgres, mysql or mssql)}"; shift 2 ;;
    --self-test) SELF_TEST=1; shift ;;
    *) echo "tier-gate: unknown argument: $1" >&2; exit 2 ;;
  esac
done

fail() { echo "tier-gate: FAIL: $*" >&2; FAILED=1; }
note() { echo "tier-gate: $*"; }
FAILED=0

# compute_ebuckets N: how many of the N total shards are ./engine/... buckets.
# ENGINE_BUCKETS_OVERRIDE unset -> N-1 (today's shape: a single, unsharded rest
# shard). Set -> exactly that many, leaving N-E rest buckets (cleat#3301).
compute_ebuckets() {
  if [ -n "$ENGINE_BUCKETS_OVERRIDE" ]; then
    echo "$ENGINE_BUCKETS_OVERRIDE"
  else
    echo "$(($1 - 1))"
  fi
}

if [ -n "$ENGINE_BUCKETS_OVERRIDE" ]; then
  case "$ENGINE_BUCKETS_OVERRIDE" in
    ''|*[!0-9]*) echo "tier-gate: --engine-buckets wants a positive integer, got '$ENGINE_BUCKETS_OVERRIDE'" >&2; exit 2 ;;
  esac
  [ "$ENGINE_BUCKETS_OVERRIDE" -ge 1 ] || { echo "tier-gate: --engine-buckets must be >= 1, got $ENGINE_BUCKETS_OVERRIDE" >&2; exit 2; }
fi

# --- sharding helpers ----------------------------------------------------------
# Top-level Test funcs only. -list does not expand subtests (a dialect subtest
# like TestPluginMigrations_AllDialects/postgres never appears here), so this
# partitions exactly the names go test -run can select at this granularity.
#
# sort -u, not sort: TestDialectConstants is a top-level Test func in two
# DIFFERENT packages under ./engine/... (confirmed live,
# `go test ./engine/... -list '.*' | grep -E '^Test' | sort | uniq -d`), so the
# raw list carries the same name twice. A shared name always hashes to the same
# bucket regardless, so this cannot split it across shards either way -- but an
# undeduplicated count double-counts it, which is what --verify-shard-coverage
# measured before this line read plain `sort`: sum-of-buckets 3486, full list
# 3486, but only 3485 DISTINCT names in the union. Both readings were of a real
# duplicate name, not a partition bug; dedupe once here rather than at every
# caller.
engine_all_tests() {
  # `^(Test|Fuzz)`, not `^Test`: FuzzCompactionEquivalence is a fuzz target that
  # runs its seed corpus as an ordinary test and costs 0.55s, and Test MySQL was
  # the only per-PR job running it (cleat#3940 review). With that job sharded the
  # listing has to carry it here too, or the engine shards would be the place it
  # disappears to.
  (cd "$REPO_ROOT" && go test ./engine/... -list '.*' 2>/dev/null) | grep -E '^(Test|Fuzz)' | LC_ALL=C sort -u
}

# REST_PACKAGES (cleat#3301): tiers.yaml's tier1.packages minus ./engine/... and minus
# ./tests/typescript/... (cleat#4185: that package runs in its own per-dialect jobs, see
# TS_DIALECTS), today.
# A LITERAL list, not read from tiers.yaml here, for the same reason engine_all_tests
# hardcodes ./engine/... rather than reading it: --self-test and --verify-shard-coverage
# both run in the tier1-coverage job, which has "No DB, no Python, no wasm-tools" by
# design (see the header), and the real tiers.yaml parse a few hundred lines down needs
# PyYAML. The REAL run path (--shard I/N, which does have Python) does not use this list
# -- it derives ACTIVE_PKGS from tiers.yaml's own parse, as it always has -- and asserts
# there, every real run, that this literal agrees with that parse exactly (search for
# "REST_PACKAGES disagrees"). A literal that drifts fails loud on the very next real run,
# not silently on the next person who trusts --verify-shard-coverage's green.
REST_PACKAGES=(
  ./wasm/...
  ./wasmrw/...
  ./plugin/...
  ./auth/...
  ./internal/...
  ./cmd/...
  ./pluginapi/...
  ./monitoring/...
  ./tests/integrity/...
  ./tests/upgrade/...
  ./tests/crash/...
)

# TS_DIALECTS (cleat#4185): the dialects the TypeScript package runs on, one Tier 1 Gate job
# each (`--typescript <dialect>`). A LITERAL for the reason REST_PACKAGES is one: --self-test
# runs in tier1-coverage, which has no PyYAML. Every real TypeScript run asserts it equals
# tiers.yaml's tier1.dialects ("TS_DIALECTS disagrees"), and --self-test (a) asserts that
# tier1-gate.yml runs exactly these.
TS_DIALECTS=(postgres mysql mssql)
TS_PATTERN='./tests/typescript/...'

# rest_active_pkgs: the packages a REST shard runs, from the tier-1 package list on stdin:
# everything but ./engine/... (the engine shards) and ./tests/typescript/... (the
# --typescript jobs). One function, so --self-test calls the code the real run calls.
rest_active_pkgs() {
  grep -Fxv -e './engine/...' -e "$TS_PATTERN"
}

# rest_active_pkgs_keep_engine: the unsharded run's package list, which is the tier-1 list
# minus only the TypeScript package (the engine is part of the run there).
rest_active_pkgs_keep_engine() {
  grep -Fxv -e "$TS_PATTERN"
}

# crash_db_required MODE: does a run in MODE execute ./tests/crash/..., and so need
# CLEAT_CRASH_DB? It used to be "anything but an engine shard", which a new mode that runs
# neither would have inherited without anyone deciding it.
crash_db_required() {
  case "$1" in
    rest-shard|full) return 0 ;;
    *) return 1 ;;
  esac
}

# ts_flag_check DIALECT SHARD LIST_SHARD VERIFY_N ENGINE_BUCKETS SELF_TEST: --typescript is exclusive
# with every flag that selects another shape of run, and takes only a dialect TS_DIALECTS names.
# Arguments, not the globals the argument loop set, so --self-test can drive it without a
# subshell that assigns them. Exit status 2 is "usage", as everywhere in this script.
ts_flag_check() {
  local dialect="$1" shard="$2" list="$3" verify="$4" buckets="$5" selftest="$6"
  [ -n "$dialect" ] || return 0
  local flag
  for flag in "--shard:$shard" "--list-shard:$list" "--verify-shard-coverage:$verify" "--engine-buckets:$buckets"; do
    if [ -n "${flag#*:}" ]; then
      echo "tier-gate: --typescript cannot be combined with ${flag%%:*}: --typescript runs one dialect of the TypeScript package, not a shard" >&2
      return 2
    fi
  done
  if [ "$selftest" = "1" ]; then
    echo "tier-gate: --typescript cannot be combined with --self-test" >&2
    return 2
  fi
  case " ${TS_DIALECTS[*]} " in
    *" $dialect "*) return 0 ;;
  esac
  echo "tier-gate: --typescript wants one of: ${TS_DIALECTS[*]}; got '$dialect'" >&2
  return 2
}
ts_flag_check "$TS_DIALECT" "$SHARD_SPEC" "$LIST_SHARD_SPEC" "$VERIFY_N" "$ENGINE_BUCKETS_OVERRIDE" "$SELF_TEST" || exit 2

# rest_all_tests: the same top-level-Test-funcs-only, deduped-by-name list
# engine_all_tests returns, over the union of REST_PACKAGES instead of
# ./engine/... (cleat#3301). One `go test -list` invocation across all of them,
# not one per package: a name shared between two of these packages hashes to the
# same bucket regardless (same reasoning as engine_all_tests' own sort -u).
rest_all_tests() {
  (cd "$REPO_ROOT" && go test "${REST_PACKAGES[@]}" -list '.*' 2>/dev/null) | grep -E '^Test' | LC_ALL=C sort -u
}

# --- rest shard pins (cleat#3940, cleat#4850) ----------------------------------
#
# The rest pool is uniform by NAME under `sha1(test name) % N` and not uniform in
# TIME, so a run's slowest rest shard is set by where the heavy few tests happen to
# hash. cleat#3940 measured that at two rest buckets (develop 3466755e's own
# tier-gate-log-rest-{3,4}: 1674.6s against 1238.8s) and pinned the heavy head by
# name, which gave 1469.7s / 1443.7s. The pins applied only at two buckets, so when
# the gate went to four (cleat#4833) they did nothing, and the pool fell back to
# `sha1 % 4` without a word: run 48082087269 summed 848.3 / 1110.5 / 1297.0 / 946.3s
# of passing-test time over rest shards 5..8, and shard 7 ran 35.6 min against 24-28
# for its siblings (cleat#4850). The lists below are derived for four buckets, and
# rest_shard_names and rest_pin_count_check refuse any other count above one rather
# than hash again.
#
# A FULL static list -- the technique #3934 used for tests/crash -- does not scale
# here: a table listing every top-level test would fail Tier 1 on any PR that adds a
# test until it was regenerated. So only the heavy head is pinned, and the tail is
# hashed. Re-derive (this is a recipe to run, not a description of the numbers):
#
#   1. Download a completed rest run's logs and sum PASS seconds per top-level test:
#        gh run download <run> -R cleat-team/cleat -p 'tier-gate-log-rest-*' -D <dir>
#        '^--- PASS: (Test\w+) \(([0-9.]+)s\)'   summed per name over every rest log
#      (top level only: a subtest name carries a "/"). Average several runs if you can.
#   2. The pool is exactly what rest_all_tests lists. Keep only logged names in it.
#      HEAVY is every name whose summed seconds are >= 0.5.
#   3. Seed each of the N buckets with the load of the hashed tail: every pool name that
#      is not heavy adds its seconds to sha1(name) % N, which is where it will land.
#   4. Assign HEAVY, heaviest first (ties by name), each to the currently lightest bucket
#      (ties: lowest index). Write the N sorted lists as REST_PIN_0..REST_PIN_<N-1> below,
#      add one `for` per list to REST_PIN_ARGS, and set REST_PIN_BUCKETS=N.
#   5. Run `scripts/tier-gate.sh --self-test` and `--verify-shard-coverage <total> --engine-buckets <E>`
#      with total-E = N.
#
# Derived 2026-12-08 from run 48082087269 alone (one run; no newer run had all four rest
# shards to average with): pool 3577 top-level tests, 367 of them heavy, so 367 are pinned.
# That predicts about 1048 seconds in each bucket against 848-1297 before. That is a
# prediction from one run, not a measurement: it assumes a test costs the same whichever
# shard runs it, and under `-p 1` the first test in a package can carry one-time warm-up,
# which moving tests between shards moves too.
#
# Every pinned name must exist in rest_all_tests; rest_pins_present checks that
# on every real run and in --verify-shard-coverage, so a renamed or deleted test
# fails loudly instead of silently unbalancing the split.
#
# The rest bucket count the lists below were derived for. With more than one rest
# bucket, rest_shard_names and rest_pin_count_check refuse any other count
# (cleat#4850): a partition balanced for 4 is not one for 2, 3 or 5, and hashing
# instead -- what this did until cleat#4850 -- left the 4-bucket split unpinned for
# a whole fan-out without a word. One rest bucket uses no pins at all.
REST_PIN_BUCKETS=4
REST_PIN_0=(
  TestABootedWorkerSweepsAnAbandonedLogin
  TestAChangeFeedWaitAnswersWhenARunStarts
  TestACompactedRunFinishesWithTheRightResultOnARealWorker
  TestADropWaitsForAResumeAndForASecondDropOnPostgres
  TestAFencedExecutionMakesNoFurtherCallsAndASecondWorkerFinishesTheWorkflow
  TestAHeldRunPublishesTheQueryStateItSetBeforeItsWait
  TestAKilledCSharpComponentRunsItsDefersThroughTheWorker
  TestAKilledPythonComponentRunsItsDefersThroughTheWorker
  TestAPlainTextUpdateResultFailsTheUpdateOnEveryDialect
  TestAPromiseStillPendingAtTheBoundIsAnswered200Pending
  TestAPythonBuildAndThePythonSDKStampTheSameArtifacts
  TestAReaderThatAlreadySawEverythingWaitsForTheNextAnswer
  TestARelativeOutputDirectoryIsNotMisplaced
  TestARequiredHostCallIsReadFromAnImportedPackage
  TestARotatingClaimServesEveryTenantOnSQLServer
  TestAShardedWorkerReportsNothingWhenEveryShardsFeedIsOff
  TestASingleFailedHeartbeatRetryCanOutlastTheOldReclaimInvariantButNotTheNewOne
  TestATenantIsDroppedOnSQLServer
  TestATenantsBeatDoesNotQueueBehindTheExecutionPoolUnderRLS
  TestATenantsDeferPhaseDeadlineIsSweptByAnotherTenantsWorkerUnderRLS
  TestAnSDKFunctionUsedAsAValueIsRefusedAndNotMiswired
  TestBuildAutoThreadedPackage
  TestBuildEntryPointSchemasZeroParamEntryPointStillGetsAKey
  TestBuildIgnoresAnAbsentEntryPointsManifest
  TestBuildOutputsBasic
  TestBuildRefusesAnEntryPointsManifestMismatch
  TestBuildRefusesTheOldMapShapedManifest
  TestBuildStillAcceptsTheDocumentedOrder
  TestCleatLockKeepsAHandAddedEntryThroughTheBinary
  TestComputeBasicCorrectlyTagsPureFunctions
  TestComputeBasicIdentifiesDurableClosure
  TestComputeBasicIdentifiesDurableLeaves
  TestComputeErrorsCorrectlyTagsPure
  TestComputeErrorsDetectsClosure
  TestDeployAndRunDocumentedPositionalsAreTheKindTheSubcommandExpects
  TestEveryDocumentedCleatInvocationClearsFlagParsing
  TestEverySDKFunctionThatReachesAHostCallHasAFixture
  TestExecuteWorkflowInstallsTheFetcherOnlyWhenTheFlagIsSet
  TestFrozenBuildRefusesAChildItCannotPin
  TestGenerateDevMain_WithConcurrencyKey
  TestGenerateGo_Empty
  TestGenerateGo_InputTypedOutputRaw
  TestGenerateGo_WithTypes
  TestGenerateHostAdapterBasic
  TestGraphString
  TestHandlerCallerARealWorkerRecordsTheCallerAndJoinsTheAuditRow
  TestHasHostCallsParamEntryPoint
  TestHostAdapterReportsCallErrorCodeNotErrCode
  TestIdempotencyKeyReplayEndToEnd_ResolvesACrashedCall
  TestInitBasicRefusesANameThatIsNoModulePath
  TestJavaBuildRefusesNondeterminism
  TestMethodWithHostCallsFieldStillBuilds
  TestMigrateOnlyMigratesEveryShard
  TestNoEmbeddedFileIsHiddenFromGit
  TestPayloadEncryptionKeyRotationWiresIntoARealWorker
  TestPayloadEncryptionWiringKnownPositive
  TestPointerParamIsOptionalStringParamIsRequired
  TestREADMEQuickStartReachesADoneWorkflow
  TestREADMEsTryItSnippetCompletes
  TestReaperRecoveryGateHoldsAcrossTheParameterSpace
  TestReplayHashConsistency
  TestResolveImportPath
  TestRunBuild_GoTarget
  TestRunBuild_WithOutputDir
  TestRunDag_EmptyArgs
  TestRunInit_NoArgs
  TestSIGTERM_a_LetsAnInFlightRunFinishInsideTheGrace
  TestSIGTERM_d_AFinalizeInFlightWhenTheGraceEndsIsReleasedNotFailed
  TestSIGTERM_h_AGenuineFailureDuringTheDrainIsStillRecorded
  TestSIGTERM_m_ADeferPhaseCutOffByShutdownIsReleasedNotTerminatedWithoutItsCleanup
  TestShutdownDuringABackoffNeverReachesAGuestThatCompensates
  TestStartPluginWorkflow_MSSQLScopesTheWriteUnderTheDestinationTenantsSessionContext
  TestTenantIsolationOverHTTP_MySQL
  TestTheAppLoginCannotWriteDeploymentSecrets
  TestTheBuiltCleatctlPublishesWithOnlyThePublisherRole
  TestTheDocumentListsAGoAndAPythonFixtureWorkflow
  TestTheIdleBackoffCountsPassesInTheLoop
  TestThePprofAndInternalHoldsListenersLogTheAddressTheyBound
  TestTheShippedAppRoleScriptsProvisionAWorkingLogin
  TestTransformAutothreadAllFilesContainHostCalls
  TestUninstallDownChainIsClassifiedOnEveryDialect
  TestVerifyThreadingDoesNotReportBadWorkflowAsError
  TestVerifyThreadingDoesNotReportPureFunctions
  TestVetAndBuildAgreeOnAnAutoThreadedPackage
  TestVetGo_E001_Goroutine
  TestVetGo_E003_TimeNow
  TestVetGo_E005_NetHttp
  TestVetGo_E013_SyncMutex
  TestWaitForDB_RetriesOnError
  TestWorkerRefusesToBootWithAMisconfiguredIdempotencyKeyOp
)
REST_PIN_1=(
  TestABootedWorkerMintsAnOAuthAPIKeyOnARealLogin
  TestABootedWorkerSuspendsAnExpiredTrial
  TestACSharpGuestIsHeldByTheWorkerThroughASleepAndFinishesInPlace
  TestACancelPollAfterAResumeReplaysOnARealWorker
  TestAChangeFeedSwitchedOnInAShardsDatabaseIsReportedByName
  TestAChangeFeedWaitDoesNotSkipAChangeHeldBackByAnOpenTransaction
  TestAChangeFeedWaitIsNotWokenByAnotherTenantsChange
  TestAChangeFeedWaitTakesNoPromiseOrStateVersionSlot
  TestAConstNamedChildIsPinnedAndAComputedOneIsReported
  TestADBBuildKeepsAHandAddedLockEntry
  TestAModernMCPClientListsCallsAndCancelsARealWorkflow
  TestAReaperTickThatReclaimsNothingWakesNoLoop
  TestAResolvedUpdatePromiseMeansItsStateIsStoredOnARealWorker
  TestASQLServerStoreSeesOnlyItsOwnTenantsVersions
  TestAScopedOperatorKeyReachesOnlyTheRoutesItsScopeNames
  TestAShardedWorkerReportsAShardItCannotReadAndChecksTheRest
  TestASlowHostCallIsNotChargedToTheInstanceFence
  TestATenantsBeatDoesNotQueueBehindTheExecutionPoolUnderRLSOnSQLServer
  TestATenantsRunOutlivesItsHeartbeatsUnderRLS
  TestATenantsRunOutlivesItsHeartbeatsUnderRLSOnSQLServer
  TestATerminatedWorkflowsDeferSegmentDoesNotContinueAsNew
  TestAWorkerBootsAndServesAsTheAppLoginOnEveryDialect
  TestAWorkerOnAConnectionThatBypassesRLSRefusesToServeMoreThanOneTenant
  TestAWorkerThatCannotDecryptAReplayReleasesTheRun
  TestAWorkerWithNoWasmtimeRefusesBeforeAnyDatabaseWork
  TestAnSDKFunctionsHostCallsAreWiredIntoTheWorkflowThatCallsIt
  TestAnalyze_InvalidPackageNoEntryPoints
  TestAnotherTenantsMemorySamplesAreTrimmedUnderRLS
  TestAnotherTenantsOldVersionsAreCollectedUnderRLSOnSQLServer
  TestBuildRefusesACleatYAMLThatFailsToParseAsYAMLAtAll
  TestComputeBasicTagsAreConsistentWithFuncDecl
  TestComputeErrorsDetectsDurableLeaves
  TestComputeErrorsNamesTheCallForErrError
  TestContainsNodeHandlesNilTarget
  TestCrashWithWriteAheadIntentDoesNotRepeatTheCall
  TestDebugWatchOfARunOfAnotherTenantCountsThatTenantsEvents
  TestDebugWatch_LoadPaginatedError
  TestDebugWatch_PollNewEvents
  TestDeterminismChecksReachAHelperOutsideTheDurableClosure
  TestDiagnosticsWithinOneFunctionAreOrderedByLine
  TestDispatchLoop_ProgressiveBackoff
  TestDispatchLoop_StickyErrorContinuesLoop
  TestEachRewiredMethodWiresItsImport
  TestEncryptionKeyFilePreviousWithoutCurrentIsRefusedByARealWorker
  TestEventsArePersistedDuringExecution
  TestEveryAdapterDefCompiles
  TestEveryTenantScopedStatementNamesItsContext
  TestFindGlobalHBasicNil
  TestFullstackTemplateRunStartsAWorkflow
  TestGenerateGo_InputRawOutputTyped
  TestGenerateGo_Simple
  TestGenerateGo_StreamingUntyped
  TestGenerateImportsSyntaxValid
  TestHasHostCallsCallOnLeaf
  TestHeartbeatBatchFencedIsolatedFromASaturatedExecutionPool
  TestMainRefusesToStartWithoutAKeyOnceEncryptionHasEverBeenEnabled
  TestMigrationIsADeployStepOnEveryDialect
  TestMultiParamEntryPointRequiresEveryNonPointerField
  TestPendingIntentDetection
  TestRequireHostMatchBootsAsTheAppRoleAndServesOnEveryDialect
  TestResealPayloadsReachesTheChangeFeedCopy
  TestRollingWorkerRestart
  TestRunBuild_GoTargetBuildDir
  TestRunBuild_PythonTarget_NoPyFile
  TestRunBuild_RustTarget_NoCargoToml
  TestRunDag_UnknownSubcommand
  TestRunDownMigrationsReversesNewestFirst
  TestRustBuildRefusesNondeterminism
  TestSIGTERM_e_AContinueAsNewInFlightWhenTheGraceEndsMakesExactlyOneNewRun
  TestSIGTERM_g_ARunWithADeferDoesNotRunItsCleanupOnTheWorkerThatIsLeaving
  TestSIGTERM_j_ADrainThenSIGTERMStillLetsTheRunFinish
  TestScaffoldAgent
  TestSignalsTutorialExpenseIsApprovedAndRejected
  TestTenantPolicyRouteOnEveryDialect
  TestTheBuiltCleatctlPublishesToEveryShardAndAReRunCompletesOne
  TestTheDetectionFollowsAHelper
  TestTheGeneratedFileDefinesWhatItCalls
  TestTheHTTPAPILogsThePortItActuallyBound
  TestTheSidecarCleatBuildWritesIsTheOneDeployReads
  TestTheTransitionsAreLoggedOnceEachWithTheOutageLength
  TestTheWorkerRunsADeferPhaseRatherThanReschedulingIt
  TestTheWorkersGapIsNeverShorterThanTheWritersGap
  TestTransformAutothreadEntryPointsNotModified
  TestTransformGenericsNoUnnecessaryModifications
  TestTransformGenericsPreservesTypeParams
  TestTutorialGoSnippetsCompile
  TestTwoDependenciesDeclaringTheSameMethodAreNotConflated
  TestUpdateCallSitesSkipsWhenHAlreadyFirstArg
  TestVetAndBuildGiveOneAnswerOnTheRefusalsOnlyBuildUsedToTake
  TestVetChecksForbiddenNetHTTP
  TestVetChecksInitFunction
  TestVetStillRejectsAGenuineThreadingError
  TestWorkerMigratesTheDatabaseItServes
)
REST_PIN_2=(
  TestABootedWorkerBindsLoginToTheHost
  TestABootedWorkerDisablesAnExpiredOAuthMintedKey
  TestABuildInsideAGitCheckoutDoesNotEmbedTheCommit
  TestACrashedTenantsRunIsReclaimedUnderRLS
  TestADagRunReportsEveryTaskOnARealWorker
  TestAGlobalFlagBeforeASubcommandIsNotItsPackage
  TestAHeldExecutionThatThisWorkerReplacedWhileItWasHeldIsSentBackAtItsWake
  TestAHeldRunWhoseClaimCannotBeCheckedAtItsWakeIsSuspendedNotResumed
  TestAListenerWhoseConnectionIsKilledStillForwardsTheNextNotify
  TestAPythonSignalReachesTheGuestThroughTheWorker
  TestARealGoFixtureWorkflowValidatesStartInput
  TestAReconnectBeforeTheRetryBreaksTheZeroSlackInvariantButNotWithReclaimSlack
  TestARecordedContinueAsNewInADeferSegmentDoesNotStartARun
  TestAShardedDeployChecksTheFirstShardsRegistryAndWritesEveryShardOrNone
  TestASlowHeartbeatCycleDoesNotOpenAGapWiderThanReclaimAfterAllows
  TestAStaleConcurrencyKeyOfAnotherTenantIsReapedUnderRLS
  TestAStaleConcurrencyKeyOfAnotherTenantIsReapedUnderRLSOnSQLServer
  TestATenantsRunExecutesItsOwnDefinitionEvenThroughARoleThatBypassesRLS
  TestATerminatedOrCancelledRunDoesNotActAfterItsSleepWhetherOrNotItIsHeld
  TestAWaitAnswersWhenThePromiseSettlesNotAtTheBound
  TestAWaitPastTheMySQLTimestampRangeParksOnEveryDialect
  TestAmbiguityDetectionOnTruncatedHistory
  TestAmbiguityLookupEndToEnd_ResolvesACrashedCall
  TestAnAgentPythonRequirementsTxtResolves
  TestAnIdleWorkerDoesNotReclaimABusyWorkersLiveRunAcrossAStall
  TestAnUndeclaredExposureIsEmptyNotAuth
  TestAnalyzeUsageWithEmptyClosure
  TestAnalyze_InvalidPackagePath
  TestAnonymousOAuthLoginIsNotAborted401UnderRequireAuth
  TestAnotherTenantsHistoryIsSweptUnderRLSOnSQLServer
  TestAnotherTenantsMemorySamplesAreTrimmedUnderRLSOnSQLServer
  TestAuditVerifyExitStatusesAreDistinct
  TestBuildCalledByConsistency
  TestBuildGenericsCalledByConsistency
  TestBuildGenericsHasEdges
  TestBuildParams_CancelOrder
  TestBuildReportsFailuresOnStderrNotStdout
  TestChecksumChainSurvivesAwaitChild
  TestCleanRunCallsEachOperationOnce
  TestComputeGenericsClosure
  TestComputeGenericsDurableLeaves
  TestDurableFetchReturnsTheStatusTheWorkerSends
  TestDurableReachableIsStrictlyLargerThanTheDurableClosure
  TestEmittedHelperMatchesReference
  TestErrorOnlyEntryPointResultSchemaIsUnconstrained
  TestEveryGoTemplateScaffoldsIntoAProjectThatBuilds
  TestEveryTemplateDocumentedCommandActuallyRuns
  TestGenerateExportsBasic
  TestGenerateGo_Streaming
  TestGenerateGo_UnreferencedType
  TestGenerateHostAdapterNoUnusedFields
  TestGeneratePluginClientCodeCompiles
  TestGeneratedAdapterCompilesForEveryHostCall
  TestHasHostCallsCallOnNonLeaf
  TestInvalidTargetError
  TestLoadPluginClientSpecRefusesNonLiteralOptsName
  TestNoPluginScansIntoUUIDDirectly
  TestNoSDKFunctionHandsTheRuntimeToCodeTheBuildCannotRead
  TestPayloadEncryptionShardedWorkerDoesNotWritePlaintext
  TestPythonBuildRefusesNondeterminism
  TestReplayDivergenceDetection
  TestReplayStressRandomCrashPoints
  TestReplayWithInjectedCrashPoints
  TestRollingRestartNoDuplicateExecution
  TestRunBuild_AllScalarParamsCompile
  TestRunBuild_JavaTarget_RelativePathWithGradlew
  TestRunEmbedded_NoArgs
  TestSIGHUPReloadsWithNoKeysConfiguredAndKeepsServing
  TestSIGTERMKeepsHeartbeatingSoTheRunIsNotReclaimedWhileItDrains
  TestScaffoldedGoFilesHaveNoBuildConstraint
  TestShutdownScenariosOnMySQLAndMSSQL
  TestSortedDiagnosticsUseTheDocumentedKey
  TestSortedErrorsAreStableAcrossFunctions
  TestTenRunsTheWorkerCannotOpenDoNotStarveAFreshRun
  TestTenantIsolationOverHTTP_MSSQL
  TestTheDropPlanSeesUnsettledRunsOnPostgres
  TestTheDropPlanSeesUnsettledRunsOnSQLServer
  TestTheHelperEscapeFixtureStillHasViolations
  TestTheLoaderRetainsImportedPackages
  TestTheRefusalIsReachedFromMain
  TestTheRunnableCountIsAskedOnlyAtFullBackoff
  TestTheShippedAppRoleScriptsRefuseToReportSuccessWhenTheyFailed
  TestTutorialQuickStartReachesADoneWorkflow
  TestTwoShardsWithTheFeedOnAreReportedInOneErrorWithAStatementEach
  TestUninstallPluginRefusesAnUnprovenPluginOnEveryDialect
  TestVerifyThreadingAutothreadReportsPassThroughErrors
  TestVetExitCode
  TestVetGo_E015_FmtPrintln
  TestWasmOutputName_IsDeterministic
  TestWorkerRefusesToBootWithAnUndeclaredAmbiguityLookupOp
  TestZeroParameterEntryPointParamSchemaIsUnconstrained
)
REST_PIN_3=(
  TestABuildDoesNotEmbedTheOutputPath
  TestACompiledModuleImportsTheHostCallsOfTheSDKFunctionsItCalls
  TestACrashedTenantsRunIsReclaimedUnderRLSOnSQLServer
  TestACreateCannotReuseAnIdThatWasDroppedAfterItsFirstCheckOnSQLServer
  TestADropWaitsForAResumeAndForASecondDropOnSQLServer
  TestAForceReplacedDefinitionIsWhatAWarmWorkerRuns
  TestAForeignMigrationChainIsRefusedBeforeAnyChange
  TestAHeldRunFreesItsSlotAgainstARealStore
  TestAHeldRunWhoseClaimIsStillGoodFinishesInPlaceAndIsNotSuspended
  TestAPendingPromiseOnASettledRunIsAnsweredAfterTheGrace
  TestAPluginStartIsRefusedForASuspendedTenantOnSQLServer
  TestAPythonClientWorksAgainstARealWorker
  TestAPythonFixtureWorkflowDeploysWithASchema
  TestARealPythonFixtureWorkflowValidatesStartInput
  TestAReclaimWakesTheIdleDispatchLoopOfTheWorkerThatReclaimed
  TestAReclaimedRunIsNotClobberedByItsStaleHolderUnderRLS
  TestARelativePythonEntryResolvesWhereTheUserStands
  TestARetryPolicySurvivesAResumeOnARealWorker
  TestARotatingClaimServesEveryTenantOnPostgres
  TestASQLServerStoreReadsOnlyItsOwnTenantsDefinition
  TestASessionShapedBearerOnAnExemptRouteIsNotRefusedByTheOAuthPlugin
  TestASettledPromiseWhoseWakeFailedIsNotAnsweredAsResolvedOnMySQL
  TestAShardedWorkerBootsWithAPerShardHeartbeatPool
  TestATenantsDeferPhaseDeadlineIsSweptByAnotherTenantsWorkerUnderRLSOnSQLServer
  TestATerminatedWorkflowsDeferSegmentDoesNotMakeItsNextCall
  TestATypedPromiseIsCreatedAndAwaitedOnARealWorker
  TestAWorkflowAgentWiresItsImportsFromAnImportedPackage
  TestAnalyzeUsageBasicDetectsDurableCall
  TestAnotherTenantsLongHistoryIsCompactedUnderRLS
  TestAnotherTenantsLongHistoryIsCompactedUnderRLSOnSQLServer
  TestBuildAllFunctionsInitialized
  TestBuildEntryPointSchemasKeysByWASMExportName
  TestBuildGenericsDurableLeaves
  TestBuildParams
  TestBuildWritesNothingToStdoutOnSuccess
  TestComputeGenericsPartitionComplete
  TestConcurrentMintsCannotPassTheLiveKeyCap
  TestCrashMidAgentLoopResumesWithoutReaskingTheModel
  TestCrashMidDurableCallReplaysOnlyTheUnrecordedStep
  TestCrashWithIdempotencyKeysDoesNotDuplicate
  TestDispatchLoop_StoreError
  TestEnablingEncryptionMidRunDoesNotStrandTheRun
  TestEveryDocumentedDiagnosticCodeIsEmitted
  TestEveryGoFixtureMatchesItsExpectedVerification
  TestEveryMultiBackendTestIsSelectedByTheMultiDialectJob
  TestFullstackTemplateProxyPassesItsOwnVetAndTests
  TestGenerateExportsEmptyEntryPoints
  TestGenerateExportsSyntaxValid
  TestInitBasicNamesTheModuleForTheDirectory
  TestLoadPluginClientSpec
  TestLoadPluginClientSpecRefusesNoCallSites
  TestLoadPluginClientSpecRefusesUnexportedType
  TestLoneStringParamSchemaIsUnconstrainedNotTypeString
  TestMainRefusesToStartOnAStaleRouteSignature
  TestMigrateOnlySucceedsWithADatabaseScopedLoginOnMySQLAndMSSQL
  TestNumEdges
  TestPurgedAwaiterUnregistersAcrossDialects
  TestReaperRecoveryGateHoldsAcrossTheParameterSpaceMultiAttempt
  TestReplayReadsWhatTheGuestWasGiven
  TestReplayStressBasic
  TestResultSchemaIsAlwaysStringForAValueReturningEntryPoint
  TestRetentionPolicyPostgresZeroFlagsRows
  TestRetentionPolicySweepOnEveryDialect
  TestRevokingTheLastTwoKeysConcurrentlyLeavesOne
  TestRunBuild_EntryPointWithNoArguments
  TestRunBuild_JavaTarget_NoBuildFile
  TestRunBuild_PythonTarget_WasmRoundtrip
  TestRunDag_ValidateBadFile
  TestRunDownMigrationsRefusesWhenAnAppliedVersionHasNoDown
  TestRunEmbedded_NoWasmFlag
  TestRunInit_InvalidTemplate
  TestRunPlugin_NoArgs
  TestRunPlugin_UnknownSubcommand
  TestSIGTERM_b2_ACatchingGuestIsReleasedNotCompleted
  TestSIGTERM_b_ReleasesARunThatOutlastsTheGraceInsteadOfFailingIt
  TestSIGTERM_c_ACompensatingRunIsNotToldItsCallFailed
  TestSignalPluginWorkflow_MSSQLScopesToTheTargetsTenant
  TestStartPluginWorkflow_MySQLIsSingleTenantOnly
  TestTemplateSourceCompilesAgainstTheTree
  TestTheClaimCheckAnswersHeldLostAndUnknownAsThreeDifferentThings
  TestTransformAutothreadAddsH
  TestTransformGenericsASTPreservesGenericCallSyntax
  TestVerifyThreadingDetectsUnthreadedHelper
  TestVetChecksForbiddenMathRand
  TestVetChecksForbiddenSyncMutex
  TestVetChecksGoroutine
  TestVetChecksNoErrors
  TestVetGo_HostCallsInAParameterStruct
  TestVetJSONOutputSchema
  TestWASMVersionUpgrade
  TestWorkerMigratesFromOutsideTheRepo
  TestWorkerShutdownAbortsADurableCallsHostBackoffWait
  TestWorkerShutdownAbortsAFireAndForgetSchedule
)

# REST_PIN_ARGS is every list above flattened to "BUCKET:NAME", which is what the
# python below wants. Built once rather than per call. No associative arrays and no
# `local -n`, so this stays bash-3.2-safe.
REST_PIN_ARGS=()
for _t in "${REST_PIN_0[@]}"; do REST_PIN_ARGS+=("0:$_t"); done
for _t in "${REST_PIN_1[@]}"; do REST_PIN_ARGS+=("1:$_t"); done
for _t in "${REST_PIN_2[@]}"; do REST_PIN_ARGS+=("2:$_t"); done
for _t in "${REST_PIN_3[@]}"; do REST_PIN_ARGS+=("3:$_t"); done
unset _t

# The one wording both the shell check and the python refuse with. Two literals in two
# languages, so --self-test asserts on the text of both rather than trusting they agree.
# rest_pin_count_mismatch_message NBUCKETS
rest_pin_count_mismatch_message() {
  echo "tier-gate: the rest pins (REST_PIN_*) were derived for $REST_PIN_BUCKETS rest buckets and this run has $1. Re-derive REST_PIN_0..$(($1 - 1)) and set REST_PIN_BUCKETS=$1 by the recipe above REST_PIN_BUCKETS in scripts/tier-gate.sh; refusing to fall back to the unpinned sha1 split (cleat#4850)."
}

# rest_pin_count_check NBUCKETS: 0 when the pins apply or there is nothing to apply
# (one rest bucket, or no pins); 2, with the message, for any other count. Called
# before the rest pool is listed, so a mismatch fails in seconds, not after a compile.
rest_pin_count_check() {
  if [ "$1" -le 1 ] || [ "${#REST_PIN_ARGS[@]}" -eq 0 ] || [ "$1" = "$REST_PIN_BUCKETS" ]; then
    return 0
  fi
  rest_pin_count_mismatch_message "$1" >&2
  return 2
}

# rest_shard_names BUCKET NBUCKETS: reads test names on stdin and prints this
# bucket's. At REST_PIN_BUCKETS a pinned name goes to its pinned bucket and every
# other name keeps the sha1 split. One bucket takes everything. Any other count
# exits 2 and prints nothing: the lists are balanced as a set of REST_PIN_BUCKETS,
# and hashing instead is what voided them unnoticed (cleat#4850).
rest_shard_names() {
  python3 -c '
import sys, hashlib
bucket, n, derived = int(sys.argv[1]), int(sys.argv[2]), int(sys.argv[3])
pins = {}
for a in sys.argv[4:]:
    b, name = a.split(":", 1)
    pins[name] = int(b)
if pins and n > 1 and n != derived:
    sys.stderr.write("tier-gate: the rest pins (REST_PIN_*) were derived for %d rest buckets and this run has %d. "
                     "Re-derive REST_PIN_0..%d and set REST_PIN_BUCKETS=%d by the recipe above REST_PIN_BUCKETS in "
                     "scripts/tier-gate.sh; refusing to fall back to the unpinned sha1 split (cleat#4850).\n"
                     % (derived, n, n - 1, n))
    sys.exit(2)
use_pins = n == derived
for name in sorted(l.strip() for l in sys.stdin if l.strip()):
    if use_pins and name in pins:
        if pins[name] == bucket:
            print(name)
        continue
    if int(hashlib.sha1(name.encode()).hexdigest(), 16) % n == bucket:
        print(name)
' "$1" "$2" "$REST_PIN_BUCKETS" "${REST_PIN_ARGS[@]}"
}

# rest_pins_present: reads the full rest name list on stdin and fails, naming
# each, if any pinned name is missing from it. A pinned test that was renamed or
# deleted otherwise just stops being pinned -- the split silently reverts toward
# the imbalance the pins exist to remove, and nothing says so.
# It reads REST_PIN_ARGS ("BUCKET:NAME") and nothing else, so it covers any number
# of lists.
rest_pins_present() {
  local all missing=() t dups
  all=$(cat)
  # (cleat#3940 review) A name in two lists is last-wins in the python dict: it
  # silently lands in one bucket only and is absent from the other. The split is
  # still a partition, so every other check passes; it is simply not the balanced
  # one any more. TWO duplicate shapes, and they are not the same finding. A name
  # twice in ONE list is harmless to the split (same bucket) but means the lists
  # were edited by hand; a name in two DIFFERENT lists is the dangerous one.
  dups=$(printf '%s\n' "${REST_PIN_ARGS[@]}" | LC_ALL=C sort | uniq -d)
  if [ -n "$dups" ]; then
    echo "tier-gate: a pin is listed TWICE IN THE SAME list. The split is unaffected -- both copies are the same bucket -- but the lists were edited by hand and should be re-derived:" >&2
    printf '%s\n' "$dups" | sed 's/^\([0-9]*\):/  REST_PIN_\1: /' >&2
    return 1
  fi
  dups=$(printf '%s\n' "${REST_PIN_ARGS[@]}" | cut -d: -f2- | LC_ALL=C sort | uniq -d)
  if [ -n "$dups" ]; then
    echo "tier-gate: two REST_PIN_* lists share a name. The name would silently land in one bucket only:" >&2
    printf '%s\n' "$dups" | sed 's/^/  /' >&2
    return 1
  fi
  # Pure-shell matching, NOT `printf ... | grep -qxF "$t"`. Under `pipefail`,
  # `grep -q` exits as soon as it matches, printf takes SIGPIPE, and the
  # PIPELINE is non-zero exactly when the grep SUCCEEDED -- so the check
  # reported every pin it found as missing. Measured here on 21 of 60 pins
  # before this line changed. (Same failure recorded in the memory store as
  # "grep -q on a pipe under pipefail lies in both directions".)
  for t in "${REST_PIN_ARGS[@]#*:}"; do
    case $'\n'"$all"$'\n' in
      *$'\n'"$t"$'\n'*) ;;
      *) missing+=("$t") ;;
    esac
  done
  if [ "${#missing[@]}" -gt 0 ]; then
    echo "tier-gate: REST_PIN_* name tests that are not in the rest pool (renamed or deleted?), so the rest split is no longer the balanced one it was measured to be:" >&2
    printf '  %s\n' "${missing[@]}" >&2
    echo "  Re-derive the lists from a run's tier-gate-log-rest-* artifacts; the comment above REST_PIN_BUCKETS says how." >&2
    return 1
  fi
  return 0
}

# engine_shard_names BUCKET NBUCKETS: reads test names on stdin (one per line),
# prints the ones whose sha1 falls in this bucket. sha1, not hash() -- see the
# usage comment above.
engine_shard_names() {
  python3 -c '
import sys, hashlib
bucket, n = int(sys.argv[1]), int(sys.argv[2])
for name in sorted(l.strip() for l in sys.stdin if l.strip()):
    if int(hashlib.sha1(name.encode()).hexdigest(), 16) % n == bucket:
        print(name)
' "$1" "$2"
}

# names_to_run_pattern: reads names on stdin, prints an anchored go test -run
# alternation. Empty input prints the LITERAL PATTERN '^$', which matches no
# test -- never the empty string, which go test reads as "run everything" and
# is exactly the false-green this format exists to avoid on an empty bucket.
# Test names are Go identifiers (go test ./engine/... -list '.*' | grep -vE
# '^Test[A-Za-z0-9_]*$' returns nothing but module 'ok' lines), so none can
# carry a regex metacharacter that would need escaping here.
names_to_run_pattern() {
  local names
  names=$(cat)
  if [ -z "$names" ]; then
    echo '^$'
  else
    echo "^($(printf '%s\n' "$names" | paste -sd '|' -))\$"
  fi
}

# verify_bucket_coverage LABEL NBUCKETS: reads the full, deduped test-name list
# on stdin, partitions it into NBUCKETS via engine_shard_names (the same
# function both ./engine/... and the rest packages use -- it is name-hashing,
# not package-specific), and fails -- printing exactly what's wrong -- if the
# union of the buckets is not precisely that full list. One mechanism, two
# callers (cleat#3301: engine_all_tests | ... and rest_all_tests | ...),
# because engine's own version of this logic already exists inline below the
# first time this is called and this is that logic, made reusable rather than
# duplicated a second time with its own chance to drift from the first.
# Returns 0 OK, 1 a real coverage finding, 2 could not measure (empty list).
verify_bucket_coverage() {
  local label="$1" nbuckets="$2" sharder="${3:-engine_shard_names}"
  local all nall union total b part n uniq_count missing extra
  all=$(cat)
  nall=$(printf '%s\n' "$all" | grep -c . || true)
  if [ "$nall" = "0" ]; then
    echo "tier-gate --verify-shard-coverage: $label: -list produced no top-level tests -- could not measure, not a coverage finding" >&2
    return 2
  fi
  note "  $label: full unsharded list: $nall top-level tests"

  union=""
  total=0
  b=0
  while [ "$b" -lt "$nbuckets" ]; do
    part=$(printf '%s\n' "$all" | "$sharder" "$b" "$nbuckets") || return 2
    n=$(printf '%s\n' "$part" | grep -c . || true)
    note "  $label bucket $b/$nbuckets: $n tests"
    total=$((total + n))
    union="$union
$part"
    b=$((b + 1))
  done

  uniq_count=$(printf '%s\n' "$union" | grep . | sort -u | grep -c . || true)
  missing=$(comm -23 <(printf '%s\n' "$all" | grep . | sort -u) <(printf '%s\n' "$union" | grep . | sort -u))
  extra=$(comm -13 <(printf '%s\n' "$all" | grep . | sort -u) <(printf '%s\n' "$union" | grep . | sort -u))

  if [ "$total" != "$nall" ] || [ "$uniq_count" != "$nall" ] || [ -n "$missing" ] || [ -n "$extra" ]; then
    echo "tier-gate --verify-shard-coverage: FAIL -- $label: union of $nbuckets bucket(s) does not equal the full list" >&2
    echo "  full=$nall  sum-of-buckets=$total  distinct-in-union=$uniq_count" >&2
    [ -n "$missing" ] && { echo "  MISSING from every bucket:" >&2; printf '%s\n' "$missing" | sed 's/^/    /' >&2; }
    [ -n "$extra" ] && { echo "  in a bucket but not in the full list (stale? flaky -list?):" >&2; printf '%s\n' "$extra" | sed 's/^/    /' >&2; }
    return 1
  fi

  note "  $label: OK -- $nbuckets bucket(s) partition all $nall tests exactly once"
  return 0
}

# classify_no_test_failure LOGFILE: go test exited non-zero and no test failed. Say WHY,
# from the package's own output, one message per line on stdout; the caller fail()s each.
#
# CLAUDE.md records that "did not build" and "ran out of time" give the same -json numbers.
# A Go runtime abort gives them too, and this gate used to report one as a build error
# (cleat#4419, Tier 1 run 45136386931, rest shard 4/4: 2917 tests, none failed, ended by
# `fatal error: invalid pointer found on stack`). Classes, each quoting its FIRST matching
# line in file order:
#   timed out        ^panic: test timed out
#   runtime abort    ^fatal error:   or   ^runtime: bad pointer in frame
#   panic, no test   ^panic:  that is not the timeout (TestMain, init, or a goroutine a test
#                    started: testing's recover never runs, so there is no --- FAIL)
#   did not build    the unchanged message, when no class above matched, OR when a package
#                    says [build failed] / [setup failed]. Both are go test's own per-package
#                    failure markers. A bare "# pkg" header is NOT used: go test also prints
#                    one above build WARNINGS (cgo) for a package that built.
# More than one class can be present (one package aborts, another fails to build), so each
# class found is reported and none is chosen silently.
#
# Anchoring at column 0 keeps t.Log output out: go test indents it
# ("    x_test.go:5: fatal error: ..."). It does NOT keep out a test that writes one of these
# strings to stdout with fmt.Print, which reaches the log at column 0 and matches. That can
# only ADD a message to a run that is already red, never remove one, so it is accepted.
classify_no_test_failure() {
  local log="$1" line found=0
  line=$(grep -m1 -E '^panic: test timed out' "$log" 2>/dev/null)
  if [ -n "$line" ]; then
    echo "the test binary timed out, not a build error -- first line: \"$line\""
    found=1
  fi
  line=$(grep -m1 -E '^(fatal error:|runtime: bad pointer in frame)' "$log" 2>/dev/null)
  if [ -n "$line" ]; then
    echo "the Go runtime aborted the test binary, not a build error -- first line: \"$line\""
    found=1
  fi
  line=$(awk '/^panic: / && !/^panic: test timed out/ { print; exit }' "$log" 2>/dev/null)
  if [ -n "$line" ]; then
    echo "a panic outside any test killed the test binary, not a build error -- first line: \"$line\""
    found=1
  fi
  if [ "$found" = "0" ] || grep -qE '\[(build|setup) failed\]' "$log" 2>/dev/null; then
    echo "build/module error, not a test failure"
  fi
  return 0
}

# workflow_rest_bucket_check FILE: read the shard shapes a workflow file runs this script
# with, and say whether the rest bucket count each implies (N - E, E defaulting to N - 1)
# is one the pins can serve (cleat#4850). Exit 0 fine, 1 a mismatch (named), 2 UNMEASURED:
# the file cannot be read, or a line that looks like a shard invocation cannot be parsed,
# or there is not at least one --shard line and one --verify-shard-coverage line. Counts are
# a property of the workflow and not of this script, which is why nothing here hardcodes 8/4.
# Whole-line comments are skipped; a trailing `\` joins the next line, so an
# --engine-buckets on a continuation line is read rather than defaulted; and an
# --engine-buckets whose value is not a number is UNMEASURED, never defaulted.
workflow_rest_bucket_check() {
  python3 -I -c '
import re, sys
path, derived = sys.argv[1], int(sys.argv[2])
def unmeasured(msg):
    print("UNMEASURED: " + msg)
    print("  (a failure of the check, not a finding about the workflow)")
    sys.exit(2)
try:
    raw = open(path).read().split("\n")
except OSError as e:
    unmeasured("cannot read %s: %s" % (path, e))
logical, i = [], 0
while i < len(raw):
    start, line = i + 1, raw[i]
    if line.lstrip().startswith("#"):
        i += 1
        continue
    while line.rstrip().endswith("\\") and i + 1 < len(raw):
        i += 1
        line = line.rstrip()[:-1] + " " + raw[i].strip()
    i += 1
    logical.append((start, re.sub(r"\s#.*$", "", line)))
forms, bad = set(), []
for ln, l in logical:
    if "tier-gate.sh" not in l:
        continue
    form = "shard"
    m = re.search(r"--shard\s+(?:\$\{\{[^}]*\}\}|[^\s/]+)/(\d+)", l)
    if m is None:
        form = "verify"
        m = re.search(r"--verify-shard-coverage\s+(\d+)", l)
    if m is None:
        if re.search(r"--shard|--verify-shard-coverage", l):
            unmeasured("line %d: could not read the shard shape" % ln)
        continue
    n = int(m.group(1))
    if "--engine-buckets" in l:
        e = re.search(r"--engine-buckets\s+(\d+)(?!\S)", l)
        if e is None:
            unmeasured("line %d: could not read the --engine-buckets value" % ln)
        e = int(e.group(1))
    else:
        e = n - 1
    r = n - e
    forms.add(form)
    print("L%d %s N=%d E=%d R=%d" % (ln, form, n, e, r))
    if r > 1 and r != derived:
        bad.append("line %d: N=%d E=%d R=%d rest buckets, but REST_PIN_* were derived for %d -- re-derive them (recipe above REST_PIN_BUCKETS in scripts/tier-gate.sh)" % (ln, n, e, r, derived))
if forms != {"shard", "verify"}:
    unmeasured("%s: need at least one --shard line and one --verify-shard-coverage line, read: %s" % (path, sorted(forms) or "none"))
for b in bad:
    print(b)
sys.exit(1 if bad else 0)
' "$1" "$REST_PIN_BUCKETS"
}

# workflow_ts_dialect_check FILE: which dialects does FILE pass to `tier-gate.sh --typescript`,
# and is that exactly TS_DIALECTS (cleat#4185)? Text, not YAML, because --self-test runs in
# tier1-coverage, which has no PyYAML. Same reader shape as workflow_rest_bucket_check: comment
# lines are dropped, backslash continuations are joined, and a trailing ` # ...` is cut BEFORE
# any question is asked about the line, so a commented-out job cannot count and a flag on a
# continuation line cannot be missed.
#   0  every dialect of TS_DIALECTS is run and nothing else is
#   1  a dialect is missing (named)
#   2  UNMEASURED: the file is unreadable, or a --typescript value is an expression, absent or
#      not a dialect this script knows, so what it runs cannot be read
workflow_ts_dialect_check() {
  # shellcheck disable=SC2016  # a python program, not shell: nothing in it is meant to expand
  python3 -I -c '
import re, sys
path, want = sys.argv[1], sys.argv[2].split()
def unmeasured(msg):
    print("UNMEASURED: " + msg)
    print("  (a failure of the check, not a finding about the workflow)")
    sys.exit(2)
try:
    raw = open(path).read().split("\n")
except OSError as e:
    unmeasured("cannot read %s: %s" % (path, e))
logical, i = [], 0
while i < len(raw):
    start, line = i + 1, raw[i]
    if line.lstrip().startswith("#"):
        i += 1
        continue
    while line.rstrip().endswith("\\") and i + 1 < len(raw):
        i += 1
        line = line.rstrip()[:-1] + " " + raw[i].strip()
    i += 1
    logical.append((start, re.sub(r"\s#.*$", "", line)))
seen = []
for ln, l in logical:
    if "tier-gate.sh" not in l or "--typescript" not in l:
        continue
    for m in re.finditer(r"--typescript(?![A-Za-z0-9_-])(?:\s+(\S+))?", l):
        v = m.group(1)
        if v is None:
            unmeasured("line %d: --typescript has no value" % ln)
        if v not in want:
            unmeasured("line %d: --typescript value %r is not one of %s (an expression cannot be read here)" % (ln, v, " ".join(want)))
        seen.append(v)
missing = [d for d in want if d not in seen]
print("runs --typescript for: %s" % (" ".join(sorted(set(seen))) or "nothing"))
for d in missing:
    print("missing: no job runs `tier-gate.sh --typescript %s`" % d)
sys.exit(1 if missing else 0)
' "$1" "${TS_DIALECTS[*]}"
}

if [ "$SELF_TEST" = "1" ]; then
  st_fail() { echo "tier-gate --self-test: FAIL: $*" >&2; ST_FAILED=1; }
  ST_FAILED=0
  ST_UNMEASURED=0

  # Determinism across independent processes -- the property sha1 has and a
  # PYTHONHASHSEED-randomised hash() would not.
  FIXTURE=$(printf 'TestAlpha\nTestBeta\nTestGamma\nTestDelta\nTestEpsilon\n')
  A1=$(printf '%s' "$FIXTURE" | engine_shard_names 1 3)
  A2=$(printf '%s' "$FIXTURE" | engine_shard_names 1 3)
  [ "$A1" = "$A2" ] || st_fail "engine_shard_names disagreed with itself across two invocations on the same input: '$A1' vs '$A2'"

  # Coverage + disjointness over a synthetic 50-name corpus, 4 buckets.
  SYN=$(python3 -c "print('\n'.join('TestSynthetic%d' % i for i in range(50)))")
  UNION=""
  TOTAL=0
  for b in 0 1 2 3; do
    part=$(printf '%s' "$SYN" | engine_shard_names "$b" 4)
    n=$(printf '%s\n' "$part" | grep -c . || true)
    TOTAL=$((TOTAL + n))
    UNION="$UNION
$part"
  done
  UNIQ_COUNT=$(printf '%s\n' "$UNION" | grep . | sort -u | grep -c . || true)
  [ "$TOTAL" = "50" ] || st_fail "4 buckets covered $TOTAL of 50 synthetic names, not 50"
  [ "$UNIQ_COUNT" = "50" ] || st_fail "4 buckets produced $UNIQ_COUNT distinct names from 50 -- not disjoint"

  # Known positive: splitting one name two ways must leave one bucket empty,
  # and that empty bucket's pattern must be the literal '^$', never "".
  EMPTY_BUCKET=""
  for b in 0 1; do
    part=$(printf 'TestLonely' | engine_shard_names "$b" 2)
    [ -z "$part" ] && EMPTY_BUCKET="$b"
  done
  [ -n "$EMPTY_BUCKET" ] || st_fail "splitting one name into 2 buckets left neither empty -- cannot exercise the empty-bucket case"
  PAT=$(printf '' | names_to_run_pattern)
  [ "$PAT" = '^$' ] || st_fail "names_to_run_pattern on empty input produced '$PAT', not '^\$' -- an empty -run pattern matches EVERYTHING"

  PAT2=$(printf 'TestFoo\nTestBar\n' | names_to_run_pattern)
  [ "$PAT2" = '^(TestFoo|TestBar)$' ] || st_fail "names_to_run_pattern on [TestFoo TestBar] produced '$PAT2', expected '^(TestFoo|TestBar)\$'"

  # cleat#3301: compute_ebuckets. Unset override -> N-1 (today's shape,
  # unchanged). Set override -> exactly that value, whatever N is.
  ENGINE_BUCKETS_OVERRIDE=""
  [ "$(compute_ebuckets 3)" = "2" ] || st_fail "compute_ebuckets 3 with no override gave '$(compute_ebuckets 3)', want 2 (today's N-1 shape)"
  ENGINE_BUCKETS_OVERRIDE="2"
  [ "$(compute_ebuckets 5)" = "2" ] || st_fail "compute_ebuckets 5 with --engine-buckets 2 gave '$(compute_ebuckets 5)', want 2"
  ENGINE_BUCKETS_OVERRIDE=""

  # cleat#3301: verify_bucket_coverage is engine's own inline coverage logic,
  # made reusable so rest can call the identical mechanism. Prove it still
  # catches the ONE real-world failure this script's own header documents:
  # a name hashed to the same bucket twice because the caller passed an
  # UNDEDUPLICATED "all" list (TestDialectConstants, two packages, cleat's
  # own history -- "sum-of-buckets 3486, full list 3486, but only 3485
  # DISTINCT names in the union"). A plain modulo partition is complete for
  # any NBUCKETS by construction, so that is NOT a failure mode to simulate;
  # a duplicate line in "all" is the one real bug this check exists for.
  DUPED=$(printf 'TestOne\nTestOne\nTestTwo\nTestThree\n')
  if printf '%s\n' "$DUPED" | verify_bucket_coverage synthetic-duplicate-name 2 >/tmp/vbc-out.$$ 2>&1; then
    st_fail "verify_bucket_coverage passed an UNDEDUPLICATED list (TestOne twice) -- it must fail exactly the way cleat's own history did"
  elif ! grep -q 'distinct-in-union' /tmp/vbc-out.$$; then
    st_fail "verify_bucket_coverage failed the duplicate case for the wrong reason -- expected a distinct-in-union mismatch in its own output"
  fi

  # cleat#3940, cleat#4850: the rest pins. --self-test is where a bucket-count change is
  # caught before CI is: every check below names the property it checks.
  case "$REST_PIN_BUCKETS" in ''|*[!0-9]*) st_fail "REST_PIN_BUCKETS is not an integer: [$REST_PIN_BUCKETS]"; REST_PIN_BUCKETS=4 ;; esac
  [ "$REST_PIN_BUCKETS" -gt 1 ] || st_fail "REST_PIN_BUCKETS=$REST_PIN_BUCKETS; the pins serve more than one rest bucket"

  # Shape of the shipped table: every index below REST_PIN_BUCKETS is used, none above.
  RP_IDX=$(printf '%s\n' "${REST_PIN_ARGS[@]%%:*}" | LC_ALL=C sort -un | paste -sd ' ' -)
  RP_WANT=$(seq 0 $((REST_PIN_BUCKETS - 1)) | paste -sd ' ' -)
  [ "$RP_IDX" = "$RP_WANT" ] || st_fail "REST_PIN_ARGS uses bucket indexes [$RP_IDX] but REST_PIN_BUCKETS=$REST_PIN_BUCKETS wants exactly [$RP_WANT] -- re-derive the pins for $REST_PIN_BUCKETS buckets (recipe above REST_PIN_BUCKETS)"

  # The pins APPLY at the count they were derived for. One real pin per bucket whose sha1
  # bucket is somewhere else, so a fallback to hashing is visible; with the original
  # `n == 2` condition restored these pins hash elsewhere and this goes red.
  RP_PICK=$(python3 -I -c '
import sys, hashlib
n = int(sys.argv[1]); seen = {}
for a in sys.argv[2:]:
    b, name = a.split(":", 1); b = int(b)
    if b not in seen and int(hashlib.sha1(name.encode()).hexdigest(), 16) % n != b:
        seen[b] = name
for b in range(n):
    print(seen.get(b, "NONE"))
' "$REST_PIN_BUCKETS" "${REST_PIN_ARGS[@]}")
  RSYN=$(printf '%s\nTestUnpinnedAlpha\nTestUnpinnedBeta\nTestUnpinnedGamma\n' "$RP_PICK" | grep -vx NONE | LC_ALL=C sort)
  RS_SUM=0
  RS_ALL_OUT=""
  RP_B=0
  while [ "$RP_B" -lt "$REST_PIN_BUCKETS" ]; do
    RP_NAME=$(printf '%s\n' "$RP_PICK" | sed -n "$((RP_B + 1))p")
    RS_OUT=$(printf '%s\n' "$RSYN" | rest_shard_names "$RP_B" "$REST_PIN_BUCKETS")
    if [ "$RP_NAME" = "NONE" ]; then
      st_fail "cannot discriminate pinned from hashed for bucket $RP_B: every pin in it hashes there anyway"
    else
      printf '%s\n' "$RS_OUT" | grep -qxF "$RP_NAME" || st_fail "rest_shard_names $RP_B $REST_PIN_BUCKETS dropped $RP_NAME, which is pinned to bucket $RP_B and hashes elsewhere -- the pins do not apply"
    fi
    RS_SUM=$((RS_SUM + $(printf '%s\n' "$RS_OUT" | grep -c . || true)))
    RS_ALL_OUT="$RS_ALL_OUT
$RS_OUT"
    RP_B=$((RP_B + 1))
  done
  RS_ALL=$(printf '%s\n' "$RSYN" | grep -c . || true)
  RS_UNIQ=$(printf '%s\n' "$RS_ALL_OUT" | grep . | sort -u | grep -c . || true)
  [ "$RS_SUM" = "$RS_ALL" ] || st_fail "rest_shard_names buckets summed to $RS_SUM of $RS_ALL names"
  [ "$RS_UNIQ" = "$RS_ALL" ] || st_fail "rest_shard_names buckets held $RS_UNIQ distinct names of $RS_ALL -- not disjoint"

  # The guard: any other count above one is REFUSED, by status AND by text (a status alone
  # is supplied by other mechanisms too). The known-positive is the derived count, which
  # must pass.
  RP_N=2
  while [ "$RP_N" -le $((REST_PIN_BUCKETS + 1)) ]; do
    if [ "$RP_N" != "$REST_PIN_BUCKETS" ]; then
      RP_OUT=$(printf '%s\n' "$RSYN" | rest_shard_names 0 "$RP_N" 2>"${TMPDIR:-/tmp}/rp-err.$$"); RP_RC=$?
      RP_ERR=$(cat "${TMPDIR:-/tmp}/rp-err.$$")
      [ "$RP_RC" = "2" ] || st_fail "rest_shard_names 0 $RP_N exited $RP_RC, want 2: the pins were derived for $REST_PIN_BUCKETS and a count change must refuse"
      [ -z "$RP_OUT" ] || st_fail "rest_shard_names 0 $RP_N printed names while refusing: [$RP_OUT]"
      for RP_W in "Re-derive" "derived for $REST_PIN_BUCKETS" "REST_PIN_BUCKETS=$RP_N"; do
        case "$RP_ERR" in *"$RP_W"*) ;; *) st_fail "rest_shard_names 0 $RP_N refused without saying [$RP_W]: $RP_ERR" ;; esac
      done
      rest_pin_count_check "$RP_N" 2>"${TMPDIR:-/tmp}/rp-err.$$"; RP_RC=$?
      RP_ERR=$(cat "${TMPDIR:-/tmp}/rp-err.$$")
      [ "$RP_RC" = "2" ] || st_fail "rest_pin_count_check $RP_N returned $RP_RC, want 2"
      for RP_W in "Re-derive" "derived for $REST_PIN_BUCKETS" "REST_PIN_BUCKETS=$RP_N"; do
        case "$RP_ERR" in *"$RP_W"*) ;; *) st_fail "rest_pin_count_check $RP_N refused without saying [$RP_W]: $RP_ERR" ;; esac
      done
    fi
    RP_N=$((RP_N + 1))
  done
  rest_pin_count_check "$REST_PIN_BUCKETS" 2>/dev/null || st_fail "rest_pin_count_check refused the count the pins were derived for ($REST_PIN_BUCKETS)"
  rm -f "${TMPDIR:-/tmp}/rp-err.$$"

  # One rest bucket is exempt: --verify-shard-coverage N with the default E reaches
  # rest_shard_names with 1, and nothing is pinned or refused there.
  RP_ONE=$(printf '%s\n' "$RSYN" | rest_shard_names 0 1); RP_RC=$?
  [ "$RP_RC" = "0" ] || st_fail "rest_shard_names 0 1 exited $RP_RC; one rest bucket uses no pins and must pass"
  [ "$RP_ONE" = "$RSYN" ] || st_fail "rest_shard_names 0 1 did not return every name"
  rest_pin_count_check 1 2>/dev/null || st_fail "rest_pin_count_check 1 refused; one rest bucket is exempt"

  # The pins match the counts CI runs, read from the workflow itself.
  RP_WF="$REPO_ROOT/.github/workflows/tier1-gate.yml"
  RP_OUT=$(workflow_rest_bucket_check "$RP_WF"); RP_RC=$?
  case "$RP_RC" in
    0) note "  workflow rest bucket counts: $(printf '%s\n' "$RP_OUT" | paste -sd ',' -)" ;;
    1) st_fail "tier1-gate.yml runs a rest bucket count the pins were not derived for: $RP_OUT" ;;
    *) ST_UNMEASURED=1; echo "tier-gate --self-test: $RP_OUT" >&2 ;;
  esac

  # Fixtures for that reader, on every run. F1: known-positive, a wrong expression-form
  # line must be named. F2: comments of both forms, at column 0, must not count (so the
  # comment skip is what yields UNMEASURED). F3: the default E is exempt. F4/F5: shapes
  # that must not be read as the default.
  RP_FX=$(mktemp "${TMPDIR:-/tmp}/tiergate-wf.XXXXXX") || { echo "tier-gate --self-test: mktemp failed" >&2; exit 2; }
  wf_case() { printf '%s\n' "$2" > "$RP_FX"; RP_OUT=$(workflow_rest_bucket_check "$RP_FX"); RP_RC=$?
    [ "$RP_RC" = "$3" ] || st_fail "workflow fixture $1 exited $RP_RC, want $3: $RP_OUT"; }
  wf_has() { case "$RP_OUT" in *"$2"*) ;; *) st_fail "workflow fixture $1 output lacks [$2]: $RP_OUT" ;; esac; }
  wf_case F1 "# scripts/tier-gate.sh --shard I/8 --engine-buckets 4
        run: scripts/tier-gate.sh --verify-shard-coverage 8 --engine-buckets 4
        run: scripts/tier-gate.sh --shard \${{ matrix.shard }}/8 --engine-buckets 3" 1
  wf_has F1 "line 3"; wf_has F1 "R=5"; wf_has F1 "re-derive"
  wf_case F2 "# scripts/tier-gate.sh --shard \${{ matrix.shard }}/8 --engine-buckets 4
# run: scripts/tier-gate.sh --verify-shard-coverage 8 --engine-buckets 4" 2
  wf_has F2 "UNMEASURED"
  wf_case F3 "        run: scripts/tier-gate.sh --verify-shard-coverage 8
        run: scripts/tier-gate.sh --shard \${{ matrix.shard }}/8" 0
  wf_case F4 "        run: scripts/tier-gate.sh --verify-shard-coverage 8 --engine-buckets 4
        run: |
          scripts/tier-gate.sh --shard \${{ matrix.shard }}/8 \\
            --engine-buckets 5" 1
  wf_has F4 "line 3"; wf_has F4 "R=3"
  wf_case F5 "        run: scripts/tier-gate.sh --verify-shard-coverage 8 --engine-buckets 4
        run: scripts/tier-gate.sh --shard \${{ matrix.shard }}/8 --engine-buckets \${{ matrix.e }}" 2
  wf_has F5 "UNMEASURED"
  rm -f "$RP_FX"

  # cleat#3940: a pin that names nothing must FAIL, or a renamed test silently
  # reverts the split to the imbalance the pins were measured to remove. Both
  # directions, because a check that always fails is as useless as one that never does.
  if printf 'TestSomethingElse\n' | rest_pins_present >/tmp/rpp-out.$$ 2>&1; then
    st_fail "rest_pins_present passed a list containing none of the pins"
  elif ! grep -q 'not in the rest pool' /tmp/rpp-out.$$; then
    st_fail "rest_pins_present failed for the wrong reason -- expected its own message naming the pins"
  fi
  printf '%s\n' "${REST_PIN_ARGS[@]#*:}" | rest_pins_present || st_fail "rest_pins_present rejected a list made of the pins themselves"

  # cleat#3940 review: the SHIPPED lists must be disjoint. rest_pins_present enforces it at
  # runtime; this catches a duplicate that ships, before a run. And both duplicate shapes
  # must fail, each with its own words, over a copy of REST_PIN_ARGS (a subshell, so the
  # real table is untouched); rest_pins_present reads REST_PIN_ARGS and nothing else.
  RS_DUP=$(printf '%s\n' "${REST_PIN_ARGS[@]}" | LC_ALL=C sort | uniq -d | head -1)
  RS_DUPX=$(printf '%s\n' "${REST_PIN_ARGS[@]}" | cut -d: -f2- | LC_ALL=C sort | uniq -d | head -1)
  [ -z "$RS_DUP$RS_DUPX" ] || st_fail "the pin lists hold a duplicate entry ($RS_DUP$RS_DUPX) -- a name twice in one list or in two; rest_pins_present names which"
  RS_ALLP=$(printf '%s\n' "${REST_PIN_ARGS[@]#*:}")
  RS_P0="${REST_PIN_ARGS[0]#*:}"
  # shellcheck disable=SC2030,SC2031  # the subshell is the point: the real table is untouched
  RS_OUT=$(REST_PIN_ARGS+=("$((REST_PIN_BUCKETS - 1)):$RS_P0"); printf '%s\n' "$RS_ALLP" | rest_pins_present 2>&1); RS_RC=$?
  { [ "$RS_RC" != "0" ] && case "$RS_OUT" in *"share a name"*) true ;; *) false ;; esac; } || st_fail "a name in two REST_PIN lists was not reported as 'share a name' (rc=$RS_RC): $RS_OUT"
  # shellcheck disable=SC2030,SC2031
  RS_OUT=$(REST_PIN_ARGS+=("0:$RS_P0"); printf '%s\n' "$RS_ALLP" | rest_pins_present 2>&1); RS_RC=$?
  { [ "$RS_RC" != "0" ] && case "$RS_OUT" in *"TWICE IN THE SAME list"*) true ;; *) false ;; esac; } || st_fail "a name twice in one REST_PIN list was not reported as 'TWICE IN THE SAME list' (rc=$RS_RC): $RS_OUT"
  rm -f /tmp/vbc-out.$$

  # Known positive, same names, deduplicated: must pass, proving the failure
  # above is about the duplicate, not verify_bucket_coverage being broken.
  DEDUPED=$(printf 'TestOne\nTestTwo\nTestThree\n')
  if ! printf '%s\n' "$DEDUPED" | verify_bucket_coverage synthetic-deduplicated 2 >/tmp/vbc-out2.$$ 2>&1; then
    st_fail "verify_bucket_coverage failed a clean, deduplicated 3-name list -- known-positive did not pass"
  fi
  rm -f /tmp/vbc-out2.$$

  # --- cleat#4185: the TypeScript legs ---------------------------------------------
  # (a) tier1-gate.yml runs exactly TS_DIALECTS through `--typescript`. The real file first,
  # then fixtures, because a reader that cannot see its own input answers "nothing missing".
  TS_WF="$REPO_ROOT/.github/workflows/tier1-gate.yml"
  TS_OUT=$(workflow_ts_dialect_check "$TS_WF"); TS_RC=$?
  case "$TS_RC" in
    0) note "  workflow --typescript dialects: $(printf '%s\n' "$TS_OUT" | head -1)" ;;
    1) st_fail "tier1-gate.yml does not run every dialect through --typescript: $TS_OUT" ;;
    *) ST_UNMEASURED=1; echo "tier-gate --self-test: $TS_OUT" >&2 ;;
  esac
  TS_FX=$(mktemp "${TMPDIR:-/tmp}/tiergate-ts.XXXXXX") || { echo "tier-gate --self-test: mktemp failed" >&2; exit 2; }
  ts_case() { printf '%s\n' "$2" > "$TS_FX"; TS_OUT=$(workflow_ts_dialect_check "$TS_FX"); TS_RC=$?
    [ "$TS_RC" = "$3" ] || st_fail "typescript workflow fixture $1 exited $TS_RC, want $3: $TS_OUT"; }
  ts_has() { case "$TS_OUT" in *"$2"*) ;; *) st_fail "typescript workflow fixture $1 output lacks [$2]: $TS_OUT" ;; esac; }
  # T1: the negative control -- three jobs, one per dialect.
  ts_case T1 "        run: scripts/tier-gate.sh --typescript postgres
        run: scripts/tier-gate.sh --typescript mysql
        run: scripts/tier-gate.sh --typescript mssql" 0
  # T2: known-positive -- mssql has no job.
  ts_case T2 "        run: scripts/tier-gate.sh --typescript postgres
        run: scripts/tier-gate.sh --typescript mysql" 1
  ts_has T2 "--typescript mssql"
  # T3: a commented-out run line is not a job (both comment forms).
  ts_case T3 "        run: scripts/tier-gate.sh --typescript postgres
        run: scripts/tier-gate.sh --typescript mysql
# run: scripts/tier-gate.sh --typescript mssql
        run: scripts/tier-gate.sh --typescript mssql   # --typescript mssql was here" 0
  ts_case T3b "        run: scripts/tier-gate.sh --typescript postgres
        run: scripts/tier-gate.sh --typescript mysql
        # run: scripts/tier-gate.sh --typescript mssql" 1
  ts_has T3b "--typescript mssql"
  # T4: the value on a continuation line still counts.
  ts_case T4 "        run: scripts/tier-gate.sh --typescript postgres
        run: scripts/tier-gate.sh --typescript mysql
        run: |
          scripts/tier-gate.sh --typescript \\
            mssql" 0
  # T5: an expression, a bare flag and an unknown dialect are UNMEASURED, never a pass.
  ts_case T5 "        run: scripts/tier-gate.sh --typescript \${{ matrix.dialect }}" 2
  ts_has T5 "UNMEASURED"
  ts_case T5b "        run: scripts/tier-gate.sh --typescript" 2
  ts_case T5c "        run: scripts/tier-gate.sh --typescript oracle" 2
  rm -f "$TS_FX"

  # (b) The rest pool drops BOTH the engine and the TypeScript package, by the function the
  # real run calls; and the literal REST_PACKAGES, which the real run compares with it, holds
  # no TypeScript package.
  RA_OUT=$(printf '%s\n' ./engine/... ./wasm/... ./tests/typescript/... ./tests/crash/... | rest_active_pkgs)
  [ "$RA_OUT" = "$(printf '%s\n' ./wasm/... ./tests/crash/...)" ] || st_fail "rest_active_pkgs did not return exactly the non-engine, non-TypeScript packages: [$RA_OUT]"
  case " ${REST_PACKAGES[*]} " in *" $TS_PATTERN "*|*" ./engine/... "*) st_fail "REST_PACKAGES contains $TS_PATTERN or ./engine/..." ;; esac
  RA_OUT=$(printf '%s\n' ./engine/... ./tests/typescript/... | rest_active_pkgs_keep_engine)
  [ "$RA_OUT" = "./engine/..." ] || st_fail "the unsharded package list kept [$RA_OUT], want exactly ./engine/..."

  # (c) The crash database is demanded by the modes that run ./tests/crash/..., and by no other.
  for CM in rest-shard full; do crash_db_required "$CM" || st_fail "crash_db_required says $CM needs no CLEAT_CRASH_DB, but it runs ./tests/crash/..."; done
  for CM in engine-shard typescript-leg; do crash_db_required "$CM" && st_fail "crash_db_required says $CM needs CLEAT_CRASH_DB, but it never runs ./tests/crash/..."; done

  # (d) --typescript is exclusive, by status AND by text, with a clean call as the control.
  ts_flags() { ts_flag_check "$@" 2>&1; }
  TF_OUT=$(ts_flags postgres "" "" "" "" 0); TF_RC=$?
  [ "$TF_RC" = "0" ] && [ -z "$TF_OUT" ] || st_fail "ts_flag_check refused a lone --typescript postgres (rc=$TF_RC): $TF_OUT"
  TF_OUT=$(ts_flags "" "1/8" "" "" "" 0); TF_RC=$?
  [ "$TF_RC" = "0" ] || st_fail "ts_flag_check refused --shard without --typescript (rc=$TF_RC): $TF_OUT"
  for TF in "1/8::::0:--shard" ":1/8:::0:--list-shard" "::8::0:--verify-shard-coverage" ":::4:0:--engine-buckets" "::::1:--self-test"; do
    IFS=: read -r TF_A TF_B TF_C TF_D TF_E TF_W <<< "$TF"
    TF_OUT=$(ts_flags mysql "$TF_A" "$TF_B" "$TF_C" "$TF_D" "$TF_E"); TF_RC=$?
    [ "$TF_RC" = "2" ] || st_fail "ts_flag_check --typescript mysql with $TF_W exited $TF_RC, want 2: $TF_OUT"
    case "$TF_OUT" in *"cannot be combined with $TF_W"*) ;; *) st_fail "ts_flag_check --typescript mysql with $TF_W refused without naming it: $TF_OUT" ;; esac
  done
  TF_OUT=$(ts_flags oracle "" "" "" "" 0); TF_RC=$?
  [ "$TF_RC" = "2" ] || st_fail "ts_flag_check accepted the dialect 'oracle' (rc=$TF_RC): $TF_OUT"

  # --- classify_no_test_failure (cleat#4419) ---------------------------------------
  CLS_F=$(mktemp "${TMPDIR:-/tmp}/tiergate-cls.XXXXXX") || { echo "tier-gate --self-test: mktemp failed" >&2; exit 2; }
  CLS_B="build/module error, not a test failure"
  TAB=$'\t'
  cls_case() { printf '%s\n' "$1" > "$CLS_F"; CLS_OUT=$(classify_no_test_failure "$CLS_F"); }
  cls_has() { case "$CLS_OUT" in *"$2"*) ;; *) st_fail "classifier case $1: output lacks [$2]: $CLS_OUT" ;; esac; }
  cls_lacks() { case "$CLS_OUT" in *"$2"*) st_fail "classifier case $1: output has [$2]: $CLS_OUT" ;; esac; }
  cls_eq() { [ "$CLS_OUT" = "$2" ] || st_fail "classifier case $1: output is not exactly [$2]: $CLS_OUT"; }

  RT_LINE='runtime: bad pointer in frame github.com/cleat-team/cleat/engine.(*wasmtimeBackend).registerWasiDeterminismImports at 0x1142fbefcc70: 0x215'
  # 1. known positive: real lines from Tier 1 run 45136386931, rest shard 4/4
  cls_case "=== RUN   TestX
$RT_LINE
fatal error: invalid pointer found on stack

runtime stack:
runtime.throw({0x2c5a8a2?, 0x3be1bd8?})
FAIL${TAB}github.com/cleat-team/cleat/cmd/cleat-worker${TAB}180.838s"
  cls_eq 1 "the Go runtime aborted the test binary, not a build error -- first line: \"$RT_LINE\""
  # 2. fatal with no runtime: line
  cls_case "fatal error: concurrent map writes
FAIL${TAB}p${TAB}1.0s"
  cls_has 2 'Go runtime aborted'; cls_has 2 '"fatal error: concurrent map writes"'; cls_lacks 2 "$CLS_B"
  # 3. timeout
  cls_case "panic: test timed out after 10m0s
FAIL${TAB}github.com/cleat-team/cleat/engine${TAB}600.038s"
  cls_has 3 'timed out'; cls_has 3 '"panic: test timed out after 10m0s"'
  cls_lacks 3 'Go runtime aborted'; cls_lacks 3 'panic outside'; cls_lacks 3 "$CLS_B"
  # 4. plain build failure, unchanged
  cls_case "# github.com/x/y
./a.go:3:2: undefined: foo
FAIL${TAB}github.com/x/y [build failed]"
  cls_eq 4 "$CLS_B"
  # 5. module error, no marker
  cls_case "main module (github.com/x) does not contain package github.com/x/z"
  cls_eq 5 "$CLS_B"
  # 6. build failure beside an abort: both reported, abort first
  cls_case "fatal error: concurrent map writes
FAIL${TAB}p${TAB}1.0s
FAIL${TAB}github.com/x/y [build failed]"
  cls_eq 6 "the Go runtime aborted the test binary, not a build error -- first line: \"fatal error: concurrent map writes\"
$CLS_B"
  # 7. anchoring negative control: indented / non-column-0 lines must not match
  cls_case "    x_test.go:5: fatal error: not really
--- PASS: TestX (0.00s)
panic({0x10df7f0?, 0xac66d0?})
${TAB}panic: nested
FAIL${TAB}p${TAB}1.0s"
  cls_eq 7 "$CLS_B"
  # 8. panic outside any test
  cls_case "=== RUN   TestX
panic: boom

goroutine 7 [running]:
FAIL${TAB}p${TAB}0.1s"
  cls_has 8 'panic outside any test'; cls_has 8 '"panic: boom"'; cls_lacks 8 "$CLS_B"; cls_lacks 8 'timed out'
  # 9. timeout with its own goroutine dump: exactly the one timeout line
  cls_case "panic: test timed out after 10m0s
running tests:
${TAB}TestX (10m0s)
goroutine 1 [running]:
panic({0x1, 0x2})
FAIL${TAB}p${TAB}600s"
  cls_eq 9 "the test binary timed out, not a build error -- first line: \"panic: test timed out after 10m0s\""
  # 10. [setup failed] beside an abort: the marker must add the build message
  cls_case "fatal error: concurrent map writes
FAIL${TAB}github.com/x/y [setup failed]"
  cls_eq 10 "the Go runtime aborted the test binary, not a build error -- first line: \"fatal error: concurrent map writes\"
$CLS_B"
  # 11. empty log and a missing file: never silent
  cls_case ""
  cls_eq 11a "$CLS_B"
  CLS_OUT=$(classify_no_test_failure "$CLS_F.missing")
  cls_eq 11b "$CLS_B"
  rm -f "$CLS_F"

  if [ "$ST_UNMEASURED" = "1" ]; then
    echo "tier-gate --self-test: UNMEASURED -- a check could not establish what it measures; this is a failure of the check, not a finding about the tree" >&2
  fi
  if [ "$ST_FAILED" = "1" ]; then
    echo "tier-gate --self-test: FAILED" >&2
    exit 1
  fi
  [ "$ST_UNMEASURED" = "1" ] && exit 2
  echo "tier-gate --self-test: all checks passed"
  exit 0
fi

[ -f "$TIERS" ] || { echo "tier-gate: $TIERS not found" >&2; exit 2; }

if [ -n "$VERIFY_N" ]; then
  case "$VERIFY_N" in ''|*[!0-9]*) echo "tier-gate --verify-shard-coverage: N must be a positive integer, got '$VERIFY_N'" >&2; exit 2 ;; esac
  [ "$VERIFY_N" -ge 2 ] || { echo "tier-gate --verify-shard-coverage: N must be >= 2 (>=1 engine bucket plus >=1 rest bucket), got $VERIFY_N" >&2; exit 2; }
  EBUCKETS=$(compute_ebuckets "$VERIFY_N")
  [ "$EBUCKETS" -ge 1 ] || { echo "tier-gate --verify-shard-coverage: --engine-buckets must be >= 1, got $EBUCKETS" >&2; exit 2; }
  RBUCKETS=$((VERIFY_N - EBUCKETS))
  [ "$RBUCKETS" -ge 1 ] || { echo "tier-gate --verify-shard-coverage: --engine-buckets ($EBUCKETS) must be < N ($VERIFY_N), leaving at least 1 rest bucket" >&2; exit 2; }

  note "verifying shard coverage: $EBUCKETS engine bucket(s), $RBUCKETS rest bucket(s) (N=$VERIFY_N, cleat#3301)"
  RC=0
  # cleat#4850: refuse a rest bucket count the pins were not derived for before any
  # `go test -list` compiles anything.
  rest_pin_count_check "$RBUCKETS" || exit 2
  engine_all_tests | verify_bucket_coverage "./engine/..." "$EBUCKETS" || RC=$?
  # cleat#3940: the rest side shards through rest_shard_names (pins + sha1),
  # not engine_shard_names, so the coverage check has to ask the same function
  # the real run asks. A check that partitions differently from the run it
  # vouches for is the "two readings nobody compares" failure this file's own
  # header records.
  # (cleat#3940 review) A `go test -list` that FAILED returns a partial list. Sharding
  # on it would look like "some pins were renamed" (the next check's message) when the
  # real news is that the pool could not be listed at all -- the UNMEASURED case, which
  # gets its own exit status and its own words.
  REST_ALL=$(rest_all_tests) || {
    echo "tier-gate --verify-shard-coverage: could not list the rest pool -- go test -list failed (a pinned package that does not build?). This is a failure of the check, not a finding about the split." >&2
    exit 2
  }
  r=0
  printf '%s\n' "$REST_ALL" | verify_bucket_coverage "rest (${#REST_PACKAGES[@]} tier1 packages other than ./engine/... and $TS_PATTERN)" "$RBUCKETS" rest_shard_names || r=$?
  # A pin that names nothing is not a coverage hole -- it is a split that is no
  # longer the balanced one -- so it gets its own check and its own message.
  if [ "$RBUCKETS" -gt 1 ]; then
    printf '%s\n' "$REST_ALL" | rest_pins_present || r=1
  fi
  [ "$r" -gt "$RC" ] && RC=$r
  exit "$RC"
fi

RUN_MODE="full"
[ -n "$TS_DIALECT" ] && RUN_MODE="typescript-leg"
SHARD_I_NUM=""
SHARD_N_NUM=""
EBUCKETS=""
RBUCKETS=""
SHARD_TO_PARSE="${SHARD_SPEC:-$LIST_SHARD_SPEC}"
if [ -n "$SHARD_TO_PARSE" ]; then
  case "$SHARD_TO_PARSE" in
    */*) ;;
    *) echo "tier-gate: --shard/--list-shard wants I/N, got '$SHARD_TO_PARSE'" >&2; exit 2 ;;
  esac
  SHARD_I_NUM=${SHARD_TO_PARSE%%/*}
  SHARD_N_NUM=${SHARD_TO_PARSE##*/}
  case "$SHARD_I_NUM" in ''|*[!0-9]*) echo "tier-gate: --shard I must be a positive integer, got '$SHARD_I_NUM'" >&2; exit 2 ;; esac
  case "$SHARD_N_NUM" in ''|*[!0-9]*) echo "tier-gate: --shard N must be a positive integer, got '$SHARD_N_NUM'" >&2; exit 2 ;; esac
  [ "$SHARD_N_NUM" -ge 2 ] || { echo "tier-gate: --shard N must be >= 2 (>=1 engine bucket plus >=1 rest bucket), got $SHARD_N_NUM" >&2; exit 2; }
  { [ "$SHARD_I_NUM" -ge 1 ] && [ "$SHARD_I_NUM" -le "$SHARD_N_NUM" ]; } || { echo "tier-gate: --shard I must be between 1 and N ($SHARD_N_NUM), got $SHARD_I_NUM" >&2; exit 2; }
  EBUCKETS=$(compute_ebuckets "$SHARD_N_NUM")
  [ "$EBUCKETS" -ge 1 ] || { echo "tier-gate: --engine-buckets must be >= 1, got $EBUCKETS" >&2; exit 2; }
  RBUCKETS=$((SHARD_N_NUM - EBUCKETS))
  [ "$RBUCKETS" -ge 1 ] || { echo "tier-gate: --engine-buckets ($EBUCKETS) must be < N ($SHARD_N_NUM), leaving at least 1 rest bucket" >&2; exit 2; }
  if [ "$SHARD_I_NUM" -le "$EBUCKETS" ]; then
    RUN_MODE="engine-shard"
  else
    RUN_MODE="rest-shard"
  fi
fi

if [ -n "$LIST_SHARD_SPEC" ]; then
  if [ "$RUN_MODE" = "engine-shard" ]; then
    BUCKET=$((SHARD_I_NUM - 1))
    engine_all_tests | engine_shard_names "$BUCKET" "$EBUCKETS" | names_to_run_pattern
  elif [ "$RBUCKETS" -gt 1 ]; then
    # cleat#3301: more than one rest bucket -- same name-hash mechanism as
    # engine, over the union of REST_PACKAGES instead of ./engine/....
    REST_BUCKET=$((SHARD_I_NUM - EBUCKETS - 1))
    rest_pin_count_check "$RBUCKETS" || exit 2
    echo "REST shard $SHARD_I_NUM/$SHARD_N_NUM (bucket $REST_BUCKET/$RBUCKETS): every tier1 package except ./engine/... and $TS_PATTERN, plus the cleat module"
    # cleat#3940: rest_shard_names, not engine_shard_names -- the heavy head is
    # pinned by name and only the tail is hashed. The pins are checked here too:
    # a listing is what a reader uses to answer "does this shard run X", and a
    # stale pin makes that answer quietly wrong rather than obviously broken.
    REST_ALL=$(rest_all_tests) || {
      echo "tier-gate: could not list the rest pool -- go test -list failed (a pinned package that does not build?). Refusing to list a shard from a partial pool." >&2
      exit 2
    }
    printf '%s\n' "$REST_ALL" | rest_pins_present || exit 2
    printf '%s\n' "$REST_ALL" | rest_shard_names "$REST_BUCKET" "$RBUCKETS" | names_to_run_pattern || exit 2
  else
    # Today's default shape (RBUCKETS=1): the single, unsharded rest shard --
    # unchanged, byte for byte, from before cleat#3301.
    echo "REST shard $SHARD_I_NUM/$SHARD_N_NUM: every tier1 package except ./engine/... and $TS_PATTERN, plus the cleat module"
  fi
  exit 0
fi

# --- 0. Every tier1.* read comes from ONE YAML parse --------------------------------
# See the header. Four separate awk parses of one file disagreed about the same key;
# this replaces all of them. It is also what scripts/check-required-contexts.py
# already did -- and that script read 12 tier1.packages while this one read 8, for
# as long as both existed. Two readings of one file that nobody compares are not a
# check; the disagreement is what found this (CLAUDE.md, "could this check have
# disagreed?").
#
# Fail closed, with its OWN exit status. 2 means "could not establish what was being
# measured" and is deliberately not 1 ("a finding about the tree"), because the two
# send the next person to different places: 1 says go and look at the code, 2 says
# the gate itself is broken. A gate that cannot read its own manifest must not
# report a green -- that is the failure this whole script exists to refuse.
TIERS_TSV=$(python3 - "$TIERS" <<'PY'
import sys

try:
    import yaml
except ImportError:
    sys.stderr.write(
        "tier-gate: PyYAML is not installed, so tiers.yaml cannot be parsed.\n"
        "  Install it (pip install pyyaml). A gate that cannot read its own\n"
        "  manifest must not report success.\n")
    sys.exit(2)

try:
    with open(sys.argv[1]) as fh:
        doc = yaml.safe_load(fh)
except Exception as exc:                 # any parse failure is the same answer here
    sys.stderr.write("tier-gate: %s is not valid YAML: %s\n" % (sys.argv[1], exc))
    sys.exit(2)

tier1 = doc.get("tier1") if isinstance(doc, dict) else None
if not isinstance(tier1, dict):
    sys.stderr.write("tier-gate: %s has no `tier1:` mapping\n" % sys.argv[1])
    sys.exit(2)

# `key<TAB>value`, one line per entry. An ABSENT key prints nothing rather than
# erroring -- skip_allowlist and exclude_tests are legitimately empty in some trees,
# and an empty list is a legitimate value for any of these. A key of the WRONG SHAPE
# is an error: that is a manifest this gate does not understand, not an empty one.
for key in ("dialects", "languages", "packages", "modules",
            "skip_allowlist", "exclude_tests"):
    value = tier1.get(key)
    if value is None:
        continue
    if not isinstance(value, list):
        sys.stderr.write("tier-gate: tier1.%s is not a list (got %s)\n"
                         % (key, type(value).__name__))
        sys.exit(2)
    for item in value:
        if key == "modules":
            if not isinstance(item, dict) or not isinstance(item.get("dir"), str):
                sys.stderr.write(
                    "tier-gate: tier1.modules entries must be `- dir: <path>`\n")
                sys.exit(2)
            item = item["dir"]
        if not isinstance(item, str):
            sys.stderr.write("tier-gate: tier1.%s has a non-string entry\n" % key)
            sys.exit(2)
        sys.stdout.write("%s\t%s\n" % (key, item))
PY
) || exit 2

# tier1_list KEY: the entries for one key, one per line. tier1_list_ws: the same,
# space-separated, for the inline lists the code below walks with `for d in $V`.
tier1_list()    { printf '%s\n' "$TIERS_TSV" | awk -F'\t' -v k="$1" '$1==k{print $2}'; }
tier1_list_ws() { tier1_list "$1" | paste -sd ' ' -; }

[ -n "$SHARD_SPEC" ] && note "shard $SHARD_I_NUM/$SHARD_N_NUM ($RUN_MODE)"

# --- 1. CGO must be on -------------------------------------------------------------
# CGO_ENABLED=0 does not skip a check: it removes NewWasmtimeBackend (//go:build cgo)
# from the binary and silently runs everything on wazero, which tier 1 does not name.
# A tier-1 result obtained that way is not evidence about tier 1.
if [ "${CGO_ENABLED:-1}" = "0" ]; then
  fail "CGO_ENABLED=0 -- this removes the wasmtime backend entirely. Tier 1 names wasmtime."
fi

# --- 2. Every tier-1 dialect must actually connect ----------------------------------
# Read the dialect list out of tiers.yaml rather than restating it here, so the file
# stays the source of truth.
DIALECTS=$(tier1_list_ws dialects)
[ -n "$DIALECTS" ] || { echo "tier-gate: could not read tier1.dialects from $TIERS" >&2; exit 2; }
note "tier 1 dialects: $DIALECTS"

# cleat#4185: the TypeScript package runs once per dialect, so a run that executes it must
# know the dialect set it was written for. TS_DIALECTS is a literal (see its comment), so
# compare it with the parse here, on every real run that runs the package -- a dialect added
# to tiers.yaml must not leave the package untested on it, and that is only visible here.
if [ "$RUN_MODE" = "typescript-leg" ] || [ "$RUN_MODE" = "full" ]; then
  TS_FROM_LITERAL=$(printf '%s\n' "${TS_DIALECTS[@]}" | LC_ALL=C sort)
  TS_FROM_TIERS=$(tier1_list dialects | LC_ALL=C sort)
  if [ "$TS_FROM_LITERAL" != "$TS_FROM_TIERS" ]; then
    echo "tier-gate: TS_DIALECTS (hardcoded in this script) disagrees with tiers.yaml's tier1.dialects." >&2
    echo "  The TypeScript package runs once per dialect, and tier1-gate.yml needs one --typescript job per" >&2
    echo "  dialect, so update TS_DIALECTS and the jobs together:" >&2
    diff <(echo "$TS_FROM_LITERAL") <(echo "$TS_FROM_TIERS") >&2 || true
    exit 2
  fi
fi
if [ "$RUN_MODE" = "typescript-leg" ]; then
  # Only this dialect's database is provisioned and checked below. The other two DSN variables
  # are expected to be UNSET: that is what makes a dropped CLEAT_TS_DIALECT fall back to
  # postgres, find no DSN and skip -- which section 4 then turns into a failure.
  DIALECTS="$TS_DIALECT"
  note "typescript leg: only $TS_DIALECT is checked"
fi

# No associative arrays: macOS ships bash 3.2 and `declare -A` is a syntax error there.
# This script has to run on a developer's Mac as well as on a Linux runner, because a
# gate that only works in CI is a gate developers route around.
for d in $DIALECTS; do
  # Postgres needs BOTH names. The tree carries two conventions for the same DSN:
  # CLEAT_TEST_DB (26 files, and what ci.yml sets) and CLEAT_TEST_POSTGRES (12 files,
  # and what the workstream docs tell a developer to export). Setting only the second
  # silently skips everything keyed on the first -- which is how
  # TestAuthMiddlewareRejectsInvalidKey, an auth-rejection test, skipped in this gate's
  # own first run. The comment above that test records the same thing happening in CI
  # after a rename. Requiring both here is a stopgap; converging on one name is the fix.
  case "$d" in
    postgres) v="CLEAT_TEST_POSTGRES CLEAT_TEST_DB" ;;
    mysql)    v=CLEAT_TEST_MYSQL ;;
    mssql)    v=CLEAT_TEST_MSSQL ;;
    *)        fail "no DSN variable known for dialect '$d'"; continue ;;
  esac
  for one in $v; do
    eval "dsn=\${$one:-}"
    if [ -z "$dsn" ]; then
      fail "$one is unset -- $d tests keyed on it would skip silently and still print ok"
    else
      note "  $d: $one is set"
    fi
  done
done

# --- 2a1. ...and every one of them must actually CONNECT ----------------------------
# A DSN that is SET but wrong is indistinguishable from one that works, by every signal
# this script had until now. Setting the variable is what stops a test skipping;
# connecting is a separate question, and neither the skip count nor the wall clock asks
# it -- those tests fail on connect instead of skipping.
#
# Measured 2026-09-03, reconstructing the three DSNs from memory instead of reading
# the ones written down: wrong database name, wrong passwords on MySQL and MSSQL. The run produced
# a clean monotonic-looking result -- skips falling 876 -> 581 -> 4 across no-DSN /
# postgres-only / all-three, with the final 4 matching the table above EXACTLY. It was 1086
# connection failures. The matching 4 read as corroboration.
#
# The loop above would have passed all three. This is what it costs to find out otherwise:
# without the probe the gate discovers it 4779 tests and ~18 minutes later, as a wall of
# failures that mean "nobody could connect" and are indistinguishable from real ones in the
# summary line -- the same shape as the CLEAT_CRASH_DB precondition below, and the specific
# failure mode this whole script exists to prevent.
#
# TestTenantSelfAccess is the probe because it already does exactly this: forEachBackend
# calls backend.Setup(t) for every registered dialect, and Setup pings and Fatals rather
# than skipping. Measured: ~1s with all three reachable, and 0.9s to fail naming the
# dialect when one password is wrong.
#
# Asserting a PASS PER DIALECT rather than the exit code is the point. forEachBackend SKIPS
# a backend whose Enabled() is false, and a skipped subtest leaves `go test` printing ok --
# so an exit-code check here would be a green that measured nothing, in the script whose
# entire job is to refuse those.
note "checking that each tier-1 dialect accepts a connection"
PROBE=$(cd "$REPO_ROOT" && go test ./engine/ -run '^TestTenantSelfAccess$' -count=1 -v 2>&1)
for d in $DIALECTS; do
  if grep -q -- "--- PASS: TestTenantSelfAccess/$d" <<< "$PROBE"; then
    note "  $d: connected"
  else
    fail "$d: no connection was made. TestTenantSelfAccess/$d did not pass, so this dialect
       refused the connection, or was never registered, or skipped -- and a skip here leaves
       \`go test\` exiting 0, which is why this asserts a PASS per dialect rather than an exit
       code. If the DSN-is-set check above also failed for $d, that is the cause and this is
       the echo. Otherwise the variable is set and WRONG, which looks exactly like one that
       works to every other check in this script. Read the DSNs from WORKSTREAM.md, under
       'Sandboxes, databases, and shared files', rather than reconstructing them. Note
       that the credentials differ per port -- a probe that varies only the port is not
       a test of the credentials.

$(echo "$PROBE" | grep -E '^\s+.*(ping|unreachable|Access denied|login error|does not exist)' | head -3)"
  fi
done

# --- 2a2. Packages that need a database the dialect DSNs do not name ----------------
# tests/crash is in tier1.packages and does not use any CLEAT_TEST_* DSN. It reads
# CLEAT_CRASH_DB and, when that is unset, defaults to port 5433 -- deliberately not
# 5432, because WORKSTREAM.md assigns this suite its own instance so its
# crash-and-recover cycles cannot disturb another workstream's fixtures.
#
# Its five tests then Fatal rather than skip when that instance is unreachable, which
# is the right behaviour and is exactly why this check belongs here. Without it the
# gate does what it does for no other precondition: it runs the whole suite, spends
# several minutes, and reports
#
#   tier-gate: FAIL: tier 1 has 7 failing test(s)
#
# where five of the seven mean "nobody configured this" and two are real. Measured
# 2026-08-06 from inside the Python toolchain container: with CLEAT_CRASH_DB set,
# `go test ./tests/crash/...` is ok in 73.9s and the count drops to 2.
#
# A precondition the gate discovers 6605 tests in is not a precondition, it is a
# failure mode -- and the failures it produces are indistinguishable from real ones
# in the summary line, which is the specific thing this script exists to prevent.
#
# Guarded on the package actually being listed, so removing ./tests/crash/... from
# tiers.yaml removes this requirement with it rather than leaving a check for a
# suite that no longer runs.
# An engine shard never runs ./tests/crash/... (it isn't part of the engine module and
# never can be), and neither does a --typescript leg (cleat#4185), so this precondition
# does not apply there -- decided by crash_db_required, one function --self-test calls, and
# listing the modes that DO run it rather than the one that does not, so a new mode that
# runs neither does not inherit a requirement it cannot trigger.
#
# This guard never fired until cleat#2085. It tested membership by running the SAME
# truncated packages extraction the rest of the script used, and ./tests/crash/... is
# one of the four entries that extraction dropped -- so the check for "is the crash
# suite in tier 1" was itself answered by the bug it was written to be robust against,
# and the whole of 2a2 above was dead. Checked on the real list now:
# `tier1_list packages | grep -qxF ./tests/crash/...` -> matches.
if crash_db_required "$RUN_MODE" && tier1_list packages | grep -qxF './tests/crash/...'; then
  if [ -z "${CLEAT_CRASH_DB:-}" ]; then
    fail "CLEAT_CRASH_DB is unset -- ./tests/crash/... is a tier-1 package and does not use
       the CLEAT_TEST_* DSNs. It defaults to port 5433 (WORKSTREAM.md gives this
       suite its own instance) and its tests Fatal, not skip, when that is unreachable --
       so leaving it unset produces five failures that mean 'nobody asked' and are
       indistinguishable from real ones in this script's summary."
  else
    note "  crash suite: CLEAT_CRASH_DB is set"
  fi
fi

# --- 2b. Every tier-1 guest language must have its toolchain ------------------------
# Same principle as the dialects. A guest language whose compiler is absent does not
# fail: its tests skip, and the suite still prints ok. Python is the case that forced
# this -- engine/python_wasm_e2e_test.go and cmd/cleat's build round-trip both skip on a
# missing componentize-py, and there are TWO prerequisites checked independently
# (componentize-py and wasm-tools), so installing only the first leaves the engine tests
# skipping with a different message.
LANGS=$(tier1_list_ws languages)
[ -n "$LANGS" ] || { echo "tier-gate: could not read tier1.languages from $TIERS" >&2; exit 2; }
note "tier 1 languages: $LANGS"

# cleat#4185: --typescript runs the TypeScript package, which is a tier-1 package only because
# typescript is a tier-1 language. A tree where the two disagree is not one this gate can
# describe, so it is a usage-class failure (2), not a finding (1).
if [ "$RUN_MODE" = "typescript-leg" ]; then
  case " $LANGS " in
    *" typescript "*) ;;
    *) echo "tier-gate: --typescript was given but tiers.yaml's tier1.languages ($LANGS) does not name typescript" >&2; exit 2 ;;
  esac
fi
# Where the TypeScript toolchain is REQUIRED: the runs that execute the package. The engine
# and rest shards do not (the package is excluded from the rest pool), so they must not
# demand Rust, Node or javy -- which would make every shard install them for nothing.
TS_TOOLCHAIN_HERE=0
if [ "$RUN_MODE" = "typescript-leg" ] || [ "$RUN_MODE" = "full" ]; then TS_TOOLCHAIN_HERE=1; fi

for l in $LANGS; do
  case "$l" in
    # Nothing to check: the Go toolchain is what runs this script's `go test`.
    go) note "  go: the test runner's own toolchain" ;;
    python)
      for tool in componentize-py wasm-tools; do
        if command -v "$tool" >/dev/null 2>&1; then
          note "  python: $tool found"
        else
          fail "python is tier 1 but $tool is not on PATH -- its tests would skip and this gate would still print ok.
       On macOS componentize-py cannot run natively (it dies on EXC_GUARD /
       GUARD_TYPE_MACH_PORT, a Darwin kernel guard). Use the Linux container:
         docker build -f scripts/docker/python-toolchain.Dockerfile -t cleat-py-toolchain .
         mkdir -p .wasmtime
         docker run --rm -v \"\$PWD\":/src -v /src/.wasmtime -v cleat-wasmtime-cache:/cache \\
           -w /src -e CGO_ENABLED=1 cleat-py-toolchain sh -c \\
           \"scripts/wasmtime-archive.sh prepare --cache /cache && go test ./engine/ -run 'TestPython'\"
       -v /src/.wasmtime keeps this checkout's .wasmtime (on a Mac, a macOS library)
       out of the container, which prepares the Linux one itself (cleat#4604).
       CHECK THE MOUNT FIRST -- a runtime that cannot bind-mount this path does
       not fail, it mounts an EMPTY directory, and the run then dies with
       'go.mod file not found', which reads as a checkout problem:
         docker run --rm -v \"\$PWD\":/src cleat-py-toolchain test -f /src/go.mod
       This used to prescribe --context desktop-linux, which was right on a
       machine that also ran colima (2026-08-06) and could not work on this one
       (2026-09-16: Docker Desktop is not running, so the flag fails to connect
       while a plain docker run mounts the tree). The check is the instruction;
       a context name is a property of one machine at one time. cleat#1694."
        fi
      done
      ;;
    typescript)
      # cleat#4185. The same set tests/typescript's needToolchain checks, which SKIPS on a
      # missing one unless CLEAT_REQUIRE_TOOLCHAINS names typescript; tier 1 allows no
      # skip, so this asks first and FAILS. wasm-tools is not here: build.sh, bootstrap.sh
      # and needToolchain never invoke it (it is installed in the TypeScript legs only for
      # the python arm above).
      if [ "$TS_TOOLCHAIN_HERE" = "0" ]; then
        note "  typescript: not run by this shard (the --typescript jobs run it)"
      else
        ts_hint="install it with: packages/cleat-ts/bootstrap.sh (javy, esbuild and typescript), rustup target add wasm32-wasip1, and Node 24"
        if ! command -v node >/dev/null 2>&1; then
          fail "typescript is tier 1 but node is not on PATH -- its tests would skip and this gate would still print ok. $ts_hint"
        else
          ts_node_major=$(node --version 2>/dev/null | sed -E 's/^v([0-9]+)\..*/\1/')
          case "$ts_node_major" in
            ''|*[!0-9]*) fail "typescript is tier 1 but \`node --version\` printed nothing this gate can read ('$ts_node_major')" ;;
            *)
              if [ "$ts_node_major" -ge 24 ]; then
                note "  typescript: node $(node --version) found"
              else
                fail "typescript is tier 1 but node is $(node --version) -- the URL conformance tests use Node as the oracle and need 24 or later (needNodeAtLeast). $ts_hint"
              fi ;;
          esac
        fi
        if command -v cargo >/dev/null 2>&1; then
          note "  typescript: cargo found"
        else
          fail "typescript is tier 1 but cargo is not on PATH -- the guest's plugin and linker are built with it. $ts_hint"
        fi
        if command -v rustup >/dev/null 2>&1 && rustup target list --installed 2>/dev/null | grep -qx 'wasm32-wasip1'; then
          note "  typescript: rust target wasm32-wasip1 installed"
        else
          fail "typescript is tier 1 but the Rust target wasm32-wasip1 is not installed (or rustup is not on PATH). $ts_hint"
        fi
        ts_javy="$REPO_ROOT/packages/cleat-ts/.tools/javy"
        ts_javy_want=$(awk '$1=="javy.version"{print $2}' "$REPO_ROOT/packages/cleat-ts/toolchain.lock" 2>/dev/null)
        if [ -z "$ts_javy_want" ]; then
          fail "could not read javy.version from packages/cleat-ts/toolchain.lock -- the pinned javy cannot be checked, which is a failure of this gate and not of the tree"
        elif [ ! -x "$ts_javy" ]; then
          fail "typescript is tier 1 but packages/cleat-ts/.tools/javy is missing or not executable. $ts_hint"
        elif ! "$ts_javy" --version 2>&1 | grep -qF "$ts_javy_want"; then
          fail "typescript is tier 1 but packages/cleat-ts/.tools/javy does not report the pinned version $ts_javy_want (toolchain.lock): got '$("$ts_javy" --version 2>&1 | head -1)'. $ts_hint"
        else
          note "  typescript: javy $ts_javy_want found"
        fi
        if [ -x "$REPO_ROOT/packages/cleat-ts/node_modules/.bin/esbuild" ]; then
          note "  typescript: esbuild found"
        else
          fail "typescript is tier 1 but packages/cleat-ts/node_modules/.bin/esbuild is missing. $ts_hint"
        fi
        # The schema emitter (cleat#5320) runs the compiler's type checker in every build.
        if [ -f "$REPO_ROOT/packages/cleat-ts/node_modules/typescript/package.json" ]; then
          note "  typescript: the typescript compiler package found"
        else
          fail "typescript is tier 1 but packages/cleat-ts/node_modules/typescript/package.json is missing -- every build runs the schema emitter on it. $ts_hint"
        fi
        # The tests themselves fail rather than skip only when the job DECLARES the
        # toolchain; a gate run that does not is one where a dropped setup step skips.
        for ts_decl in typescript python ${TS_DIALECT:+$TS_DIALECT}; do
          case ",${CLEAT_REQUIRE_TOOLCHAINS:-}," in
            *",$ts_decl,"*) ;;
            *)
              if [ "$RUN_MODE" = "typescript-leg" ]; then
                fail "CLEAT_REQUIRE_TOOLCHAINS ('${CLEAT_REQUIRE_TOOLCHAINS:-}') does not name $ts_decl -- under it an absent $ts_decl toolchain or DSN is a skip in tests/typescript, not a failure. The leg must declare typescript,python,$TS_DIALECT"
              fi ;;
          esac
        done
      fi
      ;;
    *) fail "no toolchain precondition known for tier-1 language '$l' -- add one here rather than letting it skip" ;;
  esac
done

if [ "$FAILED" = "1" ] && [ "$MEASURE" = "0" ]; then
  echo "tier-gate: refusing to run -- the preconditions above make a green result meaningless." >&2
  exit 1
fi

# --- 3. Run tier-1 packages ---------------------------------------------------------
PKGS=$(tier1_list packages)
[ -n "$PKGS" ] || { echo "tier-gate: could not read tier1.packages from $TIERS" >&2; exit 2; }

NPKG=$(echo "$PKGS" | grep -c .)

# NDECL is a deliberately DIFFERENT reading of the same key: a line-range scan that
# never parses YAML at all and never exits early. Its only job is to disagree.
#
# It replaces two awk counters that shared the extractor's own pattern, so a short
# read confirmed itself -- the check that existed to catch an 8-of-12 extraction was
# the same bug written twice, and reported 8 == 8. A check that cannot disagree with
# the thing it checks is a claim, not a check (CLAUDE.md, "Is this result real?").
#
# Two things this scan deliberately does NOT understand, both on purpose:
#   * `- ` entries with trailing YAML comments (`- foo   # note`) are counted whole;
#     the YAML parse strips the comment. That would differ, so the difference is
#     reported rather than resolved. No entry carries one today; if one ever does,
#     this is where a reviewer is told.
#   * it ends the block at the next 2-space key, which is the manifest's shape. A
#     construct it does not model is a disagreement, not a silent truncation -- the
#     failure mode the old pattern had and this exists to refuse.
NDECL=$(awk '
  /^tier1:[[:space:]]*$/              {t=1; next}
  t && /^[^[:space:]#]/               {exit}       # next top-level key ends the block
  t && /^  packages:[[:space:]]*$/    {p=1; next}
  p && /^  [A-Za-z_]/                 {exit}       # next sibling key ends the block
  p && /^    - /                      {n++}        # an entry, whatever follows it
  END                                 {print n+0}
' "$TIERS")

if [ "$NPKG" != "$NDECL" ]; then
  echo "tier-gate: the YAML parse found $NPKG tier1.package(s), an independent line-range scan found $NDECL." >&2
  echo "  The two disagree, so one of them is wrong and this gate will not run until that is resolved:" >&2
  echo "  a short read here means packages silently run in NO tier-1 gate." >&2
  exit 2
fi
note "tier1.packages: $NPKG entries (YAML parse and independent line-range scan agree)"

# --- Which packages does THIS invocation actually run? -------------------------
# Unsharded: all of them, as always. An engine shard: only ./engine/..., further
# narrowed by -run below. The rest shard: everything else.
#
# The rest shard grew its four packages when cleat#2085 was fixed: it is the shard
# that runs ./monitoring/..., ./tests/integrity/..., ./tests/upgrade/... and
# ./tests/crash/..., none of which any shard ran before.
SHARD_PATTERN=""
RUN_MOD_DIRS=1
case "$RUN_MODE" in
  engine-shard)
    if ! grep -Fxq './engine/...' <<< "$PKGS"; then
      echo "tier-gate: --shard requested an engine shard but ./engine/... is not in tier1.packages" >&2
      exit 2
    fi
    BUCKET=$((SHARD_I_NUM - 1))
    SHARD_PATTERN=$(engine_all_tests | engine_shard_names "$BUCKET" "$EBUCKETS" | names_to_run_pattern)
    ACTIVE_PKGS="./engine/..."
    RUN_MOD_DIRS=0
    note "  engine shard $SHARD_I_NUM/$SHARD_N_NUM: -run '$SHARD_PATTERN'"
    ;;
  typescript-leg)
    # cleat#4185. One package, one dialect. It must be a tier-1 package: the language and the
    # package move together (scripts/check-typescript-tier.py checks the same pairing), and a
    # tree with one and not the other is not one this leg can describe.
    if ! grep -Fxq "$TS_PATTERN" <<< "$PKGS"; then
      echo "tier-gate: --typescript was given but $TS_PATTERN is not in tier1.packages" >&2
      exit 2
    fi
    ACTIVE_PKGS="$TS_PATTERN"
    RUN_MOD_DIRS=0
    # The suite reads the dialect ONCE, here. Exported rather than inherited from the job's
    # env so that the dialect this leg checked above and the one the tests run on cannot
    # differ; if this line is lost the tests fall back to postgres, find no DSN (the other
    # DSNs are unset by design) and skip, and section 4 fails the skip.
    export CLEAT_TS_DIALECT="$TS_DIALECT"
    note "  typescript leg: $TS_PATTERN on $TS_DIALECT (CLEAT_TS_DIALECT=$CLEAT_TS_DIALECT)"
    ;;
  rest-shard)
    ACTIVE_PKGS=$(printf '%s\n' "$PKGS" | rest_active_pkgs)
    # REST_PACKAGES is a literal list, kept in sync with tiers.yaml by hand
    # (see its own comment for why --verify-shard-coverage can't just read
    # tiers.yaml). Cross-check it against the REAL, just-parsed package list
    # on every real run, so a drift between the two fails loud here rather
    # than silently passing --verify-shard-coverage while sharding the wrong
    # set (cleat#3301).
    REST_FROM_LITERAL=$(printf '%s\n' "${REST_PACKAGES[@]}" | LC_ALL=C sort)
    REST_FROM_TIERS=$(printf '%s\n' "$ACTIVE_PKGS" | LC_ALL=C sort)
    if [ "$REST_FROM_LITERAL" != "$REST_FROM_TIERS" ]; then
      echo "tier-gate: REST_PACKAGES (hardcoded in this script) disagrees with tiers.yaml's" >&2
      echo "tier1.packages minus ./engine/... and $TS_PATTERN. Update REST_PACKAGES to match:" >&2
      diff <(echo "$REST_FROM_LITERAL") <(echo "$REST_FROM_TIERS") >&2 || true
      exit 2
    fi
    if [ "$RBUCKETS" -gt 1 ]; then
      REST_BUCKET=$((SHARD_I_NUM - EBUCKETS - 1))
      rest_pin_count_check "$RBUCKETS" || exit 2
      # cleat#3940: the same sharder --list-shard prints, so what a shard is
      # listed as and what it runs cannot drift apart.
      REST_ALL=$(rest_all_tests) || {
        echo "tier-gate: could not list the rest pool -- go test -list failed (a pinned package that does not build?). Refusing to shard on a partial pool." >&2
        exit 2
      }
      printf '%s\n' "$REST_ALL" | rest_pins_present || exit 2
      # No content test on SHARD_PATTERN: '^$' is the legitimate pattern for an empty
      # bucket, so only the pipeline's status (pipefail) tells "refused" from "empty".
      SHARD_PATTERN=$(printf '%s\n' "$REST_ALL" | rest_shard_names "$REST_BUCKET" "$RBUCKETS" | names_to_run_pattern) || {
        echo "tier-gate: could not compute rest shard $SHARD_I_NUM/$SHARD_N_NUM's tests (the sharder refused or failed; see above). Refusing to run -run '^\$', which would run no test and report green." >&2
        exit 2
      }
      note "  rest shard $SHARD_I_NUM/$SHARD_N_NUM (bucket $REST_BUCKET/$RBUCKETS): $(echo "$ACTIVE_PKGS" | tr '\n' ' ')"
      note "  rest shard $SHARD_I_NUM/$SHARD_N_NUM: -run '$SHARD_PATTERN'"
    else
      note "  rest shard $SHARD_I_NUM/$SHARD_N_NUM: $(echo "$ACTIVE_PKGS" | tr '\n' ' ')"
    fi
    ;;
  *)
    # Unsharded: everything, as always -- except that the TypeScript package is run below,
    # once per dialect, rather than once here, because the suite reads one dialect per run.
    ACTIVE_PKGS=$(printf '%s\n' "$PKGS" | rest_active_pkgs_keep_engine)
    ;;
esac

# --- 3b. Lower-tier tests living in tier-1 packages ---------------------------------
# D5. tier1.packages contains the Rust, Java and AssemblyScript integration tests and
# the parked decomposition test; tier 1 forbids skips, and no test fix removes a skip
# whose cause is an absent tier-2 toolchain. The decision was to filter rather than
# provision -- see the long note above tier1.exclude_tests in tiers.yaml.
#
# `go test -skip` is the right tool and the dangerous one: unlike t.Skip it emits no
# `--- SKIP` line, so an excluded test is invisible in the log rather than merely
# unrun. An exclusion list that silently swallowed a failing test would be exactly the
# "known failures" mechanism tier 1 forbids, wearing a different hat.
#
# Two things keep it honest, and both are below rather than in a comment:
#   * every pattern is resolved to concrete test names with `go test -list` and printed
#     on every run, so what was excluded is in the log next to what ran;
#   * a pattern matching nothing is a hard failure, so an entry cannot rot into place
#     after the test it names is renamed or deleted.
EXCL=$(tier1_list exclude_tests)

SKIP_RE=""
# cleat#4185: a --typescript leg runs one package and applies no -skip. The two checks below
# ask whether each exclusion pattern still names a test somewhere in tier 1, which is a
# property of the whole package set that every other mode checks on the same tree, and which
# would list ~40 patterns over every tier-1 package (building each one's test binary) in a job
# that runs none of them. What the leg owes instead is the reverse: that no exclusion pattern
# selects a TypeScript test, because the other modes would hide it with `-skip` and this leg
# would run it -- two answers to one question.
if [ "$RUN_MODE" = "typescript-leg" ] && [ -n "$EXCL" ]; then
  TS_SKIP_RE=$(printf '%s\n' "$EXCL" | grep . | paste -sd '|' -)
  # shellcheck disable=SC2086
  TS_HIT=$(cd "$REPO_ROOT" && go test -list "$TS_SKIP_RE" $ACTIVE_PKGS 2>/dev/null | grep -E '^Test' | sort)
  if [ -n "$TS_HIT" ]; then
    fail "a tier1.exclude_tests pattern selects a TypeScript test, which the other modes would hide with -skip and this leg runs:
$TS_HIT"
  else
    note "typescript leg: no tier1.exclude_tests pattern selects a test in $ACTIVE_PKGS (the exclusion list is checked against the whole tier-1 set by the engine and rest shards)"
  fi
  EXCL=""
fi
if [ -n "$EXCL" ]; then
  # One pattern per line, read with `while read` rather than `for pat in $EXCL`.
  # The old word-splitting form was fine only because no pattern contains a space;
  # a quoted regex with one would have been split into two patterns silently, and
  # a split pattern matches nothing -- the stale-entry failure this block exists to
  # detect, reached from the other side.
  while IFS= read -r pat; do
    [ -n "$pat" ] || continue
    if [ -z "$SKIP_RE" ]; then SKIP_RE="$pat"; else SKIP_RE="$SKIP_RE|$pat"; fi
  done <<EOF
$EXCL
EOF
  note "excluding lower-tier tests: $SKIP_RE"

  # Resolve to names. -list does not run anything, so this is cheap and is the only
  # thing that makes the exclusion auditable rather than blind.
  # shellcheck disable=SC2086
  MATCHED=$(cd "$REPO_ROOT" && go test -list "$SKIP_RE" $PKGS 2>/dev/null | grep -E '^Test' | sort)
  NMATCH=$(printf '%s\n' "$MATCHED" | grep -c . || true)
  if [ "$NMATCH" = "0" ]; then
    fail "tier1.exclude_tests is non-empty but matches no test in tier1.packages.
       Every pattern is stale: the tests were renamed or removed and the list was not.
       Delete the entries rather than leaving a filter that hides nothing and says
       nothing."
  else
    note "  $NMATCH test(s) excluded, by name:"
    printf '%s\n' "$MATCHED" | while IFS= read -r n; do [ -n "$n" ] && note "    $n"; done
  fi

  # A pattern that matches nothing individually is just as stale as the whole list
  # being stale, and is far easier to miss.
  while IFS= read -r pat; do
    [ -n "$pat" ] || continue
    # SC2086: $PKGS is a deliberately unquoted package list.
    # SC2015: `A && B || C` is not if-then-else, but here C is `|| true` on
    # the pipeline, guarding grep -c's exit 1 on no match -- which is the
    # case this loop exists to detect, so it must not abort.
    # shellcheck disable=SC2086,SC2015
    n=$(cd "$REPO_ROOT" && go test -list "$pat" $PKGS 2>/dev/null | grep -cE '^Test' || true)
    [ "$n" = "0" ] && fail "tier1.exclude_tests pattern '$pat' matches no test -- stale entry"
  done <<EOF
$EXCL
EOF
fi

if [ "$FAILED" = "1" ] && [ "$MEASURE" = "0" ]; then
  echo "tier-gate: refusing to run -- the exclusion list above is not describing this tree." >&2
  exit 1
fi

# Keep the log. A gate that deletes its evidence on failure makes the CI operator
# re-run the whole suite to find out what broke.
LOG="${TIER_GATE_LOG:-$REPO_ROOT/tier-gate.log}"
: > "$LOG"

# The REPORT is `go test -json`, and it exists for scripts/check-skip-budget.sh, whose
# usage is `<job-key> <test-report.json>` (cleat#3949). Before this, Tier 1's shards
# produced only the text log below and no budget could read them, which is why the
# Postgres arm of ./engine/... lost its per-PR skip budget when cleat#3935 removed the
# cluster job's copy of the run.
#
# The suite still runs ONCE. `-json` already carries every line the test binary printed,
# in an `Output` field, so scripts/test2json-text.py renders that stream back into $LOG
# and every judge below -- the four greps, the named-skip check against
# tier1.exclude_tests, the dialect-skip listing -- reads the same log it always has.
REPORT="${TIER_GATE_REPORT:-$REPO_ROOT/tier-gate.json}"
: > "$REPORT"
command -v python3 >/dev/null || { fail "python3 is required to render the go test -json report into $LOG (cleat#3949)"; exit 1; }

# run_json DIR ARGS...: run the suite in DIR, append the JSON stream to $REPORT, and
# render THIS invocation's events into $LOG.
#
# Per invocation, not once at the end: the root module and each tier-1 module run
# sequentially into the same two files, and rendering later would put every module's
# text after every root-module line. The temp file also keeps the report append atomic
# with respect to the render.
#
# `awk 1`, not `cat`, for the append: the next invocation's first record would otherwise
# weld onto a file whose last line arrived without a newline, and a JSONL reader would
# see one malformed line and one lost record. Same reason check-skip-budget.sh:95 gives
# for its own reader.
run_json() {
  local dir="$1"; shift
  local part rc rcs
  part="$(mktemp "${TMPDIR:-/tmp}/tiergatejson.XXXXXX")" || { fail "could not create a temp file for the go test -json report"; return 2; }
  # STREAMED, not rendered afterwards. The log used to be written live by `go test -v >>
  # $LOG`, and a job-level timeout killed the step with a partial log still on disk. If
  # the render moved after the run, that same timeout would leave an EMPTY log -- losing
  # exactly the evidence (which test was hanging) the log exists for. tee keeps the
  # report complete and the renderer reads the same stream as it arrives.
  ( cd "$dir" && go test -json "$@" ) 2>> "$LOG"     | tee -a "$part"     | python3 -u "$REPO_ROOT/scripts/test2json-text.py" - >> "$LOG"
  # One array assignment, because ANY other command resets PIPESTATUS -- reading it twice
  # in two commands would return the first element and then that command's own status.
  #
  # All three stages are checked, not just go test's (cleat#3969). The streaming rewrite
  # kept `PIPESTATUS[0]` -- correctly, that is the suite's verdict -- and silently dropped
  # the other two, so a crash in the renderer left $LOG short and nothing said so. That
  # direction is the dangerous one: every judge below greps $LOG for `^=== RUN` and
  # `--- PASS/FAIL/SKIP`, so a partial render UNDERCOUNTS instead of failing, and an
  # undercount flatters the run. The pre-streaming version carried an explicit
  # `|| fail "rendering ... failed"`; this restores it.
  #
  # tee is checked for the same reason one step further out: it feeds $REPORT, which
  # check-skip-budget.sh reads. A truncated report loses skip events, and a budget that
  # cannot see a skip reports it inside the budget.
  rcs=("${PIPESTATUS[@]}")
  rc=${rcs[0]}
  awk 1 "$part" >> "$REPORT"
  rm -f "$part"
  if [ "${rcs[2]:-0}" -ne 0 ]; then
    fail "rendering the go test -json stream into $LOG failed (renderer rc=${rcs[2]}) -- the log is short, so the judges that grep it undercount rather than fail"
  elif [ "${rcs[1]:-0}" -ne 0 ]; then
    fail "appending the go test -json stream to $REPORT failed (tee rc=${rcs[1]}) -- the report is short, so the skip budget would not see those events"
  fi
  # Quoted: SC2086 fires on an unquoted expansion even where word splitting is harmless,
  # and Lint runs shellcheck at its DEFAULT severity, so `-S warning` locally does not
  # see it. cleat-review caught this one at line 1378 (cleat#3964).
  return "$rc"
}

# -p 1 is required: engine/testutil's CleanupPostgresTestData is an unqualified
# DELETE FROM across eleven tables, so packages run concurrently against one database
# delete each other's fixtures mid-test.
# GO_TEST_TIMEOUT, because Go's default is 10 minutes and this gate outgrew it.
#
# Measured 2026-09-03 on a runner: `ran=6546 pass=6543 fail=0 skip=2` followed by
# `panic: test timed out after 10m0s` and `FAIL github.com/cleat-team/cleat/engine
# 600.038s`. Zero failing tests, and the job still went red -- which is the shape
# CLAUDE.md's "Is this result real?" section is about, read in the other
# direction: a red that is not a failure.
#
# This gate is the invocation that hits it because it is the one that sets all
# three DSNs. The ci.yml matrix runs the same packages against PostgreSQL only
# and finishes inside the default, which is why this surfaced here first rather
# than everywhere.
#
# 30m, not 45m: the workflow's own timeout-minutes is 45, and Go's timeout has to
# fire FIRST or the runner kills the job and prints no goroutine dump -- the
# difference between "which test was hanging" and "the job stopped". It also has
# to cover two sequential invocations, the root module and each tier-1 module.
GO_TEST_TIMEOUT="${GO_TEST_TIMEOUT:-30m}"

note "running root module: $(echo "$ACTIVE_PKGS" | tr '\n' ' ')"
# SKIP_ARGS is empty when tier1.exclude_tests is empty, so the unfiltered run is the
# default and the filter has to be asked for in the manifest.
SKIP_ARGS=""
[ -n "$SKIP_RE" ] && SKIP_ARGS="-skip $SKIP_RE"
RUN_ARGS=""
[ -n "$SHARD_PATTERN" ] && RUN_ARGS="-run $SHARD_PATTERN"
# shellcheck disable=SC2086
run_json "$REPO_ROOT" -count=1 -p 1 -timeout "$GO_TEST_TIMEOUT" $RUN_ARGS $SKIP_ARGS $ACTIVE_PKGS
TEST_RC=$?

# Separate Go modules must be tested from inside their own directory; `go test
# ./cleat/...` from the root fails with "main module does not contain package".
# Run once only -- skipped by the engine shards, which own no module directory.
if [ "$RUN_MOD_DIRS" = "1" ]; then
  MODDIRS=$(tier1_list modules)
  for md in $MODDIRS; do
    [ -f "$REPO_ROOT/$md/go.mod" ] || { fail "tiers.yaml names module '$md' but $md/go.mod does not exist"; continue; }
    note "running module: $md"
    # shellcheck disable=SC2086
    run_json "$REPO_ROOT/$md" -count=1 -p 1 -timeout "$GO_TEST_TIMEOUT" $SKIP_ARGS ./...
    rc=$?
    [ "$rc" = "0" ] || TEST_RC=$rc
  done
fi

# cleat#4185: the unsharded run's TypeScript package, once per tier-1 dialect. The suite reads
# CLEAT_TS_DIALECT once per run (tests/typescript/typescript_dialect_test.go), so one `go test`
# cannot cover three dialects. Every invocation appends to the same $LOG and $REPORT, so the
# skip, failure and package-failure accounting below sees all of them without being repeated.
# A run that skips the package for want of a database does not pass here: section 4 counts it.
if [ "$RUN_MODE" = "full" ] && grep -Fxq "$TS_PATTERN" <<< "$PKGS"; then
  for ts_d in $DIALECTS; do
    note "running $TS_PATTERN on $ts_d (CLEAT_TS_DIALECT=$ts_d)"
    # shellcheck disable=SC2086
    CLEAT_TS_DIALECT="$ts_d" run_json "$REPO_ROOT" -count=1 -p 1 -timeout "$GO_TEST_TIMEOUT" $SKIP_ARGS "$TS_PATTERN"
    rc=$?
    [ "$rc" = "0" ] || TEST_RC=$rc
  done
fi

RAN=$(grep -c '^=== RUN'    "$LOG")
PASS=$(grep -c -- '--- PASS' "$LOG")
FAILN=$(grep -c -- '--- FAIL' "$LOG")
SKIP=$(grep -c -- '--- SKIP' "$LOG")

echo
note "ran=$RAN pass=$PASS fail=$FAILN skip=$SKIP   (full log: $LOG)"

if [ "$TEST_RC" != "0" ]; then
  if [ "$FAILN" != "0" ]; then
    fail "tier 1 has $FAILN failing test(s)"
    grep -B1 -A6 -- '--- FAIL' "$LOG" | head -60
  else
    # go test exited non-zero with no test-level failure. Do not report this as "0 failing
    # tests" -- the first draft did, and it hid a whole module going untested. Nor as a build
    # error when it was not one (cleat#4419): classify_no_test_failure says which.
    # The fail below the loop keeps this branch red if the classifier ever prints nothing
    # (an early return, a substitution that did not start, a piped while whose fail() ran in
    # a subshell). Without it FAILED stays 0 and a non-zero go test reaches "tier 1 green".
    # No self-test can reach this call site, so it is closed by construction.
    cls_n=0
    while IFS= read -r cls_msg; do
      fail "go test exited $TEST_RC with no failing test -- $cls_msg"
      cls_n=$((cls_n+1))
    done < <(classify_no_test_failure "$LOG")
    [ "$cls_n" -gt 0 ] || fail "go test exited $TEST_RC with no failing test -- unclassified (classify_no_test_failure printed nothing; read the lines below)"
    grep -E '^(FAIL|#|.*cannot find|.*does not contain|panic:|fatal error:|runtime: bad pointer in frame)' "$LOG" | head -20
  fi
fi

# --- 4. A skip in tier 1 is a failure -----------------------------------------------
# The allowlist covers non-tests only (see tiers.yaml). Allowlisted skips are still
# printed, so the exception stays visible rather than becoming invisible policy.
ALLOW=$(tier1_list skip_allowlist)
SKIP_ALLOWED=0
if [ -n "$ALLOW" ]; then
  for a in $ALLOW; do
    n=$(grep -c -- "--- SKIP: $a" "$LOG")
    [ "$n" = "0" ] || note "allowlisted skip (non-test): $a x$n"
    SKIP_ALLOWED=$((SKIP_ALLOWED + n))
  done
fi
SKIP=$((SKIP - SKIP_ALLOWED))

if [ "$SKIP" != "0" ]; then
  fail "tier 1 skipped $SKIP test(s). Tier 1's contract is that a skip is a failure --"
  echo "      either the precondition belongs in tier 1 and must be installed, or the" >&2
  echo "      test belongs in tier 2. Do not widen this gate to accommodate it." >&2
  grep -A2 -- '--- SKIP' "$LOG" | grep -E 'SKIP|\.go:' | head -40
fi

if [ "$MEASURE" = "1" ]; then
  note "--measure: reporting only, not failing the build"
  exit 0
fi

[ "$FAILED" = "0" ] || exit 1
if [ "$RUN_MODE" = "typescript-leg" ]; then
  note "tier 1 green: $PASS passed, 0 failed, 0 skipped, on $TS_DIALECT (typescript leg)"
else
  note "tier 1 green: $PASS passed, 0 failed, 0 skipped, on all of: $DIALECTS${SHARD_SPEC:+ (shard $SHARD_SPEC)}"
fi
