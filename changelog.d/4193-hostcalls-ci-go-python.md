---
section: added
---
- **The host-call conformance suite runs in CI for Go and Python (cleat#4193).** A new `Host-call conformance` workflow
  runs one leg per SDK and an aggregate job that fails unless every required leg concluded `success` and its results
  reconcile against the checked-out case files, so the suite cannot pass by running nothing. Both SDKs' legs are
  `required` in the suite's inventory.
