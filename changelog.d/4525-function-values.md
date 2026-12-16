---
section: upgrade
---
- **Go function-value validation changed (cleat#4525).** The analyzer now allows indirect calls with verified local origins and checks named
  functions and concrete methods referenced as values. Opaque calls through function fields, indexed values, pointers, and function results
  previously bypassed E009. Use a direct call or a traceable local callback for those calls. Referenced bodies can also surface workflow errors
  such as E003, including when a named callback is passed to SideEffect.
