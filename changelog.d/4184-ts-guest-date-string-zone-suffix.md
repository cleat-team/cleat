---
section: fixed
---
- **The TypeScript guest printed a `Date` without Node's zone name (cleat#4184).** `Date#toString` and `Date#toTimeString` ended at `GMT+0000` where Node continues ` (Coordinated Universal Time)`, and so did every conversion that goes through them: `date + 1`, a template literal, `String(date)` and `date[Symbol.toPrimitive]("default")`. The guest now returns Node's text for every valid Date (an Invalid Date is unchanged). The fix is the first block of the new `packages/cleat-ts/builtins.ts`, which every guest build now imports first, and the engine pin's `sdk_sha256` is now the hash of `index.ts` followed by `builtins.ts`. TypeScript is a tier-2 guest, in development and not supported (`tiers.yaml`).
