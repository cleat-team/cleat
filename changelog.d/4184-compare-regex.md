---
section: fixed
---
- **The TypeScript guest orders ASCII strings the way Node does, and refuses the collation and regex shapes it cannot answer (cleat#4184).**
  QuickJS compared `String#localeCompare` by code unit, so `"a".localeCompare("B")` was `1` where Node says `-1` and sorting punctuation and
  digits gave a different order. `localeCompare` now computes the ICU-root order for any two ASCII primitive strings — the weightless code
  units, the below-space controls, the 95 printables, then the digits and the case-insensitive letters, compared by primary sequence then by
  case — and agrees with Node on a 2,400-member generated family of ASCII pairs and on the full printable alphabet sorted through it. The
  shapes a guest cannot honour throw a `RangeError` naming the method, the shape and the sweep row instead of silently ignoring the
  argument: `localeCompare` on a non-ASCII operand or with a non-default locale, a locale array, an options object or a non-default options
  value, and `String#toLocaleUpperCase`/`toLocaleLowerCase` with a locale spelling other than `en-US` (`'tr'` was silently wrong: Node
  upper-cases `i` to `İ`). Separately, a `v`-flag regular expression whose character class uses a set operation (`&&` intersection, `--`
  subtraction) now throws a `RangeError` from the global `RegExp` instead of returning a silently wrong match: QuickJS has no set-operation
  parser, so `[\w&&\d]` was the union `\w ∪ {&} ∪ \d` and matched `"ab12"` where Node matches `"12"`. Both are the owner decision of
  2026-12-17 — loud by design, no silent rows — and the follow-up Intl subset remains cleat#5131.
