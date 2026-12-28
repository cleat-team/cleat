# 04: I/O

**Entry.** Workflow code must not do I/O on its own: a replay on another worker would see a different file, a
different network answer, or fail. I/O goes through a recorded host call.

## What it shows

| source | rule | result |
|---|---|---|
| `testdata/go/net_http` | Go `E005`, `net/http` | refused |
| `testdata/go/os_file` | Go `E010`, `os.ReadFile` | refused |
| `ts/fetch.ts` | TypeScript `TS005`, `fetch` | refused |
| `python/read_file.py` | Python `PY002`, `open()` | refused |

## The command

```sh
./run.sh 04
```

```sh
"$CLEAT" vet --lang go ./testdata/go/net_http
"$CLEAT" vet --lang go ./testdata/go/os_file
"$TSCHECK" ts/fetch.ts
PYTHONPATH="$REPO_ROOT/python-sdk" "$PY" -m cleat_sdk.vet python/read_file.py
```

## Measured (2026-12-28, `./run.sh 04`)

```
Workflow:13: E005: direct net/http calls are non-deterministic (network failures, DNS, timeouts vary)
    → Use h.DurableCall() with a service name instead.
Workflow:12: E010: os package operations (files, env, processes) differ across replays and are not allowed
    → Use h.DurableCall() with a service name instead of direct OS operations.
ts/fetch.ts:3:21: TS005 fetch: ambient network I/O is not recorded; call a plugin through the host
python/read_file.py:6: PY002: File I/O is not allowed in workflow code: file system operations produce non-deterministic side effects across replays.: [suggestion: Use fetch() or HostCalls instead]
```

Each exits 1.

## Notes

- `os.Getenv` is refused by the same checker: `E010` and `E016` both fired when run by hand (MEASURED, not a runner
  row).
- The Python summary reads `1 functions, 0 in durable closure, 1 errors`: the checker flagged `open()` in an entry
  function that makes no durable call (the runner's output).
