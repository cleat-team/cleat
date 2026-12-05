---
section: added
---
- **SQL Server has the change feed's tables and its switch, with the feed off (cleat#4553).** Migration 026 adds `dbo.workflow_changes`, `dbo.workflow_change_heads`, `dbo.workflow_change_marks` and the one-row `dbo.change_feed_meta` switch, with a `TenantFilter_*` security policy on each tenant table, and `admin.change_feed_enable` / `admin.change_feed_disable`. `admin.drop_tenant` now deletes a dropped tenant's feed rows after its `workflow_instances` rows. Nothing writes to the tables (the statement triggers are a follow-up), nothing reads them and nothing sweeps them, so the feed must stay off and no run or route changes.
