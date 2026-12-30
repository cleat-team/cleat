// Typed plugin wrappers for the cleat host plugin system.
//
// Each method builds a JSON input object matching the plugin's expected schema,
// calls [`plugin_call`] on the host, and deserializes the response into a
// strongly-typed result struct.
//
// Plugin name strings match the Go plugin registration names (e.g.
// "event-triggers", "feature-flags", "kafka-connect").

use crate::HostCalls;
use serde::{Deserialize, Serialize};

// ---------------------------------------------------------------------------
// Result types
// ---------------------------------------------------------------------------

/// Result from blobstore_put.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct BlobPutResult {
    pub key: String,
    pub sha256: String,
    pub size: i64,
}

/// Result from blobstore_get.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct BlobGetResult {
    pub key: String,
    pub sha256: String,
    pub size: i64,
    pub content_type: String,
    pub data: String,
}

/// Result from await_event.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct AwaitEventResult {
    pub found: bool,
    #[serde(default)]
    pub event_id: String,
    #[serde(default)]
    pub event_type: String,
    #[serde(default)]
    pub event_data: serde_json::Value,
    #[serde(default)]
    pub received_at: String,
}

/// Result from evaluate_flag.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct EvaluateFlagResult {
    pub enabled: bool,
    pub key: String,
    #[serde(default)]
    pub evaluation: Option<serde_json::Value>,
}

/// Result from Kafka produce.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ProduceResult {
    pub success: bool,
    #[serde(default)]
    pub error: String,
}

/// Result from send_webhook.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SendWebhookResult {
    pub delivery_id: String,
}

/// Result from trigger_incident.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct TriggerIncidentResult {
    pub incident_key: String,
    pub status: String,
}

/// Result from resolve_incident.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ResolveIncidentResult {
    pub status: String,
}

/// Result from send_message.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SendMessageResult {
    pub success: bool,
    #[serde(default)]
    pub ts: String,
}

/// Result from await_webhook.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct AwaitWebhookResult {
    pub found: bool,
    #[serde(default)]
    pub id: String,
    #[serde(default)]
    pub event_type: String,
    #[serde(default)]
    pub payload: Option<serde_json::Value>,
    #[serde(default)]
    pub received_at: String,
}

// ---------------------------------------------------------------------------
// LLM result types
// ---------------------------------------------------------------------------

/// Message in an LLM chat conversation.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct LlmChatMessage {
    pub role: String,
    pub content: String,
}

/// A tool/function definition for LLM tool calling.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct LlmTool {
    pub name: String,
    pub description: String,
    #[serde(default)]
    pub parameters: serde_json::Value,
}

/// A tool call returned by the LLM.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct LlmToolCall {
    pub name: String,
    #[serde(default)]
    pub arguments: serde_json::Value,
}

/// Token usage information for an LLM call.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct LlmUsageInfo {
    #[serde(default)]
    pub prompt_tokens: i64,
    #[serde(default)]
    pub completion_tokens: i64,
    #[serde(default)]
    pub total_tokens: i64,
}

/// Result from an LLM chat completion call.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct LlmChatResult {
    pub response: String,
    #[serde(default)]
    pub tool_calls: Vec<LlmToolCall>,
    #[serde(default)]
    pub finish_reason: String,
    #[serde(default)]
    pub usage_info: Option<LlmUsageInfo>,
}

// ---------------------------------------------------------------------------
// Plugins wrapper
// ---------------------------------------------------------------------------

/// Typed wrapper around [`HostCalls`] for cleat plugin host functions.
///
/// Each method corresponds to a plugin registered with the cleat host runtime.
/// Methods return a `(Result, Option<String>)` tuple where the second element
/// is `Some(error_message)` on failure.
pub struct Plugins<'a> {
    host: &'a HostCalls,
}

/// READ (plugins/kvstore/host_functions.go): result from kvstore_get.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct KvstoreGetResult {
    pub found: bool,
    /// READ: absent and JSON null both decode to None; branch on found/too_large.
    #[serde(default)]
    pub value: Option<serde_json::Value>,
    #[serde(default)]
    pub version: i64,
    #[serde(default)]
    pub too_large: bool,
    #[serde(default)]
    pub size: i64,
}

/// READ (storage host response structs): One entry in a kvstore_list page. Never carries a value.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct KvstoreListEntry {
    #[serde(default)]
    pub key: String,
    #[serde(default)]
    pub version: i64,
    pub size: i64,
    #[serde(default)]
    pub too_large: bool,
}

/// READ (storage host response structs): Result from kvstore_list.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct KvstoreListResult {
    #[serde(default)]
    pub entries: Vec<KvstoreListEntry>,
    #[serde(default)]
    pub next: String,
}

/// READ (storage host response structs): Result from kvstore_put.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct KvstorePutResult {
    pub written: bool,
    #[serde(default)]
    pub created: bool,
    #[serde(default)]
    pub version: i64,
    #[serde(default)]
    pub conflict: bool,
    #[serde(default)]
    pub current_version: i64,
    pub found: bool,
}

/// READ (storage host response structs): Result from kvstore_delete.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct KvstoreDeleteResult {
    pub deleted: bool,
}

/// READ (storage host response structs): One event in an eventstore_read page.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct EventstoreReadEntry {
    pub sequence: i64,
    /// READ: absent and JSON null both decode to None; branch on too_large.
    #[serde(default)]
    pub event: Option<serde_json::Value>,
    pub created_at: String,
    #[serde(default)]
    pub too_large: bool,
    #[serde(default)]
    pub size: i64,
}

/// READ (storage host response structs): Result from eventstore_read.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct EventstoreReadResult {
    #[serde(default)]
    pub events: Vec<EventstoreReadEntry>,
    #[serde(default)]
    pub next: i64,
}

/// READ (storage host response structs): Result from eventstore_append.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct EventstoreAppendResult {
    pub sequence: i64,
}

/// READ (storage host response structs): Result from audit_record_event.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct AuditRecordEventResult {
    pub recorded: bool,
}

impl<'a> Plugins<'a> {
    /// Create a new Plugins wrapper around the given host.
    pub fn new(host: &'a HostCalls) -> Self {
        Self { host }
    }

    // -----------------------------------------------------------------------
    // blobstore
    // -----------------------------------------------------------------------

    /// Store a blob by key. The `data` field must be base64-encoded.
    pub fn blobstore_put(
        &self,
        key: &str,
        data: &str,
        content_type: &str,
        tags: Option<&std::collections::HashMap<String, String>>,
        ttl: &str,
    ) -> (BlobPutResult, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("key".into(), key.into());
        m.insert("data".into(), data.into());
        m.insert("content_type".into(), content_type.into());
        if let Some(t) = tags {
            m.insert("tags".into(), serde_json::to_value(t).unwrap_or_default());
        }
        if !ttl.is_empty() {
            m.insert("ttl".into(), ttl.into());
        }
        let (resp, err) = into_pair(self.host.plugin_call(
            "blobstore",
            "put",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<BlobPutResult>(resp, err, || BlobPutResult {
            key: String::new(),
            sha256: String::new(),
            size: 0,
        })
    }

    /// Retrieve a blob by key. The `data` field in the result is base64-encoded.
    pub fn blobstore_get(&self, key: &str) -> (BlobGetResult, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("key".into(), key.into());
        let (resp, err) = into_pair(self.host.plugin_call(
            "blobstore",
            "get",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<BlobGetResult>(resp, err, || BlobGetResult {
            key: String::new(),
            sha256: String::new(),
            size: 0,
            content_type: String::new(),
            data: String::new(),
        })
    }

    // -----------------------------------------------------------------------
    // event-triggers
    // -----------------------------------------------------------------------

    /// Await an event of the given type with a timeout.
    pub fn await_event(
        &self,
        event_type: &str,
        timeout_ms: i64,
    ) -> (AwaitEventResult, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("event_type".into(), event_type.into());
        m.insert("timeout_ms".into(), timeout_ms.into());
        let (resp, err) = into_pair(self.host.plugin_call(
            "event-triggers",
            "await_event",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<AwaitEventResult>(resp, err, || AwaitEventResult {
            found: false,
            event_id: String::new(),
            event_type: String::new(),
            event_data: serde_json::Value::Null,
            received_at: String::new(),
        })
    }

    // -----------------------------------------------------------------------
    // feature-flags
    // -----------------------------------------------------------------------

    /// Evaluate a feature flag. The optional `context` is a JSON object
    /// typically containing `"user_id"` and/or `"attributes"` fields.
    pub fn evaluate_flag(
        &self,
        key: &str,
        context: Option<&serde_json::Value>,
    ) -> (EvaluateFlagResult, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("key".into(), key.into());
        if let Some(ctx) = context {
            m.insert("context".into(), ctx.clone());
        }
        let (resp, err) = into_pair(self.host.plugin_call(
            "feature-flags",
            "evaluate_flag",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<EvaluateFlagResult>(resp, err, || EvaluateFlagResult {
            enabled: false,
            key: String::new(),
            evaluation: None,
        })
    }

    // -----------------------------------------------------------------------
    // kafka-connect
    // -----------------------------------------------------------------------

    /// Produce a message to a Kafka topic.
    pub fn produce(
        &self,
        config_id: &str,
        value: &str,
        key: &str,
        headers: Option<&std::collections::HashMap<String, String>>,
    ) -> (ProduceResult, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("config_id".into(), config_id.into());
        m.insert("value".into(), value.into());
        if !key.is_empty() {
            m.insert("key".into(), key.into());
        }
        if let Some(h) = headers {
            m.insert(
                "headers".into(),
                serde_json::to_value(h).unwrap_or_default(),
            );
        }
        let (resp, err) = into_pair(self.host.plugin_call(
            "kafka-connect",
            "produce",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<ProduceResult>(resp, err, || ProduceResult {
            success: false,
            error: String::new(),
        })
    }

    // -----------------------------------------------------------------------
    // notifications
    // -----------------------------------------------------------------------

    /// Send a webhook.
    pub fn send_webhook(
        &self,
        webhook_id: &str,
        event_type: &str,
        payload: Option<&serde_json::Value>,
    ) -> (SendWebhookResult, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("webhook_id".into(), webhook_id.into());
        m.insert("event_type".into(), event_type.into());
        if let Some(p) = payload {
            m.insert("payload".into(), p.clone());
        }
        let (resp, err) = into_pair(self.host.plugin_call(
            "notifications",
            "send_webhook",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<SendWebhookResult>(resp, err, || SendWebhookResult {
            delivery_id: String::new(),
        })
    }

    // -----------------------------------------------------------------------
    // pagerduty-alert
    // -----------------------------------------------------------------------

    /// Trigger a PagerDuty incident.
    pub fn trigger_incident(
        &self,
        config_id: &str,
        summary: &str,
        severity: &str,
        source: &str,
        details: Option<&str>,
    ) -> (TriggerIncidentResult, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("config_id".into(), config_id.into());
        m.insert("summary".into(), summary.into());
        m.insert("severity".into(), severity.into());
        m.insert("source".into(), source.into());
        if let Some(d) = details {
            m.insert("details".into(), d.into());
        }
        let (resp, err) = into_pair(self.host.plugin_call(
            "pagerduty-alert",
            "trigger_incident",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<TriggerIncidentResult>(resp, err, || TriggerIncidentResult {
            incident_key: String::new(),
            status: String::new(),
        })
    }

    /// Resolve a PagerDuty incident by its incident key.
    pub fn resolve_incident(
        &self,
        config_id: &str,
        incident_key: &str,
    ) -> (ResolveIncidentResult, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("config_id".into(), config_id.into());
        m.insert("incident_key".into(), incident_key.into());
        let (resp, err) = into_pair(self.host.plugin_call(
            "pagerduty-alert",
            "resolve_incident",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<ResolveIncidentResult>(resp, err, || ResolveIncidentResult {
            status: String::new(),
        })
    }

    // -----------------------------------------------------------------------
    // slack-notify
    // -----------------------------------------------------------------------

    /// Send a Slack message via a configured webhook.
    pub fn send_message(
        &self,
        config_id: &str,
        text: &str,
        channel: &str,
        blocks: Option<&serde_json::Value>,
    ) -> (SendMessageResult, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("config_id".into(), config_id.into());
        m.insert("text".into(), text.into());
        if !channel.is_empty() {
            m.insert("channel".into(), channel.into());
        }
        if let Some(b) = blocks {
            m.insert("blocks".into(), b.clone());
        }
        let (resp, err) = into_pair(self.host.plugin_call(
            "slack-notify",
            "send_message",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<SendMessageResult>(resp, err, || SendMessageResult {
            success: false,
            ts: String::new(),
        })
    }

    // -----------------------------------------------------------------------
    // webhook-ingest
    // -----------------------------------------------------------------------

    /// Await a webhook event from a source.
    pub fn await_webhook(
        &self,
        source_id: &str,
        event_type: &str,
    ) -> (AwaitWebhookResult, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("source_id".into(), source_id.into());
        m.insert("event_type".into(), event_type.into());
        let (resp, err) = into_pair(self.host.plugin_call(
            "webhook-ingest",
            "await_webhook",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<AwaitWebhookResult>(resp, err, || AwaitWebhookResult {
            found: false,
            id: String::new(),
            event_type: String::new(),
            payload: None,
            received_at: String::new(),
        })
    }

    // -----------------------------------------------------------------------
    // LLM (via plugin_call)
    // -----------------------------------------------------------------------

    /// Send a chat completion request to an LLM model.
    /// Returns the model's response, including any tool calls and usage info.
    pub fn chat(
        &self,
        model: &str,
        messages: &[LlmChatMessage],
        tools: &[LlmTool],
    ) -> (LlmChatResult, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("model".into(), model.into());
        m.insert(
            "messages".into(),
            serde_json::to_value(messages).unwrap_or_default(),
        );
        if !tools.is_empty() {
            m.insert(
                "tools".into(),
                serde_json::to_value(tools).unwrap_or_default(),
            );
        }
        let (resp, err) = into_pair(self.host.plugin_call(
            "llm",
            "chat",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<LlmChatResult>(resp, err, || LlmChatResult {
            response: String::new(),
            tool_calls: Vec::new(),
            finish_reason: String::new(),
            usage_info: None,
        })
    }

    /// Generate embeddings for a list of texts using the specified model.
    /// Returns a list of embedding vectors, one per input text.
    pub fn embed(&self, model: &str, texts: &[String]) -> (Vec<Vec<f64>>, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("model".into(), model.into());
        m.insert(
            "texts".into(),
            serde_json::to_value(texts).unwrap_or_default(),
        );
        let (resp, err) = into_pair(self.host.plugin_call(
            "llm",
            "embed",
            &serde_json::Value::Object(m).to_string(),
        ));
        if let Some(e) = err {
            return (Vec::new(), Some(e));
        }
        match serde_json::from_str::<Vec<Vec<f64>>>(&resp) {
            Ok(r) => (r, None),
            Err(e) => (
                Vec::new(),
                Some(format!("parse error (plugin response): {}", e)),
            ),
        }
    }
    /// READ (plugins/kvstore/host_functions.go): read a key (at most 255 UTF-8 bytes).
    ///
    /// Idempotent: true, SameValueOnReplay: false; replay serves the recorded answer.
    /// The encoded response is capped at 32 KiB. Branch on found and too_large;
    /// size is the encoded value length, and value is absent if missing or too large.
    /// JSON null and absent both decode to None. Values are stored in plaintext
    /// and recorded in the run's history.
    pub fn kvstore_get(&self, key: &str) -> (KvstoreGetResult, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("key".into(), key.into());
        let (resp, err) = into_pair(self.host.plugin_call(
            "kvstore",
            "get",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<KvstoreGetResult>(resp, err, KvstoreGetResult::default)
    }

    /// READ (plugins/kvstore/host_functions.go): list value-free key metadata.
    ///
    /// Idempotent: true, SameValueOnReplay: false; replay serves the recorded answer.
    /// Pass next unchanged as after. Pages contain at most 100 entries, with a
    /// 24 KiB page budget and 32 KiB encoded response cap. too_large is a response
    /// field, not an error; size then measures the entry itself rather than its value.
    /// A too_large entry may omit key and version.
    /// A nonpositive limit uses the host default.
    pub fn kvstore_list(
        &self,
        prefix: &str,
        limit: i64,
        after: &str,
    ) -> (KvstoreListResult, Option<String>) {
        let mut m = serde_json::Map::new();
        if !prefix.is_empty() {
            m.insert("prefix".into(), prefix.into());
        }
        if limit > 0 {
            m.insert("limit".into(), limit.into());
        }
        if !after.is_empty() {
            m.insert("after".into(), after.into());
        }
        let (resp, err) = into_pair(self.host.plugin_call(
            "kvstore",
            "list",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<KvstoreListResult>(resp, err, KvstoreListResult::default)
    }

    /// READ (plugins/kvstore/host_functions.go): store a JSON value, including serde_json::Value::Null.
    ///
    /// Idempotent: false, SameValueOnReplay: false; a second execution bumps the
    /// version twice. The host deduplicates by (tenant, function, workflow, run,
    /// step); an empty RunID means no dedup. Keys are at most 255 UTF-8 bytes.
    /// expected_version is omitted only for None; zero is sent and refused by the host.
    /// Inspect written, found and conflict (with current_version) for conditional writes.
    /// The value is stored in plaintext and recorded in the run's history.
    /// The host caps the re-encoded request and encoded response at 32 KiB;
    /// exceeding the request cap fails with too_large.
    /// No storage-side write-rate limit is imposed.
    pub fn kvstore_put(
        &self,
        key: &str,
        value: &serde_json::Value,
        expected_version: Option<i64>,
    ) -> (KvstorePutResult, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("key".into(), key.into());
        m.insert("value".into(), value.clone());
        if let Some(v) = expected_version {
            m.insert("expected_version".into(), v.into());
        }
        let (resp, err) = into_pair(self.host.plugin_call(
            "kvstore",
            "put",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<KvstorePutResult>(resp, err, KvstorePutResult::default)
    }

    /// READ (plugins/kvstore/host_functions.go): delete a key, returning deleted only.
    ///
    /// Idempotent: false, SameValueOnReplay: false; a second execution answers
    /// deleted: false for a key the first removed. The host deduplicates by
    /// (tenant, function, workflow, run, step); an empty RunID means no dedup.
    /// Keys are at most 255 UTF-8 bytes. No storage-side write-rate limit is imposed.
    pub fn kvstore_delete(&self, key: &str) -> (KvstoreDeleteResult, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("key".into(), key.into());
        let (resp, err) = into_pair(self.host.plugin_call(
            "kvstore",
            "delete",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<KvstoreDeleteResult>(resp, err, KvstoreDeleteResult::default)
    }

    /// READ (plugins/eventstore/host_functions.go): read events after from_sequence (exclusive).
    ///
    /// Idempotent: true, SameValueOnReplay: false; replay serves the recorded answer.
    /// Stream IDs are at most 255 UTF-8 bytes. Pages contain at most 100 events,
    /// with a default 24 KiB budget and a 32 KiB encoded response cap. Pass next
    /// as from_sequence; zero means end. too_large omits event and reports the
    /// entry's encoded size (which can be below max_bytes due to page overhead).
    /// Retry with a larger max_bytes up to the cap to recover such an event.
    /// Nonpositive limit and max_bytes use the host defaults.
    /// Absent event and JSON null both decode to None. Events are stored in
    /// plaintext and recorded in the run's history.
    pub fn eventstore_read(
        &self,
        stream_id: &str,
        from_sequence: i64,
        limit: i64,
        max_bytes: i64,
    ) -> (EventstoreReadResult, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("stream_id".into(), stream_id.into());
        if from_sequence > 0 {
            m.insert("from_sequence".into(), from_sequence.into());
        }
        if limit > 0 {
            m.insert("limit".into(), limit.into());
        }
        if max_bytes > 0 {
            m.insert("max_bytes".into(), max_bytes.into());
        }
        let (resp, err) = into_pair(self.host.plugin_call(
            "eventstore",
            "read",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<EventstoreReadResult>(resp, err, EventstoreReadResult::default)
    }

    /// READ (plugins/eventstore/host_functions.go): append a JSON event, including serde_json::Value::Null.
    ///
    /// Idempotent: false, SameValueOnReplay: false; a second execution appends a
    /// second event. The host deduplicates by (tenant, function, workflow, run,
    /// step); an empty RunID means no dedup. Stream IDs are at most 255 UTF-8 bytes.
    /// The event is stored in plaintext and recorded in the run's history.
    /// The host caps the re-encoded request and encoded response at 32 KiB;
    /// exceeding the request cap fails with too_large. Events also obey MaxEventSize
    /// (default 1 MiB; plugins/eventstore/plugin.go). New appends are limited to
    /// 50 writes/s per tenant (burst 50), with rate_limited on refusal. The tenant
    /// quota is 100,000 events / 256 MiB of stored events, with quota on refusal;
    /// this is a soft growth bound under concurrent appends. Stored-byte accounting
    /// uses the database representation and differs by dialect. Returns the sequence.
    pub fn eventstore_append(
        &self,
        stream_id: &str,
        event: &serde_json::Value,
    ) -> (EventstoreAppendResult, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("stream_id".into(), stream_id.into());
        m.insert("event".into(), event.clone());
        let (resp, err) = into_pair(self.host.plugin_call(
            "eventstore",
            "append",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<EventstoreAppendResult>(resp, err, EventstoreAppendResult::default)
    }

    /// READ (plugins/auditlog/host_functions.go): synchronously commits before returning.
    /// Idempotent: false, SameValueOnReplay: false (zero-valued registration).
    /// Deduplicates by default using a step-based key; event_id overrides that key.
    /// Details must be an object; absent and JSON null both mean no details.
    pub fn audit_record_event(
        &self,
        event_type: &str,
        details: &serde_json::Value,
        event_id: Option<&str>,
    ) -> (AuditRecordEventResult, Option<String>) {
        let mut m = serde_json::Map::new();
        m.insert("event_type".into(), event_type.into());
        if !details.is_null() {
            m.insert("details".into(), details.clone());
        }
        if let Some(v) = event_id.filter(|v| !v.is_empty()) {
            m.insert("event_id".into(), v.into());
        }
        let (resp, err) = into_pair(self.host.plugin_call(
            "audit-log",
            "record_event",
            &serde_json::Value::Object(m).to_string(),
        ));
        default_on_error::<AuditRecordEventResult>(resp, err, AuditRecordEventResult::default)
    }
}

/// The `(response, error text)` pair this module's wrappers return, from the `Result` a plugin call gives (cleat#5197). The
/// text is `CallError`'s `Display`: the host's message for a failure that carries one, `workflow suspended` for a stop, and a
/// fixed sentence for code 7 and code 6.
fn into_pair(r: Result<String, crate::CallError>) -> (String, Option<String>) {
    match r {
        Ok(v) => (v, None),
        Err(e) => (String::new(), Some(e.to_string())),
    }
}

/// Helper: if there is an error, return a default-constructed result struct
/// with the error.  Otherwise attempt to deserialize the response JSON.
fn default_on_error<T>(
    resp: String,
    err: Option<String>,
    default: impl FnOnce() -> T,
) -> (T, Option<String>)
where
    T: for<'de> Deserialize<'de>,
{
    if let Some(e) = err {
        return (default(), Some(e));
    }
    match serde_json::from_str::<T>(&resp) {
        Ok(r) => (r, None),
        Err(e) => (
            default(),
            Some(format!("parse error (plugin response): {}", e)),
        ),
    }
}

#[cfg(test)]
mod storage_tests {
    use super::*;

    #[test]
    fn storage_responses_decode() {
        let get: KvstoreGetResult =
            serde_json::from_str(r#"{"found":true,"value":{"version":99},"version":3,"size":14}"#)
                .unwrap();
        assert!(get.found);
        assert_eq!(get.value.unwrap()["version"], 99);
        assert_eq!((get.version, get.size, get.too_large), (3, 14, false));
        for response in [r#"{"found":false}"#, r#"{"found":true,"value":null}"#] {
            let get: KvstoreGetResult = serde_json::from_str(response).unwrap();
            assert!(get.value.is_none());
            assert_eq!((get.version, get.size), (0, 0));
        }
        let large: KvstoreGetResult =
            serde_json::from_str(r#"{"found":true,"version":3,"too_large":true,"size":40000}"#)
                .unwrap();
        assert!(large.too_large && large.value.is_none());
        assert_eq!(large.size, 40000);
        let list: KvstoreListResult = serde_json::from_str(r#"{"entries":[{"key":"k","version":3,"size":14},{"size":40000,"too_large":true}],"next":"opaque"}"#).unwrap();
        assert_eq!(list.next, "opaque");
        assert_eq!(
            (
                &*list.entries[0].key,
                list.entries[0].version,
                list.entries[0].size
            ),
            ("k", 3, 14)
        );
        assert!(list.entries[1].too_large && list.entries[1].key.is_empty());
        let put: KvstorePutResult = serde_json::from_str(
            r#"{"written":false,"conflict":true,"current_version":3,"found":true}"#,
        )
        .unwrap();
        assert!(!put.written && !put.created && put.conflict && put.found);
        assert_eq!((put.version, put.current_version), (0, 3));
        let created: KvstorePutResult =
            serde_json::from_str(r#"{"written":true,"created":true,"version":1,"found":true}"#)
                .unwrap();
        assert!(created.written && created.created && created.found && !created.conflict);
        let delete: KvstoreDeleteResult = serde_json::from_str(r#"{"deleted":true}"#).unwrap();
        assert!(delete.deleted);
        let read: EventstoreReadResult = serde_json::from_str(r#"{"events":[{"sequence":8,"event":{"next":99},"created_at":"now"},{"sequence":9,"created_at":"then","too_large":true,"size":40000}],"next":9}"#).unwrap();
        assert_eq!(read.next, 9);
        assert_eq!(read.events[0].event.as_ref().unwrap()["next"], 99);
        assert_eq!((read.events[0].sequence, read.events[0].size), (8, 0));
        assert_eq!(read.events[0].created_at, "now");
        assert!(read.events[1].too_large && read.events[1].event.is_none());
        assert_eq!(read.events[1].size, 40000);
        let empty: EventstoreReadResult = serde_json::from_str(r#"{"events":[]}"#).unwrap();
        assert!(empty.events.is_empty());
        assert_eq!(empty.next, 0);
        let append: EventstoreAppendResult = serde_json::from_str(r#"{"sequence":10}"#).unwrap();
        assert_eq!(append.sequence, 10);
        let audit: AuditRecordEventResult = serde_json::from_str(r#"{"recorded":true}"#).unwrap();
        assert!(audit.recorded);
    }

    #[test]
    fn storage_response_errors() {
        let (result, error) =
            default_on_error::<KvstoreGetResult>("{}".into(), None, KvstoreGetResult::default);
        assert!(!result.found);
        assert!(error.unwrap().contains("found"));
        let (_, error) = default_on_error::<EventstoreAppendResult>(
            "not JSON".into(),
            None,
            EventstoreAppendResult::default,
        );
        assert!(error.unwrap().contains("parse error"));
        let (_, error) = default_on_error::<KvstorePutResult>(
            "{}".into(),
            Some("refused".into()),
            KvstorePutResult::default,
        );
        assert_eq!(error.as_deref(), Some("refused"));
    }
}
