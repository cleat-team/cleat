// Shared memory and threads have no deterministic replay (TS004).
export function counter(): Int32Array {
  return new Int32Array(new SharedArrayBuffer(4));
}
