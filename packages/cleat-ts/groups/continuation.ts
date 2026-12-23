// The `continuation` group of host-call bindings (cleat#3827): `continueAsNew`, which ends this run and starts a fresh one with a
// new input (and, optionally, a new workflow version). The group is `continuation` and not `continue`, a Rust keyword.
//
// NOT A DISPATCH POINT: neither the Go nor the Rust SDK dispatches updates before continuing as new, so this does not either.

import type { Helpers } from "./helpers";

declare function __cleat_continue_as_new(inputJson: string): string;
declare function __cleat_continue_as_new_versioned(inputJson: string, version: number): string;

export interface ContinueAsNewOptions {
  /** Start the new run on this workflow version (a whole number from 1). Omitted means the current version. */
  version?: number;
}

export interface ContinuationCtx {
  /**
   * End this run and start a new one with `input`. Resolves when the host accepts the call, as Go's and Python's calls return (cleat#5212);
   * the run is over from then on, whatever the body does next.
   *
   * Code after the call runs, up to the next call the host refuses: the engine has recorded the continuation, so a later call that would
   * start work answers a refusal (a rejection, or a promise that never settles where the host stops the segment) and records nothing for
   * the run that has been replaced. A body that returns after the call continues as new, its result unused, and its defers run. A second
   * `continueAsNew` in the body is refused by the host, and the first input stands. Rejects with a `CleatError` when the host refuses the
   * call itself: a malformed input, or an invalid `options.version`. It rejects too from a defer body (this run's, or the drain that
   * follows a continuation), before any host call, because that is where the work cannot be taken.
   *
   * **`options.version`: the next run starts on that version.** If it is not deployed, or is deprecated, the run FAILS with an error naming
   * the version; it never continues on the current one instead (cleat#4041, owner-approved 2026-11-17). A plain `continueAsNew(input)`
   * stays on the current version. `TestTypeScriptContinueAsNewStartsTheNextRunOnTheRequestedVersion` holds all three on every dialect.
   *
   * On replay the recorded continuation is returned to the same suspension, and no second event is recorded. An update that arrives after
   * the run's last dispatch point is not delivered before it is replaced.
   */
  continueAsNew(input: unknown, options?: ContinueAsNewOptions): Promise<void>;
}

export function makeContinuation(h: Helpers): ContinuationCtx {
  return {
    continueAsNew: async (input, options) => {
      if (h.inDeferPhase()) return h.deferPhaseRefusal("continueAsNew");
      const json = h.encode(input);
      const raw =
        options?.version === undefined ? __cleat_continue_as_new(json) : __cleat_continue_as_new_versioned(json, options.version);
      await h.settle<null>(raw);
    },
  };
}
