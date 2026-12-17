---
section: added
---
- **Added crash coverage for direct workflow fetch (cleat#4281).** The PostgreSQL chaos harness kills a worker after a Rust workflow records its fetch and checks that reclaim completes without a second HTTP request.
