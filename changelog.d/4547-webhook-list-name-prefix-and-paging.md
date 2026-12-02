---
section: added
---
- **`GET /webhooks` finds one owner's webhooks: a `name_prefix` filter, and `limit` with a cursor in the `X-Next-Cursor` response header (cleat#4547).** An app that names its webhooks `<owner>.<suffix>` lists one owner's with `?name_prefix=<owner>.`; the prefix is checked as a name's characters are, an empty one is a `400`, and `_` matches only `_`. The body is still a bare JSON array. A request with none of the new parameters returns the same bare array, every live webhook, in the same order, as before; only webhooks created in the same instant are now ordered by `id`, where their order was undefined.
