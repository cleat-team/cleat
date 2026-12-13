// POSITIVE control for a route OUTSIDE the typed-start family (cleat#4877).
//
// The operationId is pinned by the document's own test
// (openapi_routes_test.go: TestOperationIDsAreUniqueAcrossTheDocument); this
// fixture is what fails if the document stops carrying it, if the path moves,
// or if the body's shape changes.
//
// requestBody is indexed WITHOUT `?.` or `!` on purpose: the pinned shape is
// requestBody.required = true (an absent body is a 400), and a `!` would
// silently accept a document that made it optional. Measured: dropping
// `required` turns `["content"]` into TS2339 "possibly undefined" -- the red
// we want.
import type { operations } from "./api";

type SignalBody =
  operations["post_api_workflows_by_id_signal"]["requestBody"]["content"]["application/json"];

// payload is optional in the pinned shape, so both forms must compile.
export const minimal: SignalBody = { signal_name: "payment_received" };
export const withPayload: SignalBody = {
  signal_name: "payment_received",
  payload: "{\"order\":42}",
};
