---
section: upgrade
---
- **Removed the exported Go field `plugin.CallContext.DB` (cleat#4879).**
  The field exposed the engine's pool and was used only in in-tree test
  fixtures. Plugins that referenced the field or set it in a struct literal
  must update their source. Keep the scoped `Environment.DB` handle supplied
  at `Init` and pass the operation's context to `Exec` and `Query`. A nil
  handle means the plugin received no database access.
