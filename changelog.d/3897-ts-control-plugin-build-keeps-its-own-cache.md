---
section: fixed
---
- **A `CLEAT_SHIMS_OFF` or `CLEAT_FAULT` build of the TypeScript guest no longer leaves its plugin where the next ordinary build reuses it (cleat#3897).** A control build wrote its shim-less or faulted plugin to cleat-plugin.wasm in the TypeScript toolchain's `.work` directory and a later build, finding nothing newer, shipped it. A control build now compiles its own `.work/cleat-plugin.control-<k>.wasm`, and every managed plugin is rebuilt when the `.variant` file beside it does not name the variant asked for, which also repairs a tree poisoned before this change. A `PLUGIN` supplied by the caller is used as is, and is refused together with either switch.
