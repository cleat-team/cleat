---
section: added
---
- **Added internal audit checks for checked tenant drops.** The PostgreSQL and SQL Server implementations inventory audit data, acquire the same head locks as audit writers and verify audit deletion (cleat#3552).
