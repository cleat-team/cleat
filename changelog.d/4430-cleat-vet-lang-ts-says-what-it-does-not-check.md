---
section: added
---
- **`cleat vet --lang ts` answered instead of refusing the language (cleat#4430).** It used to exit 1 with `unknown vet language "ts"`. It exited 2 (UNMEASURED) after this change and said what was measured: `Date.now()` and `new Date()` read the same recorded clock as `ctx.now()`, and `performance` is not defined in a TypeScript guest unless a bundled dependency defines it. It named `cleat build --target ts` as the TypeScript gate. No TypeScript vet rule was added, because neither measurement justified one.
