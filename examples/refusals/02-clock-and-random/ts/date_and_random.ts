// Accepted, not refused: the runtime shims Date.now() and Math.random() onto
// the recorded host clock and random value, so a replay sees the same ones.
export function stamp(): { at: number; roll: number } {
  return { at: Date.now(), roll: Math.random() };
}
