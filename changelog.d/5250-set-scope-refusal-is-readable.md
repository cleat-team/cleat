---
section: fixed
---
- **TypeScript `ctx.setScope` rejected with a message of 65,536 NUL characters when the host refused its arguments (cleat#5250).** The host accepts only ASCII letters,
  digits, `.`, `_` and `-` in an object type and an instance key (and a bounded length), so `setScope("order", "a:b")` was refused before any scope was recorded,
  and the plugin read its zeroed answer buffer as the previous scope. The call now rejects with a `CleatError` that names the call, echoes at most 80 characters of
  each argument and states the rule, and the previous scope still holds. A `:` in a key is still refused; accepting one would need the engine's name rule to change.
