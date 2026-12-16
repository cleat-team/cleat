---
section: changed
---
- **Cross-tenant claims reuse spare batch capacity (cleat#3552).** After the first round of tenant visits, the worker can make one extra claim per tenant that filled its share, up to the dispatch tick's batch limit.
