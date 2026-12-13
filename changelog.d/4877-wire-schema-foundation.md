---
section: added
---
- **`GET /api/openapi.json` declares the run and history response bodies it used to leave as a placeholder (cleat#4877).** Seven
  operations now publish a typed success body — `GET /api/workflows`, `GET /api/workflows/{id}/terminal`,
  `GET /api/workflows/{id}/history`, `GET /api/dead-letters`, `GET /api/instances/{id}`, `GET /api/instances/{id}/state` and
  `GET /api/instances/{id}/events` — as references to the new `WorkflowInstanceWire` and `EventRecordWire` components, with the
  pagination headers those handlers actually set (`X-Total-Count`, and `X-Next-Cursor` on the run listing). Properties that exist
  only because of how the engine stores or leases a row are marked `x-cleat-non-contract` and the document explains the marking;
  cleat#4935 replaces those with declared wire types. A generated client can now type these responses instead of receiving `{}`.
