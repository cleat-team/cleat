# How to use plugins from workflows

## Overview

Plugins are external services that workflows call via `h.PluginCall(pluginName, functionName, inputJSON)`. Unlike built-in `DurableCall` operations that target a service+operation pair registered with the worker, plugins are independently versioned WASM modules, designed so that installing, updating or deprecating one does not require restarting the worker.

> That is the design, and it is why the resolution path reads the database per
> call. **It is not yet true end to end**: the *installing* half is unwired, so
> a community plugin can be installed but not run. Everything this guide teaches
> uses the plugins bundled into the binary, which need no install at all -- see
> [Installing community plugins](#installing-community-plugins).

Plugins a workflow is most likely to call:

| Plugin name         | Purpose            | Functions                        |
|---------------------|--------------------|----------------------------------|
| `llm`               | LLM chat completion| `chat`                           |
| `slack-notify`      | Slack messaging    | `send_message`                   |
| `pagerduty-alert`   | Incident management| `trigger_incident`               |
| `webhook-ingest`    | Webhook sourcing   | `await_webhook`                  |
| `pgvector`          | Vector search      | `search`, `upsert`, `upsert_batch`, `delete` |

> This table used to be headed *"Available built-in plugins"*, which reads as
> the complete set. It is a handful of them: the worker links many more. What
> these have in common is that this guide uses them, not that they are all there are.
> For the set the binary in front of you actually carries, ask it --
> `cleat-worker --list-plugins` -- because that is a build-time fact and a number
> written here would be a census that drifts.

For durable JSON state and ordered event logs, see
[Durable storage from a workflow](#durable-storage-from-a-workflow).
(READ: `plugins/kvstore/host_functions.go:67`; `plugins/eventstore/host_functions.go:68`.)

## Configuring plugins

Plugins are configured via a JSON file passed to the worker with the `--plugin-config` flag:

```bash
cleat-worker --db "$CLEAT_DATABASE_URL" --plugin-config ./plugins.json
```

The config file supports environment variable substitution with `${VAR}` syntax:

```json
{
  "llm": {
    "provider": "anthropic",
    "api_key": "${ANTHROPIC_API_KEY}",
    "default_model": "claude-sonnet-4-20250514"
  },
  "slack-notify": {
    "bot_token": "${SLACK_BOT_TOKEN}",
    "default_channel": "#workflow-alerts"
  },
  "pagerduty-alert": {
    "routing_key": "${PD_ROUTING_KEY}",
    "severity": "warning"
  },
  "webhook-ingest": {
    "base_url": "https://webhooks.example.com",
    "default_timeout_secs": 300
  }
}
```

To switch LLM providers, change the `provider` field:

```json
{
  "llm": {
    "provider": "openai",
    "api_key": "${OPENAI_API_KEY}",
    "default_model": "gpt-4o"
  }
}
```

The worker picks up the config at startup.

> Corrected (cleat#3027): this said *"a subset of plugins (like `llm`) are
> bundled ... others (like `slack-notify`) are installed via `cleat plugin
> install`"*, and the example chosen for the second half is bundled. Measured on
> a tree build then, `cleat-worker --list-plugins` reported 22 linked plugins and
> `slack-notify` was one of them -- along with all four in the table above. So
> nothing in this guide requires an install.

## Calling a plugin

Use `h.PluginCall(pluginName, functionName, inputJSON)` from within any workflow entry point. The call is durable: it is recorded in the event history and replayed during recovery.

> The first argument is the plugin's **registered name**, which is not always its package directory:
> `audit-log` is `plugins/auditlog`, `webhook-ingest` is `plugins/webhookingest`, `email-notify` is
> `plugins/email`, and so on. `cleat-worker --list-plugins` is the truth for a given build; it prints
> one line per plugin as `name version description`.

```go
func SummarizeOrder(h cleat.HostCalls, input string) error {
    var req struct {
        OrderID string `json:"order_id"`
        Details string `json:"order_details"`
        Prompt  string `json:"prompt"`
    }
    if err := json.Unmarshal([]byte(input), &req); err != nil {
        return fmt.Errorf("invalid input: %w", err)
    }

    chatInput := map[string]interface{}{
        "model": "claude-sonnet-4-20250514",
        "messages": []map[string]string{
            {"role": "system", "content": "You are an order processing assistant. Summarize orders concisely."},
            {"role": "user",   "content": req.Prompt},
        },
        "max_tokens": 500,
    }
    chatJSON, _ := json.Marshal(chatInput)

    resp, err := h.PluginCall("llm", "chat", string(chatJSON))
    if err != nil {
        return fmt.Errorf("LLM call failed: %w", err)
    }

    var chatResp struct {
        Content string `json:"content"`
        Model   string `json:"model"`
        Usage   struct {
            InputTokens  int `json:"input_tokens"`
            OutputTokens int `json:"output_tokens"`
        } `json:"usage"`
    }
    if err := json.Unmarshal([]byte(resp), &chatResp); err != nil {
        return fmt.Errorf("failed to parse LLM response: %w", err)
    }

    h.SetQueryState("summary", chatResp.Content)
    return nil
}
```

The JSON input format varies by plugin. Each plugin's manifest documents the expected request schema.

## Handling plugin errors

Plugins can fail for many reasons: the downstream API is down, rate limits are exceeded, or the input is invalid. Always check the error return and handle failures gracefully.

```go
func NotifyOnSlack(h cleat.HostCalls, input string) error {
    resp, err := h.PluginCall("slack-notify", "send_message", input)
    if err != nil {
        // No err.Error(): a call through an interface is unresolvable
        // dispatch to the analyzer (E008), and error is an interface.
        h.DurableLog("slack notification failed")

        // Optionally fall back to a different channel or method.
        fallbackInput := strings.Replace(input, "#workflow-alerts", "#ops-logs", 1)
        resp, err = h.PluginCall("slack-notify", "send_message", fallbackInput)
        if err != nil {
            // Last resort: log and continue. The error's text isn't lost by
            // dropping err.Error() here -- it would still be in the error if
            // this returned it instead of nil; it's discarded deliberately
            // below because a failed Slack notification is non-critical.
            h.DurableLog("fallback slack notification also failed")
            return nil // non-critical failure
        }
    }
    _ = resp
    return nil
}
```

For critical plugin calls, use the retry policy mechanism:

```go
policy := cleat.RetryPolicy{
    MaxAttempts:        3,
    InitialInterval:    1 * time.Second,
    BackoffCoefficient: 2.0,
}

resp, err := h.DurableCallWithOptions(
    cleat.CallOptions{Retry: &policy},
    "payments", "Charge", requestJSON,
)
```

Note that `DurableCallWithOptions` operates on plugin-backed service+operation pairs when the worker has a "payments" service registered. Plugin calls directly via `h.PluginCall` do not yet have built-in retry; implement retry logic in your workflow code if needed.

## Common plugin patterns

### LLM: chat completion

```go
func GenerateResponse(h cleat.HostCalls, input string) error {
    chatInput := map[string]interface{}{
        "model": "claude-sonnet-4-20250514",
        "messages": []map[string]string{
            {"role": "system", "content": "You are a helpful assistant."},
            {"role": "user",   "content": input},
        },
        "max_tokens": 1000,
        "temperature": 0.7,
    }
    chatJSON, _ := json.Marshal(chatInput)

    resp, err := h.PluginCall("llm", "chat", string(chatJSON))
    if err != nil {
        return err
    }

    // Store the result as queryable state.
    h.SetQueryState("llm_response", resp)
    return nil
}
```

### Slack: send message with Block Kit

```go
func SendAlert(h cleat.HostCalls, input string) error {
    msgInput := map[string]interface{}{
        "channel": "#workflow-alerts",
        "blocks": []map[string]interface{}{
            {
                "type": "header",
                "text": map[string]string{"type": "plain_text", "text": "Workflow Alert"},
            },
            {
                "type": "section",
                "text": map[string]string{"type": "mrkdwn", "text": input},
            },
        },
    }
    msgJSON, _ := json.Marshal(msgInput)

    _, err := h.PluginCall("slack-notify", "send_message", string(msgJSON))
    return err
}
```

### PagerDuty: trigger incident on critical severity

```go
func EscalateToOnCall(h cleat.HostCalls, input string) error {
    var failure struct {
        WorkflowName string `json:"workflow_name"`
        InstanceID   string `json:"instance_id"`
        ErrorMessage string `json:"error_message"`
    }
    json.Unmarshal([]byte(input), &failure)

    incidentInput := map[string]interface{}{
        "title":        "Workflow failure: " + failure.WorkflowName,
        "service_name": "cleat-workflows",
        "dedup_key":    failure.InstanceID,
        "severity":     "critical",
        "body":         failure.ErrorMessage,
    }
    incidentJSON, _ := json.Marshal(incidentInput)

    _, err := h.PluginCall("pagerduty-alert", "trigger_incident", string(incidentJSON))
    return err
}
```

### Webhooks: await an inbound event

```go
func AwaitWebhookEvent(h cleat.HostCalls, input string) error {
    // input is {"source_id": "<id>"}: the id POST /ingest/sources returned.
    var in struct {
        SourceID string `json:"source_id"`
    }
    if err := json.Unmarshal([]byte(input), &in); err != nil {
        return fmt.Errorf(`input must be {"source_id": "..."}: %w`, err)
    }
    req, _ := json.Marshal(map[string]string{
        "source_id":  in.SourceID,
        "event_type": "payment.confirmed",
    })

    resp, err := h.PluginCall("webhook-ingest", "await_webhook", string(req))
    if err != nil {
        return fmt.Errorf("await_webhook: %w", err)
    }

    // resp is {"found": true, "payload": ...} once a matching event is waiting
    // and {"found": false} until then.
    h.SetQueryState("webhook_result", resp)
    return nil
}
```

`await_webhook` takes `source_id` (required), `event_type` and `keys`, and rejects any
other field. **It is a single poll**: it returns `{"found": false}` at once when no
event is waiting, so a workflow that has to wait calls it in a loop with a durable
sleep between attempts. Creating the source, the signing secret and the master key
the worker needs for it, delivering an event, and that loop are in
[How to wait for an inbound webhook](wait-for-a-webhook.md).

### pgvector: store and search embeddings

`pgvector` stores embeddings in PostgreSQL and finds the nearest ones by cosine
similarity. It is PostgreSQL only: on MySQL and SQL Server the worker still starts and
every call refuses with `pgvector: requires PostgreSQL; this worker's database is mysql`.

**Declare the collections you use, in the plugin config.** A collection is operator
configuration, not a host call, because each one is global to the deployment and needs an
index:

```json
{
  "pgvector": {
    "embedding_provider": "openai",
    "embedding_model": "text-embedding-3-small",
    "dimensions": 1536,
    "default_collection": "docs",
    "collections": [
      {"name": "faq", "dimensions": 768},
      {"name": "code", "dimensions": 1024}
    ]
  }
}
```

`dimensions` is per collection (a collection that does not name one uses the top-level
value, 1536 by default), from 1 to 16000. Every embedding written to or searched in a
collection must have exactly that length, and a call that does not is refused naming both
lengths. Changing a collection's `dimensions` in the config after it has been created does
not change it: the worker starts, refuses calls that name that collection, and says which
two values disagree. **The `vector` extension is created only when `default_collection` or
`collections` is configured**, so linking the plugin adds nothing to a database that does
not use it.

**The `vector` extension must be usable by the worker's database.** Install pgvector
(0.5.0 or later; 0.8.0 or later for the small-tenant behaviour below) on the server. If
the worker's role may not create extensions, a superuser runs `CREATE EXTENSION vector;`
once, in the worker's database. Without the extension the worker starts and the plugin
registers: `search` with a query vector, and `upsert` and `upsert_batch` with an
embedding, refuse with a message naming the extension and that statement. `delete`, an
`upsert` without an embedding, and a `search` without a query vector still work. A refused
call looks at the server again at most every 30 seconds, so installing the extension needs
no restart, but the indexes are built at the next worker start.

```go
req, _ := json.Marshal(map[string]any{
    "collection": "docs",
    "items": []map[string]any{
        {"external_id": "doc1#0", "content": "first chunk", "embedding": vec0, "metadata": map[string]any{"doc": "doc1"}},
        {"external_id": "doc1#1", "content": "second chunk", "embedding": vec1},
    },
})
resp, err := h.PluginCall("pgvector", "upsert_batch", string(req))
// resp is {"ids": ["<id of item 0>", "<id of item 1>"]}, in item order.
```

`upsert_batch` writes a document's chunks in one statement, one plugin call and one history
event. Every item needs an `external_id`, unique within the call, and an item without an
`embedding` keeps the one already stored under its `external_id`. **Chunk the call**: a
plugin call's input is capped at 2 MiB, which is about 60 items of 1536 dimensions or 120
of 768 (a JSON float is about 22 bytes). The plugin itself accepts 1 to 1000 items. The
Python SDK has `pgvector_upsert_batch`; there is no Go SDK client, so a Go workflow calls
`h.PluginCall` as above.

`search` takes `top_k` up to **1000** and refuses more (it used to be unbounded). Results are
cosine similarity scores, most similar first, and rows with no embedding are never returned.

**Indexes.** The worker builds one HNSW cosine index per collection of 2000 dimensions or
fewer (`pgvector_hnsw_<collection id>`), in the background, after it has started, without
blocking writes. A collection of more than 2000 dimensions has no index and every search
scans it. The role that builds the index must own the table. Under role separation, where
the runtime role does not, each such worker start logs one WARN per collection carrying the
statement to run as the table's owner:

```sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS pgvector_hnsw_<collection id without dashes>
  ON pgvector_embeddings USING hnsw ((embedding::vector(<dimensions>)) vector_cosine_ops)
  WHERE collection_id = '<collection id>';
```

Run that yourself, too, for a large collection: the worker's build waits for every older
transaction and an interrupted build starts again from scratch, so one longer than the time
between deploys never finishes. Until an index exists, searches are correct and slower.

**A tenant with few rows in a collection a larger tenant fills** still gets its `top_k`
rows on pgvector 0.8.0 or later: the search sets `hnsw.iterative_scan` and `hnsw.ef_search`
for its own transaction. Measured on 0.8.1 with 5000 rows for one tenant and 5 for another,
the small tenant got 0 rows with the setting off and the requested rows with it on, and the
same at 25000. HNSW does not promise that every row is reachable, so a tenant asking for
every one of a handful of rows may still get fewer. Before 0.8.0 there is no such setting
and that tenant can get fewer than it asked for; this is UNMEASURED there.

**Upgrading a database whose pgvector plugin ran before this change** (only a custom
binary could have run it): migration version 2 converts the `embedding` column from
`vector(1536)` to `REAL[]`, rows intact. It fails if you created your own `hnsw` or
`ivfflat` index on that column, because the type change rebuilds every index on it: drop
yours first.

## Durable storage from a workflow

`kvstore` keeps small JSON values across runs and workflows within a tenant;
`eventstore` keeps an ordered JSON event log per named stream. The host functions
use the same tables as the HTTP routes, without an HTTP request. Each function
refuses missing tenant context or a non-UUID tenant before any database statement;
reads and writes select only that tenant's rows. (READ:
`plugins/kvstore/host_functions.go:96-110,222,286,867,1029`;
`plugins/eventstore/host_functions.go:175-185,290,659`.)

### The calls and their wrapper names

| Call | Input | Answer | Source |
|---|---|---|---|
| `kvstore.get` | Required `key` | `found`, `value`, `version`, `size`, `too_large` | READ: `plugins/kvstore/host_functions.go:115-133,197-251` |
| `kvstore.list` | Optional `prefix`, `limit`, `after` | `entries` of key metadata, optional `next` | READ: `plugins/kvstore/host_functions.go:136-177,260-417` |
| `kvstore.put` | Required `key`, `value`; optional `expected_version` | `written`, `found`, `created`, `version`, `conflict`, `current_version` | READ: `plugins/kvstore/host_functions.go:709-741,767-943` |
| `kvstore.delete` | Required `key` | `deleted` | READ: `plugins/kvstore/host_functions.go:962-1052` |
| `eventstore.read` | Required `stream_id`; optional `from_sequence`, `limit`, `max_bytes` | `events` of `{sequence, event, created_at}`, optional `next` | READ: `plugins/eventstore/host_functions.go:189-245,261-437` |
| `eventstore.append` | Required `stream_id`, `event` | `sequence` | READ: `plugins/eventstore/host_functions.go:85-87,498-506,551-676` |

| Call | Python `Plugins(h)` | Rust `Plugins::new(h)` | Java `Plugins` |
|---|---|---|---|
| `kvstore.get` | `kvstore_get` | `kvstore_get` | `kvstoreGet` |
| `kvstore.list` | `kvstore_list` | `kvstore_list` | `kvstoreList` |
| `kvstore.put` | `kvstore_put` | `kvstore_put` | `kvstorePut` |
| `kvstore.delete` | `kvstore_delete` | `kvstore_delete` | `kvstoreDelete` |
| `eventstore.read` | `eventstore_read` | `eventstore_read` | `eventstoreRead` |
| `eventstore.append` | `eventstore_append` | `eventstore_append` | `eventstoreAppend` |

READ: `python-sdk/cleat_sdk/plugins.py:1202-1310`;
`crates/cleat-sdk/src/plugins.rs:519-616`;
`crates/cleat-java/src/main/java/cleat/Plugins.java:1511-1687`.
See the [SDK reference](../reference/sdk-api.md#storage-wrappers-in-the-python-rust-and-java-sdks)
for signatures and result types. TypeScript and C# have no typed storage wrappers;
use `pluginCall` / `PluginCall`, including C#'s generic typed overload.
(READ: `packages/cleat-ts/groups/plugins.ts:61`;
`packages/cleat-csharp/src/Bindings/HostCalls.H.cs:33,67`.)

**`get`:** branch on `found` first: a missing key is `found:false`, without an
error. A response too large to deliver has `found:true`, `too_large:true`,
`version` and `size`, with no `value`, never a truncated prefix. `size` is the
value's JSON-encoded length. (READ: `plugins/kvstore/host_functions.go:122-133,229-251`.)

**`list`:** entries normally contain `{key, version, size}` and never values;
normal `size` measures the encoded value. A `too_large` entry instead reports the
entry's own encoded length as it would normally be emitted. It can omit `key`
and `version`; if even the keyless form plus cursor cannot fit the response cap,
the call fails. Pass `next` back unchanged as `after`, keeping the same prefix:
the opaque cursor is bound to the tenant and prefix, and a mismatched cursor is
`invalid_input`. `next` is omitted at the end. Listing reads each selected value
to measure its size, so large values still cost a large read. (READ:
`plugins/kvstore/host_functions.go:153-177,286-294,329-335,429-489,515-557`.)

**`put`:** without `expected_version`, create or overwrite and increment the
version; with it, write only at that stored version. A mismatch is `written:false`,
`found:true`, `conflict:true`, with `current_version`. A missing conditional target
is `written:false, found:false`. `expected_version` must be at least 1; zero is
refused. An absent `value` is refused, but JSON `null` is valid. `created`,
`version`, `conflict` and `current_version` are omitted when false/zero; typed
wrappers decode those omissions as false/zero, so a failed conditional's `version`
is zero, not its current version. (READ: `plugins/kvstore/host_functions.go:709-741,783-788,867-943`.)

**`delete`:** `deleted:true` means a row was removed; a missing key is
`deleted:false`. There is no `found` field. (READ: `plugins/kvstore/host_functions.go:966-973,1029-1052`.)

**`read`:** `from_sequence` is exclusive; use 0 to start at the beginning.
`next` is an integer sequence to pass as `from_sequence`, and is omitted at the
end. Typed wrappers decode an absent `next` as 0; that signals exhaustion in a
result, whereas sending 0 starts a new read. A `too_large` entry has `sequence`,
`created_at`, and `size` (the normal entry's encoded length), with no event body.
To try to recover that body, raise `max_bytes` up to the response cap and re-read
from a sequence **strictly less** than that entry's sequence (the preceding
entry's sequence, or 0). Following `next` skips the oversized event when another
event follows. Page envelope/cursor overhead counts too: even an entry smaller
than the budget can fail to fit. An entry exceeding 32 KiB cannot be delivered
with its body at any `max_bytes`. (READ:
`plugins/eventstore/host_functions.go:189-245,282-287,350-400,443-465`;
`python-sdk/cleat_sdk/plugins.py:409-414`; `crates/cleat-sdk/src/plugins.rs:224-228`;
`crates/cleat-java/src/main/java/cleat/Plugins.java:1035-1050`.)

**`append`:** appends the required JSON `event` to `stream_id`, returning its
allocated `sequence`. An absent event is refused; JSON `null` is valid. Sequence
allocation and the event insert share a transaction, with retry/resynchronisation
for concurrent writers. (READ: `plugins/eventstore/host_functions.go:498-506,570-575,653-676`;
`plugins/eventstore/routes.go:232-379`.)

### Limits, quota and retention

| Limit | As shipped | Source |
|---|---|---|
| Encoded response | 32 KiB | READ: `plugins/kvstore/host_functions.go:37,242-251,443-448`; `plugins/eventstore/host_functions.go:39,418-437,451-465`; write result structs at `kvstore:734-741,971-973`, `eventstore:85-87` |
| Encoded write request (`put`, `append`) | 32 KiB, measured on the re-marshalled decoded request, including its envelope | READ: `plugins/kvstore/host_functions.go:789-801`; `plugins/eventstore/host_functions.go:580-587` |
| Caller-supplied key / stream id | Nonempty, at most 255 UTF-8 bytes; `list.prefix` and its cursor are not key-length bounded | READ: `plugins/kvstore/host_functions.go:53,207-211,257-259,778-782,994-999`; `plugins/eventstore/host_functions.go:54,269-275,564-569` |
| Page entries (`list`, `read`) | At most 100; `limit` ≤0 or >100 uses 100 | READ: `plugins/kvstore/host_functions.go:45,270-272`; `plugins/eventstore/host_functions.go:48,278-280` |
| Encoded page budget | `list`: 24 KiB; `read`: defaults to 24 KiB when `max_bytes` ≤0, clamped to 32 KiB; oversized-entry forms can exceed the preferred budget but must fit the cap | READ: `plugins/kvstore/host_functions.go:43,376-402,443-448`; `plugins/eventstore/host_functions.go:46,282-287,443-465` |
| `eventstore.append` tenant quota | 100,000 events / 256 MiB of stored events; a soft growth bound, so concurrent appends can both pass | READ: `plugins/eventstore/host_functions.go:597-608,636,717-729` |
| Stored-byte accounting for that quota | PostgreSQL: rendered JSONB text bytes; MySQL: LONGTEXT bytes; SQL Server: NVARCHAR bytes; not byte-identical across dialects | READ: `plugins/eventstore/host_functions.go:726-729` |
| `eventstore.append` tenant rate | 50 writes/s, burst 50, per worker process; no shared bucket across workers | READ: `plugins/eventstore/host_functions.go:773-820` |
| `kvstore` quota / write rate | Neither implemented | READ: `plugins/kvstore/host_functions.go:767-860,989-1052` |
| `kvstore` value expiry | No TTL: values stay until overwritten or deleted | READ: `plugins/kvstore/migrations.go:10-50`; `plugins/kvstore/background.go:83-107` |
| `eventstore` event expiry | Global `RetentionDays`: 0 defaults to 30 days, negative disables cleanup; sweep crosses tenants | READ: `plugins/eventstore/background.go:58-59,95-107` |

The HTTP and workflow surfaces have different limits. HTTP uses `max_value_size`
/ `max_event_size` (default 1 MiB). A value stored through HTTP whose workflow
response exceeds 32 KiB remains readable over HTTP, but `get` supplies only the
`too_large` metadata to a workflow. The limit is on the encoded answer, not the
stored bytes. (READ: `plugins/kvstore/plugin.go:42,74-75`;
`plugins/kvstore/routes.go:64-91,111`; `plugins/eventstore/plugin.go:58,91-92`;
`plugins/eventstore/routes.go:150,423-470`; `plugins/kvstore/host_functions.go:242-251`.)

Workflow `put` does **not** enforce `max_value_size`; its write bound is the
encoded request cap. Workflow `append` also enforces `max_event_size` before
checking that cap. (READ: `plugins/kvstore/host_functions.go:774-801`;
`plugins/eventstore/host_functions.go:573-587`.) JSON re-encoding can expand
`<`, `>` and `&`, so a stored value below the cap can still produce an answer
above it. (READ: `plugins/eventstore/host_functions.go:257-260`.) Whether a
request is refused by its original wire size is **UNMEASURED**: compare wire
bytes with the re-marshalled input for the same call to measure that distinction.

Deduplication, quota and rate checks described here belong to host functions.
The HTTP routes `PUT /kv/{key}` and `POST /events/{stream_id}` carry no dedup
token and no storage quota or write-rate checks. (READ:
`plugins/kvstore/routes.go:21,98-216`;
`plugins/eventstore/routes.go:106,125-218,287-291`.)

### Replay, crashes and re-execution

All six calls serve their recorded answers on replay: reads do not fetch a newer
value and the three writes are recorded steps that are not re-issued. (READ:
`engine/plugins.go:554-578`; `plugins/kvstore/host_functions.go:70-88`;
`plugins/eventstore/host_functions.go:71-79`.)

If a write committed but the worker crashed before recording its answer, a
re-execution deduplicates using a namespaced SHA-256 token derived from tenant,
function, workflow id, run id and step. Token insert, write and stored answer
commit in one transaction; the next execution returns the stored answer. A
non-writing outcome (a conditional miss or a missing delete target) rolls back
the token too, so re-execution can legitimately answer differently. An empty
`CallContext.RunID` means **no dedup**. Tokens are retained for 30 days, with
hourly sweeps in both plugins; deduplication cannot rely on a token after it is
swept. (READ: `plugins/kvstore/host_functions.go:602-618,747-860,976-1052`;
`plugins/eventstore/host_functions.go:524-542,591-594,659-676`;
`plugins/eventstore/routes.go:287-379`; `plugins/kvstore/background.go:29,41`;
`plugins/eventstore/background.go:17,27,76-83`.)

### Plaintext, history and audit

Stored values/events are plaintext even when run history is sealed. A plugin
call records its input and output in run history; payload sealing protects those
history copies, not `kv_store` or `event_stream`. No separate audit row is
written in v1: history is the call's trail. (READ:
`plugins/kvstore/host_functions.go:763-766`;
`plugins/eventstore/host_functions.go:548-549`; `engine/plugins.go:648-654`;
`engine/event_storage_encoding.go:59,137,200`;
`docs/design/workflow-callable-storage.md:37`, owner decision row 14, 2026-12-04.)
See [the storage plugins](../explanation/plugin-system.md#the-storage-plugins)
and [secrets handling](../explanation/security-model.md#secrets-handling).

### When a storage call fails

A refusal arrives as a failed `plugin_call` in the retryable error class
(`CleatCallTransientError` in Python). Do not retry on class alone: inspect the
message after the plugin/function name for `invalid_input:`, `too_long:`,
`too_large:`, or, on `append`, `quota:` / `rate_limited:`. Tenant refusals have no
such prefix: for example, `kvstore: get: no tenant context` or a message saying
the tenant is not a UUID. (READ: `engine/plugins.go:757-767`;
`engine/callerrors.go:83-86`;
`python-sdk/cleat_sdk/host_calls.py:393,3627-3666`;
`plugins/kvstore/host_functions.go:103-110,778-801`;
`plugins/eventstore/host_functions.go:564-587,636,652`.)

For example, a conditional update with explicit conflict handling uses these
interfaces (READ: `cleat/runtime.go:93`; `plugins/kvstore/host_functions.go:734-741`;
`python-sdk/cleat_sdk/plugins.py:1202,1236`):

```go
package main
import ("encoding/json"; "fmt"; "github.com/cleat-team/cleat/cleat")
func update(h cleat.HostCalls) error {
    raw, err := h.PluginCall("kvstore", "put", `{"key":"checkpoint","value":2,"expected_version":1}`)
    if err != nil { return err }
    var out struct { Conflict bool; Written bool }
    if err := json.Unmarshal([]byte(raw), &out); err != nil { return err }
    if out.Conflict { return fmt.Errorf("checkpoint version changed") }
    if !out.Written { return fmt.Errorf("checkpoint missing") }; return nil
}
func main() {}
```

```python
from cleat_sdk import Plugins
p = Plugins(h)
result = p.kvstore_put("checkpoint", 2, expected_version=1)
if result.conflict or not result.written:
    raise ValueError("checkpoint changed or missing")
current = p.kvstore_get("checkpoint")
```

## Plugin response formats

Each plugin returns JSON. The exact schema is documented in the plugin's manifest, but common patterns are shown below.

### LLM response

```json
{
  "content": "Your order #12345 has been summarized:\n- Item: Widget A, Qty: 2\n- Item: Widget B, Qty: 1\n- Total: $49.99",
  "model": "claude-sonnet-4-20250514",
  "usage": {
    "input_tokens": 145,
    "output_tokens": 42
  },
  "finish_reason": "stop"
}
```

### Slack response

```json
{
  "ok": true,
  "channel": "C0123456789",
  "ts": "1712345678.000100",
  "message": {
    "text": "Workflow Alert",
    "type": "message"
  }
}
```

### PagerDuty response

```json
{
  "incident_id": "abc123",
  "incident_url": "https://example.pagerduty.com/incidents/abc123",
  "status": "triggered",
  "urgency": "high"
}
```

## Plugin HTTP routes

A plugin that has HTTP routes registers them on the worker's **root mux**, the same one that
carries the core API. So paths are root-level, and every plugin shares one namespace with the others
and with the core API: it is `POST /webhooks`, not `/api/plugins/notifications/webhooks` or
`/plugins/notifications/webhooks`.

- **Routes exist only when `--api-addr` is set.** Its default is empty, and without it the worker
  serves no HTTP at all, core API included. Plugins still load and `plugin_call` from a workflow
  still works. (`cmd/cleat-worker/config.go`, `cmd/cleat-worker/main.go`.)
- **An unhealthy plugin registers no routes.** `GET /api/plugins` lists each loaded plugin with its
  `name`, `healthy` and any `error`, so it is the running worker's counterpart of
  `cleat-worker --list-plugins`.
- **A route conflict stops the worker.** Plugin routes and core routes go on one `*http.ServeMux`,
  so a pattern that conflicts with another one panics at registration. A plugin whose
  `RegisterRoutes` returns an error also stops the worker (`refusing to start: plugin route
  registration failed`). This is derived from Go's `ServeMux` behaviour and the shared mux.
- **A path that matches no route** is answered by the dashboard's catch-all when the binary embeds
  the dashboard. Under `/api/` that is `404 {"error":"not found"}`. Outside `/api/` it is the
  dashboard's HTML with `200`, which is why a wrong guess such as
  `/plugins/notifications/webhooks` looks like it worked (tracked in #4517, not fixed here).
  (`apiAware404`, `cmd/cleat-worker/app.go`.)
- **Request bodies are capped** by `--plugin-max-body-size` (1 MiB by default; see
  [the worker reference](../reference/worker-config.md#--plugin-max-body-size)). A route may
  tighten that cap, never loosen it. The one exception is blobstore's `PUT /blobs/{key...}`, whose
  cap comes from its own `max_blob_size` setting in `--plugin-config` (10 MiB by default).

### Authentication

This holds when authentication is on, which is the default (`--require-auth`, default `true`).

- Send a tenant API key as `Authorization: Bearer <key>` or `X-Cleat-API-Key: <key>`. With no key
  the worker answers `401 {"error":"authentication required: provide an API key via Authorization:
  Bearer <key> or X-Cleat-API-Key: <key>"}`; a bad key gets `401 {"error":"invalid or revoked API key"}`.
  The tenant comes from the key, and a tenant-scoped handler that finds none answers
  `401 {"error":"tenant required"}`. This is what you see with `--require-auth=false` and the
  default `--tenant-resolver=single-tenant`, where nothing puts a tenant on the request.
  `--tenant-resolver=header:<name>` supplies one from a header.
- With `--require-host-match`, a request whose `Host` is not bound to its tenant is refused too.
- Four routes are **exempt** from that check, each verifying the caller another way
  (`cmd/cleat-worker/plugin_exempt_routes.go`):
  - `POST /ingest/{source_id}`: an HMAC signature in `X-Hub-Signature-256`, against the source's secret.
  - `POST /slack/interactive`: Slack's request signature, `X-Slack-Signature`, keyed with the deployment secret `slacknotify.signing_secret`.
  - `GET /oauth/{provider}/login`: carries no credential; it takes the tenant from `?tenant_id=` when there is no key.
  - `GET /oauth/{provider}/callback`: identified by the OAuth `state` parameter.
- `GET /oauth/sessions` and `DELETE /oauth/sessions/{id}` authenticate by an OAuth *session token*,
  which the login flow does not hand out (it delivers only the minted API key), and core auth reads
  the same bearer header as an API key. On today's worker no request reaches them successfully.

### Routes per plugin

Read from each plugin's `RegisterRoutes` on 2026-11-28. The named source file is the authority; if
a table and the file disagree, the file is right. Plugins are listed by registered name. All the
tables below are tenant-scoped unless the entry says otherwise. A one-line purpose is given only
where the path does not say it.

**`audit-log`** (`plugins/auditlog/plugin.go`): `GET /audit/events`, `GET /audit/export` and
`GET /audit/verify`. See [the audit log reference](../reference/audit-log.md), which documents
reading events, export and verification.

**`blobstore`** (`plugins/blobstore/routes.go`)

| Method | Path |
|---|---|
| `PUT`, `GET`, `HEAD`, `DELETE` | `/blobs/{key...}` |
| `GET` | `/blobs` |

**`datadog-export`** (`plugins/datadogexport/routes.go`). Needs `CLEAT_SECRET_MASTER_KEY` to store
the API key (see [Prerequisites shared by several plugins](#prerequisites-shared-by-several-plugins)).

| Method | Path |
|---|---|
| `POST`, `GET` | `/datadog/configs` |
| `GET`, `PUT`, `DELETE` | `/datadog/configs/{id}` |

**`event-triggers`** (`plugins/eventtriggers/routes.go`)

| Method | Path |
|---|---|
| `POST` | `/api/events/publish` |
| `POST`, `GET` | `/api/events/subscriptions` |
| `DELETE` | `/api/events/subscriptions/{id}` |
| `POST` | `/api/events/{event_id}/retry` |

**`eventstore`** (`plugins/eventstore/routes.go`)

| Method | Path | Purpose |
|---|---|---|
| `POST`, `GET` | `/events/{stream_id}` | append, read |
| `GET` | `/events/{stream_id}/stream` | server-sent events |

**`feature-flags`** (`plugins/featureflags/routes.go`)

| Method | Path |
|---|---|
| `POST`, `GET` | `/features/flags` |
| `GET`, `PUT`, `DELETE` | `/features/flags/{id}` |
| `POST` | `/features/evaluate` |

**`jobqueue`** (`plugins/jobqueue/routes.go`)

| Method | Path |
|---|---|
| `POST`, `GET` | `/jobqueue/{queue_name}/jobs` |
| `GET`, `DELETE` | `/jobqueue/{queue_name}/jobs/{job_id}` |

**`kafka-connect`** (`plugins/kafkaconnect/routes.go`)

| Method | Path |
|---|---|
| `POST`, `GET` | `/kafka/configs` |
| `DELETE` | `/kafka/configs/{id}` |

**`kvstore`** (`plugins/kvstore/routes.go`)

| Method | Path |
|---|---|
| `GET`, `PUT`, `DELETE` | `/kv/{key}` |
| `GET` | `/kv` |

**`llm`** (`plugins/llm/routes.go`): `GET /api/llm/health` and `GET /api/llm/models`.

**`notifications`** (`plugins/notifications/routes.go`), described in full [below](#notifications-webhooks).

| Method | Path |
|---|---|
| `POST`, `GET` | `/webhooks` |
| `GET`, `PUT`, `DELETE` | `/webhooks/{id}` |
| `GET` | `/webhooks/{id}/deliveries` |
| `POST` | `/webhooks/{id}/deliveries/{delivery_id}/redeliver` |

**`oauth-provider`** (`plugins/oauthprovider/routes.go`)

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/oauth/{provider}/login` | exempt from API-key auth |
| `GET` | `/oauth/{provider}/callback` | exempt from API-key auth |
| `GET` | `/oauth/sessions` | session token; see [Authentication](#authentication) |
| `DELETE` | `/oauth/sessions/{id}` | session token; see [Authentication](#authentication) |

Login needs two things in place for the tenant and provider: an enabled `oauth_config` row, which
nothing but SQL creates, and the tenant secret `oauthprovider.client_secret.<provider>`.
[Connect any identity provider](connect-any-identity-provider.md) shows both. If either is missing,
`/login` answers `302` to `/` on purpose, so an anonymous caller cannot tell a configured pair from
an unconfigured one; the cause is only in the worker log (`oauth: config lookup`, with
`secret_not_found`). A login with neither a key nor `?tenant_id=` gets `400 {"error":"tenant_id required"}`.

**`pagerduty-alert`** (`plugins/pagerdutyalert/routes.go`). Needs `CLEAT_SECRET_MASTER_KEY` to store the routing key.

| Method | Path |
|---|---|
| `POST`, `GET` | `/pagerduty/configs` |
| `GET`, `PUT`, `DELETE` | `/pagerduty/configs/{id}` |

**`rate-limiter`** (`plugins/ratelimiter/routes.go`). The base path is the fixed constant `/rate-limits`.

| Method | Path |
|---|---|
| `GET` | `/rate-limits` |
| `PUT`, `DELETE` | `/rate-limits/{key}` |

**`scheduler`** (`plugins/scheduler/routes.go`)

| Method | Path |
|---|---|
| `POST`, `GET` | `/schedules` |
| `GET`, `PUT`, `DELETE` | `/schedules/{id}` |
| `POST` | `/schedules/{id}/trigger` |
| `POST` | `/schedules/{id}/set-enabled-guarded` |

**`slack-notify`** (`plugins/slacknotify/routes.go`, `plugins/slacknotify/interactive.go`)

| Method | Path | Purpose |
|---|---|---|
| `POST`, `GET` | `/slack/configs` | |
| `GET`, `PUT`, `DELETE` | `/slack/configs/{id}` | |
| `POST` | `/slack/interactive` | exempt from API-key auth; Slack's button callbacks |

`/slack/interactive` needs the deployment secret `slacknotify.signing_secret`, set with
`cleatctl set-deployment-secret --name slacknotify.signing_secret [--from-file <path>]` (see
[Use deployment secrets](use-deployment-secrets.md)). Without it, or with an empty value, every
request is refused with `401 {"error":"signing secret unavailable"}`. It is read on every request, so
no restart is needed. The `/slack/configs` routes do not need it.

**`tenant-lifecycle`** (`plugins/tenantlifecycle/routes.go`): `GET /api/tenant/lifecycle`.

**`webhook-ingest`** (`plugins/webhookingest/routes.go`). Same prerequisites as `notifications`.
[Wait for a webhook](wait-for-a-webhook.md) walks through them.

| Method | Path | Purpose |
|---|---|---|
| `POST` | `/ingest/{source_id}` | exempt from API-key auth; the receiver |
| `GET`, `POST` | `/ingest/sources` | |
| `GET`, `DELETE` | `/ingest/sources/{id}` | |
| `GET` | `/ingest/events` | |

Linked plugins with no HTTP routes: `dag`, `email-notify`, `scheduled-backup`, `tenant-quota`.

### Prerequisites shared by several plugins

- **`CLEAT_SECRET_MASTER_KEY`** is needed wherever a route stores a secret: `notifications`,
  `webhook-ingest`, `datadog-export`, `pagerduty-alert`, and the `oauth-provider` client secret
  (set with `cleatctl set-secret`). Set it on the worker, as a base64-encoded 32-byte key, and
  restart. See [Use secrets](use-secrets.md#set-up-a-master-key-once). `notifications` and
  `webhook-ingest` name the cause in their error:
  `500 {"error":"failed to store secret: this worker has no secret master key configured; set
  CLEAT_SECRET_MASTER_KEY (a base64-encoded 32-byte key) on the worker and restart it"}`
  (`plugin.StoreFailureMessage`). `datadog-export` and `pagerduty-alert` do not: they answer
  `500 {"error":"failed to store api key"}` and `500 {"error":"failed to store routing key"}`.
- **A required secret on create.** `POST /webhooks` and `POST /ingest/sources` without `secret`
  answer `400 {"error":"secret is required"}`; `POST /datadog/configs` without `api_key` answers
  `400 {"error":"api_key is required"}` and `POST /pagerduty/configs` without `routing_key`
  answers `400 {"error":"routing_key is required"}`.

### Notifications webhooks

Use `notifications` to have a workflow call an external HTTPS endpoint with a signed payload. You
register a webhook once over HTTP, then a workflow sends to it with `plugin_call`. See
[the integration hub playbook](../playbooks/integration-hub.md) for how this fits a larger design.

**Create a webhook** (`handleCreateWebhook`, `plugins/notifications/routes.go`):

```bash
curl -X POST http://localhost:8080/webhooks \
  -H "X-Cleat-API-Key: $CLEAT_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"url": "https://offices.example.com/decisions", "secret": "s3cret", "name": "provider-offices"}'
```

`url` and `secret` are required (`400 {"error":"url is required"}`, `400 {"error":"secret is
required"}`). `name` is optional: lowercase letters, digits, `.`, `_` and `-`, starting with a letter
or digit, up to 128 characters (`400 {"error":"name must be 1 to 128 characters of a-z, 0-9, '.', '_'
or '-', starting with a letter or digit"}` otherwise), and unique per tenant (`409 {"error":"a webhook
named \"<name>\" already exists"}`). The `201` response carries `id`, `url`, `secret_configured`,
`events`, `enabled` and `name`; the secret is never returned.

**List and find webhooks** (`handleListWebhooks`, `plugins/notifications/routes.go`). `GET /webhooks` answers a
bare JSON array of the caller's live webhooks, newest first (`created_at`, then `id`, so webhooks created in
the same instant have one order). It never returns a deleted webhook.

| Parameter | Meaning |
|---|---|
| `name` | an exact name. It is checked as a name is, so a value that could never be a name is a `400`, and so is an empty one |
| `name_prefix` | the webhooks whose name starts with this. It is checked as a name's characters are: 1 to 128 characters of `a-z`, `0-9`, `.`, `_` or `-`, starting with a letter or digit. It may be one character, and may end in `.`, `_` or `-`. An empty or uppercase prefix, or one with another character, is a `400`; `_` matches only `_`. It may be given once. With `name`, both apply |
| `limit` | turns paging on: a positive integer, at most 1000. A value that is zero, negative or not a number is read as 100. An empty `limit=` is "not given" |
| `cursor` | the `X-Next-Cursor` of the previous page, unchanged. Empty is "not given" (the first page). A cursor that does not decode, was issued for another tenant, `name` or `name_prefix`, or is repeated, is a `400` |

A request with neither `limit` nor `cursor` is not paged: it returns every match, as it did before these
parameters existed. When paging, the response carries an `X-Next-Cursor` header if (and only if) a further
webhook exists, so the last page has none; the body is still a bare array. A cursor is for one listing: keep
`name` and `name_prefix` the same from page to page, and `limit` may change.

An app that names each webhook `<owner>.<suffix>` lists one owner's webhooks like this:

```bash
curl -si -H "X-Cleat-API-Key: $CLEAT_API_KEY" \
  "http://localhost:8080/webhooks?name_prefix=practice-42.&limit=100"
# HTTP/1.1 200 OK
# X-Next-Cursor: dzE6...            (only when more follow)
# [{"id": "...", "name": "practice-42.3f9a1c0b7d2e", ...}, ...]

curl -s -H "X-Cleat-API-Key: $CLEAT_API_KEY" \
  "http://localhost:8080/webhooks?name_prefix=practice-42.&limit=100&cursor=dzE6..."
```

`events` is stored and returned and nothing more. `send_webhook` selects the webhook by `id` and
never compares the event type with `events`, so setting it neither subscribes the webhook to
anything nor filters what is delivered.

**Send from a workflow**, using the `id` from the response:

```go
resp, err := h.PluginCall("notifications", "send_webhook", `{
  "webhook_id": "<id>",
  "event_type": "decision.made",
  "payload": {"decision": "approved"}
}`)
```

`webhook_id` and `event_type` are required and `payload` defaults to `{}`. A refusal comes back as
the `plugin_call` error, not as HTTP: `notifications: webhook_id is required`,
`notifications: event_type is required`, `notifications: webhook not found: <id>`, and
`notifications: webhook disabled: <id>` (a disabled webhook takes no new deliveries), and
`notifications: delivery id already recorded for a different webhook or event` (see below). The
call returns once the delivery is queued; a background sweep sends it.

The delivery id is derived from the tenant, workflow, run and step, so the engine re-executing a
call after a crash returns the same `delivery_id` and queues nothing twice. If the re-executed call
names a different `webhook_id` or `event_type` than the delivery already recorded for that step,
it is refused with the conflict error above rather than answered with the other delivery's id; the
payload is not compared.

**Reaching a private receiver.** A receiver on a loopback or private address is refused unless the
worker runs with `--plugin-egress-allow-private <host>[,<host>]`. Matching is on the host as written
in the URL, so `localhost` and `127.0.0.1` are different entries, and link-local and metadata
addresses stay refused whatever the flag says. The refusal does not appear on `POST /webhooks`: it
shows on the delivery, whose `response_body` (in `GET /webhooks/{id}/deliveries`) reads
`request failed: … egress to <host> (<ip>) is refused by cleat's network policy: <reason>`.
If the operator also sets `--egress-allowlist`, that applies to the sweep's deliveries too, since a
sweep has no tenant (`cmd/cleat-worker/plugin_egress.go`).

**What a delivery looks like** (`deliver`, `plugins/notifications/background.go`). A `POST` to the
webhook's URL, `Content-Type: application/json`, with:

| Header | Value |
|---|---|
| `X-Webhook-Signature` | `sha256=` and the lowercase hex HMAC-SHA256 of the request body, keyed with the webhook's secret |
| `X-Webhook-Timestamp` | the time of this attempt in Unix seconds, decimal and UTC; new on every attempt, retries and redeliveries included |
| `X-Webhook-Signature-V2` | `sha256=` and the lowercase hex HMAC-SHA256, keyed with the webhook's secret, of the exact `X-Webhook-Timestamp` value, a `.`, and the request body |
| `X-Webhook-Event` | the `event_type` the workflow passed; it is the only thing `event_type` does |
| `X-Webhook-Delivery` | the delivery's id, the same on every retry and redelivery; **not** covered by either signature |
| `traceparent` | always set, carrying a trace originated for this delivery |

The body is the `payload` the workflow passed, as the same JSON value. The bytes can differ: the
payload is stored in a JSON column, and PostgreSQL's `JSONB` normalises whitespace and key order on
write, so on PostgreSQL the delivered bytes are not the bytes the workflow sent (derived from the
column types in `plugins/notifications/migrations.go`).

**Outcomes.** Any `2xx` is delivered. `410`, `413` and `422` fail permanently. Every other status,
and any transport error, is retried: after the 1st attempt in 1 minute, after the 2nd in 5 minutes,
after the 3rd in 15 minutes, then hourly, and the delivery is marked `failed` at its 10th attempt.
A webhook that is disabled holds its already-queued deliveries (neither sent nor failed) until it is
enabled again. A `failed` delivery is resent with
`POST /webhooks/{id}/deliveries/{delivery_id}/redeliver` (`409` if the delivery is not `failed`, or
`409 {"error":"webhook is disabled: enable it, then redeliver, or the delivery would wait unsent"}`).

**Verify the signature** over the raw bytes you received, before parsing the JSON, and never over
your own re-encoding of the payload:

```go
func verify(secret string, body []byte, header string) bool {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(want), []byte(header))
}
```

The shell equivalent is `printf %s "$BODY" | openssl dgst -sha256 -hmac "$SECRET"`, whose hex output
goes after `sha256=`.

**Refuse replays with `X-Webhook-Signature-V2`.** `X-Webhook-Signature` is unchanged, so a verifier
written against it keeps working, but it covers the body alone: a captured request verifies for as
long as the secret is unchanged. To refuse a replay, verify V2 over the string
`<X-Webhook-Timestamp>` + `.` + `<raw body>` (the header's exact decimal text, one ASCII dot, the
bytes you received), refuse a timestamp outside a freshness window (±300 seconds, for example), and
refuse a V2 value you have already accepted inside that window, keeping seen values for at least the
window. A retry or a redelivery is a new attempt with its own timestamp and its own V2 over the same
body, so it passes this check; to treat it as the same event, dedupe on `X-Webhook-Delivery`, which
neither signature covers. Do not key the replay cache on `X-Webhook-Delivery` instead: it is not
signed, so a replayer can change it and bypass the cache. The shell equivalent of the V2 check is
`printf '%s.%s' "$TS" "$BODY" | openssl dgst -sha256 -hmac "$SECRET"`.

One limit of the V2 replay cache: V2 covers the timestamp (whole seconds) and the body, and nothing
that tells two deliveries apart. Two different deliveries with byte-identical bodies attempted in the
same second carry the same `X-Webhook-Timestamp` and the same V2, so a V2-keyed cache treats the second
as a replay and drops it. A sender that needs such events kept apart makes the bodies differ, for
example with an event id or a nonce in the payload.

## Installing community plugins

Plugins from the community index are installed with the `cleat plugin` CLI:

```bash
# Search available plugins.
cleat plugin list --available

# Install a specific version.
cleat plugin install acme/salesforce@^1.0.0

# List installed plugins.
cleat plugin list

# Check for updates.
cleat plugin update --all
```

Installed plugins are recorded in the `plugin_defs` database table.

> **They are not executed yet** (found by cleat#3027's audit). The install path
> is real -- `cleat plugin install` resolves a definition and stores it, and
> `cleat plugin list` reads it back -- but the worker does not load a plugin
> from that table: `engine.PluginLoader.LoadPlugin` has no caller outside tests,
> and `cmd/cleat-worker` constructs no loader.
>
> You can check this without taking anyone's word for it -- `cleat plugin list`
> says the same thing about its own output:
>
> ```
> NOTE: STATUS above reflects plugin_defs only. No cleat-worker today loads an
> installed WASM plugin (IMPROVEMENT-PLAN 3.315); none of the rows above run.
> ```
>
> So the sentence this section used to end with contradicted the output of a
> command the page had already taught.
>
> The sentence that used to close this section said installed plugins are
> *"loaded by `cleat-worker` at startup"*. It was wrong twice over: it claimed a
> capability that is not wired, and it contradicted this page's own Overview,
> where installing without restarting the worker is given as a property. **The
> Overview is the side that matches the design** -- `PluginLoader.ResolvePlugin`
> queries `plugin_defs` live, per call -- but that is moot while nothing calls
> it.
>
> What works is everything above: **bundled** plugins are linked into the binary
> and callable, which is every plugin in this guide. The gap is only for plugins
> that are not bundled. See [the plugin
> system](../explanation/plugin-system.md) for the mechanism, and
> IMPROVEMENT-PLAN §3.315 for the repair.

## Next steps

- See [Plugin HTTP routes](#plugin-http-routes) and the [audit log reference](../reference/audit-log.md) for a plugin's HTTP side, and [how the plugin system mounts them](../explanation/plugin-system.md#plugin-http-routes)
- See the [plugin developer guide](../contributor/plugins/plugin-developer-guide.md) for contributing an in-tree plugin driver
- See the [plugin security guide](../contributor/plugins/plugin-security.md) for security considerations
- See the [common patterns guide](common-patterns.md) for combining plugins with Saga, signals, and child workflows
