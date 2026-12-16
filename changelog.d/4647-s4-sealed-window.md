---
section: added
---
- **Workers sealing published state can order a PostgreSQL window by state key (cleat#4647).**
  Use `order_by=state.<key>` on a single PostgreSQL store to sort the newest configured
  query-state window in either direction. Pages use offsets and report coverage in the
  query-state response headers.
