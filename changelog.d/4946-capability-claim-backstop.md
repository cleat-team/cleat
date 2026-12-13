---
section: changed
---
- **A claiming worker now refuses a run whose module requires a capability that worker does not serve, and a run no worker
  in the pool serves ends `failed` instead of cycling for ever (cleat#4946).** The claiming worker re-derives the run's
  required `call.*` ids from the module it loaded and checks them against its own served set. A miss releases the run for
  another worker, counting the release in a new `capability_check_releases` column (its own column, never the
  `plugin_check` one); after 60 consecutive such releases — about five minutes at the default
  `--unservable-release-backoff` — a claim fails the run with `capability_check_releases_exhausted`, `error_op =
  "capability_check"`, naming the required ids no claiming worker served. The run ends `failed`, not `dead_lettered`, so
  `RetryWorkflow` does not bring it back once a capable worker is deployed.
  **This makes the deploy-time capability check advisory rather than a promise.** A definition admitted because the pool
  had recorded the capability once can still be released at claim time by every worker currently running that does not
  serve it; the claim check is the one that decides. A component, an artefact whose import section does not parse, and an
  artefact newer than the worker's ABI are admitted and the claim check is skipped for them (a component is exempt until
  the component reader lands), the same unmeasured treatment the deploy check gives them.
