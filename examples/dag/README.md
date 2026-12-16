# DAG Pipeline

Demonstrates a diamond dependency-graph pipeline using the `dagplugin` package: extract, classify + translate (parallel), then summarize.

## What it shows

- `dagplugin.NewDAG` / `AddTask` for building a directed acyclic graph of tasks
- `dagplugin.(*DAG).Execute` for level-by-level execution via `ChildWorkflow` / `AwaitAllChildren`
- `parent_outputs` in child inputs for flowing results from upstream to downstream tasks
- `dagplugin.(*DAG).Output` for retrieving individual task results

## Build

```bash
cleat build -o /tmp/out ./examples/dag/
```

## Run

Deploy child workflows named `extract`, `classify`, `translate`, and `summarize` before running the pipeline. Each child receives the original input and the outputs of its immediate parents.

```bash
cleat deploy --name dag /tmp/out/pipeline.wasm
cleat run --wasm /tmp/out/pipeline.wasm --entry-point pipeline \
  --input '{"text":"raw document content","lang":"en"}'
```

## Key files

- `pipeline.go` — pipeline entry point and child workflow dependencies
- `pipeline.json` — workflow definition metadata
- `pipeline_test.go` — unit tests for the DAG workflow
