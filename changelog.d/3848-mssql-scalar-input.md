---
section: fixed
---
- **SQL Server accepts a JSON scalar as a workflow input or a schedule input, as PostgreSQL and MySQL already did (cleat#3848).** The two CHECK constraints
  on those columns used the one-argument `ISJSON`, which is 0 for a bare string, number, boolean or `null`, so starting a workflow or creating a schedule
  with `"Alice"`, `5`, `true` or `null` as its input failed with a constraint violation (a 500 over HTTP). Migration `migrations/mssql/054_a_json_scalar_input_is_stored.sql`
  recreates both constraints with `ISJSON(..., VALUE)`; malformed JSON is still refused.
