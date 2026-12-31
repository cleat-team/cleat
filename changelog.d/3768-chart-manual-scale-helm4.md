---
section: upgrade
---
- **With `autoscaling.enabled=false`, a `helm upgrade` on Helm 4 failed after a manual non-zero `kubectl scale` (cleat#3768).** The chart renders `.spec.replicas` in that mode, so `kubectl scale` to 1, 2 or 5 made the next `helm upgrade` stop with `conflict with "kubectl" with subresource "scale" ... .spec.replicas` (measured 2026-12-31 on k3s v1.31.5, Helm 4.3.0); a scale to 0 did not. The chart is unchanged. Change the count with `--set replicaCount=N`, or after a manual scale run `helm upgrade --force-conflicts --set replicaCount=<count>`; `--force-conflicts` also reverts any other field someone else changed by hand. `docs/operations/upgrading.md` has the measured table.
