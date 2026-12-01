---
section: changed
---
- **A promise that is settled keeps its first outcome (cleat#4662).** A second resolve or reject of a settled promise used to match the settled row and rewrite it, on every dialect: a replayed update completion whose handler read something that is not durable (its own clock, a random number) replaced the value the caller had already read, and an API client that resolved a settled promise again was answered 200 and overwrote it. Every statement that settles a promise now carries `status = 'pending'`. A settle that repeats the stored outcome still succeeds; one with a different outcome changes nothing and answers `409 promise already settled` on the API (a store error to a guest); an unknown promise is still `404`.
