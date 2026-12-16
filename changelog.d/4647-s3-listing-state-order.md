---
section: added
---
- **Workflow listings can order by a declared published state key (cleat#4647).**
  Use `order_by=state.<key>` with cursor pagination. Absent values sort last in either direction.
  Deployments that seal published state return HTTP 422 for state ordering.
