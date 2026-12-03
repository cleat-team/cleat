---
section: upgrade
---
- **A Java workflow built with this release's SDK needs a worker of this release or later (cleat#4539).** Its `waitForEvent` imports a new host function,
  `cleat_wait_for_event_resumable`. The host registers only the imports a module asks for, so a worker that lacks it fails to instantiate such a module (READ, not run
  against an old worker). Upgrade workers before deploying workflows built with this SDK. A workflow built before this release links only `cleat_wait_for_event`,
  runs on a worker of this release unchanged, and keeps the old behaviour for an update that arrives during the wait.
