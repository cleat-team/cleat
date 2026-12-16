---
section: added
---
- **Live tenant key listing.** `GET /api/keys?live=true` returns all enabled, unexpired keys for the authenticated tenant and sets `live_only` to `true`. This includes live keys outside the default listing’s recent history window.
