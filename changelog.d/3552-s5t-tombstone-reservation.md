---
section: changed
---
- Tenant tombstone release now refuses while the dropped id still has audit rows. The audit reference tool can compare the rows returned by a disposal transaction with the kept exports before the operator commits.
