---
section: fixed
---
- **MySQL: a schedule's next fire time can be later than 2038-01-19 (cleat#4630).** `workflow_schedules.next_run_at` and `last_run_at`, and the scheduler plugin's `schedules.next_run_at` and `last_run_at`, were `timestamp(6)`, which ends on that date; a cron whose next fire was further out (from about 2034 a leap-day or yearly schedule) failed with `Error 1292` on create or on the claim that advances it. They are `datetime(6)` now (core migration `015`, scheduler plugin step 6), and the due-query compares with `UTC_TIMESTAMP(6)`, which also stops a schedule reading as due early or late in a MySQL session whose `time_zone` is not UTC (cleat#4686). PostgreSQL and SQL Server are unchanged.
