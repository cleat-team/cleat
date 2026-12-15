---
section: added
---
- **A workflow definition now stores the task queue it was deployed with (cleat#4878).** `WorkflowDef` gained a `TaskQueue` field, written by `DeployWorkflowDef` on all three databases and read back by every definition read. New instances already took their queue from the stored definition, so a definition deployed with a queue now routes its runs there. An empty value keeps the queue already stored (the schema default `default` on a first deploy), so an older caller's redeploy changes nothing. The field is not on the wire yet; the deploy API gains it in a follow-up.
