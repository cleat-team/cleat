// An ambient clock that is not a recorded host call (TS003).
export function elapsed(): number {
  return performance.now();
}
