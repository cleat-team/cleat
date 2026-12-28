// Garbage-collection timing differs between a run and its replay (TS002).
export function remember(value: object): WeakRef<object> {
  return new WeakRef(value);
}
