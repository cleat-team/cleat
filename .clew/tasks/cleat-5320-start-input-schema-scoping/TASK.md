cleat#5320: scope start-input JSON Schema emitters for Rust, Java and C# (report only)

Read cleat#5320 and its comments, cleat#5340 (the merged TypeScript slice, PR #5340 `bd29033cd95f`), `docs/design/` for the start-input validation design if one exists, and the code at your base.

**What exists today (READ; verify every cite at your head).**
- The start route validates a run's input against an entry-point JSON Schema before a run row exists (`cmd/cleat-worker/server.go` around :1327-1341; `engine/entry_point_schemas_decode.go`; the sidecar travels with the definition — `cmd/cleat/deploy_target.go`, `cmd/cleat/deploy_target_http.go`, `cmd/cleat-worker/definition_upload_fields.go`).
- Go and Python compute schemas at build time (`cmd/cleat/entrypoint_schemas.go`, `internal/jsonschema/entrypoint.go`, `cmd/cleat/build_python.go` around :315-328 with `python-sdk/cleat_sdk/jsonschema_emitter.py`).
- The TypeScript slice (cleat#5340) writes `<wasm>.schema.json` beside the module: `packages/cleat-ts/schema-emitter.mjs` reads each entry's `input` type with the pinned `typescript` type checker; `cmd/cleat/build_ts.go` around :186-189 notes the sidecar. An entry whose type cannot be read exactly starts untyped, as before.
- The entry-point list for each remaining SDK comes from its own codegen (see `cmd/cleat/build_entry_points.go` header): Rust — the `cleat-macro` proc macro / linker-merged entry-points section (`crates/cleat-macro/src/entry.rs`, `crates/cleat-sdk/src/bin/inject_metadata.rs`); Java — the annotation processor `crates/cleat-java/src/main/java/cleat/CleatEntryProcessor.java` and its sidecar manifest; C# — the source generator `packages/cleat-csharp/generator/EntryGenerator.cs`, whose `obj/cleat-entry-points.txt` `cmd/cleat/build_csharp.go` reads.

**Deliverable: a scoping report, posted as a comment on cleat#5320 and saved as the task's report artifact. No branch expected.** For EACH of Rust, Java and C# (and say if any is already feasible with what is on develop):
1. What type information that SDK's build actually has at the point its entry-point list is produced: e.g. Rust proc-macro token stream only (no type resolution) vs a compiler pass; Java `javax.lang.model` `TypeMirror` in the annotation processor; C# Roslyn `ISymbol`/`ITypeSymbol` in the generator. Cite file:line for each claim (READ).
2. Whether an entry-point input schema can be derived exactly from that metadata, or only approximately, or not at all; what would be needed (tool, pin, step in `cmd/cleat/build_*.go`, sidecar file name and format matching the TS slice's `.schema.json` / the definition's `entry_point_schemas` field), and what type shapes (primitives, optionals, lists, structs/records, maps) it could and could not cover.
3. Size and risk: rough file count and areas touched, any new pinned toolchain or devDependency (name the pin mechanism the repo uses), dialect/ABI or determinism implications, test strategy (including the repo's tree-scanning guards and skip-ledger rules).
4. A recommendation: which single SDK is the smallest safe next slice (if any), the proposed task text outline for it, and for any SDK where it is not feasible whether #5320 should record that as a documented capability (name the doc page).
5. State what is UNMEASURED (e.g. no toolchain was run; every claim is READ from source).

**Not in scope:** changing any code, adding a branch or PR, running the Rust/Java/C# toolchains or containers, editing docs or issues other than commenting the report on #5320.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Read-only task: no worktree changes shipped, no containers, no builds.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

Deliverable: the report comment on cleat#5320 and the artifact. No branch expected. Every claim carries READ, MEASURED or UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
