---
section: added
---
- **`GET /api/openapi.json` declares the core, admin and infrastructure response and request bodies it used to leave as a
  placeholder (cleat#4877).** The infrastructure probes, the worker-level admin routes, keys, tenant policy, schedules,
  definitions, libraries, the OpenAPI document itself and the seven engine-installed version routes now publish typed success
  bodies and, where the endpoint decodes one, a declared request body with the requiredness the handler actually enforces.
  Responses the server serialises whole are declared as mirrors over the storage types, compared against them in both
  directions so a field added to either side fails by name; replies whose shape was an anonymous struct or a map became named
  wire types with identical JSON. `WorkflowDefWire.gc_eligible` is marked `x-cleat-non-contract` as the interim position that
  cleat#4935 replaces. No route, response, status or body changes.
