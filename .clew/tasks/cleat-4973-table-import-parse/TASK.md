cleat#4973: parse a table import as a reftype then limits, so a valid module importing a table is not refused

**Scope, first line: `wasm/scan_strict.go` and its test. One switch case, its comment, and the covering tests.**

## Why this task exists

PR #4972 (slice 2 of #4946) landed `wasm.StrictImportList`, and its `case 1, 2:` reads a table import exactly like a memory import: limits immediately after the kind byte. The binary table type is `reftype limits` — the reftype byte (`0x70` funcref, `0x6f` externref) comes first — so a legal module that imports a table is refused as unparseable (exit 2 from `cleat capability-check`).

Measured at develop `49e2e0a5` with a scratch test (not committed there), on these 23 bytes:

```
00 61 73 6d 01 00 00 00    magic + version
02 0d                      import section, 13 bytes
01                         one import
03 65 6e 76                "env"
03 74 62 6c                "tbl"
01                         kind: table
70                         reftype: funcref
00 01                      limits: flags 0, min 1
```

`StrictImportList` returns `the import section has 1 trailing bytes after 1 imports`. The parser reads flag=`0x70`, min=`0x00`, and leaves `0x01` as trailing. `wasm-tools parse` of `(module (import "env" "tbl" (table 1 funcref)))` emits exactly these bytes and `wasm-tools validate` accepts them, so the module is legal. Real toolchain output imports tables (`__indirect_function_table` under emscripten dynamic linking).

## For this task

1. `case 1:` reads the reftype byte, then the limits exactly as `case 2:` reads them today (flags, min, and max when flags is `0x01`). `case 2:` is unchanged. Anything else (a shared-table flag `0x02`/`0x03`, an unknown reftype) keeps the strict refusal with a message naming what it saw.
2. Tests, each with its red-before (they fail on `develop`'s current code):
   - a table import with limits flags `0x00` (min only) and with `0x01` (min+max);
   - both reftypes (`0x70` funcref, `0x6f` externref);
   - a module importing a function **and** a table, so a byte-count coincidence cannot pass the single-import case.
3. The `case 1:` comment states the table encoding and cites the binary-format clause, the way `case 0` and `case 3` already do.

## Acceptance

- The scratch fixture above (and its variants) parse; `StrictImportList` still refuses the truncated/overrun shapes its existing tests pin.
- Each new test's red-before shown on `develop`; `go build`, `go vet`, `go test ./wasm/...` green; the repo-wide guards (`lint-go`, the tree-scanning CI jobs) green.
- One changelog fragment: `cleat capability-check` no longer refuses a valid module that imports a table (operator-visible fix), or the policy line that decides it.

CONTRACT.md is binding and wins where this file and it disagree.
