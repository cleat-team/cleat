---
section: added
---
- **Two opt-in flags shape an idle worker's pass over many tenants on PostgreSQL and SQL Server (cleat#4712).** `--idle-pass-chunk-gap` is the least wait between two
  chunks of one unfinished pass (it was none, so a pass was 63 back-to-back chunks at N=1,000 and 626 at N=10,000), and `--idle-pass-period-per-tenant` makes the sleep
  after a completed empty pass the longer of `--idle-pass-period` and that value x the tenant count (`189ms` is the 1 s / 5.3 shape: 189 s at N=1,000). Both default
  to `0`, which is the behaviour before this change; neither has any effect on MySQL. A gap lengthens a pass by (chunks - 1) x the gap, which is how late a run in a tenant late in the rotation is first reached on every dialect (a wake ends only the gap it lands in), and a per-tenant period
  lengthens the revisit of an idle tenant to that value x N, which is what first notice of a new run costs on a dialect with no wake; both are documented in
  `docs/reference/worker-config.md`.
