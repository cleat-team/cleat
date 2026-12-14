cleat#4878 S3: extract the deploy target interface in cmd/cleat

## Why this task exists

Slice S3 of `docs/design/deploy-targets.md` §10 and §5 (design merged in #5006). S3 is the small independent start of the deploy-target chain; S4 (worker/HTTP target) and S5 (MySQL and SQL Server direct) build on the interface it extracts.

## For this task (design §5, §6, §10 S3)

1. Extract the deploy request, result and error types in `cmd/cleat`; wrap the current PostgreSQL deployment path behind the target interface, preserving its success and failure text and exit codes exactly (pin the rendered messages with a test).
2. Implement the target selection and option validation rules from §5/§6 for the options that exist today (`--db`, the environment) with tests for each selection and each named refusal.
3. Do not add the HTTP target (S4) or MySQL/SQL Server dialect support (S5); leave the seam points the design names.

## Acceptance

- `Refs #4878`, `Refs #4930`. Existing and new `cmd/cleat` tests green; today's `--db` deploy behaviour unchanged.
- The body carries: the types and the seam; each selection/validation test and red-before; what S4/S5 plug into; Deviations (or "none"); Not done.

CONTRACT.md is binding and wins where this file and it disagree.
