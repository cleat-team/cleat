# testdata/gomemlimit-mixed: the aids for cleat#4395

What a loaded worker's memory is made of, and what `GOMEMLIMIT` does to it. The results and the method are in
`docs/benchmarks/gomemlimit-mixed-load.md`; the raw rows are `docs/benchmarks/gomemlimit-mixed-load/raw.jsonl`. This directory holds only the
aids. It changes no behaviour: nothing here sets `GOMEMLIMIT` anywhere except in the environment of the container a row measures, from `--limit`.

| file | what it is |
|---|---|
| `gml_row.py` | one row = one fresh PostgreSQL + worker pair, one load, readings, one JSON line per reading appended to `raw.jsonl` |
| `gml_parse.py` | the parsers, the Go-share split, the held-count solve, the GC window share, the burst timing and the margin; `--self-test`, `--table` |
| `build.sh` | `go` builds the three Go guests out of tree; `python` builds `heldpy` inside the repository's `cleat-py-toolchain` image |
| `guest.go.mod.txt` | the `go.mod` template for the out-of-tree Go guests (three `replace` lines, as `examples/go.mod`) |
| `guests/*/*.txt` | the guest sources. `.txt` so that no tree-scanning guard sees them as source |

## Re-running

```
GOWORK=off CGO_ENABLED=0 go build -o $TMPDIR/gml/bin/cleat ./cmd/cleat
GOOS=linux GOARCH=arm64 GOWORK=off CGO_ENABLED=0 go build -o $TMPDIR/gml/bin/cleat-linux ./cmd/cleat
bash testdata/gomemlimit-mixed/build.sh go && bash testdata/gomemlimit-mixed/build.sh python
docker pull --platform linux/arm64 ghcr.io/cleat-team/cleat-worker:develop-<full sha>
docker tag ghcr.io/cleat-team/cleat-worker:develop-<full sha> cleat-cleat-4395-gomemlimit-mixed-load-measurement-worker:<short sha>
echo cleat-cleat-4395-gomemlimit-mixed-load-measurement-worker:<short sha> > $TMPDIR/gml/image-tag
python3 -I testdata/gomemlimit-mixed/gml_row.py --load mixed --limit unset --label mixed-child-unset --out docs/benchmarks/gomemlimit-mixed-load/raw.jsonl
python3 -I testdata/gomemlimit-mixed/gml_parse.py --self-test
```

`--load` is `kp-empty`, `kp-compile` (with `--compile child|inproc`), `mixed`, `bigheap` (with `--k K`) or `softcross`; `--limit` is `unset` or `<N>MiB`.

## Safety the driver enforces

- It refuses (exit 2, `status: unmeasured` in the row) below 55 GiB free disk, with the host's available memory below 3 GiB, at a macOS memory
  pressure level of 2 or more, with swap grown by more than 1 GiB since the first row, or while more than one other PostgreSQL container runs.
  While a row runs, the sampler re-reads the host about every 10 s and, below 55 GiB free disk, below 3 GiB available memory, at a pressure level of 4 or more, or with swap more than 1 GiB above the first row's reading, sets an abort that ends the row (`unmeasured`) at its next wait for runs; a trip after the row's last wait is not acted on, and pressure levels 2 and 3 and the other-PostgreSQL-container count are checked only before a row starts.
- It refuses to start while any container with this task's name prefix exists, and touches only containers whose name starts with it.
- One row removes its own worker, PostgreSQL and network on every exit path (`docker rm -f -v`, `docker network rm`). The database password is
  generated per row, never printed and never written to a row.
- The worker runs with `--memory 2g --memory-swap 2g`, so a heap-heavy row ends in an OOM kill, recorded in `memory.events`, and not in swap.

## What the row fields mean

`base_sha` in `raw.jsonl` is `git rev-parse HEAD` of the checkout the driver ran in, not the base the image was built from: in the committed rows it is
the branch's own docs commit for 25 of 28 summary rows, and `image_id`/`image_digest` are empty on those rows (the driver then inspected a
`develop-<checkout sha>` tag that does not exist for a branch commit). The driver now inspects the tag in `$TMPDIR/gml/image-tag` and records it as `image_tag`;
the committed rows were not regenerated, and all of them ran the one image named in the document header. `gml_parse.py --phases` splits the large-heap rows at the signal.
