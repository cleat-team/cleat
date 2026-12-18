---
section: fixed
---
- **`Number#toLocaleString` in a TypeScript guest now answers the en-US default shape, and refuses the shapes it cannot honour (cleat#4184).**
  QuickJS's implementation read no argument and printed `ToString(value)`, so `(1234.5).toLocaleString()` was `"1234.5"` where Node says
  `"1,234.5"`, `Infinity` was `"Infinity"` where Node says `"∞"`, and `-0` lost its sign. The prelude now formats from the same shortest
  digits Node rounds, with three fraction digits, half-expand, en-US grouping, the specials and the negative-zero sign, so the default shape
  agrees on a 2,400-member generated family of doubles. By owner decision (2026-12-17) the shapes a guest cannot honour — an option object,
  a locale array, or any locale other than `'en-US'` — throw a `RangeError` naming the shape and the value instead of silently ignoring the
  argument; `DIVERGENCES.md` records each of them.
