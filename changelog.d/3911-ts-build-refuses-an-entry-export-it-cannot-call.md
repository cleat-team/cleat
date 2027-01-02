---
section: fixed
---
- **`packages/cleat-ts/build.sh` refuses, at build time, a TypeScript source that does not export what an ABI entry calls (cleat#3911).** A source exporting `place_order` instead of `placeOrder` built cleanly, because esbuild only warns about the missing export, and failed when the workflow ran with `Error: not a function`. The build now exits 1 before the plugin, esbuild and javy are spent, naming the ABI entry, the camelCase export it calls and the snake_case export it found (or that the export is missing, a type only, or not a function). A source that exports the camelCase name builds as before, and a type the checker cannot read (`any`, a union, an `export *` from an untyped module) is accepted.
