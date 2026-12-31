---
section: fixed
---
- **`GET /api/admin/health`'s `schema` object omitted `latest_shipped`, `latest_applied` and `pending` when they were zero or empty (cleat#4996).** Each key was omitted on its
  own: a worker that was behind on its schema but had applied nothing dropped `latest_applied` and still served the other two, and a worker whose schema state had not yet
  been recorded (a plugin schema behind before any core check had run) served `behind: true` with none of the three. It had always served all three whenever it was behind
  (the 0.8.0 change that declared the body's type made them `omitempty` values). A behind worker now serves all three, zero values and `pending: null` included, and a worker
  that is not behind serves none of them. The served document now types `latest_shipped` and `latest_applied` as nullable, although the handler never sends null.
