---
section: fixed
---
- **MySQL parent-close enforcement locked unrelated runs while checking their parent (cleat#4410).**
  The enforcement now reads children through `idx_instances_parent_policy`, so closing a parent no
  longer scans a tenant-wide index or locks rows of workflows unrelated to it; the deadlock retry
  test now forces a cycle between the closing parent's two children.
