---
section: changed
---
- **`POST /api/definitions` refuses a definition whose module requires a capability no worker in the pool has ever
  served (cleat#4946).** A core-module guest's imported `env.cleat_*` functions are `call.*` capability requirements; each
  is checked against `admin.registered_capabilities`, which workers write at registration and nothing deletes from. An id
  with no row is refused `422` with `code: "tier-lacks-capability"`; one only ever recorded as disabled is refused
  `disabled-by-deployment`, naming the flag or setting in `detail`. The refusal body is declared:
  `{error, missing_capabilities: [{id, code, detail}]}`. `allow_missing_capabilities: true` on the request deploys anyway,
  logs at `WARN` and writes one append-only row to `admin.capability_admission_overrides` (kept after a tenant drop); if that
  row cannot be written, or the pool record cannot be read while there is something to check, the deploy is refused `501`
  and nothing is written. Because the record is written by workers, **a first deploy of a core-module guest must come after
  a worker serving what it calls has started once** — every core-module guest imports at least one `env.cleat_*` — or the
  deploy must carry the override. A component's required set is not judged yet: it is admitted with
  `capability_check: {status: "unmeasured", reason}` on the success body (201, or the 200 no-op), a `WARN`, and nothing
  recorded.
  **Scope, because it matters for reading this entry.** The check runs at `POST /api/definitions` only. `cleatctl deploy
  workflow` and `deploy-workflow` are not capability-gated, and `cleat deploy` prints the unmeasured warning and admits.
  The `--enable-workflow-fetch` case changes at the POST: a workflow importing `cleat_fetch` is refused
  `disabled-by-deployment` only while the pool has never recorded `call.cleat_fetch` as served; once any worker has served
  it, the deploy is admitted even if every current worker has the flag off, and the run is released at claim time by a
  worker that cannot serve it.
  **This is the design's advisory pass, not yet a gate.** The deploy check refuses the clearly unservable; a met check is
  advisory until the claim-time backstop that re-derives a run's required ids against a claiming worker's own served set
  lands. Between this change and that one, a met deploy is not a promise that a run will start.
