# 10: a bad schedule is refused at creation

**Entry.** Creating a schedule with a cron expression that does not parse, a timezone that does not exist, or an
unknown misfire or overlap policy is refused with a 400 that quotes the validator's own message, before anything
is stored. Without that, a bad cron would be silently "repaired" later (it falls back to firing daily) and an
unloadable timezone to UTC (READ: the header of the route test named in the notes).

## What it shows

`bodies/*.json` are the request bodies. Each bad one is bad in exactly one field; `valid.json` is the control.

| body | bad field |
|---|---|
| `bad_cron.json` | `cron`: `not a cron` |
| `bad_timezone.json` | `timezone`: `Mars/Olympus` |
| `bad_misfire_policy.json` | `misfire_policy`: `sometimes` |
| `valid.json` | none |

## The command

```sh
./run.sh 10
```

```sh
curl -sS --max-time 15 -w "\nHTTP %{http_code}\n" -H "Content-Type: application/json" --data @bodies/bad_cron.json "http://$API/api/schedules"
```

## Measured (2026-12-28, `./run.sh 10`)

```
{"error":"cron: \"not a cron\" has 3 field(s), want 5: minute hour day-of-month month day-of-week"}
HTTP 400
{"error":"cron: timezone \"Mars/Olympus\": unknown time zone Mars/Olympus"}
HTTP 400
{"error":"cron: misfire policy \"sometimes\": want \"catch_up\" or \"skip\""}
HTTP 400
{"idempotent_replay":false,"status":"created"}
HTTP 201
```

The last one is the valid body.

## Notes

- Handler: `handleCreateSchedule`, `cmd/cleat-worker/server.go:3415`; route `POST /api/schedules`,
  `cmd/cleat-worker/routes_core.go:349` (READ).
- The same messages are pinned, per field and with "nothing written", by the route test
  `cmd/cleat-worker/a_schedule_create_route_refuses_bad_fields_test.go` (READ). This entry shows them live on a real
  worker. `overlap_policy` and a negative `catch_up_limit` are refused the same way and are in that test; not run here.
- The worker runs with `--require-auth=false` and no credential is used.
