---
section: upgrade
---
- **A PostgreSQL database first created or migrated by this release is refused by 0.5.0 to 0.6.x workers (cleat#4683).** The release ships a changed `001_schema.sql`, and a
  database records its checksum, which those workers do not accept: they stop at version 1 with `foreign migration chain`. Rolling a worker back to 0.5.0 to 0.6.x
  therefore works only for a database created before this release, and the way back for any other is a restore from backup. A database upgraded from 0.6.x keeps the
  earlier checksum and starts under both.
