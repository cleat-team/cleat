---
section: added
---
- **`cleat-worker --migrate-only` refuses a stop-first migration while workers are live (cleat#3760).** A migration whose leading comment block carries `-- cleat-stop-first: <reason>` marks a release the previous release's workers cannot run beside. While such a migration is pending, `--migrate-only` reads the worker registry on all three dialects (every shard, and the MySQL tenant database) and exits non-zero, before changing anything, if a worker has heartbeated within `--live-worker-window` (default 5 minutes), naming the workers and the next step. A crashed worker's row stops blocking after that window, and `--allow-live-workers` overrides. An additive release migrates as before. No shipped migration is marked yet. See `docs/operations/upgrading.md`.
