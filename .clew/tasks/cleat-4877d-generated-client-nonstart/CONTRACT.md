**Parent:** cleat-4877-openapi-whole-api

## Goal

The generated-client CI check proves a **non-start** route: `.github/workflows/openapi-client.yml` exercises `POST /api/workflows/{id}/signal` through the generated types. Nothing about what the script asserts for the start route changes.

## Files

- Edit: `scripts/openapi-client-check/correct.ts`, `misspelled.ts` (or a new fixture pair), `tsconfig.positive.json`, `tsconfig.negative.json`, `scripts/run-openapi-client-check.sh` (fixture wiring only), `.github/workflows/openapi-client.yml` (only if path filters need the new files).
- Edit only if needed: `cmd/cleat-worker/openapi_client_check_document_test.go` (child B has already relaxed `len(paths) == 1`).

## Deliverables

1. A positive fixture importing the generated client's `operations["post_api_workflows_by_id_signal"]` (the operationId pinned by child B's contract) and type-checking a correct call: `{signal_name: "...", payload?: "..."}`.
2. A negative fixture misspelling that required field and being **refused** by tsc — the negative control must fail on the non-start route's required field, not on the start route.
3. Exit statuses stay 0 (typed client supported) / 1 (finding about the document) / 2 (UNMEASURED). No new network dependency; the fixture builds from the real handler via the existing mockStore sidecar path.

## Acceptance

- Red-before recorded: remove the signal operation from the document -> the positive fixture fails to compile (exit 1); restore and verify. Also show the negative control refusing the misspelled field for the right reason.
- Run the script end to end and record its output and exit status in the PR body (this is the parent ledger item for the generated-client run against a non-start route).
- `Closes nothing.` on its own line; `Refs #4877`. Tests/CI/scripts need no changelog fragment.
- Public wording.