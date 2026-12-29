---
section: upgrade
---
- **A worker upload now refuses a module that declares no entry point and exports no `handle_*` function (cleat#5315).** `POST /api/definitions` stored such a
  module and answered `201`; the first start that did not name an entry point then failed with `cannot determine entry point`. A module whose `cleat.metadata` is
  readable, lists no entry points and exports no `handle_*` function is now refused with `400` before anything is written. A module whose metadata cannot be read
  is still accepted. The modules this reaches are a `cleat build --target python` whose entry-point schema emitter failed (the build prints `could not compute an
  entry point schema`), a Java build with an empty entry-point manifest, a Go module built before `cleat build` stamped entry points, and one stamped by a
  standalone script that was given none. Rebuild with `cleat build`, or, if every start names its entry point, deploy with `cleat deploy --allow-no-entry-point`
  (or `"allow_no_entry_point": true` in the request body). The override is logged, not recorded. `cleat deploy --db` does not run the check.
