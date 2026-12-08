---
section: fixed
---
- **A write the event quota refused no longer logs a step-count violation (cleat#4694).** When the quota refused the write inside a call (`complete_update` was the measured case, on the mock store), the engine logged `recorded 1 event(s) through the handle but the step count moved by 2` at error level and kept it as a step violation. The continue-as-new that the refusal started is now counted once, by its own step.
