---
section: fixed
---
- **The repository's Go toolchain is now go1.27.5, which carries the standard-library fixes for GO-2026-7037, -7038, -7039, -7049, -7051 and -7052 (cleat#4920).** The `toolchain` line in every `go.mod` and in `go.work`, the `FROM golang:` pins in `Dockerfile` and `scripts/docker/python-toolchain.Dockerfile`, and the install hint in `make tools-go` moved from go1.27.4. `govulncheck` reports those six as reachable in go1.27.4's `net/http` and `mime/multipart`, through `httptest.NewServer` in the plugin mock servers. `golang.org/x/net` moved from v0.63.0 to v0.64.0 in the five modules that require it, because GO-2026-7051 is also fixed there. A worker built from a checkout, or from the Dockerfile, is built with the fixed standard library.
