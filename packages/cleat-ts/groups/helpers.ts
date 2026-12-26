// The functions every group needs from index.ts, handed to it so a group module never imports index.ts back (a cycle
// the bundler would have to untangle, and a reason for a group's PR to edit the core file). Types only: esbuild erases this.

export interface Helpers {
  /** Turn a binding's JSON envelope into a promise: resolves with `ok`, rejects with a CleatError for `err` (carrying the host's `code` where the binding has one), NEVER SETTLES for a suspension. */
  settle<T>(raw: string): Promise<T>;
  /** JSON.stringify for anything that leaves the guest: refuses NaN and +-Infinity, as Go's encoding/json does. */
  encode(v: unknown): string;
  /**
   * `encode` for a member's caller payload: a top-level `rawText(...)` goes as its text, byte for byte, and anything else is `encode`d. Only the
   * members listed in DIVERGENCES.md D4 call it; every other payload goes through `encode`, which refuses a `rawText`.
   */
  encodeArg(v: unknown): string;
  /** True for a `rawText(...)`. `callRetry` tells the plugin, which re-serialises a value's request but must not touch a raw one. */
  isRawText(v: unknown): boolean;
  /** True while a defer body runs, in the guest's own drain or the host's (cleat#5212). `defer` and `continueAsNew` are refused there, as Go's and Rust's are. */
  inDeferPhase(): boolean;
  /** A rejection with the SDK's defer-phase refusal for `what` (the same text Rust's `defer_phase_refusal` gives), as a `CleatError`. */
  deferPhaseRefusal(what: string): Promise<never>;
  /** Parse JSON text if it is JSON, else hand the string back unchanged. */
  parseJSON(s: unknown): unknown;
}
