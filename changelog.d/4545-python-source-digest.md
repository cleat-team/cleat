---
section: fixed
---
- **A Python redeploy of unchanged source is a no-op instead of a refusal while runs are open
  (cleat#4545).** componentize-py is not byte-reproducible -- five builds of unchanged source
  gave five SHA-256s (READ: `cmd/cleat/build_python.go`'s header) -- so
  `cleat build --target python` now stamps a `source_digest` into `cleat.metadata`: the `*.py`
  files under the entry file's directory, sorted and content-hashed, plus the entry file's name
  and function, the cleat SDK, Python and componentize-py versions, and the target runtime, with
  the SDK version read from the same checkout or installed package the build compiles from. Deploying a version
  whose bytes differ but whose digest matches writes nothing to the definition: `cleat deploy`
  exits 0, `deploy-workflow` exits 0, and the upload API answers `200 {"status":"unchanged"}`
  where it answered 409. A different digest, or one missing on either side, is still refused.
  The digest does not cover installed dependencies, modules imported from outside the entry
  directory, a symlinked subdirectory inside it, the SDK's own source or the WIT beyond their
  version strings, a modified SDK checkout at an unchanged version, or a change to the
  artifact's own metadata; `--force` still deploys regardless.
