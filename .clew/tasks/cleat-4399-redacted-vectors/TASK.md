cleat#4399: the redacted copy's fourth vector becomes engine's 26-byte literal, so "the SAME literals" is true and the guard is as strong as its comment claims

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cleat/internal/redacted/`'s test vectors and, only if the wording needs it, the package comment in `cleat/internal/redacted/redacted.go`, one `changelog.d/` fragment. It must not change `engine/`'s tests. It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4399 (found by cleat-review reading #4392): `cleat/internal/redacted/redacted.go`'s package comment says the two copies of the redaction helper are "held equal by tests that assert the same **LITERAL** expected values" (engine's `TestRedactedBodyIsItsSizeAndAShortHashAndNothingElse` / `TestADivergenceNamesItsBodiesAndNeverPrintsThem` and this package's `TestBodyIsItsSizeAndAShortHashAndNothingElse`). **Three of the four vectors are the same; the fourth is `{"a":1}` in `cleat/` and a 26-byte request in `engine/`.** So the claim overstates the guard: an engine-only change to how a 26-byte body is named would not turn the `cleat/` test red. The filer's preferred fix is the second of the two offered — **make the fourth vector the same literal in both**, so the sentence is true and the guard is as strong as it says.

**Read at your head, and quote what you find:** `cleat/internal/redacted/redacted.go`'s package comment; `cleat/internal/redacted/redacted_test.go`'s four vectors and their expected strings; engine's `a_divergence_names_its_bodies_and_never_prints_them_test.go` (the 26-byte request literal and its expected `[redacted: 26 bytes, sha256=0dc4fab9a4425bbe]`); `engine/helpers.go`'s `redactedBody`.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4399` on a line of its own, whose body says "Closes nothing."**

1. **Make the fourth vector identical:** take engine's 26-byte request **literal** (read it from the engine test named above — copy the bytes, not the description) into `cleat/internal/redacted`'s test, with the same expected string `[redacted: 26 bytes, sha256=0dc4fab9a4425bbe]`. Leave engine's tests untouched; say why that side was chosen.
2. **The claim is now true, and shown to be:** the PR body lists all four vectors side by side (cleat's test vs engine's) and demonstrates the equality; the package comment's sentence stays as it is (or is corrected to exactly what is true — quote before/after).
3. **A mutant that shows the guard is real:** revert the fourth vector to `{"a":1}` → the test fails because the expected text for the 26-byte body no longer matches (name red test). Revert before commit.
4. **One `changelog.d/` fragment** only if the change is user-visible (it is test-only — say `none` and why, per the repo's changelog rules).

**Not for this task:** any change to `engine/`'s tests or the shared behaviour; the package's `Body` implementation; any other vector; any migration.

## Acceptance

- The four vectors are the same literals in both copies; the claim's wording is true; the mutant is red and named; engine's tests are untouched.
- `gofmt`, `go vet`, `go test ./cleat/internal/redacted/` and `./engine/` (the named tests at least).
- What the task asks for is built, or the PR says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
