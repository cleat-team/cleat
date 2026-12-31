---
section: upgrade
---
- **The `durable-register-query-handler` component function and the `cleat_register_query_handler` host import were removed, with no compatibility shim (cleat#4108, a breaking change by owner decision).**
  Both had been a no-op that recorded a handler name nothing ever read back, and every SDK had dropped its wrapper on 2026-08-09. **Every Python workflow built before this change must be rebuilt and
  redeployed**: a componentize-py component imports the whole world, and a Python component built at the previous head imports the removed function (measured 2026-12-31 with
  `wasm-tools component wit <component> | grep -c durable-register-query-handler`, which printed 1 for that build and 0 for one built after). A guest that still imports it now fails at link, naming
  the import, instead of instantiating; a run of an old build that is still in flight is expected to fail when it next resumes (derived, not exercised), so let those drain before upgrading the
  worker. Go, Rust, Java and TypeScript core modules emit no such import and are unaffected, as are the checked-in C# components. `CurrentABIVersion` is unchanged (a removal is not a new import, a
  changed arity or a changed layout; see the `ABI.md` changelog row of 2026-12-31). The capability registry moved to `registry_version: 2` and its row `call.cleat_register_query_handler` is retired
  with `removed_registry: 2`; a deployment file that still claims it is refused. Publish queryable state with `set_query_state` instead.
