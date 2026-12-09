---
section: fixed
---
- **A component callback whose registry entry is missing now traps with an error naming its id, instead of failing with an anonymous type mismatch, or succeeding silently if it returns no result (cleat#4259).** The host used to return success without writing the results. A backend with no session attached still succeeds silently, as before.
