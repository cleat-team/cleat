// cleat-ts/testing: run a BUILT TypeScript workflow module in a test (cleat#3828).
//
// The constraint comes from the issue and it decides the whole design: a test must run the module that gets DEPLOYED,
// not a reimplementation of the host calls. So this is a thin wrapper over `cleat-ts-run`, the Go binary that loads a
// .wasm built by packages/cleat-ts/build.sh and executes it in the same engine a worker uses. Nothing about the host is
// re-implemented in JavaScript, which is the only way a green test can be a claim about the deployed module.
//
// WHAT KEEPS THIS HONEST. The module is the built artefact, so it cannot drift. The STORES can: `cleat-ts-run` gives the
// engine stubbed answers, and where a stub cannot match the shipped store the difference has to be recorded the way
// packages/cleat-ts/DIVERGENCES.md records a language difference. Durable CALLS are scripted by the test through
// `options.answers`; a call the script does not name is REFUSED rather than answered with `{}`, and a run with no script
// at all says so in `stubbedCalls` (cleat#3828).
//
// UNMEASURED is the third outcome and it is not a failure of the workflow: a missing binary or an unreadable module
// throws an `Unmeasured` error so a broken harness cannot read as a passing test.
//
// REPLAY (cleat#5322). `new ReplayRecorder()` is the TypeScript form of Go's `EnableReplay` / `StartReplay` /
// `AssertReplayDivergence` (cleat/cleattest/cleattest.go:837-870): `enableReplay()`, `run(...)` the workflow, `startReplay()`,
// `run(...)` it again, `assertReplayDivergence(0)`. A run with a changed argument or an added call is a divergence. Claims
// below are READ from cmd/cleat-ts-run/replay.go and pinned by testing.test.ts.
//
//   * WHAT IS RECORDED: the durable calls (`ctx.call` and the retry, heartbeat and intent forms) under Go's key
//     `DurableCall|<service>|<operation>|<request>`, and the scripted fetch under `Fetch|<method>|<url>|<headersJSON>|<body>`
//     (Go has no fetch family). `send` and `scheduleInvoke` reach the same seam from goroutines the engine does not join: they
//     are recorded only if their goroutine got there before the run returned, and under `DurableCall|...`, where Go has
//     separate `DurableSend|` and `ScheduleInvoke|` families. A workflow that uses them gets timing-dependent records, and a
//     recorded send can answer a durable call with the same service, operation and request.
//   * WHAT IS NOT: sleep, now, random, version, uuid, defer, continue-as-new and side effects (the engine answers them itself,
//     with no runner object on the path); signals, children, promises and locks (they reach the runner as engine store methods,
//     not one per host call); and a scripted plugin call (out of scope). A change in any of them is NOT a divergence here.
//   * THE KEY IS THE RAW REQUEST TEXT, as the guest serialised it, not a canonical form: object keys keep their insertion
//     order, `1.0` is written `1`, `undefined` is dropped. A re-run of the same workflow with the same input builds the same
//     text. Fields are joined with an unescaped `|`, as in Go, so two different calls can share a key.
//   * RULES, all Go's: a hit returns the recorded result or error WITHOUT consulting the script (a hit leaves no
//     `extras.fetchRequests` row); a miss counts one divergence and runs live; a record is never consumed; order is not checked;
//     for the same key the recorded result wins; an error is recorded too.
//   * DIFFERENCES FROM GO (also in DIVERGENCES.md H3): the history is JSON that crosses a process boundary, so a recorded
//     error replays as a plain error with the same TEXT, not the same type; `assertReplayDivergence` refuses before
//     `startReplay()` (Go's passes a 0 there, which measured nothing); the divergence accumulates over the `run()`s since
//     `startReplay()`; a recorded or replayed fetch NEEDS a `scripts.fetch` (without one the engine refuses the fetch before
//     any Fetcher, so nothing could be recorded or checked, and the run is `Unmeasured` rather than a false 0).

import { AssertionError } from "node:assert";
import { execFileSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

export interface WorkflowEvent {
  step: number;
  type: string;
  service?: string;
  operation?: string;
  stateKey?: string;
  error?: string;
}

export interface WorkflowRun {
  /** Whether the workflow itself succeeded. A workflow that threw is `ok: false` with `error` set. */
  ok: boolean;
  entry: string;
  /** The guest's result, parsed from the JSON text it returned. Absent when the run suspended. */
  result?: unknown;
  /** The result exactly as the guest produced it, for a test that cares about byte form. */
  resultText?: string;
  suspended: boolean;
  suspendReason?: string;
  queryState?: Record<string, string>;
  events: WorkflowEvent[];
  error?: string;
  /**
   * True when the run supplied no scripted answers, so every durable call returned ``{}`` unread. A test that cares
   * whether the calls were exercised should assert this is absent (cleat#3828).
   */
  stubbedCalls?: boolean;
  /**
   * The promise names the workflow CREATED, in order, as the store saw them. Deliberately not derived from the
   * workflow's own result: a test asserting only on `result` can pass without the store ever being touched, which is
   * the same hole `stubbedCalls` closes for calls (cleat#3828).
   */
  promises?: string[];
  /** The signal names the workflow CONSUMED, in order, as the store saw them. */
  signalsConsumed?: string[];
  /** The child workflow names the run STARTED, in order, as the store saw them. */
  childrenStarted?: string[];
  /**
   * Whatever a REGISTERED store reported, keyed by that store. The generic counterpart of `promises`,
   * `signalsConsumed` and `childrenStarted`: a new store puts its observation here and needs no change to
   * this interface (cleat#3827 F1).
   */
  extras?: Record<string, unknown>;
  /**
   * What a `record` run recorded, in order (cleat#5322). Present only on a recording run: `[]` is a workflow that made no
   * recorded call, and absent is a run that was not recording. Use `ReplayRecorder` rather than reading this.
   */
  hostCalls?: HostCallRecord[];
  /** What a `replay` run counted: the calls with no recorded counterpart. Present only on a replay run. */
  replayDivergence?: number;
}

/**
 * One recorded host call: Go's `cleattest.RecordedCall` with the error as text, because the history crosses a process
 * boundary as JSON (cleat#5322). `key` is the whole matching key, `function` its family.
 */
export interface HostCallRecord {
  function: string;
  key: string;
  response: string;
  error?: string;
}

/** What a durable call returns, keyed by `"<service>/<operation>"`. A value is the JSON text the guest receives. */
export type HostAnswers = Record<string, string>;

export interface RunOptions {
  /**
   * Scripted answers for durable calls.
   *
   * WITHOUT THIS, EVERY CALL RETURNS ``{}`` AND NOBODY SEES IT. With it, a call the script does not name refuses with
   * an error that quotes the missing key, because a workflow passing on an empty object it never chose is the failure
   * this option exists to prevent.
   */
  answers?: HostAnswers;

  /**
   * Promise outlets, keyed by the NAME the workflow creates the promise under. A promise whose name appears here is
   * settled with that value at the moment it is created, standing in for the other run that would have settled it.
   *
   * WITHOUT THIS, EVERY PROMISE STAYS PENDING and a workflow awaiting one SUSPENDS -- it does not fail, and it does
   * not quietly get `{}`. That is the property a test relies on in both directions: script the name to let the workflow
   * finish, leave it out to assert that it parks.
   */
  promises?: Record<string, unknown>;

  /** Promise outlets that REJECT, keyed the same way. A name in both this and `promises` is a broken fixture and fails. */
  promiseRejects?: Record<string, string>;

  /**
   * Signals delivered BEFORE the run starts, oldest first per name, standing in for a caller that signalled first.
   *
   * There is no "deliver a signal later" here: this process runs one segment and exits, so a signal a workflow waits
   * for after the queue is empty suspends. Delivering mid-run is resume support, which is a different change.
   */
  signals?: Record<string, unknown[]>;

  /**
   * Child workflow outcomes, keyed by the NAME the parent starts the child under. A child is reported as having finished
   * before the run began, so the parent never waits.
   *
   * `{ result: <value> }` is a child that succeeded; `{ error: "<message>" }` is one that FAILED, which is a different
   * thing and the reason this accepts both -- a harness that could only script success would leave the parent's error
   * path untested by construction. A name that is absent leaves the child RUNNING, so the parent suspends.
   */
  children?: Record<string, { result?: unknown; error?: string }>;

  /**
   * Fixtures for stores registered in `cleat-ts-run`, keyed by the store's `-script` name. Each is written
   * to its own temp file and passed as `-script <name>=<file>`, so adding a store is one entry here and no
   * new field on this interface.
   *
   * A NAME THAT IS NOT REGISTERED FAILS THE RUN rather than being ignored: a typo would otherwise configure
   * nothing, and for the update store that means the engine reports no pending update and a test passes
   * having delivered nothing (cleat#3827 F1).
   *
   * ONE LINE PER GROUP, so ten groups can add their name in parallel without touching the same line:
   *   updates    group A   in-memory UpdateStore. Fixture: [{ name, payload? }], pending from the start, delivered oldest first.
   *                         Reported in `extras.updates`: { completed: [{ name, requestId, result?, error? }], pending, settled }
   *   signals    group B   the existing -signals queue; `extras.signalsSent` is what the run sent (`signalWorkflow`)
   *   children   group C   no store of its own: the `children` field above scripts the child store these calls read
   *   detached   group D   no store of its own: a detached start goes through the same child store a child does (engine/children.go), and nothing waits for the run it mints
   *   locks      group E   ConcurrencyKeyStore; WITHOUT a locks script every acquire answers false (no store at all)
   *   schedules  group F   NO store: the cron calls need a workflow store the harness does not have, so they answer "no workflow store"
   *   continuation group G   NO store: a continuation ends the segment, reported as a suspension with reason continue_as_new (NOT `continue`: a Rust keyword)
   *   calls      group H   no store of its own: the durable calls are scripted through `answers` above, and an unscripted one is refused
   *   plugins    group I   scripted PluginRegistry. Fixture: { "plugin/function": { result | error | chunks } }, exactly one of the three; `extras.pluginCalls` is what reached it
   *   utilities  group J   scripted Fetcher. Fixture: { "METHOD url": { status | error, headers?, body? } }; `extras.fetchRequests` is what it was asked. WITHOUT a fetch script every fetch is refused
   */
  scripts?: Record<string, unknown>;

  /**
   * Record every durable call and scripted fetch of this run into the result's `hostCalls` (cleat#5322). Prefer
   * `ReplayRecorder`, which carries the recording from one run to the next. Not with `replay`.
   */
  record?: boolean;

  /** Replay against a recording (a `hostCalls` array); the result's `replayDivergence` counts the calls it lacks. */
  replay?: HostCallRecord[];
}

/** A failure of the HARNESS, not of the workflow under test. Never assert on this as if it were a result. */
export class Unmeasured extends Error {}

/** Serialise each value once: the runner takes JSON text per key, and a caller should not have to do this by hand. */
function stringifyValues(values: Record<string, unknown>): Record<string, string> {
  const out: Record<string, string> = {};
  for (const [key, value] of Object.entries(values)) out[key] = JSON.stringify(value);
  return out;
}

function runnerPath(): string {
  const fromEnv = process.env.CLEAT_TS_RUN;
  if (fromEnv && fromEnv !== "") return fromEnv;
  return "cleat-ts-run"; // PATH; the TypeScript CI jobs and the package's own test put it there
}

/**
 * Run `entry` from a built module with `input`, and return what happened.
 *
 * Throws `Unmeasured` when the runner could not look (exit 2, or no binary): that is the harness failing, and a test
 * that treated it as a workflow failure would be reporting the wrong cause.
 */
export function runWorkflow(modulePath: string, entry: string, input: unknown = {}, options: RunOptions = {}): WorkflowRun {
  const args = ["-module", modulePath, "-entry", entry, "-input", JSON.stringify(input)];
  // Temp files rather than flag values: each script is JSON, and quoting arbitrary JSON through argv on every platform
  // is a class of bug this does not need to have.
  //
  // Every directory is removed in the `finally` below. A test file that runs a dozen runs would otherwise leave a dozen
  // directories in the temp area per execution, and on a CI runner that accumulates across a matrix.
  const scripts: string[] = [];
  const writeScript = (name: string, value: unknown, flag: string): void => {
    const dir = mkdtempSync(join(tmpdir(), `cleat-ts-${name}-`));
    scripts.push(dir);
    const file = join(dir, `${name}.json`);
    // Values are JSON TEXT on the Go side, so each is stringified HERE rather than there: the harness is JavaScript, and
    // a caller passing an object should not have to serialise it by hand for one argument and not the others.
    writeFileSync(file, JSON.stringify(value), "utf8");
    args.push(flag, file);
  };
  if (options.record && options.replay) {
    throw new Error("runWorkflow: `record` and `replay` are exclusive: one run is the recording or the replay");
  }
  if (options.record) {
    args.push("-record");
  }
  if (options.replay) {
    writeScript("replay", options.replay, "-replay");
  }
  if (options.answers) {
    writeScript("answers", options.answers, "-answers");
  }
  if (options.promises) {
    writeScript("promises", stringifyValues(options.promises), "-promises");
  }
  if (options.promiseRejects) {
    writeScript("promise-rejects", options.promiseRejects, "-promise-rejects");
  }
  if (options.signals) {
    writeScript("signals", options.signals, "-signals");
  }
  if (options.children) {
    writeScript("children", options.children, "-children");
  }
  // The generic path. Each store's fixture is its own file, and the flag repeats: `-script name=file`.
  if (options.scripts) {
    for (const [name, value] of Object.entries(options.scripts)) {
      const dir = mkdtempSync(join(tmpdir(), `cleat-ts-script-${name}-`));
      scripts.push(dir);
      const file = join(dir, `${name}.json`);
      writeFileSync(file, JSON.stringify(value), "utf8");
      args.push("-script", `${name}=${file}`);
    }
  }
  let stdout: string;
  try {
    stdout = execFileSync(runnerPath(), args, {
      encoding: "utf8",
      stdio: ["ignore", "pipe", "pipe"],
      // Node's default is 1 MiB, and a recording grows with the run: an overflow would surface as ENOBUFS and be reported as an
      // Unmeasured run for a reason that has nothing to do with the workflow.
      maxBuffer: 64 * 1024 * 1024,
    });
  } catch (e) {
    const err = e as { status?: number; stdout?: string; stderr?: string; message?: string };
    if (err.status === 2) {
      throw new Unmeasured(`cleat-ts-run could not run the module: ${(err.stderr ?? "").trim() || err.message}`);
    }
    if (typeof err.status !== "number") {
      // No process at all: the binary was not found. That is the harness, not the workflow.
      throw new Unmeasured(`could not execute cleat-ts-run (${err.message}); set CLEAT_TS_RUN or put it on PATH`);
    }
    if (err.status !== 1) {
      // Only 1 means the WORKFLOW failed. Anything else -- a signal, a crash, an exit code the runner does not document
      // -- is the harness failing, and reporting it as a workflow failure would send the reader to the wrong file.
      throw new Unmeasured(`cleat-ts-run exited ${err.status}, which is not one of its documented outcomes (0 ran, 1 workflow failed, 2 unmeasured)`);
    }
    // Exit 1 is the workflow failing, and the envelope on stdout says how.
    stdout = err.stdout ?? "";
  } finally {
    // Every path out of the block above, including the throws for Unmeasured: the scripts have been handed to the
    // runner by then, and nothing needs them afterwards.
    for (const dir of scripts) rmSync(dir, { recursive: true, force: true });
  }
  let raw: WorkflowRun;
  try {
    raw = JSON.parse(stdout) as WorkflowRun;
  } catch {
    throw new Unmeasured(`cleat-ts-run printed something that is not the JSON envelope: ${stdout.slice(0, 300)}`);
  }
  if (raw.result !== undefined) {
    raw.resultText = raw.result as unknown as string;
    try {
      raw.result = JSON.parse(raw.result as unknown as string);
    } catch {
      // A result that is not JSON text stays as the string the guest returned.
    }
  }
  return raw;
}

/**
 * `runWorkflow` plus the assertion that it ran at all: returns the run when `ok`, throws with the workflow's own error
 * when not, and never swallows an Unmeasured. A test that wants to assert a FAILING workflow calls `runWorkflow`.
 */
export function runWorkflowOrFail(modulePath: string, entry: string, input: unknown = {}, options: RunOptions = {}): WorkflowRun {
  const run = runWorkflow(modulePath, entry, input, options);
  if (!run.ok) throw new Error(`the workflow failed: ${run.error ?? "(no error text)"}`);
  return run;
}

/**
 * Record a run and replay it, counting what changed (cleat#5322): the TypeScript form of Go's `EnableReplay`,
 * `StartReplay` and `AssertReplayDivergence`. See the header of this file for what is recorded, the key, and the rules.
 *
 *     const r = new ReplayRecorder();
 *     r.enableReplay();
 *     r.run(module, "checkout", input, { answers });          // recorded
 *     r.startReplay();
 *     r.run(module, "checkout", input, { answers });          // replayed
 *     r.assertReplayDivergence(0);
 *
 * The history lives in this object; each `cleat-ts-run` process is stateless and is handed it as a file. `reset()` clears it.
 */
export class ReplayRecorder {
  private history: HostCallRecord[] = [];
  private enabled = false;
  private recording = false;
  private divergence = 0;

  /** Start recording (Go: `EnableReplay`). Keeps any history already recorded. */
  enableReplay(): void {
    this.enabled = true;
    this.recording = true;
  }

  /** Switch from recording to replay (Go: `StartReplay`): zero the divergence count, keep the history. */
  startReplay(): void {
    this.recording = false;
    this.divergence = 0;
  }

  /** Clear the history and the phase (Go: `Reset`'s replay fields). */
  reset(): void {
    this.history = [];
    this.enabled = false;
    this.recording = false;
    this.divergence = 0;
  }

  /**
   * `runWorkflow`, recorded or replayed according to the phase. Before `enableReplay()` it is a plain `runWorkflow`.
   * Throws `Unmeasured` when the runner did not return the field this phase needs, rather than treating it as nothing
   * recorded or no divergence.
   */
  run(modulePath: string, entry: string, input: unknown = {}, options: RunOptions = {}): WorkflowRun {
    if (options.record || options.replay) {
      throw new Error("ReplayRecorder.run sets `record` and `replay` itself: do not pass them");
    }
    if (!this.enabled) return runWorkflow(modulePath, entry, input, options);
    if (this.recording) {
      const run = runWorkflow(modulePath, entry, input, { ...options, record: true });
      if (!Array.isArray(run.hostCalls)) {
        throw new Unmeasured("cleat-ts-run returned no `hostCalls` array for a -record run, so nothing was recorded");
      }
      this.history.push(...run.hostCalls);
      return run;
    }
    const run = runWorkflow(modulePath, entry, input, { ...options, replay: this.history });
    if (typeof run.replayDivergence !== "number") {
      throw new Unmeasured("cleat-ts-run returned no `replayDivergence` for a -replay run, so nothing was checked");
    }
    this.divergence += run.replayDivergence;
    return run;
  }

  /**
   * Fail unless exactly `expected` calls had no recorded counterpart since `startReplay()` (Go:
   * `AssertReplayDivergence`). Unlike Go it refuses outside the replay phase, because a 0 asserted there measures nothing.
   */
  assertReplayDivergence(expected: number): void {
    if (!this.enabled) {
      throw new AssertionError({ message: "ReplayRecorder: enableReplay() has not been called, so no call was recorded or checked" });
    }
    if (this.recording) {
      throw new AssertionError({ message: "ReplayRecorder: startReplay() has not been called since enableReplay(), so no call was checked" });
    }
    if (this.divergence !== expected) {
      throw new AssertionError({
        message: `ReplayRecorder: expected replay divergence count ${expected}, got ${this.divergence}`,
        actual: this.divergence,
        expected,
        operator: "===",
      });
    }
  }
}
