import { workflow } from "@cleat/ts";

// cleat#4539, the TypeScript half: an update that arrives while the workflow waits in `waitForEvent`. The fixture mirrors
// testdata/updatewaitforevent/main.go (the Go guest of the engine's own end-to-end tests): it registers an update handler
// that counts the updates it applied, then waits for an event through the claim-shaped function claimplug/claim.
//
// The ABI entry is update_during_wait_for_event; the input's `mode` picks one of four bodies:
//   ""         ctx.waitForEvent, then a dispatch point after it.
//   "old"      the same wait through the RAW old binding, __cleat_wait_for_event, which the host never interrupts. A control.
//   "late"     a raw call of the new binding AFTER a call that suspended the segment (README convention 3).
//   "sametick" ctx.waitForEvent NOT awaited, and a host call in the same tick as it. See
//              TestTypeScriptAHostCallInTheSameTickAsAnInterruptedWaitForEventDoesNotDiverge.
//   "gap"      two updates pending at once; while the first one's drain runs, a second ctx.waitForEvent and a ctx.pluginCall are
//              started in the same tick, in the gap after the first update's completion and before the drain's next poll (input
//              `gapTicks` microtask hops after the handler returns). The two waits pass different inputs, {w:"main"} and {w:"gap"}, so
//              a recorded claimplug row says which wait made it (the claim function ignores its input); the gap wait's timeout is the
//              input's `gapTimeoutMs` (default 120000). See TestTypeScriptAWaitForEventStartedInADrainGapKeepsThePollNext.

declare function __cleat_wait_for_event(plugin: string, func: string, input: string, namesJson: string, timeoutMs: number): string;
declare function __cleat_wait_for_event_resumable(
  plugin: string,
  func: string,
  input: string,
  namesJson: string,
  timeoutMs: number,
  deadlineMs: string,
  attempt: string,
): string;

export const updateDuringWaitForEvent = workflow<{ mode?: string; gapTicks?: number; gapTimeoutMs?: number }, unknown>(async (ctx, input) => {
  const mode = input?.mode ?? "";
  let applied = 0;
  let gap: Promise<unknown> | undefined;
  await ctx.registerUpdateHandler<unknown, { n: number }>("bump", () => {
    applied++;
    if (mode === "gap" && applied === 1) {
      let left = input?.gapTicks ?? 4;
      const tick = (): void => {
        if (--left > 0) {
          Promise.resolve().then(tick);
          return;
        }
        const w = ctx.waitForEvent("claimplug", "claim", ["__evt:claim"], { timeoutMs: input?.gapTimeoutMs ?? 120_000, input: { w: "gap" } }).then(
          () => ({ gapWait: "event" }),
          (e) => ({ gapWait: String(e) }),
        );
        const x = ctx.pluginCall("demo", "echo", { after: "gap" }).then(
          () => ({ gapEcho: "ok" }),
          (e) => ({ gapEcho: String(e) }),
        );
        gap = Promise.all([w, x]);
      };
      Promise.resolve().then(tick);
    }
    return { n: applied };
  });

  if (mode === "late") {
    const p = ctx.sleep(60000);
    __cleat_wait_for_event_resumable("claimplug", "claim", "null", '["__evt:claim"]', 60000, "0", "0");
    await p;
    return { reached: true };
  }

  if (mode === "sametick") {
    const w = ctx
      .waitForEvent("claimplug", "claim", ["__evt:claim"], { timeoutMs: 60_000 })
      .then(
        (event) => ({ event }),
        (e) => ({ failed: true, error: String(e) }),
      );
    const x = ctx.pluginCall("demo", "echo", { after: "wait" }).then(
      (v) => ({ v }),
      (e) => ({ echoError: String(e) }),
    );
    const [wr, xr] = await Promise.all([w, x]);
    await ctx.dispatchUpdates();
    return { n: applied, ...wr, ...xr };
  }

  let event: unknown = null;
  let failed = false;
  let error = "";
  try {
    if (mode === "old") {
      const r = JSON.parse(__cleat_wait_for_event("claimplug", "claim", "null", '["__evt:claim"]', 60_000)) as {
        ok?: string;
        err?: string;
        suspended?: true;
      };
      if (r.suspended) await new Promise<void>(() => {});
      if (r.err !== undefined) throw new Error(r.err);
      event = r.ok;
    } else {
      event = await ctx.waitForEvent("claimplug", "claim", ["__evt:claim"], {
        timeoutMs: 60_000,
        input: mode === "gap" ? { w: "main" } : undefined,
      });
    }
  } catch (e) {
    failed = true;
    error = String(e);
  }
  // A dispatch point AFTER the wait: an update that arrived during it is handled here at the latest.
  await ctx.dispatchUpdates();
  const g = gap === undefined ? {} : await gap;
  return { n: applied, event, failed, error, gap: g };
});
