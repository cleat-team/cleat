// A wait's millisecond count as the host is given it (cleat#4144).
//
// `waitForSignal` and `awaitPromise` pass a JavaScript number across the ABI as an i64, and three values did the wrong thing on
// the way: a POSITIVE fraction (0.4 ms) truncated to 0, which the host reads as "do not wait"; `Infinity` is not an integer and
// became an arbitrary one; and a count past 2^53 lost precision. The rules, stated once:
//
//   * `Infinity` is the explicit way to wait without a limit. It becomes the largest exact integer, which the host clamps (cleat#4105).
//   * A positive count rounds UP to a whole millisecond, so a positive wait is never 0.
//   * Zero, a negative number and NaN are passed through exactly as before; what they mean is the host's, not this file's.
//   * A `bigint` (cleat#5214) can state the host's whole range, up to 9223372036854775807n: see `waitMs` for how it crosses.
//
// It lives in its own module so that a test can import it without building a WASM module.

/** The largest count a JavaScript `number` holds exactly, and so the largest a `number` timeout can state. `Infinity` becomes this. */
export const MAX_WAIT_MS = Number.MAX_SAFE_INTEGER;

/**
 * The host's largest count, i64::MAX, which only a `bigint` can state (cleat#5214). A `number` above `MAX_WAIT_MS` is still sent as
 * `MAX_WAIT_MS` (a double cannot hold the larger value), and that is deliberate (cleat#4144), not an arithmetic slip.
 */
export const MAX_WAIT_BIGINT = 2n ** 63n - 1n;

// A `bigint` states the whole range. Above 2^53 the double the plugin's binding takes (`timeout_ms: f64`) is the nearest one, so a
// count there is exact only when it is a multiple of the spacing between doubles at that size. i64::MAX is not one, and 2^63 is: a
// bigint at or above i64::MAX is sent as 2^63 (at or below i64::MIN, as -(2^63)), which the binding's saturating `as i64` cast turns
// into i64::MAX (i64::MIN) exactly. Read from Rust's cast rules, and measured by the hostcalls leg's `await-signals/max-timeout-waits`.
const TWO_63 = 2 ** 63;

export function waitMs(ms: number | bigint): number {
  if (typeof ms === "bigint") {
    if (ms >= MAX_WAIT_BIGINT) return TWO_63;
    if (ms <= -(2n ** 63n)) return -TWO_63;
    return Number(ms); // a whole number: no rounding up, and no clamp to MAX_WAIT_MS, which is the `number` rule
  }
  if (ms > MAX_WAIT_MS) return MAX_WAIT_MS; // includes Infinity
  if (ms > 0) return Math.ceil(ms);
  return ms;
}
