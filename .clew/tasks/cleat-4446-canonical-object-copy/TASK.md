cleat#4446: `writeCanonical` writes an object's canonical text straight into its parent, so a hostile deep body costs size, not depth × size

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/request_identity.go` (`writeCanonical`) and its tests, one `changelog.d/` fragment if behaviour ships. It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4446 (measured by cleat-review3, a throwaway test): `writeCanonical` builds each object level's canonical text into a `strings.Builder` per level and writes that level's text into the parent's — so a deep object costs about **depth × size** in copying; a 2 MiB string under 255 nested objects with keys reordered (so the equal-bytes fast path cannot help) cost **~140 ms and ~1 GiB of cumulative allocation per comparison**. It runs only when two bodies differ as bytes (a cross-language replay or a divergence), the depth is capped at 256, and the body is guest-controlled, so a workflow that replays many large nested requests pays it repeatedly. Arrays already write directly into the parent's builder; objects take the slow path, and the existing hostile-body test has no object-nested case.

**Read at your head, and quote what you find:** `engine/request_identity.go`'s `writeCanonical` (the object branch and the array branch), `maxCanonicalDepth`, `TestAHostileRequestBodyIsComparedQuicklyAndAsBytes` (why it misses this), and the issue's measured numbers.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4446` on a line of its own, whose body says "Closes nothing."**

1. **Make the object branch write directly into the parent's builder**, the way the array branch does (or otherwise remove the per-level copy), with **byte-identical canonical output** — the canonical form is a compatibility surface: replay comparison depends on it, so prove equality on a corpus (existing golden/fixture cases plus a generated set of nested objects).
2. **The test the issue asks for:** the object-nested hostile case (a 2 MiB string under 255 nested objects, keys reordered) with a **stated bound** — the comparison's allocation/time bounded near size rather than depth × size; report the before/after numbers from your own run (the issue's 140 ms/1 GiB is the before; re-measure).
3. **Mutant:** restore the per-level copy → the bound test goes red.
4. **One `changelog.d/` fragment** if behaviour ships (`changed:`/none — say which).

**Not for this task:** the equal-bytes fast path, the depth cap, the diff/replay protocol, any migration, any other JSON canonicaliser.

## Acceptance

- Canonical output is byte-identical (the corpus test proves it) and the hostile object case is bounded near size; the numbers are in the PR; the mutant is red.
- `gofmt`, `go vet`, `go test ./engine/`, the guards.

CONTRACT.md is binding where this file and it disagree.
