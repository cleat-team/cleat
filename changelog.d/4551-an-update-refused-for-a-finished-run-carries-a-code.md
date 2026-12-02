---
section: changed
---
- **Both refusals of an update to a finished run carry a stable code and the run's terminal status (cleat#4551).** They
  carried prose only, which an application matched by substring. The `409` for an update sent to a finished run now adds
  `detail: workflow_terminal` and `status` (the run's state), with its `error` text unchanged. The `error_msg` of a promise
  rejected because its run ended with the update pending now starts `update_stranded status=<status>: `, followed by the
  same prose as before, so for that promise a match by substring still works and an exact or starts-with match on the old string no longer does.
