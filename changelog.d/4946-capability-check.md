---
section: added
---
- **`cleat capability-check` judges a built workflow against a tier's advertised capabilities (cleat#4946).** It reads the `.wasm`'s own import section
  (never a source-level prediction) and classifies every import: an `env.*` function the developer contract defines requires a `call.*` id, `teavm.*` and
  `env.abort` are support imports, `wasi_snapshot_preview1.*` is a notice in v1, and anything else is `not-in-registry`. The required ids are judged
  against a tier advertisement file (`--deployment-tier`) or a running worker's served form (`--worker-url`), giving `tier-lacks-capability`,
  `no-tier-implements` (which subsumes the first when no known tier advertises the id), `disabled-by-deployment` naming the flag or setting, or
  `invalid-tier-set`. Exit 0 means every required id is in the target, 1 is a finding, and 2 is `UNMEASURED` — a component artefact (until component
  import listing ships), an artefact ABI newer than the tool, an unreadable input, or an invalid tier set — and the message says it is a failure of the
  check rather than a finding about the workflow. `--json` prints a declared schema, and the text report prints the preconditions beside every verdict so
  "checked" and "never looked" cannot read alike. The `--worker-url` credential comes from `CLEAT_API_KEY_FILE` or `CLEAT_API_KEY` and is never printed;
  a URL carrying userinfo or a query is refused rather than echoed, and a redirect to a different host is refused rather than followed.
