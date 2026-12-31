---
section: added
---
- **`cleatctl deploy plugin` runs on MySQL and SQL Server, and `engine.PluginLoader` has statements for both (cleat#4005).** The command was
  refused on those two dialects because the loader's six statements were PostgreSQL-shaped (`$N` placeholders, `ON CONFLICT`, `NOT deprecated`);
  on MySQL it failed with `Error 1064` at `ON CONFLICT`. The loader is now built for a dialect (`engine.NewPluginLoaderForDialect`;
  `NewPluginLoader` still builds the PostgreSQL one), and every statement takes its placeholders from the dialect. A version stays immutable on
  all three: redeploying the same bytes is a no-op and different bytes are refused, naming both checksums. MySQL and SQL Server run a plain
  `INSERT` and read a duplicate-key error as "already deployed" instead of upserting, so the refusal cannot turn into an update.
  `DeprecatePlugin` on an already-deprecated version succeeds on MySQL as it already did on PostgreSQL. Reading a plugin's `config` on SQL Server
  failed before this and now works.
