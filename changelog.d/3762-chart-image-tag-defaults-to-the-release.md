---
section: upgrade
---
- **The Helm chart's `image.tag` defaults to `v<appVersion>` instead of `latest` (cleat#3762).** `values.yaml` carried `tag: latest`, so a `helm install` or
  `helm upgrade` from a git checkout deployed whatever `latest` meant at the next pull. The tag is now empty and the chart renders `v` + its own `appVersion`
  (`v0.8.0` for this chart) in the Deployment, the migration Job and the upgrade guard, through one `cleat.image` helper. The `v` matters: the release pushes
  `cleat-worker:vX.Y.Z`, and `cleat-worker:0.8.0` does not exist (404 on ghcr.io, 2026-12-26). The chart published by a release was already pinned to its own
  `vX.Y.Z`, so this changes installs from a checkout that never set `image.tag`: set `--set image.tag=latest` to keep the old behaviour, or any other tag to pin it.
