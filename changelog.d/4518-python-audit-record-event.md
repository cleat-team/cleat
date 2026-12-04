---
section: added
---
- **The Python SDK wraps `audit-log`'s `record_event` as `Plugins.audit_record_event(event_type, details, event_id=None)` (cleat#4518).** It appends one event to the calling workflow's tenant's audit chain, synchronously, and returns `AuditRecordEventResult` whose `recorded` is true when the event is in the chain — either appended by that call or already recorded under the same dedup key. `event_id`, when supplied, overrides the default step-based dedup key; it is omitted from the request when it is `None`. The call needs a database and a tenant context at call time, as before.
