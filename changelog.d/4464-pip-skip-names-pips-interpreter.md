---
section: fixed
---
- **The `pip download` skip in `cmd/cleat`'s agent-python resolve test named `python3`'s interpreter, not the one pip is bound to (cleat#4464).** With two interpreters on PATH it could say pip's Python was "older than 3.10: 3.12.15". It now reads pip's interpreter from `pip --version` and names `python3`'s too when the two differ.
