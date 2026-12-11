---
section: fixed
---
- **Release binaries are built with Go 1.27.5, which fixes six standard-library vulnerabilities published 2026-12-08 (cleat#4926).** Five are in
  `net/http` and `mime/multipart` (`GO-2026-7052`, `GO-2026-7051`, `GO-2026-7049`, `GO-2026-7039`, `GO-2026-7037`) and one in `encoding/json`
  (`GO-2026-7038`); govulncheck v1.9.0 reported all six reachable with the previous toolchain. `golang.org/x/net` moves to v0.64.0 for
  `GO-2026-7051`'s module half, and the Dockerfiles' builder stages move to `golang:1.27.5-bookworm` by digest.
