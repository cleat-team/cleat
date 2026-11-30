---
section: fixed
---
- **On MySQL, settling a promise and waking the run that waits on it are now one transaction, and a wake that fails fails the call** (cleat#4618). `ResolvePromise` and `RejectPromise` wrote the promise and then woke the run in a separate statement whose error was discarded. When that wake failed, the API still answered `{"status":"resolved"}` while the run stayed parked: measured on MySQL 8.4, it resumed only at the await's own deadline (150 s in the measurement), because nothing else reads promise state to make a suspended run runnable. The call now returns the error, the promise stays pending, and the same call can be repeated. PostgreSQL and SQL Server already settled and woke in one transaction.
