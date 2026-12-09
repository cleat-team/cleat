---
section: upgrade
---
- **`cleat vet` PY016 no longer warns on a clock call in a def's default or decorator, and follows an alias of an alias (cleat#4436).** A call such as
  `def f(t0=time.monotonic())` was warned, though it runs when the `def` runs, at build time, like a module-level `T0 = time.monotonic()`; it is no
  longer. A clock reference used as a default (`def f(clock=time.perf_counter)`) is still warned, and a clock read deferred inside a header (a lambda
  default, a decorator argument) is no longer seen. `clock = perf_counter` after `from time import perf_counter`, then `clock()`, was missed and is now
  PY016. The same chain applies to `sleep`, so `from time import sleep` / `nap = sleep` / `nap(1)` is now the PY004 error: a workflow that builds today
  can stop building. Use `h.sleep()`.
