---
section: fixed
---
- **`cleat build` retries a transient module-fetch error instead of failing the build (cleat#4453).** A transient stream error from the checksum database (`stream error: … INTERNAL_ERROR`) or a 5xx/429 from the module proxy during the build's `go mod tidy` or `go build` failed the whole build, and a re-run was the only remedy. Each of those two commands is now run up to 3 times (pauses of 2s and 4s, so up to 6s of waiting per command), with one line on stderr for each retry. A checksum mismatch (`SECURITY ERROR`) is never retried. `cleat init`'s own `go mod tidy` is unchanged and still does not retry.
