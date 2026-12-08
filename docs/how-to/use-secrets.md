# Per-tenant secrets

Third-party credentials — payment keys, CRM tokens, model API keys — stored
encrypted, scoped to a tenant, and referenced from a workflow by name.

**The value never reaches the guest, and never reaches event history.** That is
the point of the design, and it is what makes this different from putting a
credential in `kvstore`.

## Set up a master key, once

```sh
head -c 32 /dev/urandom | base64
```

Give it to every worker and to `cleatctl` as `CLEAT_SECRET_MASTER_KEY`, or write it to a
file and set `CLEAT_SECRET_MASTER_KEY_FILE` to its path ([Read the key from a
file](#read-the-key-from-a-file)).

**From the environment, never a flag.** A flag value appears in `ps`, in
`/proc/<pid>/cmdline` to any local user, and in whatever records the command
line — a container spec, a systemd unit, a shell history. "The environment" may carry
the key itself or the path of a file that holds it; either way the key is never on
the command line. `cleatctl` reads the same four variables, and their `_FILE` forms,
in `set-secret`, `reseal-secrets`, `set-deployment-secret` and
`reseal-deployment-secrets`; `retire-secret` needs no key.

**Keep it.** Secrets are sealed under a key derived from it, so losing it means
losing every stored value. There is no recovery path, deliberately.

A worker started without it, on a deployment that holds secrets, **refuses to
start**. The alternative is a worker that runs fine until the first workflow
needing a credential, then fails from inside a plugin call with an error that
does not mention keys. This holds on all three databases, and it includes
secrets belonging to a suspended tenant and secrets that have been retired,
since either can be revived and needs the key to be read again.

If the worker cannot read the secrets table at all, it also refuses, and says
so. Without a key it cannot tell whether it would fail on its first plugin
call, so it does not assume it would not.

## Read the key from a file

Each of the four variables below has a `_FILE` form: set it to a path, and the
content of that file is used in place of the inline value. A running process cannot
change its own environment, so the file form is what lets a worker pick up a new key
without a restart.

| inline | file form | the file holds |
|---|---|---|
| `CLEAT_SECRET_MASTER_KEY` | `CLEAT_SECRET_MASTER_KEY_FILE` | the base64 key |
| `CLEAT_SECRET_MASTER_KEY_VERSION` | `CLEAT_SECRET_MASTER_KEY_VERSION_FILE` | the integer version |
| `CLEAT_SECRET_MASTER_KEY_PREVIOUS` | `CLEAT_SECRET_MASTER_KEY_PREVIOUS_FILE` | the previous base64 key |
| `CLEAT_SECRET_MASTER_KEY_PREVIOUS_VERSION` | `CLEAT_SECRET_MASTER_KEY_PREVIOUS_VERSION_FILE` | its integer version |

**These are not the payload-encryption variables.** The key that encrypts workflow
payloads is a separate key, set by worker **flags** (`--encryption-key-file` and its
siblings), not by these variables; see
[Rotate the payload encryption key](rotate-payload-encryption-key.md).

**One form per name, never both.** If a name and its `_FILE` form are both set to
something other than whitespace, cleat refuses rather than picking one:

```
both CLEAT_SECRET_MASTER_KEY and CLEAT_SECRET_MASTER_KEY_FILE are set; set exactly one
```

At boot a worker logs `the secret master key configuration is unusable` and exits;
`cleatctl` prints the error. Different names may use different forms: the key from a
file and the version inline is fine. A path that cannot be read is an error too:
`read CLEAT_SECRET_MASTER_KEY_FILE: open <path>: no such file or directory`.

**What is trimmed.** Leading and trailing whitespace in the file, a trailing newline
included, is removed, so the output of `base64` or `echo` can be written as it is. A
space or a tab *inside* the key is not removed and fails as
`secret master key is not valid base64`. A line break inside it is skipped by the
base64 decoder, so a key wrapped across lines, or a file with CRLF line endings,
is accepted. An empty or whitespace-only key file counts as not set. An empty
current-version file means version 1; an empty previous-version file, with a
previous key set, is the half-configuration error described under
[Rotate the master key](#rotate-the-master-key). Any other version file holds a bare
positive integer, and anything else is refused:
`CLEAT_SECRET_MASTER_KEY_VERSION must be a positive integer, got "two"`.

### Reloading without a restart

The files are read again at boot and on every `SIGHUP`, and one reload swaps the key
ring for both tenant secrets and deployment secrets. On a worker with payload
encryption configured, the same signal reloads the payload key first; if that is
refused, the secret key is not reloaded either, and the only log line is about the
payload key (read `reloadKeyRingsOnSIGHUP`, `sighup_reload.go:111-127`). Look for a
`payload encryption key` error.

- **Replace a file by writing a new file and renaming it over the old one**, so a
  reload never reads half a key.
- **A new key needs a new version number.** A running worker refuses a reload that
  gives an already-live version different key bytes (`reload refused: key version 1
  is already live under different key bytes …`) and keeps its live ring. A restart
  does not make that check, so always write a new version number.
- **The reload is refused, and the live ring kept, if the new ring cannot open every
  stored secret.** So empty the `_PREVIOUS` files only after `reseal-secrets` and
  `reseal-deployment-secrets` both report nothing left. A configuration error on reload logs
  `SIGHUP: the secret master key configuration is unusable, keeping the live ring`
  and the worker keeps running; at boot the same error stops it.
- **Only file content is picked up.** Switching a name between inline and `_FILE`,
  pointing a `_FILE` at another path, or setting a `_FILE` variable that was not set
  at boot all need a restart. **So set all four `_FILE` variables at boot**, pointing
  at files that may start empty.
- **Write the four files in this order, and send `SIGHUP` only after the last one:**
  previous key, previous version, current version, current key. Each in-between state
  is refused rather than read as a valid ring, so a restart or a `cleatctl` command
  that happens mid-way fails loudly instead of reading the new key under the old
  version number. Do not run `cleatctl` against these files, or restart a worker,
  until all four are written. To drop the previous key, empty both `_PREVIOUS` files,
  then signal.
- **A worker with no key** can be given one this way only on a deployment that holds
  no secrets yet: with tenant secrets stored, a worker without a key refuses to start (see
  [Set up a master key, once](#set-up-a-master-key-once)). Start it with
  `CLEAT_SECRET_MASTER_KEY_FILE` pointing at an existing empty file, then write the
  key and send `SIGHUP`.
- **Check that it took effect.** A successful reload logs `SIGHUP: key reload complete`
  with `secret_key_versions`. Read the versions in that line: a reload of files that
  have not changed yet also logs "complete", with the old versions.

Steps 1 and 4 of [Rotate the master key](#rotate-the-master-key) can each be done by
rewriting the files as described above and sending `SIGHUP` to every worker. The
fleet-wide gate in step 2 applies unchanged.

### File permissions

Recommended, not enforced (cleat does not check the file's mode): readable only by
the process that needs it. Own it by the worker's user with mode `0400`, or by root
and a group the worker's user is in with mode `0440`. The worker image runs as a
non-root user, so a file readable by root only fails at boot with
`read CLEAT_SECRET_MASTER_KEY_FILE: open …: permission denied`. Keep the file out of
the image and out of the repository.

### Example: a Kubernetes Secret mounted as files

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: cleat-master-key
stringData:
  master-key: "<base64 of 32 random bytes>"
  master-key-version: "1"
  previous-key: ""          # present but empty until the first rotation
  previous-key-version: ""
---
# in the worker's pod spec
spec:
  securityContext:
    fsGroup: 2000           # group-owns the mounted files, so a non-root worker can read them
  volumes:
    - name: secret-key
      secret:
        secretName: cleat-master-key
        defaultMode: 0440
  containers:
    - name: cleat-worker
      volumeMounts:
        - {name: secret-key, mountPath: /etc/cleat/secret-key, readOnly: true}
      env:
        - {name: CLEAT_SECRET_MASTER_KEY_FILE, value: /etc/cleat/secret-key/master-key}
        - {name: CLEAT_SECRET_MASTER_KEY_VERSION_FILE, value: /etc/cleat/secret-key/master-key-version}
        - {name: CLEAT_SECRET_MASTER_KEY_PREVIOUS_FILE, value: /etc/cleat/secret-key/previous-key}
        - {name: CLEAT_SECRET_MASTER_KEY_PREVIOUS_VERSION_FILE, value: /etc/cleat/secret-key/previous-key-version}
```

Notes (Kubernetes behaviour, from its own documentation):

- Mount the whole volume, not with `subPath`: a `subPath` mount is not updated when the
  Secret changes.
- The kubelet updates mounted files after a delay and does not signal the process.
  Check the **version** file, which is a number and not a secret, and send the signal
  yourself: `kubectl exec <pod> -- sh -c 'kill -HUP 1'`. Then confirm the new versions
  in the `SIGHUP: key reload complete` line. Do not print the key file to check it.
- Keep the previous-key entries in the Secret and empty them to retire the key:
  deleting an entry removes the file, and the next read is
  `read …_PREVIOUS_FILE: open …: no such file or directory`, a refused reload.
- One Secret swaps all its files together, so the write order above is the
  orchestrator's concern there; it still applies to files written by hand.

## Write a secret

```sh
printf %s "$API_KEY" | cleatctl --db "$DSN" set-secret <tenant-uuid> --name openai
```

The value is read from **stdin**, or `--from-file`, for the same reason the
master key is not a flag.

Writes are **operator-only** — no request path in cleat writes here. Tenant
self-service needs an ownership story this does not yet have, and would let one
tenant probe the namespace of another.

## Retire a secret

```sh
cleatctl --db "$DSN" retire-secret <tenant-uuid> --name openai
```

Stops it resolving: any `${secret:openai}` lookup after this fails with the
same "not found" error as a name that was never set. Needs no master key —
retiring changes only `disabled_at`, never the encrypted value, so an operator
cutting off a leaked credential during an incident is not blocked on
`CLEAT_SECRET_MASTER_KEY` being available.

**Reversible.** Run `set-secret` again for the same name — a real rotation, not
just a revival — and it starts resolving again. There is no separate "revive"
command; `set-secret` already writes the value an operator would need to bring
one back.

`--dry-run` shows what would change without changing anything.

## Rotate the master key

A key is named by an integer **version** that you declare. A deployment that has
never rotated is on version 1 without saying so: every stored secret carries
`key_version = 1`, and `CLEAT_SECRET_MASTER_KEY` with no version means version 1.

| variable | meaning |
|---|---|
| `CLEAT_SECRET_MASTER_KEY` | the **current** key: every write is sealed under it |
| `CLEAT_SECRET_MASTER_KEY_VERSION` | its version; defaults to `1` |
| `CLEAT_SECRET_MASTER_KEY_PREVIOUS` | the key being retired: **read only**, never used to write |
| `CLEAT_SECRET_MASTER_KEY_PREVIOUS_VERSION` | its version; **required** with the previous key |

Each also has a `_FILE` form; see [Read the key from a file](#read-the-key-from-a-file).

Half a configuration is an error, not a default: a previous key with no version,
a version with no key, and two versions holding the same key are all refused at
startup, because each has an obvious reading that is not yours and guessing would
seal rows under a key you did not pick.

To move from version 1 to version 2:

1. Generate the new key. Give **every worker** `CLEAT_SECRET_MASTER_KEY=<new>`,
   `CLEAT_SECRET_MASTER_KEY_VERSION=2`, `CLEAT_SECRET_MASTER_KEY_PREVIOUS=<old>`,
   `CLEAT_SECRET_MASTER_KEY_PREVIOUS_VERSION=1`, and give `cleatctl` the same.
   (Each variable may use its `_FILE` form instead.) Each worker logs the versions
   it can open (never the keys).
2. **You do not have to time this by hand.** Every worker publishes the key
   versions it can open in `admin.workers`, and a write at version *v* —
   `set-secret` under the new key, and every row `reseal-secrets` moves — is
   **refused while any live worker cannot open *v***. The refusal names the
   workers (host, pid, and the versions each opens); roll the ring out to them,
   or wait for them to stop, and run it again. Nothing is written by a refused
   attempt.
3. `cleatctl reseal-secrets --dry-run` reads and verifies every secret and writes
   nothing. Then run it without `--dry-run`.
4. When `reseal-secrets` (and `reseal-deployment-secrets`, if this deployment holds
   deployment secrets) report nothing left on version 1, remove the `_PREVIOUS`
   variables (or, with the `_FILE` forms, empty the `_PREVIOUS` files).

`reseal-secrets` is online and can be interrupted and re-run. It verifies the new
ciphertext opens **before** it writes, and its write is conditional on the row
still being what it read, so a `set-secret` that lands in the middle is kept and
not overwritten with the older value. It covers suspended tenants and retired
secrets, and leaves `disabled_at` and `updated_at` alone. It exits non-zero while
anything is left, including a secret that **no configured key can open**, which
it reports by tenant and name and never skips.

**A worker with no master key blocks every write.** It would fail the first
workflow that resolves the secret, so `set-secret` is refused while one is live,
and says which. Configure `CLEAT_SECRET_MASTER_KEY` (or its `_FILE` form) on it, or wait
for it to stop (a stopped worker leaves the registry within seconds).

**Waiting.** A worker holds a database lock while it starts (it publishes its keys
and reads every stored secret under it), and a write holds it briefly. Each waits
up to a bounded time and then says what it was waiting for — "workers that are
booting", or "a set-secret or reseal-secrets is running" — instead of hanging.
On MySQL the lock is exclusive, so workers starting together take turns.

A worker whose ring cannot open some stored version **refuses to start** and names
the version and how many rows carry it. A worker still holding a `_PREVIOUS` key
that rows no longer use starts, and says so.

## Reference it from a workflow

Inside a plugin call argument, write `${secret:NAME}`:

```go
h.DurableCall("llm", "chat", `{
  "provider": "openai",
  "api_key": "${secret:openai}",
  "messages": [...]
}`)
```

The host substitutes the value on the way in to the plugin. For `llm`
specifically, `api_key` is optional and overrides the provider key from the
worker's `--plugin-config` for that one call — a tenant with no `api_key`
uses the operator's configured key, same as before this field existed.
`chat_stream` takes the same field.

**The same reference works in an `http.fetch` request**, which is where a
credential is most often needed:

```go
h.DurableCall("http", "fetch", `{
  "url": "https://api.example.com/v1/charges",
  "method": "POST",
  "headers": {"Authorization": "Bearer ${secret:stripe_key}"},
  "body": "{...}"
}`)
```

Write the reference, not the credential. Putting the real value in that request
puts it in `event_history.request`, where the only thing in front of it is
`engine.Redact` — a field-name heuristic, described below. It reads a key as
words and matches `token`, `secret`, `password`, `credential`, `authorization`
and `api key`, plus any string value that is a real JWT (a header and claims
that decode to JSON, with an `alg`), and it returns other non-JSON input
untouched. It does not match `X-Auth`, a `Cookie`, or a key in a URL query
string, where the field name is `url`. Keys that only describe a secret, such as
`token_usage`, `max_tokens` or `password_policy`, are left alone.

A reference naming a secret the tenant does not have is a **permanent** error,
not a retryable one: retrying cannot create it, and a retry budget spent on a
typo reports as a timeout.

A call made with no tenant in context passes the reference through as literal
text rather than resolving it. One worker serves many tenants, so resolving
against a default would risk sending another tenant's credential; literal text
fails at the far end, loudly, against the right blast radius.

## Send a secret to a declared service

A **declared service** (a `--services-file` entry, or `--service-endpoints`)
receives a body exactly as the workflow wrote it, references included, so a
workflow can put `${secret:NAME}` in a service body just as it can in an
`http.fetch` body. The worker resolves it on the way out, past the recorder, so
the event history keeps the reference.

**Limit which secrets may go to one service** with the entry's `secrets` list:

```json
{"services": {
  "billing": {"url": "https://billing.internal", "grants": "open",
              "secrets": ["billing_api_key"]}}}
```

With that list, a body referencing `${secret:billing_api_key}` is resolved and
sent; a body referencing any other secret is refused **permanently, before any
request is made**, in both the call and the `--idempotency-key-ops` replay. A
body with two references is checked in full, not only the first. MEASURED:
`TestAReferenceOutsideTheServicesSecretsAllowlistIsRefusedBeforeDialling`,
`TestEverySecretInABodyIsChecked`, `TestAReplayAlsoHonoursTheSecretsAllowlist`.

- **Omit `secrets`** and today's behaviour holds: any reference a workflow
  writes is resolved. MEASURED: `TestNoSecretsListIsTodaysBehaviour`.
- **`"secrets": []`** is an allowlist that names nothing: every reference is
  refused. It is not the same as omitting the field. MEASURED:
  `TestAnEmptySecretsListPermitsNoSecret`.
- An entry in the list must be a name the reference grammar accepts (letters,
  digits, `.`, `_`, `-`, 1-128 characters), with no duplicate. Both are boot
  errors. READ, `decodeServiceEntry`.

**The guest never chooses a header name.** A workflow chooses a service, an
operation and a body; the header names come from the operator's declaration.
That is what makes the next paragraph safe to reason about.

### What a service learns about the caller

Every request to a declared service carries three identity headers, set by the
worker and **overwriting any value the request already held**:

| header | value |
|---|---|
| `X-Cleat-Tenant` | the tenant the run belongs to |
| `X-Cleat-Run-Id` | the workflow instance id |
| `X-Cleat-Workflow` | the workflow definition name |

A caller with no tenant (a tenantless call) sends no `X-Cleat-Tenant` header at
all, rather than an empty one. READ, `applyServiceHeaders`.

**Trust these headers only under the operator credential, or when you have bound
the presented tenant credential to that same tenant.** The operator credential is
an optional per-service credential the operator holds and tenants never see:
`credential_header` names the header, and `credential_file` or `credential_env`
supplies its value, read once at boot. Its value is never logged, never put in
an error, never recorded and never hashed (the boot hash carries the header name
and a presence flag only). READ, `readServiceCredential` and
`serviceDeclsCanonical`.

Why the distinction matters — **the forged-header example the design asks for**.
Suppose an app accepts a request on a *tenant-supplied* credential alone and then
trusts `X-Cleat-Tenant`. Tenant A can call the app by another route, present its
own valid credential, and set `X-Cleat-Tenant: B`. The app accepts it and acts
for B. That is not prevented by anything cleat does, because the header value is
only as trustworthy as the credential beside it. Under the **operator**
credential, the same request carries no `X-Cleat-Tenant`-bearing credential the
tenant controls: the app refuses it for lack of the operator credential. Use the
operator credential, or bind each tenant credential to exactly one tenant.

A `credential_header` of `Authorization` is allowed; the reserved names are
`Idempotency-Key`, `traceparent`, `Content-Length`, `Content-Type`, `Host`,
`X-Cleat-Tenant`, `X-Cleat-Run-Id` and `X-Cleat-Workflow`, refused
case-insensitively because the worker sets them itself. READ,
`checkServiceHeaderName`.

Redirects are refused, so no header — credential included — leaves the declared
host. READ, the three `CheckRedirect` sites in `cmd/cleat-worker/setup.go`;
MEASURED by `TestACredentialDoesNotLeaveTheDeclaredHost`.

## What is guaranteed, and how

**The guest never holds the value.** A workflow writes a reference. Nothing
returns a secret to WASM — there is no `secrets.get` host call, deliberately,
because it would put plaintext in guest memory and in whatever the guest passed
onward.

**Event history records the reference, not the value.** This is structural
rather than a redaction rule, and it holds on both paths for the same reason.

`PluginCall` records `PluginInput: inputJSON` and separately hands that same
string to the plugin function; substitution happens *inside* a wrapper around
that function, so the recorder cannot observe it.

`DurableCall` is the same shape one layer out: `engine/durablecalls.go` calls
`callService(..., requestJSON, ...)` and then records `Request: requestJSON`
from the SAME variable, and `callintent.go` writes its write-ahead intent row
from that variable BEFORE dispatch. Substitution happens downstream of both,
inside the service caller, so neither the event nor the intent can see a
resolved value.

`TestSecretResolutionStaysPastTheRecorder` asserts that nothing in package
`engine` calls `ResolveSecretRefs`, because moving resolution up into the engine
would write the plaintext into history with no behavioural test failing — the
call would still succeed.

**Workflow data is stored as sent and redacted where it leaves the system.** Since
cleat#3581 nothing rewrites a start input, a signal payload or a recorded event on
the way in or out of the database, so a replay reads exactly what the workflow was
given. The history and event APIs, the live stream, the dashboard, the log lines and
`cleatctl debug`/`replay` output apply `engine.Redact` to what they show (`cleatctl`
prints the stored value with `--no-redact`). A tenant reading its own workflow's
status and result over the API gets it as stored; `?redact=true` asks for the
redacted view. **What that means for a secret you put in workflow data: it is in
`event_history`.** Turn on payload encryption (`--encrypt-sensitive-payloads` with
`--encryption-key-file`; see `docs/how-to/rotate-payload-encryption-key.md`) if that
can happen, and prefer a `${secret:...}` reference, which keeps the value out of the
record entirely. Rows stored before the change stay redacted.

That distinction matters because `engine.Redact` is a **field-name heuristic**:
it catches `password` and `token`, and would not catch a credential under a
field named `config`. Keeping the value out of the recorded string entirely does
not depend on guessing field names.

**A value cannot break out of its JSON string.** References sit inside quotes,
so a value containing `"` would otherwise terminate the string and let the rest
be read as structure — turning a secret into a way to reshape the document the
plugin receives. Values are escaped on substitution.

**One tenant's key does not open another's.** The encryption key is derived per
tenant via HKDF, and the tenant id is additional authenticated data, so a
ciphertext moved between rows fails to open rather than decrypting.

## What is not covered

- **Workers the registry cannot see.** The gate protects against the workers it can
  see. A worker from before this release that does not appear in `admin.workers`
  is invisible to it, and a registry row with no key set is read as "opens version
  1 only". So **complete the upgrade to a release with the gate before the first
  rotation**; a rotation begun while older workers are still running is not
  protected against them.
- **A worker stalled for more than five minutes that is still serving.** A writer
  counts a worker live if its heartbeat is within five minutes. A worker that stops
  heartbeating for longer while still handling work is invisible to a writer. When
  its own membership loop next runs it notices the gap, re-registers and re-checks,
  and **stops** if it now holds a secret it cannot open — which bounds the
  exposure to the stall; it does not remove it. That holds for every `--heartbeat`
  the worker accepts: it refuses to start with one of 150s or more, because above
  that a stall could outlast the writer's five minutes yet end before the worker
  called it a lapse. A worker's boot counts too: the gap is measured from when it
  registered, so a boot slower than the threshold re-checks on its first tick.
- **An external KMS.** The master key is supplied directly.
- **References outside plugin call arguments.** Workflow input, signals and
  schedule payloads are not scanned.
- **Reading a secret back.** There is no `get-secret`. Values go in and are used;
  they do not come out.

## Failure modes

**A reference naming a secret that is not set is an error, not an empty
string.** Substituting `""` would send an empty credential and the failure would
arrive from the third-party service as an authentication error naming nothing.

**A malformed reference is not a reference.** `${secret:has space}` does not
match, so it reaches the plugin as literal text rather than being
half-interpreted.

**No tenant in context means no substitution.** The reference passes through
unresolved rather than being resolved against a default tenant, which would hand
one tenant's credential to a call made on behalf of nobody.

**A retired secret fails resolution exactly like a name that was never set** —
the same "not found" error, not a distinct "retired" one, so a workflow's error
handling does not need to know the difference. `retire-secret` sets
`disabled_at`; it does not delete the row or touch the ciphertext, which is
what makes the reversal above possible.

**Deleting a tenant deletes its secrets**, by `ON DELETE CASCADE`.
`cleatctl drop-tenant` reports the count.
