---
section: added
---
- PostgreSQL workflow versions can declare immutable sortable state keys through the definition upload API or the repeatable `cleatctl deploy workflow --sortable-state-key` flag (cleat#4647). Deployment replies echo the stored keys. PostgreSQL projects declared string values as workflows publish state and clears the projection when payload encryption is marked.
