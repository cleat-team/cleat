# 03: order

**Entry.** Workflow code must run its steps in the same order every time. Anything whose order the language leaves
open is refused: goroutines, which the scheduler interleaves differently on each run, and map iteration, which Go
deliberately randomises.

## What it shows

| source | rule | result |
|---|---|---|
| `testdata/go/goroutine` | Go `E001`, a `go` statement | refused by `cleat vet` and by the build |
| `testdata/go/map_iteration` | Go `E021`, ranging over a map | refused |
| `ts/shared_memory.ts` | TypeScript `TS004`, `SharedArrayBuffer` | refused |

## The command

```sh
./run.sh 03
```

```sh
"$CLEAT" vet --lang go ./testdata/go/goroutine
"$CLEAT" build -o "$OUT/e001" ./testdata/go/goroutine
"$CLEAT" vet --lang go ./testdata/go/map_iteration
"$TSCHECK" ts/shared_memory.ts
```

## Measured (2026-12-28, `./run.sh 03`)

```
Workflow:9: E001: goroutines introduce non-deterministic scheduling across replays
    → Use child workflows (h.ChildWorkflow) for parallelism.
Workflow:11: E021: non-deterministic map iteration at <repo>/examples/refusals/03-order/testdata/go/map_iteration/map_iteration.go:11:2: ranging over map[string]int of type map[string]int produces non-deterministic iteration order
    → collect keys via slices.Sorted(maps.Keys(map[string]int)), then iterate over sorted keys
ts/shared_memory.ts:3:29: TS004 SharedArrayBuffer: shared memory and threads have no deterministic replay
```

The build row exits 1 and the output directory holds no files (`files written: 0`). The runner replaces the
checkout path with `<repo>`.

## Notes

- The Go examples keep a durable call (`h.DurableCall`) so that each is a durable entry point and the refusal is
  the rule named, not a missing entry point.
- The `E021` advice line names the accepted alternative (sorted keys). Not run here (UNMEASURED).
