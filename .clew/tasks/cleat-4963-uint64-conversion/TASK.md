cleat#4963: keep the uint64 conversion the 32-bit Linux build requires, with a nolint reason

**Scope, first line: `cmd/cleat-worker/process_rss_linux.go` and its test. One line, with the reason.**

## Why this task exists

PR #4961's fix round removed the `uint64` conversion on `unix.Sysinfo_t.Totalram` as "redundant". It is redundant only on 64-bit: in `golang.org/x/sys@v0.50.0` `Totalram` is `uint32` on **linux/386 and linux/arm** (and the 32-bit mips variants), while `unit` is `uint64` — so the file, which is `//go:build linux`, does not compile there. Nothing shipped or in CI covers those targets, which is why it did not block, but the property was established deliberately one commit earlier and the lint gate cannot see the difference.

## For this task

1. Restore the conversion and suppress the lint finding at the site, the repo's own convention (`engine/component_precompile_cgo.go:85,87`):

   ```go
   ram := uint64(si.Totalram) //nolint:unconvert // Totalram is uint32 on linux/386 and linux/arm; the conversion is required there
   ```

   and the same for the test's `want`/log line, as the review prescribed.
2. Prove it: `GOOS=linux GOARCH=386 CGO_ENABLED=0 go build ./cmd/cleat-worker` and the same for `GOARCH=arm`, both green, alongside `lint-go` green and the normal tests.

## Acceptance

- Both 32-bit builds green, `lint-go` green, `go test ./cmd/cleat-worker` green; the red-before shown (the two builds fail on the parent commit).
- `Refs #4963`, `Refs #4196`; `no-changelog: no behaviour change on shipped platforms` with the policy line.

CONTRACT.md is binding and wins where this file and it disagree.
