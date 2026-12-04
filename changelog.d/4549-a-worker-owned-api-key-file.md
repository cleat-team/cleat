---
section: added
---
- **`--api-key-file` lets the worker own its tenant API key: it creates the file mode 0600 when it
  is absent and never prints the value (cleat#4549).** A worker started without a key printed an
  auto-generated one into its log, so a Docker Compose stack had to mint a key before the worker
  started and every app had to grep the log for it. A file readable by group or other is refused at
  startup, and a key in the file that no longer resolves is reported in the worker's log rather than
  showing up only as a 401 in the app; that check hashes the key through the newly exported
  `auth.HashAPIKey`, the same reviewed lookup-hash path the request middleware uses, so the worker
  adds no second hashing site. The legacy log banner remains for a worker started without the flag,
  now marked not for production.
