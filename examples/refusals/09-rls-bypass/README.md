# 09: two tenants on a connection that bypasses row-level security

**Entry.** Row-level security is what keeps one tenant's rows from another's. A PostgreSQL superuser, or a role
with `BYPASSRLS`, is never subject to it. With one tenant that does not matter and the worker starts. With two or
more, the worker refuses to start, and `--require-auth=false` and `--rls-check=off` do not lift the refusal.

## What it shows

There is no source: the input is a database and a role. The runner migrates a scratch database, connects as the
container's `postgres` superuser, and:

1. starts a worker with one tenant (the default one). It starts. This is the control.
2. creates an org and a second tenant with `cleat-worker --create-org` and `--create-tenant`.
3. starts the worker again. It refuses.

## The command

```sh
./run.sh 09
```

```sh
CLEAT_DATABASE_URL="$DSN" "$WORKER" --create-org acme
CLEAT_DATABASE_URL="$DSN" "$WORKER" --create-tenant first --org "$ORG"
CLEAT_DATABASE_URL="$DSN" "$WORKER" --api-addr 127.0.0.1:0 --require-auth=false
```

## Measured (2026-12-28, `./run.sh 09`)

Creating the second tenant is not refused here: it succeeds and the worker warns that the database "now holds 2
tenants" and that its next start will refuse. The start then logs, in the `msg` field:

```
refusing to start: this worker connects as "postgres", which is not subject to row-level security, and the database holds 2 tenants, so nothing on this connection keeps one tenant's data from another's. Why it is not subject to it:
  - the connecting role "postgres" is a superuser, and PostgreSQL never applies row-level security to a superuser
  - the connecting role "postgres" has the BYPASSRLS attribute

With one tenant there is nothing to keep apart, and that configuration still starts. --require-auth=false and --rls-check=off do not lift this refusal.
```

followed by the fix (connect as the `cleat_app` role, keep the owner DSN for `--migrate-db`). The worker exits 1.
The count is 2 because the default tenant is one of them.

## Notes

- Code: `engine/rls_check.go:258-275` builds the message, and `DecideRLSMultiTenant` (`:230-235`) draws the
  line at more than one tenant (READ).
- **UNMEASURED: the "refusing to create a tenant" variant** (`engine/rls_check.go:262`). It is produced by the
  tenant-create route of the admin API, which answers 409 with it (READ: `cmd/cleat-worker/api_admin_provision.go:203-210`).
  That route returns 404 unless the worker runs with `--enable-admin-api` (READ: `cmd/cleat-worker/app.go:113-119`) and
  needs an operator credential. Minting one is a credential-handling step this directory does not take on, so
  the creation path shown here is the command-line one, which warns and does not refuse.
- Not shown: connecting as the non-superuser `cleat_app` role, which is the fix.
