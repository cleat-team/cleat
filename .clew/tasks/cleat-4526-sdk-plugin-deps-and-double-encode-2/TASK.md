cleat#4526: deploy-time plugin dependencies are empty and a JSON-string return double-encodes — report the plugins a workflow uses, name what cannot be known, and teach the return idiom

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleat/build_metadata.go` and `cmd/cleat/main.go` (the metadata and `derivePluginDeps`), `cleat/pluginclients/` (a typed client), each SDK's quick-start documentation and the examples that teach the double-encoding, the Python vet's rule set only if the warning lands there, their tests, and one `changelog.d/` fragment. It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4526 (measured on `release/v0.6.0` `70e51029`, every SDK): (1) **every deploy printed `plugins: map[]`** although each workflow calls `audit-log.record_event` and `notifications.send_webhook` with literal names — so the deploy/install refusal for unmet plugin dependencies (#3600) and `--allow-missing-plugins` protect nothing; non-Go targets never fill `PluginDeps` (`cmd/cleat/build_metadata.go`, `nonGoMetadata`), Go's `derivePluginDeps` records only that `plugin_call` is used, and no typed client exists for `notifications`. (2) **returning an already-serialized value double-encodes the run result in every SDK**, and Python's examples teach it: `GET /api/workflows/:id` gives `"result": "\"{\\\"status\\\": …}\""`.

**Prior work, read-only reference:** a prior plan for this task (the same task text, before the CTO ruling that raised the limit) is on disk at `task_state/cleat-4526-sdk-plugin-deps-and-double-encode/artifacts/plan.md`, with its reviews beside it. Read it for the itemisation and the cut list, then **re-derive your own plan** — the ruling changed the time limit and nothing else.

**Read at your head, and quote what you find:** `cmd/cleat/build_metadata.go`'s `nonGoMetadata` and where the deployed metadata is printed; `derivePluginDeps` in `cmd/cleat/main.go` ("we know plugin_call is used but not which specific plugins"); `cleat/pluginclients/` (the existing auditlog/email/webhookingest typed clients and the code that generates them); each SDK's entry-point analysis that already parses source (the vet); the quick starts and the examples named in the issue (the Python `json.dumps` default idiom, Java's `PlaceOrder`); `tiers.yaml`'s note that this is "resolved" for Java's saga port.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4526` on a line of its own, whose body says "Closes nothing."**

**What to build:**
1. **Plugin dependencies (first; the correctness half):** extract **literal** plugin names from `plugin_call` / `PluginCall` / `pluginCall` in each SDK's existing analysis pass (Go, Python, TypeScript, Rust, Java, C#), fill `PluginDeps` for non-Go targets, and make Go's `derivePluginDeps` record names, not just the fact of a call. **A `notifications` typed client** in `cleat/pluginclients/` so a Go author can get fidelity. **When the name cannot be determined, say `unknown` in the deploy output — never an empty map** — and make the unmet-dependency refusal treat `unknown` honestly (say what it does).
2. **The return idiom (second; cut here first if time runs out):** one sentence in each SDK's quick start — "return a value, not a JSON string" — and fix the examples that teach the pattern (Python's `json.dumps`, TypeScript's `JSON.stringify`, Java's `"{...}"`, Rust's `to_string`). **A build-time warning is wanted but optional:** if the SDK's analysis can tell an entry point's declared return type is a string and its body returns a serialized value, warn; if not cheap in this task, say so and stop at the docs.
3. **Tests:** a fixture deploy prints the literal plugins it uses (audit-log, notifications); a fixture with a non-literal call prints `unknown`, not empty; the typed client round-trips; per SDK, a workflow returning a dict/object stores the **object** (GET's `result` decodes once). Mutants: drop the extraction → the fixture's plugin list empty/red; re-encode → the decode-once test red.
4. **One `changelog.d/` fragment** (`fixed:`/`changed:` — say which).

**Not for this task:** the deploy/install refusal's own semantics (#3600), the SDK wire formats, any other host call, any migration.

## Acceptance

- The deploy output names the plugins a literal-calling workflow uses on every SDK, and says `unknown` where it cannot know.
- The examples no longer teach double encoding, and at least one per-SDK test proves the object form stores once.
- Mutants shown; each SDK's tests run; `gofmt`, `go vet`, the guards.

CONTRACT.md is binding and wins where this file and it disagree.
