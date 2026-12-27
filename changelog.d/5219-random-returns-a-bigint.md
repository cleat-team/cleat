---
section: upgrade
---
- **TypeScript `ctx.random()` returns a `bigint` where it returned a decimal string (cleat#5219).** The host's `cleat_random` answers a signed 64-bit integer, which Go
  returns as a number and Python as an int; TypeScript was the one SDK that returned text. It is a `bigint` rather than a `number` because a draw spans the whole
  i64 range and most are far above 2^53, where a `number` rounds. `now()`, `version()` and `minVersion()` stay `number`s: they stay below 2^53. Code that used the string
  (`ctx.random().length`, string concatenation or `parseInt`) must change: `String(ctx.random())` is the old text, and `JSON.stringify` refuses a `bigint`, so put it in
  a result as `String(x)`. `Math.random()` is unchanged.
