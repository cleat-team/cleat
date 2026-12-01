---
section: added
---
- **The change feed's tables exist, and the feed is off (cleat#4553).** Migration 014 adds four empty tables on PostgreSQL (`change_feed_meta`, `workflow_changes`, `workflow_change_heads`, `workflow_change_marks`), a nullable `workflow_payloads.query_state_digest`, and `admin.change_feed_enable(schema)` and `admin.change_feed_disable(schema)`. Nothing writes to the tables and no route reads them yet, so nothing changes for any run. `admin.drop_tenant` now deletes a tenant's rows in the three feed tables.
