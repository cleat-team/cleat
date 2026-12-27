---
section: fixed
---
- **A carried `WaitForEvent` deadline is not taken by a wait reached after signalling a different run (cleat#5066).** The path digest that matches a successor's wait to the wait its predecessor owed a deadline for left out whom a recorded `signal_workflow` send signalled, so a guest that sent the same signal and payload to either of two existing runs could enter different `WaitForEvent` sites with identical claim arguments and let the second inherit a deadline the first owed, which can already have passed. The digest now includes the send's target: an external run id as itself, and a run the same path started (a child or a detached run) as the record that started it. A path with no signal send keeps its digest byte for byte.
