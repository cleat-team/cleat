// THE NEGATIVE CONTROL FOR THE NON-START ROUTE. It MUST NOT compile.
//
// "signalName" for "signal_name" leaves the REQUIRED key absent. Measured on
// today's document (closed body): TS2561 "... 'signalName' does not exist ...
// Did you mean to write 'signal_name'?". Measured against a copy with
// additionalProperties:true: TS2322 "Property 'signal_name' is missing". Both
// refusals name signal_name, so this fixture pins the requiredness the parent
// contract pins -- not inline-vs-$ref, not open-vs-closed.
//
// The SCRIPT asserts the message names "signal_name". Status alone is not
// enough: measured, a document with this operation deleted refuses this file
// with TS2339 ("Property 'post_api_workflows_by_id_signal' does not exist"),
// which the status classifier reads as a satisfied negative control over a
// document that does not contain the route at all.
import type { operations } from "./api";

type SignalBody =
  operations["post_api_workflows_by_id_signal"]["requestBody"]["content"]["application/json"];

export const misspelled: SignalBody = { signalName: "payment_received" };
