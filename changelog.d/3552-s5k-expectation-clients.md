---
section: added
---
- **Offline audit expectations and incarnation-bound tenant drops (cleat#3552).** `cleatctl audit expect` builds an expectation from exported audit checkpoints. BackendKit can send that expectation with an incarnation-bound drop request to workers serving `drop-checked`.
