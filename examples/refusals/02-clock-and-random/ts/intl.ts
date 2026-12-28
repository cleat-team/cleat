// Locale and timezone data depend on the host (TS006).
export function format(n: number): string {
  return new Intl.NumberFormat("de-DE").format(n);
}
