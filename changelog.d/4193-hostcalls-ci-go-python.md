---
section: added
---
- **The host-call conformance suite runs in CI for Go and Python (cleat#4193).** A new `Host-call conformance` workflow
  runs one leg per SDK and an aggregate job that fails unless every required leg concluded `success` and its results
  reconcile against the checked-out case files, so the suite cannot pass by running nothing. Both SDKs' legs are
  `required` in the suite's inventory. The same branch carries the conformance trace's half of cleat#5145: a component's
  string and variant callbacks used to drop the packed status word they unpack, so the Python leg failed five tuples
  where the core ABI reported `code=`, and the trace now reports it for `durable-poll-cancellation`,
  `durable-poll-update` and `side-effect-recorded`; what the guest is handed is unchanged there, and the refusal half of
  #5145 is closed by the typing change in `changelog.d/5145-string-callbacks-result.md` (`ABI.md` 2.26c).
