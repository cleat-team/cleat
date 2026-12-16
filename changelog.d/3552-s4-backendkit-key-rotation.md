---
section: added
---
- **BackendKit can list, mint, revoke, and rotate tenant API keys (cleat#3552).** Supply a durable KeyStore and a context deadline to RotateKey. It verifies the replacement before promoting it, resumes durable progress after interruption, and fences concurrent replicas by record version.
