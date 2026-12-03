---
section: added
---
- **`GET /api/workflows/:id/promises/:promiseId` reads one promise, and `?wait=<ms>` holds the request until it settles (cleat#4513).** Before, the only way to learn
  the outcome of an update was to list every promise of the run and poll. The route answers `200` with one promise (the shape of an element of the list); `wait` is in
  milliseconds, 0 to 30000, default 0; the answer comes when the promise is `resolved` or `rejected`, or at the bound with `status: pending`. A pending answer carries
  `X-Run-Status`, and a wait on a settled run ends after a short grace. A promise that is not the run's, or does not exist, is `404`; a worker holding too many promise waits
  answers `429` with `detail: promise_waiters_exceeded` and `Retry-After`. `POST .../update/:name` is unchanged.
