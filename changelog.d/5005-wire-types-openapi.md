---
section: fixed
---
- **`GET /api/admin/health`'s `schema` object omitted `latest_shipped`, `latest_applied` and `pending` when they were zero or empty (cleat#4996).** A worker that was
  behind on its schema but had applied nothing, or whose pending list was empty, served `behind: true` with none of the three keys, although it had always served all
  three whenever it was behind (the 0.8.0 change that declared the body's type made them `omitempty` values). A behind worker now serves all three, zero values and
  `pending: null` included, and a worker that is not behind serves none of them.
