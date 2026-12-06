---
section: changed
---
- **Retention used one worker-wide cutoff for every tenant (cleat#3707).** READ:
  `cmd/cleat-worker/retention_policy.go` now resolves tenant windows against operator
  bounds and flag defaults for the sweep, manual sweep and preview. A tenant value
  can opt an arm in when its flag is zero. READ: the admin route refuses overrides
  below written floors and reports effective windows and their sources. READ:
  cutoffs use checked calendar-day arithmetic; windows above 20,000 days keep
  forever, also fixing a latent overflow in the existing operator-flag path.
