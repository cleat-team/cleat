---
section: added
---
- **`python -m cleat_sdk.build` stamps metadata, a source digest and a schema sidecar from Python alone (cleat#4549).**
  Finishing a Python build used to need the Go CLI, so a Python project needed a Go toolchain (about 13 s of compile and a 381 MB builder
  image) just to stamp and write `<wasm>.schema.json`. `build_wasm.py` compiles as before; the new module does the post-compile steps a
  Python-only project can now run itself. Both paths stay bound by
  `TestAPythonBuildAndThePythonSDKStampTheSameArtifacts`, which builds one fixture through each and requires byte-identical
  `cleat.metadata` and an identical sidecar. `stamp_metadata.py` also honours `SOURCE_DATE_EPOCH`, so `created_at` — and therefore the
  stamped module — is reproducible.
