---
section: changed
---
- **`cleat init`'s Go scaffolds no longer write a `// @cleatEntry(name=...)` comment (cleat#4531).** The comment was never read: `cleat build` names a Go entry point after its exported function (every upper-case letter starts a new word, so `SubmitOrder` is `submit_order`), so changing `name=` renamed nothing. The basic, agent, agent-workflow, workflow and fullstack templates, `examples/agent` and the quick start now show the function alone.
