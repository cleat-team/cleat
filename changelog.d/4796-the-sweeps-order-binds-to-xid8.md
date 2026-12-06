---
section: fixed
---
- **The change feed sweeper ordered transaction positions as decimal text (cleat#4796).**
  MEASURED by `TestASweepPicksTheNumericallyHighestEligiblePositionNotInDecimalStringOrder`:
  the numeric expression now selects xid 100 over xid 9, so a digit boundary no longer leaves the higher eligible position behind.
