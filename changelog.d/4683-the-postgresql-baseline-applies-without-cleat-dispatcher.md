---
section: fixed
---
- **A PostgreSQL install by a role that cannot create `cleat_dispatcher` (managed PostgreSQL) stopped at the first migration (cleat#4683).** `001_schema.sql` granted to
  `cleat_dispatcher` in four places without checking the role existed, so a connection that could not create it failed with `role "cleat_dispatcher" does not exist`
  before any later file ran. Each grant is now guarded on the role existing, so the install applies with the cross-tenant path off and the existing notice. A database
  that applied the earlier file keeps starting: the chain check accepts that file's checksum for PostgreSQL version 1, and no other.
