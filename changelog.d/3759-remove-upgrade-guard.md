---
section: removed
---
- **The Helm chart's 0.5.x stop-first upgrade guard and its `upgrade.allowLiveWorkers` value were removed (cleat#3759).** The guard
  (`templates/upgrade-guard.yaml`, added in cleat#3758) existed for the one release step from 0.5.0 to 0.6.0: it failed a `helm upgrade`
  that found a live worker Deployment on a 0.5.x image with replicas above 0. 0.6.0 has shipped, so it protected no later step, and a
  `helm upgrade` over live 0.5.x workers is no longer refused. The stop-first procedure in `docs/operations/upgrading.md` still applies to
  that move. A values file that still sets `upgrade.allowLiveWorkers` needs no edit: the chart has no values schema, so the key is ignored.
