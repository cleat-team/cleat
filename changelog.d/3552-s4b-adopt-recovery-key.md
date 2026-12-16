---
section: added
---
- **BackendKit can adopt admin-issued tenant recovery keys (cleat#3552).** AdoptRecoveryKey stores the recovery credential before rotating it to a permanent key. A retry can recognize a recent completed adoption from the KeyStore without contacting the worker.
