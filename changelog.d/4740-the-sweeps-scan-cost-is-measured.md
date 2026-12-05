---
section: changed
---
- **The change feed sweeper's scan cost is measured, and no index is added (cleat#4740).** At 1,000,000 rows for one
  tenant a whole sweep transaction (find P, delete the prefix, delete the tombstone heads) took 150 ms and its
  `changed_at` walk read 17,944 buffers, well inside the bars fixed before the measurement, so no migration ships;
  `docs/benchmarks/change-feed-sweeper-scan.md` carries the method, the generator, the plans and the numbers, including
  that the step-2 statement orders by the text of the transaction id and therefore sorts rather than walking an index.
