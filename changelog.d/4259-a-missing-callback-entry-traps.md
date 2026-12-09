---
section: fixed
---
- **A component callback whose registry entry is missing now traps with an error naming its id, instead of succeeding silently (cleat#4259).** The guest used to receive zero values and carry on. A backend with no session attached still succeeds silently, as before.
