// The TypeScript script guest of the cross-SDK host-call conformance suite (cleat#4193,
// docs/design/cross-sdk-conformance.md sections 5.2 and 5.4). One entry, `run`, interprets a JSON step list; each step is looked
// up in a dispatch table of the SDK's real public bindings, run, and mapped onto the closed outcome vocabulary of section 3.4.
// The input is the step list and nothing else: no `want` crosses into the guest, so an outcome cannot be shaped to fit an
// expectation.
//
//     input:  {"nonce": "<run nonce>", "noBrackets": false, "steps": [{"op": "<name>", "args": {...}, "body": [...]}, ...]}
//     output: {"outcomes": [<outcome>, ...]}   one per top-level step, written only when the run completes
//
// Every step is bracketed through the SDK's log binding with `cleat-hostcalls/<nonce>/open/<path>` and `.../close/<path>`, and
// the script ends with `.../return`, so the runner can tell which host calls a step's own binding made (section 5.4).
// `noBrackets` suppresses every bracket and is the self-test's known-negative only: the runner never sets it for a real case.
//
// The arms call the SDK's public `Ctx` members by their TypeScript names (`ctx.workflowId()`, `ctx.sideEffect(...)`, ...); the
// op table in tests/hostcalls/runner/optable.go records the same names and a test reads this file against it.
//
// There is deliberately NO arm for an op when no public member dispatches that op's own identity with the case's arguments:
// child_workflow, await_child, poll_update, complete_update, interrupt_requested and defer_phase. `ctx.child` starts a child AND awaits it,
// `dispatchUpdates` polls AND completes, the plugin's interrupt handler polls the interrupt flag without any `__cleat_*` global, and the
// defer-phase flag is the SDK's own drain bracket, so an arm through one of them would dispatch more than the identity under test: a
// fabricated `ok`, not a conformance result. The step reports `unsupported`, which the leg accepts only for an identity the inventory
// declares in `expected_unsupported`, each now a `permanent:` record naming the intended path (cleat#5200, #5201, #5239).
// `random` has an arm since cleat#5219: `ctx.random()` answers a `bigint`, and a bigint cannot cross `JSON.stringify`, so the arm emits it
// as a number. The result passes through the host's canonical JSON, so the leg sees a number whatever the SDK's type; the exactness of the
// bigint is pinned by tests/typescript/typescript_random_test.go. A string would be emitted quoted, and the `u64` shape refuses it.
//
// ARGUMENTS. A member that takes text gets the case's text unchanged (`callRaw`, `canonical`, `jsonParse`). A member that takes an
// `unknown` the SDK would encode and accepts a `rawText` gets `rawText(text)`: the case's text unchanged, as Go sends it (cleat#5241,
// cleat#5218). A member that takes a value and no raw text gets `value(text)`: the text parsed as JSON when it is JSON, else the string
// itself. A re-encode that changes the bytes the case named (`ok` becoming `"ok"`) is a departure the leg measures; it is never patched here.
//
// STOPS. The guest never catches a stop. A suspension never settles a promise, so the awaiting step simply never returns and no
// outcome or close bracket is written. In a HOST drain (a defer body running after a stop) `settle` rejects with a SuspendSignal
// instead; that is the one Error subclass that is not the SDK's CleatError, and it is rethrown, never reported as `raised`.
import { CleatError, rawText, workflow } from "@cleat/ts";
import type { Ctx } from "@cleat/ts";

type Json = unknown;
type Args = Record<string, Json>;
type Step = { op?: string; args?: Args; body?: Step[] };
type Outcome = { kind: string; value?: Json; empty?: boolean; code?: number; retryable?: boolean; text?: string; path?: string; op?: string };
type State = { nonce: string; brackets: boolean; outcomes: Record<string, Outcome> };

function bracket(ctx: Ctx, st: State, what: string): void {
  if (st.brackets) ctx.log("cleat-hostcalls/" + st.nonce + "/" + what);
}

async function runBody(ctx: Ctx, st: State, steps: Step[], prefix: string): Promise<void> {
  for (let i = 0; i < steps.length; i++) await runStep(ctx, st, steps[i], prefix + i);
}

// The error classes that become `raised`: the SDK's CleatError (with its `code` and `retryable` when it has them) and the
// standard-prototype errors its argument checks and `canonical` throw. Anything else (SuspendSignal, which index.ts does not export) is a stop and unwinds.
const RAISED_PROTOTYPES: object[] = [Error.prototype, TypeError.prototype, RangeError.prototype, SyntaxError.prototype];

async function runStep(ctx: Ctx, st: State, step: Step, path: string): Promise<Outcome> {
  bracket(ctx, st, "open/" + path);
  let outcome: Outcome;
  try {
    outcome = await dispatch(ctx, st, step, path);
  } catch (e) {
    if (!(e instanceof CleatError) && !(e instanceof Error && RAISED_PROTOTYPES.includes(Object.getPrototypeOf(e)))) throw e;
    outcome = { kind: "raised", text: (e as Error).message };
    // The SDK's public error exposes `code` and `retryable` when the host classified the failure (cleat#5196), and the outcome
    // carries exactly what the error exposes: no code for a standard-prototype error or a text-only CleatError.
    if (e instanceof CleatError && e.code !== undefined) {
      outcome.code = e.code;
      outcome.retryable = e.retryable;
    }
  }
  outcome.path = path;
  outcome.op = step.op ?? "";
  st.outcomes[path] = outcome;
  bracket(ctx, st, "close/" + path);
  return outcome;
}

// One argument: a literal, or the `value` of an earlier step's `ok` outcome for {"$from": "<path>"}. A reference to anything
// but an `ok` raises the design's text; the runner turns that text into UNMEASURED (section 3.3).
function arg(st: State, step: Step, name: string): Json {
  const args = step.args ?? {};
  if (!(name in args)) return undefined;
  const raw = args[name];
  if (raw !== null && typeof raw === "object" && !Array.isArray(raw) && "$from" in (raw as object)) {
    const from = String((raw as Args)["$from"]);
    const prior = st.outcomes[from];
    if (prior === undefined || prior.kind !== "ok") throw new Error("cleat-hostcalls: $from " + from + " is not ok");
    return prior.value;
  }
  return raw;
}

function str(st: State, step: Step, name: string, dflt: string): string {
  const raw = arg(st, step, name);
  if (raw === undefined || raw === null) return dflt;
  return typeof raw === "string" ? raw : JSON.stringify(raw);
}

// A number argument. A literal that is not a finite number is the CASE's mistake, not an SDK result: a NaN passed on would read as an SDK
// departure. It throws a URIError, which is outside RAISED_PROTOTYPES, so the run fails loudly (the tuple is never a pass) instead of being
// reported as `raised`. `str` coerces on purpose (a non-text literal is passed as its JSON text); `int` has nothing to coerce a word into.
function int(st: State, step: Step, name: string, dflt: number): number {
  const raw = arg(st, step, name);
  if (raw === undefined || raw === null) return dflt;
  const n = Number(raw);
  if (!Number.isFinite(n)) throw new URIError("cleat-hostcalls: argument " + name + " is not a finite number");
  return n;
}

// A wait's timeout. A count above what a number holds exactly crosses as a bigint, which is how the SDK states the host's largest
// (9223372036854775807 ms, cleat#5214); a smaller one stays a number. `n` is finite (from `int`), so `BigInt` cannot throw. The case's
// 9223372036854775807 reaches here as the double 2^63, which the SDK reads as "at or above the host's largest".
function timeout(st: State, step: Step, name: string, dflt: number): number | bigint {
  const n = int(st, step, name, dflt);
  return Math.abs(n) > Number.MAX_SAFE_INTEGER ? BigInt(n) : n;
}

function strings(st: State, step: Step, name: string): string[] {
  const raw = arg(st, step, name);
  return Array.isArray(raw) ? raw.map((x) => String(x)) : [];
}

// A text as the value an `unknown` parameter takes: JSON text is parsed (so `{}` crosses as `{}`), anything else stays a string.
function value(text: string): Json {
  try {
    return JSON.parse(text);
  } catch {
    return text;
  }
}

const ok = (v?: Json): Outcome => (v === undefined ? { kind: "ok" } : { kind: "ok", value: v });
const okText = (v: string): Outcome => ({ kind: "ok", value: v, empty: v === "" });
const num = (v: number): Outcome => ({ kind: "ok", value: v });

// A document with its empty fields omitted, so every script guest states the same JSON for a result the SDK leaves empty.
function document(fields: Record<string, Json>): Record<string, Json> {
  const out: Record<string, Json> = {};
  for (const [k, v] of Object.entries(fields)) if (v !== "" && v !== undefined) out[k] = v;
  return out;
}

// The scope as the design states it. The SDK's field names are camelCase; the values are the SDK's own.
const scope = (s: { objectType: string; instanceKey: string }): Outcome => ok({ object_type: s.objectType, instance_key: s.instanceKey });

async function dispatch(ctx: Ctx, st: State, step: Step, path: string): Promise<Outcome> {
  const op = step.op ?? "";
  switch (op) {
    case "log":
      ctx.log(str(st, step, "message", ""));
      return ok();
    case "now":
      return num(ctx.now());
    case "version":
      return num(ctx.version());
    case "min_version":
      return num(ctx.minVersion());
    case "workflow_id":
      return okText(ctx.workflowId());
    case "run_id":
      return okText(ctx.runId());
    case "get_scope":
      return scope(ctx.getScope());
    case "uuid":
      return okText(ctx.uuid(str(st, step, "seed", "")));
    case "json_parse":
      return ok(ctx.jsonParse(str(st, step, "input", "")));
    case "fetch": {
      // `fetch` answers the host's reply document parsed, not re-shaped (utilities.ts: `parseJSON(answer) as FetchResult`), so the case's value is the document itself.
      // The case names the request headers as JSON text; the member takes the map.
      const headers = value(str(st, step, "headers", ""));
      return ok(
        ctx.fetch(str(st, step, "url", ""), {
          method: str(st, step, "method", ""),
          headers: typeof headers === "object" && headers !== null && !Array.isArray(headers) ? (headers as Record<string, string>) : undefined,
          body: str(st, step, "body", ""),
        }),
      );
    }
    case "json_stringify":
      // The host's canonical text, decoded: the case reads the document, not the bytes.
      return ok(value(ctx.canonical(str(st, step, "input", ""))));
    case "poll_cancellation": {
      const c = ctx.cancellation();
      return c.cancelled ? okText(c.reason) : { kind: "not_found" };
    }
    case "poll_signal": {
      const payload = await ctx.pollSignal(str(st, step, "name", ""));
      return payload === undefined ? { kind: "not_found" } : { kind: "ok", value: payload, empty: payload === "" };
    }
    case "poll_child": {
      // The SDK's snapshot names pending / fulfilled / rejected; the design's poll names running / completed / failed. The result is the
      // host's text (`valueText`), which Go and Python return; `value` is the SDK's decoded form of it (cleat#5211).
      const snap = await ctx.pollChild(str(st, step, "run_id", ""));
      if (snap.status === "pending") return ok({ status: "running" });
      // cleat#5227: a failed child is an answer with the child's error beside the status, as every guest states it; `reason` is the SDK's own
      // CleatError, built from the host's message.
      if (snap.status === "rejected") return ok(document({ status: "failed", error: snap.reason.message }));
      return ok(document({ status: "completed", result: snap.valueText }));
    }
    case "side_effect_recorded": {
      // The op under test is the lookup `sideEffect` makes first (cleat#4113); the closure's value is only what a fresh run records.
      const v = str(st, step, "value", "v");
      const got = await ctx.sideEffect(() => v);
      return { kind: "ok", value: got, empty: got === "" };
    }
    case "side_effect":
      // The op under test is the direct write (cleat#5243): no lookup, so on a replay the write is dispatched inside this step's brackets and
      // the host answers the recorded text whatever is passed. `ctx.sideEffectWrite` is the public member that dispatches only that.
      return okText(await ctx.sideEffectWrite(str(st, step, "value", "v")));
    case "random": {
      const r = ctx.random();
      // A bigint is emitted as a number. A non-bigint (a string, from a regression) is emitted as it is: quoted, which the `u64` shape refuses.
      return typeof r === "bigint" ? num(Number(r)) : ok(r);
    }
    case "call":
    case "service":
      return ok(await ctx.callRaw(str(st, step, "svc", "svc"), str(st, step, "operation", "op"), str(st, step, "request", "{}")));
    case "call_retry": {
      const nonRetryable = str(st, step, "non_retryable_errors", "");
      const policy = {
        maxAttempts: int(st, step, "max_attempts", 3),
        initialIntervalMs: int(st, step, "initial_interval_ms", 1000),
        backoffCoefficient: int(st, step, "backoff_coefficient_100x", 200) / 100,
        maxIntervalMs: int(st, step, "max_interval_ms", 30000),
        nonRetryableErrors: nonRetryable === "" ? [] : nonRetryable.split(","),
      };
      return ok(await ctx.callRetry(str(st, step, "svc", "svc"), str(st, step, "operation", "op"), rawText(str(st, step, "request", "{}")), policy));
    }
    case "call_heartbeat":
      return ok(
        await ctx.callHeartbeat(str(st, step, "svc", "svc"), str(st, step, "operation", "op"), rawText(str(st, step, "request", "{}")), int(st, step, "heartbeat_interval_ms", 1000)),
      );
    case "send":
      await ctx.send(str(st, step, "svc", "svc"), str(st, step, "operation", "op"), rawText(str(st, step, "request", "{}")));
      return ok();
    case "schedule_invoke":
      await ctx.scheduleInvoke(str(st, step, "svc", "svc"), str(st, step, "operation", "op"), int(st, step, "delay_ms", 0), rawText(str(st, step, "request", "{}")));
      return ok();
    case "signal":
      await ctx.signalWorkflow(str(st, step, "target", ""), str(st, step, "signal_name", ""), rawText(str(st, step, "payload", "{}")));
      return ok();
    case "child_workflow_with_options":
      return okText(
        await ctx.startChildWithOptions(str(st, step, "name", ""), rawText(str(st, step, "input", "{}")), {
          version: int(st, step, "version", 0),
          priority: int(st, step, "priority", 0),
        }),
      );
    case "run_detached":
      await ctx.runDetached(str(st, step, "name", ""), rawText(str(st, step, "input", "{}")));
      return ok();
    case "start_detached":
      return okText(await ctx.startDetached(str(st, step, "name", ""), rawText(str(st, step, "input", "{}"))));
    case "create_promise":
      // The SDK's createPromise takes a name only, so a case's `ttl_ms` cannot be passed; any effect of that is measured.
      return okText(await ctx.createPromise(str(st, step, "name", "")));
    case "resolve_promise":
      await ctx.resolvePromise(str(st, step, "id", ""), rawText(str(st, step, "value", "")));
      return ok();
    case "reject_promise":
      await ctx.rejectPromise(str(st, step, "id", ""), str(st, step, "error", ""));
      return ok();
    case "cron_create":
      // The four arguments are the call's replay identity as well as its parameters: each is passed as the case names it.
      return okText(
        await ctx.scheduleCron(str(st, step, "name", ""), str(st, step, "expr", ""), {
          timezone: str(st, step, "tz", ""),
          input: rawText(str(st, step, "input", "{}")),
        }),
      );
    case "cron_delete":
      await ctx.deleteCron(str(st, step, "id", ""));
      return ok();
    case "cron_list": {
      // The SDK renames the host's snake_case fields to camelCase; the arm renames them back and passes `inputText`, the host's own text
      // for `input` (`input` is the decoded form, cleat#5211), on.
      const crons = await ctx.listCrons();
      return ok(
        crons.map((c) => ({
          schedule_id: c.scheduleId,
          workflow_name: c.workflowName,
          cron_expr: c.cronExpr,
          timezone: c.timezone,
          input: c.inputText,
          enabled: c.enabled,
        })),
      );
    }
    case "plugin_call":
      return ok(await ctx.pluginCall(str(st, step, "plugin", ""), str(st, step, "function", ""), rawText(str(st, step, "input", ""))));
    case "plugin_call_streaming":
      return ok(await ctx.pluginCallStreaming(str(st, step, "plugin", ""), str(st, step, "function", ""), rawText(str(st, step, "input", ""))));
    case "sleep":
      await ctx.sleep(int(st, step, "duration_ms", 0));
      return ok();
    case "await_signals": {
      const got = await ctx.waitForSignal(strings(st, step, "names"), timeout(st, step, "timeout_ms", 0));
      if (got.timedOut) return { kind: "timed_out" };
      return ok(document({ name: got.name, payload: got.payloadText }));
    }
    case "await_all_children": {
      // The SDK hands back an Error where the host's rows carry text: `valueText` is the document's `result` (the host's own text, as
      // Go and Python return it, cleat#5211) and `reason.message` its `error`.
      const rows = await ctx.awaitAll(strings(st, step, "run_ids"));
      return ok(
        rows.map((r) => (r.status === "fulfilled" ? document({ run_id: r.runId, result: r.valueText }) : document({ run_id: r.runId, error: r.reason.message }))),
      );
    }
    case "await_any_child": {
      try {
        const won = await ctx.awaitAny(strings(st, step, "run_ids"));
        return ok(document({ run_id: won.runId, result: won.valueText }));
      } catch (e) {
        // cleat#5227: a failed WINNER is an answer, not a host error. The SDK rejects it with the child's own error tagged with the child it
        // came from (`childRunId`, groups/children.ts `tag`); a host error is untagged and stays a raise.
        const runId = (e as { childRunId?: unknown }).childRunId;
        if (e instanceof Error && typeof runId === "string") return ok(document({ run_id: runId, error: e.message }));
        throw e;
      }
    }
    case "await_promise": {
      const got = await ctx.awaitPromise(str(st, step, "promise_id", ""), timeout(st, step, "timeout_ms", 0));
      if (got.timedOut) return { kind: "timed_out" };
      return ok({ result: got.valueText });
    }
    case "continue_as_new":
      // The call returns, as Go's and Python's do (cleat#5212): the `ok` is written and the step's close bracket reached, and the run
      // suspends with `continue_as_new` on the host's next call that the host refuses.
      await ctx.continueAsNew(value(str(st, step, "input", "{}")));
      return ok();
    case "continue_as_new_versioned":
      await ctx.continueAsNew(value(str(st, step, "input", "{}")), { version: int(st, step, "new_version", 0) });
      return ok();
    case "set_scope":
      // The previous scope is the host's own text (`text`: `""` or `vo:<type>:<key>:`), as Go and Python return it (cleat#5211).
      return okText((await ctx.setScope(str(st, step, "object_type", ""), str(st, step, "instance_key", ""))).text);
    case "acquire_lock":
      return ok(await ctx.acquireLock(str(st, step, "key", ""), int(st, step, "ttl_ms", 60000)));
    case "release_lock":
      await ctx.releaseLock(str(st, step, "key", ""));
      return ok();
    case "set_query_state":
      ctx.setQueryState(str(st, step, "key", ""), str(st, step, "value", ""));
      return ok();
    case "register_update_handler":
      // The host sees only the name; the handler is guest memory. This one answers no result.
      await ctx.registerUpdateHandler(str(st, step, "name", ""), () => null);
      return ok();
    case "defer": {
      const body = step.body ?? [];
      // The id the host minted for the registration, as Go and Python return it (cleat#5213).
      return okText(await ctx.defer(() => runBody(ctx, st, body, path + "."), "hostcalls"));
    }
  }
  if (op.trim() === "") throw new Error("hostcallsscript: step has no op");
  return { kind: "unsupported" };
}

export const run = workflow(async (ctx: Ctx, input: { nonce: string; noBrackets?: boolean; steps: Step[] }) => {
  const st: State = { nonce: input.nonce, brackets: !input.noBrackets, outcomes: {} };
  // runStep settles every step's outcome and both of its brackets; a stop never settles, so no outcome list is written for it.
  const outcomes: Outcome[] = [];
  for (let i = 0; i < input.steps.length; i++) outcomes.push(await runStep(ctx, st, input.steps[i], String(i)));
  bracket(ctx, st, "return");
  return { outcomes };
});
