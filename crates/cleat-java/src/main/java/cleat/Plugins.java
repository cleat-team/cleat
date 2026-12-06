package cleat;

import java.util.ArrayList;
import java.util.List;
import java.util.Map;

/**
 * Typed convenience wrappers for cleat plugin host functions.
 * <p>
 * Wraps a {@link HostCalls} instance and exposes every cleat plugin function
 * as a typed Java method with documented parameters and typed result classes.
 * <p>
 * Each method:
 * <ol>
 *   <li>Builds the input JSON from typed Java parameters
 *   <li>Calls {@link HostCalls#pluginCall(String, String, String)}
 *   <li>Parses the JSON response into a typed result class via
 *       {@code fromJson}
 *   <li>Throws {@link RuntimeException} on protocol errors
 * </ol>
 * <p>
 * <strong>Usage:</strong>
 * <pre>{@code
 * HostCalls host = new HostCalls();
 * Plugins p = new Plugins(host);
 *
 * // blobstore
 * BlobPutResult stored = p.blobstorePut("my-key", "binary data",
 *     "application/octet-stream", null, null);
 * System.out.println("Stored at key=" + stored.key + " sha256=" + stored.sha256);
 *
 * // event triggers
 * AwaitEventResult ev = p.awaitEvent("payment_received", 30000);
 * if (ev.found) {
 *     System.out.println("Got event " + ev.eventId + ": " + ev.eventData);
 * }
 *
 * // feature flags
 * EvaluateFlagResult flag = p.evaluateFlag("new_checkout_flow",
 *     Map.of("user_id", "u-42"));
 * if (flag.enabled) {
 *     System.out.println("Flag " + flag.key + " is enabled");
 * }
 *
 * // slack
 * SendMessageResult msg = p.sendMessage("slack-1", "Hello, world!",
 *     "#general", null);
 * }</pre>
 *
 * @see HostCalls
 * @see <a href="https://github.com/cleat/cleat/blob/main/ABI.md#219-plugin_call">
 *      ABI 2.19 — plugin_call</a>
 */
public class Plugins {

    // ========================================================================
    // JSON helpers
    // ========================================================================

    /**
     * Extract the raw JSON value (as a substring of the original JSON) for a
     * given top-level key in a JSON object.
     *
     * @param json the JSON object string
     * @param key  the field name
     * @return the raw JSON value substring, or {@code null} if the key is not
     *         found
     */
    private static String extractRawValue(String json, String key) {
        String search = "\"" + key + "\":";
        int idx = json.indexOf(search);
        if (idx < 0) {
            return null;
        }
        idx += search.length();

        // Skip whitespace
        while (idx < json.length() && json.charAt(idx) <= ' ') {
            idx++;
        }
        if (idx >= json.length()) {
            return null;
        }

        char c = json.charAt(idx);
        if (c == '"') {
            // String value — find closing unescaped quote
            int start = idx;
            idx++;
            boolean escaped = false;
            while (idx < json.length()) {
                char ch = json.charAt(idx);
                if (escaped) {
                    escaped = false;
                    idx++;
                    continue;
                }
                if (ch == '\\') {
                    escaped = true;
                    idx++;
                    continue;
                }
                if (ch == '"') {
                    idx++;
                    break;
                }
                idx++;
            }
            return json.substring(start, idx);
        } else if (c == '{' || c == '[') {
            // Object or array — find matching closing bracket
            int start = idx;
            char open = c;
            char close = (c == '{') ? '}' : ']';
            int depth = 1;
            idx++;
            boolean inString = false;
            boolean esc = false;
            while (idx < json.length() && depth > 0) {
                char ch = json.charAt(idx);
                if (esc) {
                    esc = false;
                    idx++;
                    continue;
                }
                if (ch == '\\') {
                    esc = true;
                    idx++;
                    continue;
                }
                if (ch == '"') {
                    inString = !inString;
                    idx++;
                    continue;
                }
                if (!inString) {
                    if (ch == open) {
                        depth++;
                    }
                    if (ch == close) {
                        depth--;
                    }
                }
                idx++;
            }
            return json.substring(start, idx);
        } else {
            // Number, boolean, or null — read until delimiter
            int start = idx;
            while (idx < json.length()
                && json.charAt(idx) != ','
                && json.charAt(idx) != '}'
                && json.charAt(idx) != ']'
                && json.charAt(idx) > ' ') {
                idx++;
            }
            return json.substring(start, idx).trim();
        }
    }

    /**
     * Extract a string value for a key from a JSON object.
     * <p>
     * Handles JSON unescaping.  Returns empty string if the key is missing
     * or the value is JSON null.
     *
     * @param json the JSON object string
     * @param key  the field name
     * @return the unescaped string value, or empty string if not found or null
     */
    private static String extractString(String json, String key) {
        String raw = extractRawValue(json, key);
        if (raw == null || "null".equals(raw)) {
            return "";
        }
        if (raw.startsWith("\"") && raw.endsWith("\"")) {
            return unescapeJson(raw.substring(1, raw.length() - 1));
        }
        return raw;
    }

    /**
     * Extract a long value for a key from a JSON object.
     *
     * @param json the JSON object string
     * @param key  the field name
     * @return the long value, or 0 if the key is missing or null
     */
    private static long extractLong(String json, String key) {
        String raw = extractRawValue(json, key);
        if (raw == null || "null".equals(raw)) {
            return 0;
        }
        try {
            return Long.parseLong(raw);
        } catch (NumberFormatException e) {
            System.err.println("Warning: expected number in plugin response, got: " + raw);
            return 0;
        }
    }

    /**
     * Extract a boolean value for a key from a JSON object.
     *
     * @param json the JSON object string
     * @param key  the field name
     * @return {@code true} if the value is the JSON literal {@code true}
     */
    private static boolean extractBoolean(String json, String key) {
        String raw = extractRawValue(json, key);
        return "true".equals(raw);
    }

    /**
     * Extract a raw JSON value (object, array, or literal) for a key.
     * <p>
     * Returns the raw JSON substring so that nested structures can be
     * preserved as strings for further parsing.
     *
     * @param json the JSON object string
     * @param key  the field name
     * @return the raw JSON value, or empty string if not found or null
     */
    private static String extractJsonValue(String json, String key) {
        String raw = extractRawValue(json, key);
        if (raw == null || "null".equals(raw)) {
            return "";
        }
        return raw;
    }

    /**
     * Unescape a JSON string value.
     */
    private static String unescapeJson(String s) {
        if (s == null || s.isEmpty()) {
            return s;
        }
        StringBuilder sb = new StringBuilder(s.length());
        for (int i = 0; i < s.length(); i++) {
            char c = s.charAt(i);
            if (c == '\\' && i + 1 < s.length()) {
                char next = s.charAt(i + 1);
                switch (next) {
                    case '"':
                        sb.append('"');
                        i++;
                        break;
                    case '\\':
                        sb.append('\\');
                        i++;
                        break;
                    case '/':
                        sb.append('/');
                        i++;
                        break;
                    case 'n':
                        sb.append('\n');
                        i++;
                        break;
                    case 'r':
                        sb.append('\r');
                        i++;
                        break;
                    case 't':
                        sb.append('\t');
                        i++;
                        break;
                    case 'b':
                        sb.append('\b');
                        i++;
                        break;
                    case 'f':
                        sb.append('\f');
                        i++;
                        break;
                    case 'u':
                        if (i + 5 < s.length()) {
                            String hex = s.substring(i + 2, i + 6);
                            try {
                                sb.append((char) Integer.parseInt(hex, 16));
                                i += 5;
                            } catch (NumberFormatException e) {
                                sb.append(c);
                            }
                        } else {
                            sb.append(c);
                        }
                        break;
                    default:
                        sb.append(c);
                        break;
                }
            } else {
                sb.append(c);
            }
        }
        return sb.toString();
    }

    // ---- JSON serialization helpers for input building ----

    /**
     * Convert a value to its JSON representation.
     *
     * @param value the value to serialize
     * @return the JSON string
     */
    @SuppressWarnings("unchecked")
    private static String valueToJson(Object value) {
        if (value == null) {
            return "null";
        }
        if (value instanceof String) {
            return "\"" + JsonHelper.escapeJson((String) value) + "\"";
        }
        if (value instanceof Boolean || value instanceof Number) {
            return value.toString();
        }
        if (value instanceof Map) {
            return mapToJson((Map<String, Object>) value);
        }
        if (value instanceof List) {
            return listToJson((List<Object>) value);
        }
        return "\"" + JsonHelper.escapeJson(value.toString()) + "\"";
    }

    /**
     * Convert a {@code List<Object>} to a JSON array string.
     */
    private static String listToJson(List<Object> list) {
        if (list == null || list.isEmpty()) {
            return "[]";
        }
        StringBuilder sb = new StringBuilder("[");
        for (int i = 0; i < list.size(); i++) {
            if (i > 0) {
                sb.append(",");
            }
            sb.append(valueToJson(list.get(i)));
        }
        sb.append("]");
        return sb.toString();
    }

    /**
     * Convert a {@code Map<String, String>} to a JSON object string.
     */
    private static String stringMapToJson(Map<String, String> map) {
        if (map == null || map.isEmpty()) {
            return "{}";
        }
        StringBuilder sb = new StringBuilder("{");
        boolean first = true;
        for (Map.Entry<String, String> entry : map.entrySet()) {
            if (!first) {
                sb.append(",");
            }
            sb.append("\"").append(JsonHelper.escapeJson(entry.getKey())).append("\":\"")
                .append(JsonHelper.escapeJson(entry.getValue())).append("\"");
            first = false;
        }
        sb.append("}");
        return sb.toString();
    }

    /**
     * Convert a {@code Map<String, Object>} to a JSON object string.
     */
    private static String mapToJson(Map<String, Object> map) {
        if (map == null || map.isEmpty()) {
            return "{}";
        }
        StringBuilder sb = new StringBuilder("{");
        boolean first = true;
        for (Map.Entry<String, Object> entry : map.entrySet()) {
            if (!first) {
                sb.append(",");
            }
            sb.append("\"").append(JsonHelper.escapeJson(entry.getKey())).append("\":")
                .append(valueToJson(entry.getValue()));
            first = false;
        }
        sb.append("}");
        return sb.toString();
    }

    // ========================================================================
    // BlobPutResult
    // ========================================================================

    /**
     * Result of a {@link #blobstorePut} call.
     */
    public static class BlobPutResult {
        /** The key under which the blob was stored. */
        public final String key;
        /** SHA-256 hex digest of the stored blob. */
        public final String sha256;
        /** Size of the stored blob in bytes. */
        public final long size;

        /**
         * Construct a new blob put result.
         *
         * @param key    the storage key
         * @param sha256 the SHA-256 digest
         * @param size   the blob size in bytes
         */
        public BlobPutResult(String key, String sha256, long size) {
            this.key = key;
            this.sha256 = sha256;
            this.size = size;
        }

        /**
         * Parse a {@code BlobPutResult} from a JSON response string.
         *
         * @param json the JSON response from {@code blobstore.put}
         * @return a parsed result
         */
        public static BlobPutResult fromJson(String json) {
            return new BlobPutResult(
                extractString(json, "key"),
                extractString(json, "sha256"),
                extractLong(json, "size")
            );
        }
    }

    // ========================================================================
    // BlobGetResult
    // ========================================================================

    /**
     * Result of a {@link #blobstoreGet} call.
     */
    public static class BlobGetResult {
        /** The key that was retrieved. */
        public final String key;
        /** SHA-256 hex digest of the retrieved blob. */
        public final String sha256;
        /** Size of the retrieved blob in bytes. */
        public final long size;
        /** Content type of the blob (empty if unknown). */
        public final String contentType;
        /** Base64-encoded blob data (empty if not present). */
        public final String data;

        /**
         * Construct a new blob get result.
         *
         * @param key         the storage key
         * @param sha256      the SHA-256 digest
         * @param size        the blob size in bytes
         * @param contentType the MIME content type
         * @param data        the base64-encoded blob data
         */
        public BlobGetResult(String key, String sha256, long size,
                             String contentType, String data) {
            this.key = key;
            this.sha256 = sha256;
            this.size = size;
            this.contentType = contentType;
            this.data = data;
        }

        /**
         * Parse a {@code BlobGetResult} from a JSON response string.
         *
         * @param json the JSON response from {@code blobstore.get}
         * @return a parsed result
         */
        public static BlobGetResult fromJson(String json) {
            return new BlobGetResult(
                extractString(json, "key"),
                extractString(json, "sha256"),
                extractLong(json, "size"),
                extractString(json, "content_type"),
                extractString(json, "data")
            );
        }
    }

    // ========================================================================
    // AwaitEventResult
    // ========================================================================

    /**
     * Result of an {@link #awaitEvent} call.
     */
    public static class AwaitEventResult {
        /** {@code true} if an event was received before the timeout. */
        public final boolean found;
        /** Unique event ID (empty if no event was found). */
        public final String eventId;
        /** The received event type (empty if no event was found). */
        public final String eventType;
        /** Arbitrary event payload as raw JSON (empty if no event was found). */
        public final String eventData;
        /** ISO-8601 timestamp of when the event was received. */
        public final String receivedAt;

        /**
         * Construct a new await-event result.
         *
         * @param found      whether an event was received
         * @param eventId    the event ID
         * @param eventType  the event type
         * @param eventData  the event payload as raw JSON
         * @param receivedAt the ISO-8601 reception timestamp
         */
        public AwaitEventResult(boolean found, String eventId, String eventType,
                                String eventData, String receivedAt) {
            this.found = found;
            this.eventId = eventId;
            this.eventType = eventType;
            this.eventData = eventData;
            this.receivedAt = receivedAt;
        }

        /**
         * Parse an {@code AwaitEventResult} from a JSON response string.
         *
         * @param json the JSON response from {@code eventtriggers.await_event}
         * @return a parsed result
         */
        public static AwaitEventResult fromJson(String json) {
            return new AwaitEventResult(
                extractBoolean(json, "found"),
                extractString(json, "event_id"),
                extractString(json, "event_type"),
                extractJsonValue(json, "event_data"),
                extractString(json, "received_at")
            );
        }
    }

    // ========================================================================
    // EvaluateFlagResult
    // ========================================================================

    /**
     * Result of an {@link #evaluateFlag} call.
     */
    public static class EvaluateFlagResult {
        /** {@code true} if the feature flag is enabled for the given context. */
        public final boolean enabled;
        /** The feature flag key. */
        public final String key;
        /** Detailed evaluation metadata as raw JSON (may be empty). */
        public final String evaluation;

        /**
         * Construct a new evaluate-flag result.
         *
         * @param enabled    whether the flag is enabled
         * @param key        the flag key
         * @param evaluation the evaluation metadata as raw JSON
         */
        public EvaluateFlagResult(boolean enabled, String key, String evaluation) {
            this.enabled = enabled;
            this.key = key;
            this.evaluation = evaluation;
        }

        /**
         * Parse an {@code EvaluateFlagResult} from a JSON response string.
         *
         * @param json the JSON response from {@code featureflags.evaluate_flag}
         * @return a parsed result
         */
        public static EvaluateFlagResult fromJson(String json) {
            return new EvaluateFlagResult(
                extractBoolean(json, "enabled"),
                extractString(json, "key"),
                extractJsonValue(json, "evaluation")
            );
        }
    }

    // ========================================================================
    // ProduceResult
    // ========================================================================

    /**
     * Result of a {@link #produce} call.
     */
    public static class ProduceResult {
        /** {@code true} if the message was produced successfully. */
        public final boolean success;
        /** Error message (empty on success). */
        public final String error;

        /**
         * Construct a new produce result.
         *
         * @param success whether the produce succeeded
         * @param error   the error message
         */
        public ProduceResult(boolean success, String error) {
            this.success = success;
            this.error = error;
        }

        /**
         * Parse a {@code ProduceResult} from a JSON response string.
         *
         * @param json the JSON response from {@code kafkaconnect.produce}
         * @return a parsed result
         */
        public static ProduceResult fromJson(String json) {
            return new ProduceResult(
                extractBoolean(json, "success"),
                extractString(json, "error")
            );
        }
    }

    // ========================================================================
    // SendWebhookResult
    // ========================================================================

    /**
     * Result of a {@link #sendWebhook} call.
     */
    public static class SendWebhookResult {
        /** Unique ID for the webhook delivery. */
        public final String deliveryId;

        /**
         * Construct a new send-webhook result.
         *
         * @param deliveryId the delivery ID
         */
        public SendWebhookResult(String deliveryId) {
            this.deliveryId = deliveryId;
        }

        /**
         * Parse a {@code SendWebhookResult} from a JSON response string.
         *
         * @param json the JSON response from {@code notifications.send_webhook}
         * @return a parsed result
         */
        public static SendWebhookResult fromJson(String json) {
            return new SendWebhookResult(
                extractString(json, "delivery_id")
            );
        }
    }

    // ========================================================================
    // TriggerIncidentResult
    // ========================================================================

    /**
     * Result of a {@link #triggerIncident} call.
     */
    public static class TriggerIncidentResult {
        /** Unique key for the triggered incident. */
        public final String incidentKey;
        /** Incident status (e.g. {@code "triggered"}, {@code "acknowledged"}). */
        public final String status;

        /**
         * Construct a new trigger-incident result.
         *
         * @param incidentKey the incident key
         * @param status      the incident status
         */
        public TriggerIncidentResult(String incidentKey, String status) {
            this.incidentKey = incidentKey;
            this.status = status;
        }

        /**
         * Parse a {@code TriggerIncidentResult} from a JSON response string.
         *
         * @param json the JSON response from {@code pagerdutyalert.trigger_incident}
         * @return a parsed result
         */
        public static TriggerIncidentResult fromJson(String json) {
            return new TriggerIncidentResult(
                extractString(json, "incident_key"),
                extractString(json, "status")
            );
        }
    }

    // ========================================================================
    // ResolveIncidentResult
    // ========================================================================

    /**
     * Result of a {@link #resolveIncident} call.
     */
    public static class ResolveIncidentResult {
        /** Resolution status (e.g. {@code "resolved"}). */
        public final String status;

        /**
         * Construct a new resolve-incident result.
         *
         * @param status the resolution status
         */
        public ResolveIncidentResult(String status) {
            this.status = status;
        }

        /**
         * Parse a {@code ResolveIncidentResult} from a JSON response string.
         *
         * @param json the JSON response from {@code pagerdutyalert.resolve_incident}
         * @return a parsed result
         */
        public static ResolveIncidentResult fromJson(String json) {
            return new ResolveIncidentResult(
                extractString(json, "status")
            );
        }
    }

    // ========================================================================
    // SendMessageResult
    // ========================================================================

    /**
     * Result of a {@link #sendMessage} call.
     */
    public static class SendMessageResult {
        /** {@code true} if the message was sent successfully. */
        public final boolean success;
        /** Slack message timestamp (empty on failure). */
        public final String ts;

        /**
         * Construct a new send-message result.
         *
         * @param success whether the message was sent
         * @param ts      the Slack message timestamp
         */
        public SendMessageResult(boolean success, String ts) {
            this.success = success;
            this.ts = ts;
        }

        /**
         * Parse a {@code SendMessageResult} from a JSON response string.
         *
         * @param json the JSON response from {@code slacknotify.send_message}
         * @return a parsed result
         */
        public static SendMessageResult fromJson(String json) {
            return new SendMessageResult(
                extractBoolean(json, "success"),
                extractString(json, "ts")
            );
        }
    }

    // ========================================================================
    // AwaitWebhookResult
    // ========================================================================

    /**
     * Result of an {@link #awaitWebhook} call.
     */
    public static class AwaitWebhookResult {
        /** {@code true} if a matching webhook was available. */
        public final boolean found;
        /** Unique webhook ID (empty if no webhook was found). */
        public final String id;
        /** The received webhook event type (empty if no webhook was found). */
        public final String eventType;
        /** Arbitrary webhook payload as raw JSON (empty if no webhook was found). */
        public final String payload;
        /** ISO-8601 timestamp of when the webhook was received. */
        public final String receivedAt;

        /**
         * Construct a new await-webhook result.
         *
         * @param found      whether a webhook was found
         * @param id         the webhook ID
         * @param eventType  the event type
         * @param payload    the webhook payload as raw JSON
         * @param receivedAt the ISO-8601 reception timestamp
         */
        public AwaitWebhookResult(boolean found, String id, String eventType,
                                  String payload, String receivedAt) {
            this.found = found;
            this.id = id;
            this.eventType = eventType;
            this.payload = payload;
            this.receivedAt = receivedAt;
        }

        /**
         * Parse an {@code AwaitWebhookResult} from a JSON response string.
         *
         * @param json the JSON response from {@code webhookingest.await_webhook}
         * @return a parsed result
         */
        public static AwaitWebhookResult fromJson(String json) {
            return new AwaitWebhookResult(
                extractBoolean(json, "found"),
                extractString(json, "id"),
                extractString(json, "event_type"),
                extractJsonValue(json, "payload"),
                extractString(json, "received_at")
            );
        }
    }

    // ========================================================================
    // LlmChatResult
    // ========================================================================

    /**
     * Result of an LLM chat completion call via {@link #chat}.
     * <p>
     * Contains the model's response text, any tool calls made,
     * the finish reason, and usage metadata.
     */
    public static class LlmChatResult {
        /** The response text from the LLM (empty if only tool calls were made). */
        public final String response;

        /** Raw JSON of tool calls made by the LLM (empty if none). */
        public final String toolCalls;

        /** The finish reason (e.g. {@code "stop"}, {@code "tool_calls"}, {@code "length"}). */
        public final String finishReason;

        /** Raw JSON of usage information (e.g. prompt/completion tokens). */
        public final String usageInfo;

        /**
         * Construct a new LLM chat result.
         *
         * @param response     the response text
         * @param toolCalls    the tool calls JSON
         * @param finishReason the finish reason
         * @param usageInfo    the usage info JSON
         */
        public LlmChatResult(String response, String toolCalls,
                             String finishReason, String usageInfo) {
            this.response = response;
            this.toolCalls = toolCalls;
            this.finishReason = finishReason;
            this.usageInfo = usageInfo;
        }

        /**
         * Parse an {@code LlmChatResult} from a JSON response string.
         *
         * @param json the JSON response from the LLM plugin
         * @return a parsed result
         */
        public static LlmChatResult fromJson(String json) {
            return new LlmChatResult(
                extractString(json, "response"),
                extractJsonValue(json, "tool_calls"),
                extractString(json, "finish_reason"),
                extractJsonValue(json, "usage")
            );
        }
    }

    private static long asLong(Object v) {
        return v instanceof Number ? ((Number) v).longValue() : 0L;
    }

    private static String asString(Object v) {
        return v instanceof String ? (String) v : "";
    }

    private static boolean asBoolean(Object v) {
        return Boolean.TRUE.equals(v);
    }

    /** READ (storage host response structs): typed KvstoreGetResult. */
    public static class KvstoreGetResult {
        public final boolean found;
        /**
         * READ (JsonHelper): re-serialized JSON, including quotes for strings.
         * Uses long integers and double decimals; numeric precision and formatting can differ.
         * Empty for absent or JSON null; branch on found/tooLarge rather than this text.
         * Non-empty text can be written back; use "null" to write back a JSON-null value.
         */
        public final String valueJson;
        public final long version;
        public final boolean tooLarge;
        public final long size;

        private KvstoreGetResult(boolean found, String valueJson, long version, boolean tooLarge, long size) {
            this.found = found;
            this.valueJson = valueJson;
            this.version = version;
            this.tooLarge = tooLarge;
            this.size = size;
        }

        /** READ: decode top-level fields from the response object. */
        public static KvstoreGetResult fromJson(String json) {
            Map<String, Object> m = JsonHelper.parseObject(json);
            return new KvstoreGetResult(asBoolean(m.get("found")), m.get("value") == null ? "" : JsonHelper.stringify(m.get("value")), asLong(m.get("version")), asBoolean(m.get("too_large")), asLong(m.get("size")));
        }
    }

    /** READ (storage host response structs): typed KvstoreListEntry. */
    public static class KvstoreListEntry {
        public final String key;
        public final long version;
        public final long size;
        public final boolean tooLarge;

        private KvstoreListEntry(String key, long version, long size, boolean tooLarge) {
            this.key = key;
            this.version = version;
            this.size = size;
            this.tooLarge = tooLarge;
        }

        /** READ: decode top-level fields from the response object. */
        public static KvstoreListEntry fromJson(String json) {
            Map<String, Object> m = JsonHelper.parseObject(json);
            return new KvstoreListEntry(asString(m.get("key")), asLong(m.get("version")), asLong(m.get("size")), asBoolean(m.get("too_large")));
        }
    }

    /** READ (storage host response structs): typed KvstoreListResult. */
    public static class KvstoreListResult {
        public final List<KvstoreListEntry> entries;
        public final String next;

        private KvstoreListResult(List<KvstoreListEntry> entries, String next) {
            this.entries = entries;
            this.next = next;
        }

        /** READ: decode top-level fields from the response object. */
        public static KvstoreListResult fromJson(String json) {
            Map<String, Object> m = JsonHelper.parseObject(json);
            List<KvstoreListEntry> entries = new ArrayList<>();
            Object raw = m.get("entries");
            if (raw instanceof List) {
                for (Object item : (List<?>) raw) {
                    // READ: tolerate malformed non-object elements by omitting them.
                    if (!(item instanceof Map)) { continue; }
                    Map<?, ?> e = (Map<?, ?>) item;
                    entries.add(new KvstoreListEntry(asString(e.get("key")), asLong(e.get("version")), asLong(e.get("size")), asBoolean(e.get("too_large"))));
                }
            }
            return new KvstoreListResult(entries, asString(m.get("next")));
        }
    }

    /** READ (storage host response structs): typed KvstorePutResult. */
    public static class KvstorePutResult {
        public final boolean written;
        public final boolean created;
        public final long version;
        public final boolean conflict;
        public final long currentVersion;
        public final boolean found;

        private KvstorePutResult(boolean written, boolean created, long version, boolean conflict, long currentVersion, boolean found) {
            this.written = written;
            this.created = created;
            this.version = version;
            this.conflict = conflict;
            this.currentVersion = currentVersion;
            this.found = found;
        }

        /** READ: decode top-level fields from the response object. */
        public static KvstorePutResult fromJson(String json) {
            Map<String, Object> m = JsonHelper.parseObject(json);
            return new KvstorePutResult(asBoolean(m.get("written")), asBoolean(m.get("created")), asLong(m.get("version")), asBoolean(m.get("conflict")), asLong(m.get("current_version")), asBoolean(m.get("found")));
        }
    }

    /** READ (storage host response structs): typed KvstoreDeleteResult. */
    public static class KvstoreDeleteResult {
        public final boolean deleted;

        private KvstoreDeleteResult(boolean deleted) {
            this.deleted = deleted;
        }

        /** READ: decode top-level fields from the response object. */
        public static KvstoreDeleteResult fromJson(String json) {
            Map<String, Object> m = JsonHelper.parseObject(json);
            return new KvstoreDeleteResult(asBoolean(m.get("deleted")));
        }
    }

    /** READ (storage host response structs): typed EventstoreReadEntry. */
    public static class EventstoreReadEntry {
        public final long sequence;
        /**
         * READ (JsonHelper): re-serialized JSON, including quotes for strings.
         * Uses long integers and double decimals; numeric precision and formatting can differ.
         * Empty for absent or JSON null; branch on tooLarge rather than this text.
         * Non-empty text can be written back; use "null" to write back a JSON-null value.
         */
        public final String eventJson;
        public final String createdAt;
        public final boolean tooLarge;
        public final long size;

        private EventstoreReadEntry(long sequence, String eventJson, String createdAt, boolean tooLarge, long size) {
            this.sequence = sequence;
            this.eventJson = eventJson;
            this.createdAt = createdAt;
            this.tooLarge = tooLarge;
            this.size = size;
        }

        /** READ: decode top-level fields from the response object. */
        public static EventstoreReadEntry fromJson(String json) {
            Map<String, Object> m = JsonHelper.parseObject(json);
            return new EventstoreReadEntry(asLong(m.get("sequence")), m.get("event") == null ? "" : JsonHelper.stringify(m.get("event")), asString(m.get("created_at")), asBoolean(m.get("too_large")), asLong(m.get("size")));
        }
    }

    /** READ (storage host response structs): typed EventstoreReadResult. */
    public static class EventstoreReadResult {
        public final List<EventstoreReadEntry> events;
        public final long next;

        private EventstoreReadResult(List<EventstoreReadEntry> events, long next) {
            this.events = events;
            this.next = next;
        }

        /** READ: decode top-level fields from the response object. */
        public static EventstoreReadResult fromJson(String json) {
            Map<String, Object> m = JsonHelper.parseObject(json);
            List<EventstoreReadEntry> events = new ArrayList<>();
            Object raw = m.get("events");
            if (raw instanceof List) {
                for (Object item : (List<?>) raw) {
                    // READ: tolerate malformed non-object elements by omitting them.
                    if (!(item instanceof Map)) { continue; }
                    Map<?, ?> e = (Map<?, ?>) item;
                    events.add(new EventstoreReadEntry(asLong(e.get("sequence")), e.get("event") == null ? "" : JsonHelper.stringify(e.get("event")), asString(e.get("created_at")), asBoolean(e.get("too_large")), asLong(e.get("size"))));
                }
            }
            return new EventstoreReadResult(events, asLong(m.get("next")));
        }
    }

    /** READ (storage host response structs): typed EventstoreAppendResult. */
    public static class EventstoreAppendResult {
        public final long sequence;

        private EventstoreAppendResult(long sequence) {
            this.sequence = sequence;
        }

        /** READ: decode top-level fields from the response object. */
        public static EventstoreAppendResult fromJson(String json) {
            Map<String, Object> m = JsonHelper.parseObject(json);
            return new EventstoreAppendResult(asLong(m.get("sequence")));
        }
    }

    /** READ (storage host response structs): typed AuditRecordEventResult. */
    public static class AuditRecordEventResult {
        public final boolean recorded;

        private AuditRecordEventResult(boolean recorded) {
            this.recorded = recorded;
        }

        /** READ: decode top-level fields from the response object. */
        public static AuditRecordEventResult fromJson(String json) {
            Map<String, Object> m = JsonHelper.parseObject(json);
            return new AuditRecordEventResult(asBoolean(m.get("recorded")));
        }
    }

    // ========================================================================
    // HostCalls wrapper
    // ========================================================================

    private final HostCalls host;

    /**
     * Create a new {@code Plugins} instance wrapping a {@link HostCalls}.
     *
     * @param host the host calls instance to use for low-level plugin calls
     */
    public Plugins(HostCalls host) {
        this.host = host;
    }

    // --------------------------------------------------------------------
    // blobstore
    // --------------------------------------------------------------------

    /**
     * Store a blob in the blobstore plugin.
     *
     * @param key         the key to store the blob under
     * @param data        the blob data (base64-encoded if binary)
     * @param contentType optional MIME content type (may be null or empty)
     * @param tags        optional tags to attach to the blob (may be null)
     * @param ttl         optional TTL duration (e.g. {@code "24h"},
     *                    {@code "7d"}; may be null or empty)
     * @return the result including the key, SHA-256 digest, and size
     * @throws RuntimeException if the plugin call fails
     */
    public BlobPutResult blobstorePut(String key, String data,
                                      String contentType,
                                      Map<String, String> tags,
                                      String ttl) {
        StringBuilder sb = new StringBuilder("{");
        sb.append("\"key\":\"").append(JsonHelper.escapeJson(key)).append("\"");
        sb.append(",\"data\":\"").append(JsonHelper.escapeJson(data)).append("\"");
        if (contentType != null && !contentType.isEmpty()) {
            sb.append(",\"content_type\":\"").append(JsonHelper.escapeJson(contentType)).append("\"");
        }
        if (tags != null && !tags.isEmpty()) {
            sb.append(",\"tags\":").append(stringMapToJson(tags));
        }
        if (ttl != null && !ttl.isEmpty()) {
            sb.append(",\"ttl\":\"").append(JsonHelper.escapeJson(ttl)).append("\"");
        }
        sb.append("}");

        CleatResult<String> pluginResult = host.pluginCall("blobstore", "put", sb.toString());
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(blobstore.put) failed: " + pluginResult.getError());
        }
        String response = pluginResult.getValue();
        return BlobPutResult.fromJson(response);
    }

    /**
     * Retrieve a blob from the blobstore plugin.
     *
     * @param key the key to retrieve
     * @return the blob metadata and base64-encoded data
     * @throws RuntimeException if the plugin call fails
     */
    public BlobGetResult blobstoreGet(String key) {
        String input = "{\"key\":\"" + JsonHelper.escapeJson(key) + "\"}";
        CleatResult<String> pluginResult = host.pluginCall("blobstore", "get", input);
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(blobstore.get) failed: " + pluginResult.getError());
        }
        String response = pluginResult.getValue();
        return BlobGetResult.fromJson(response);
    }

    // --------------------------------------------------------------------
    // eventtriggers
    // --------------------------------------------------------------------

    /**
     * Wait for an external event to arrive.
     *
     * @param eventType the event type to wait for
     * @param timeoutMs maximum wait time in milliseconds
     * @return the received event (if found within the timeout)
     * @throws RuntimeException if the plugin call fails
     */
    public AwaitEventResult awaitEvent(String eventType, long timeoutMs) {
        String input = "{\"event_type\":\"" + JsonHelper.escapeJson(eventType)
            + "\",\"timeout_ms\":" + timeoutMs + "}";
        CleatResult<String> pluginResult = host.pluginCall("event-triggers", "await_event", input);
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(event-triggers.await_event) failed: " + pluginResult.getError());
        }
        String response = pluginResult.getValue();
        return AwaitEventResult.fromJson(response);
    }

    // --------------------------------------------------------------------
    // featureflags
    // --------------------------------------------------------------------

    /**
     * Evaluate a feature flag for a given context.
     *
     * @param key     the feature flag key
     * @param context optional evaluation context (may be null;
     *                e.g. {@code Map.of("user_id", "u-42")})
     * @return the flag evaluation result
     * @throws RuntimeException if the plugin call fails
     */
    public EvaluateFlagResult evaluateFlag(String key, Map<String, Object> context) {
        StringBuilder sb = new StringBuilder("{");
        sb.append("\"key\":\"").append(JsonHelper.escapeJson(key)).append("\"");
        if (context != null && !context.isEmpty()) {
            sb.append(",\"context\":").append(mapToJson(context));
        }
        sb.append("}");

        CleatResult<String> pluginResult = host.pluginCall("feature-flags", "evaluate_flag", sb.toString());
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(feature-flags.evaluate_flag) failed: " + pluginResult.getError());
        }
        String response = pluginResult.getValue();
        return EvaluateFlagResult.fromJson(response);
    }

    // --------------------------------------------------------------------
    // kafkaconnect
    // --------------------------------------------------------------------

    /**
     * Produce a message to a Kafka topic.
     *
     * @param configId the Kafka connector configuration ID
     * @param value    the message value (JSON string)
     * @param key      the optional message key (may be null or empty)
     * @param headers  optional message headers (may be null)
     * @return whether the message was produced successfully
     * @throws RuntimeException if the plugin call fails
     */
    public ProduceResult produce(String configId, String value,
                                  String key,
                                  Map<String, String> headers) {
        StringBuilder sb = new StringBuilder("{");
        sb.append("\"config_id\":\"").append(JsonHelper.escapeJson(configId)).append("\"");
        sb.append(",\"value\":\"").append(JsonHelper.escapeJson(value)).append("\"");
        if (key != null && !key.isEmpty()) {
            sb.append(",\"key\":\"").append(JsonHelper.escapeJson(key)).append("\"");
        }
        if (headers != null && !headers.isEmpty()) {
            sb.append(",\"headers\":").append(stringMapToJson(headers));
        }
        sb.append("}");

        CleatResult<String> pluginResult = host.pluginCall("kafka-connect", "produce", sb.toString());
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(kafka-connect.produce) failed: " + pluginResult.getError());
        }
        String response = pluginResult.getValue();
        return ProduceResult.fromJson(response);
    }

    // --------------------------------------------------------------------
    // notifications
    // --------------------------------------------------------------------

    /**
     * Send a webhook notification.
     *
     * @param webhookId the webhook configuration ID
     * @param eventType the event type to send
     * @param payload   optional payload to include in the webhook body
     *                  (may be null; a String is embedded as a JSON string,
     *                  any other value is serialised via {@link Object#toString()}
     *                  and assumed to be valid JSON)
     * @return the webhook delivery ID
     * @throws RuntimeException if the plugin call fails
     */
    public SendWebhookResult sendWebhook(String webhookId, String eventType,
                                          Object payload) {
        StringBuilder sb = new StringBuilder("{");
        sb.append("\"webhook_id\":\"").append(JsonHelper.escapeJson(webhookId)).append("\"");
        sb.append(",\"event_type\":\"").append(JsonHelper.escapeJson(eventType)).append("\"");
        if (payload != null) {
            sb.append(",\"payload\":").append(valueToJson(payload));
        }
        sb.append("}");

        CleatResult<String> pluginResult = host.pluginCall("notifications", "send_webhook", sb.toString());
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(notifications.send_webhook) failed: " + pluginResult.getError());
        }
        String response = pluginResult.getValue();
        return SendWebhookResult.fromJson(response);
    }

    // --------------------------------------------------------------------
    // pagerdutyalert
    // --------------------------------------------------------------------

    /**
     * Trigger a PagerDuty incident.
     *
     * @param configId the PagerDuty connector configuration ID
     * @param summary  a short summary of the incident
     * @param severity severity level (e.g. {@code "critical"},
     *                 {@code "warning"}, {@code "info"})
     * @param source   the source of the incident (e.g. {@code "monitoring"})
     * @param details  optional detailed description (may be null or empty)
     * @return the triggered incident details
     * @throws RuntimeException if the plugin call fails
     */
    public TriggerIncidentResult triggerIncident(String configId, String summary,
                                                  String severity, String source,
                                                  String details) {
        StringBuilder sb = new StringBuilder("{");
        sb.append("\"config_id\":\"").append(JsonHelper.escapeJson(configId)).append("\"");
        sb.append(",\"summary\":\"").append(JsonHelper.escapeJson(summary)).append("\"");
        sb.append(",\"severity\":\"").append(JsonHelper.escapeJson(severity)).append("\"");
        sb.append(",\"source\":\"").append(JsonHelper.escapeJson(source)).append("\"");
        if (details != null && !details.isEmpty()) {
            sb.append(",\"details\":\"").append(JsonHelper.escapeJson(details)).append("\"");
        }
        sb.append("}");

        CleatResult<String> pluginResult = host.pluginCall("pagerduty-alert", "trigger_incident", sb.toString());
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(pagerduty-alert.trigger_incident) failed: " + pluginResult.getError());
        }
        String response = pluginResult.getValue();
        return TriggerIncidentResult.fromJson(response);
    }

    /**
     * Resolve a PagerDuty incident.
     *
     * @param configId    the PagerDuty connector configuration ID
     * @param incidentKey the incident key (from {@link #triggerIncident})
     * @return the resolution status
     * @throws RuntimeException if the plugin call fails
     */
    public ResolveIncidentResult resolveIncident(String configId, String incidentKey) {
        String input = "{\"config_id\":\"" + JsonHelper.escapeJson(configId)
            + "\",\"incident_key\":\"" + JsonHelper.escapeJson(incidentKey) + "\"}";
        CleatResult<String> pluginResult = host.pluginCall("pagerduty-alert", "resolve_incident", input);
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(pagerduty-alert.resolve_incident) failed: " + pluginResult.getError());
        }
        String response = pluginResult.getValue();
        return ResolveIncidentResult.fromJson(response);
    }

    // --------------------------------------------------------------------
    // slacknotify
    // --------------------------------------------------------------------

    /**
     * Send a Slack message.
     *
     * @param configId the Slack connector configuration ID
     * @param text     the message text
     * @param channel  optional target channel (may be null or empty;
     *                 overrides the configured default)
     * @param blocks   optional Slack Block Kit blocks as a JSON value
     *                 (may be null; a String is embedded as a JSON string,
     *                 any other value is serialised via
     *                 {@link Object#toString()} and assumed to be valid JSON)
     * @return whether the message was sent successfully
     * @throws RuntimeException if the plugin call fails
     */
    public SendMessageResult sendMessage(String configId, String text,
                                          String channel, Object blocks) {
        StringBuilder sb = new StringBuilder("{");
        sb.append("\"config_id\":\"").append(JsonHelper.escapeJson(configId)).append("\"");
        sb.append(",\"text\":\"").append(JsonHelper.escapeJson(text)).append("\"");
        if (channel != null && !channel.isEmpty()) {
            sb.append(",\"channel\":\"").append(JsonHelper.escapeJson(channel)).append("\"");
        }
        if (blocks != null) {
            sb.append(",\"blocks\":").append(valueToJson(blocks));
        }
        sb.append("}");

        CleatResult<String> pluginResult = host.pluginCall("slack-notify", "send_message", sb.toString());
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(slack-notify.send_message) failed: " + pluginResult.getError());
        }
        String response = pluginResult.getValue();
        return SendMessageResult.fromJson(response);
    }

    // --------------------------------------------------------------------
    // webhookingest
    // --------------------------------------------------------------------

    /**
     * Wait for an incoming webhook from a webhook source.
     *
     * @param sourceId  the webhook source configuration ID
     * @param eventType optional event type filter (may be null or empty)
     * @return the received webhook (if one was available)
     * @throws RuntimeException if the plugin call fails
     */
    public AwaitWebhookResult awaitWebhook(String sourceId, String eventType) {
        StringBuilder sb = new StringBuilder("{");
        sb.append("\"source_id\":\"").append(JsonHelper.escapeJson(sourceId)).append("\"");
        if (eventType != null && !eventType.isEmpty()) {
            sb.append(",\"event_type\":\"").append(JsonHelper.escapeJson(eventType)).append("\"");
        }
        sb.append("}");

        CleatResult<String> pluginResult = host.pluginCall("webhook-ingest", "await_webhook", sb.toString());
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(webhook-ingest.await_webhook) failed: " + pluginResult.getError());
        }
        String response = pluginResult.getValue();
        return AwaitWebhookResult.fromJson(response);
    }

    // --------------------------------------------------------------------
    // llm (Large Language Model)
    // --------------------------------------------------------------------

    /**
     * Send a chat completion request to an LLM.
     * <p>
     * The messages parameter should contain a list of message objects, each
     * with {@code role} and {@code content} fields.  The tools parameter is
     * an optional list of tool definitions the LLM may call.
     *
     * @param model    the model name (e.g. {@code "gpt-4"}, {@code "claude-3-opus-20240229"})
     * @param messages the conversation messages (list of {@code {"role": ..., "content": ...}})
     * @param tools    optional tool definitions (may be null)
     * @return the LLM chat result with response, tool calls, and usage info
     * @throws RuntimeException if the plugin call fails
     */
    public LlmChatResult chat(String model, List<Map<String, Object>> messages,
                               List<Map<String, Object>> tools) {
        StringBuilder sb = new StringBuilder("{");
        sb.append("\"model\":\"").append(JsonHelper.escapeJson(model)).append("\"");
        sb.append(",\"messages\":");
        if (messages != null && !messages.isEmpty()) {
            sb.append(listToJson(new java.util.ArrayList<Object>((List<?>) messages)));
        } else {
            sb.append("[]");
        }
        if (tools != null && !tools.isEmpty()) {
            sb.append(",\"tools\":").append(listToJson(new java.util.ArrayList<Object>((List<?>) tools)));
        }
        sb.append("}");

        CleatResult<String> pluginResult = host.pluginCall("llm", "chat", sb.toString());
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(llm.chat) failed: " + pluginResult.getError());
        }
        String response = pluginResult.getValue();
        return LlmChatResult.fromJson(response);
    }

    /**
     * Generate embeddings for a list of text strings.
     * <p>
     * Returns a list of embedding vectors, one for each input text.
     * Each embedding vector is a list of double values.
     *
     * @param model the embedding model name (e.g. {@code "text-embedding-3-small"})
     * @param texts the list of texts to embed
     * @return a list of embedding vectors, each being a list of doubles
     * @throws RuntimeException if the plugin call fails
     */
    public List<List<Double>> embed(String model, List<String> texts) {
        StringBuilder sb = new StringBuilder("{");
        sb.append("\"model\":\"").append(JsonHelper.escapeJson(model)).append("\"");
        sb.append(",\"texts\":[");
        for (int i = 0; i < texts.size(); i++) {
            if (i > 0) {
                sb.append(",");
            }
            sb.append("\"").append(JsonHelper.escapeJson(texts.get(i))).append("\"");
        }
        sb.append("]}");

        CleatResult<String> pluginResult = host.pluginCall("llm", "embed", sb.toString());
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(llm.embed) failed: " + pluginResult.getError());
        }
        String response = pluginResult.getValue();

        // Parse response: {"embeddings": [[0.1, 0.2, ...], [0.3, 0.4, ...]]}
        String rawEmbeddings = extractJsonValue(response, "embeddings");
        if (rawEmbeddings.isEmpty()) {
            return new java.util.ArrayList<>();
        }

        java.util.List<Object> parsedEmbeddings = JsonHelper.parseArray(rawEmbeddings);
        List<List<Double>> result = new java.util.ArrayList<>();
        for (Object obj : parsedEmbeddings) {
            if (obj instanceof List) {
                List<Double> embedding = new java.util.ArrayList<>();
                for (Object val : (List<?>) obj) {
                    if (val instanceof Number) {
                        embedding.add(((Number) val).doubleValue());
                    } else {
                        embedding.add(0.0);
                    }
                }
                result.add(embedding);
            }
        }
        return result;
    }

    /**
     * READ (plugins/kvstore/host_functions.go): read a key (at most 255 UTF-8 bytes).
     *
     * Idempotent: true, SameValueOnReplay: false; replay serves the recorded answer.
     * The encoded response is capped at 32 KiB. Branch on found and too_large;
     * size is the encoded value length, and value is absent if missing or too large.
     * JSON null and absent both decode to empty text. Values are stored in plaintext
     * and recorded in the run's history.
     * @param key key to access
     * @return typed KvstoreGetResult
     * @throws RuntimeException if the plugin call fails
     */
    public KvstoreGetResult kvstoreGet(String key) {
        StringBuilder sb = new StringBuilder("{");
        sb.append("\"key\":\"").append(JsonHelper.escapeJson(key)).append("\"");
        sb.append("}");
        String input = sb.toString();
        CleatResult<String> pluginResult = host.pluginCall("kvstore", "get", input);
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(kvstore.get) failed: " + pluginResult.getError());
        }
        return KvstoreGetResult.fromJson(pluginResult.getValue());
    }

    /**
     * READ (plugins/kvstore/host_functions.go): list value-free key metadata.
     *
     * Idempotent: true, SameValueOnReplay: false; replay serves the recorded answer.
     * Pass next unchanged as after. Pages contain at most 100 entries, with a
     * 24 KiB page budget and 32 KiB encoded response cap. too_large is a response
     * field, not an error; size then measures the entry itself rather than its value.
     * A too_large entry may omit key and version.
     * A nonpositive limit uses the host default.
     * @param prefix optional key prefix
     * @param limit page size; nonpositive uses the host default
     * @param after opaque next cursor
     * @return typed KvstoreListResult
     * @throws RuntimeException if the plugin call fails
     */
    public KvstoreListResult kvstoreList(String prefix, long limit, String after) {
        StringBuilder sb = new StringBuilder("{");
        if (prefix != null && !prefix.isEmpty()) { sb.append("\"prefix\":\"").append(JsonHelper.escapeJson(prefix)).append("\""); sb.append(","); }
        if (limit > 0) { sb.append("\"limit\":").append(limit); sb.append(","); }
        if (after != null && !after.isEmpty()) { sb.append("\"after\":\"").append(JsonHelper.escapeJson(after)).append("\""); sb.append(","); }
        if (sb.charAt(sb.length() - 1) == ',') { sb.setLength(sb.length() - 1); }
        sb.append("}");
        String input = sb.toString();
        CleatResult<String> pluginResult = host.pluginCall("kvstore", "list", input);
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(kvstore.list) failed: " + pluginResult.getError());
        }
        return KvstoreListResult.fromJson(pluginResult.getValue());
    }

    /**
     * READ (plugins/kvstore/host_functions.go): store a JSON value, including JSON null.
     *
     * Idempotent: false, SameValueOnReplay: false; a second execution bumps the
     * version twice. The host deduplicates by (tenant, function, workflow, run,
     * step); an empty RunID means no dedup. Keys are at most 255 UTF-8 bytes.
     * expectedVersion is omitted only for a null argument; zero is sent and refused by the host.
     * Inspect written, found and conflict (with current_version) for conditional writes.
     * The value is stored in plaintext and recorded in the run's history.
     * The host caps the re-encoded request and encoded response at 32 KiB;
     * exceeding the request cap fails with too_large.
     * No storage-side write-rate limit is imposed.
     * The payload argument must be valid JSON text, including quotes for strings.
     * Null/empty text is refused; pass "null" for a JSON null. Malformed JSON reaches the host.
     * @param key key to access
     * @param valueJson raw JSON value text
     * @param expectedVersion optional version condition; null omits it, zero is sent and refused
     * @return typed KvstorePutResult
     * @throws RuntimeException if the plugin call fails
     */
    public KvstorePutResult kvstorePut(String key, String valueJson, Long expectedVersion) {
        if (valueJson == null || valueJson.isEmpty()) {
            throw new IllegalArgumentException("valueJson must be valid JSON text; use \"null\" for JSON null");
        }
        StringBuilder sb = new StringBuilder("{");
        sb.append("\"key\":\"").append(JsonHelper.escapeJson(key)).append("\"");
        sb.append(",\"value\":").append(valueJson);
        if (expectedVersion != null) { sb.append(",\"expected_version\":").append(expectedVersion); }
        sb.append("}");
        String input = sb.toString();
        CleatResult<String> pluginResult = host.pluginCall("kvstore", "put", input);
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(kvstore.put) failed: " + pluginResult.getError());
        }
        return KvstorePutResult.fromJson(pluginResult.getValue());
    }

    /**
     * READ (plugins/kvstore/host_functions.go): delete a key, returning deleted only.
     *
     * Idempotent: false, SameValueOnReplay: false; a second execution answers
     * deleted: false for a key the first removed. The host deduplicates by
     * (tenant, function, workflow, run, step); an empty RunID means no dedup.
     * Keys are at most 255 UTF-8 bytes. No storage-side write-rate limit is imposed.
     * @param key key to access
     * @return typed KvstoreDeleteResult
     * @throws RuntimeException if the plugin call fails
     */
    public KvstoreDeleteResult kvstoreDelete(String key) {
        StringBuilder sb = new StringBuilder("{");
        sb.append("\"key\":\"").append(JsonHelper.escapeJson(key)).append("\"");
        sb.append("}");
        String input = sb.toString();
        CleatResult<String> pluginResult = host.pluginCall("kvstore", "delete", input);
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(kvstore.delete) failed: " + pluginResult.getError());
        }
        return KvstoreDeleteResult.fromJson(pluginResult.getValue());
    }

    /**
     * READ (plugins/eventstore/host_functions.go): read events after from_sequence (exclusive).
     *
     * Idempotent: true, SameValueOnReplay: false; replay serves the recorded answer.
     * Stream IDs are at most 255 UTF-8 bytes. Pages contain at most 100 events,
     * with a default 24 KiB budget and a 32 KiB encoded response cap. Pass next
     * as from_sequence; zero means end. too_large omits event and reports the
     * entry's encoded size (which can be below max_bytes due to page overhead).
     * Retry with a larger max_bytes up to the cap to recover such an event.
     * Nonpositive limit and max_bytes use the host defaults.
     * Absent event and JSON null both decode to empty text. Events are stored in
     * plaintext and recorded in the run's history.
     * @param streamId stream identifier
     * @param fromSequence exclusive sequence cursor
     * @param limit page size; nonpositive uses the host default
     * @param maxBytes preferred page budget; nonpositive uses the host default
     * @return typed EventstoreReadResult
     * @throws RuntimeException if the plugin call fails
     */
    public EventstoreReadResult eventstoreRead(String streamId, long fromSequence, long limit, long maxBytes) {
        StringBuilder sb = new StringBuilder("{");
        sb.append("\"stream_id\":\"").append(JsonHelper.escapeJson(streamId)).append("\"");
        if (fromSequence > 0) { sb.append(",\"from_sequence\":").append(fromSequence); }
        if (limit > 0) { sb.append(",\"limit\":").append(limit); }
        if (maxBytes > 0) { sb.append(",\"max_bytes\":").append(maxBytes); }
        sb.append("}");
        String input = sb.toString();
        CleatResult<String> pluginResult = host.pluginCall("eventstore", "read", input);
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(eventstore.read) failed: " + pluginResult.getError());
        }
        return EventstoreReadResult.fromJson(pluginResult.getValue());
    }

    /**
     * READ (plugins/eventstore/host_functions.go): append a JSON event, including JSON null.
     *
     * Idempotent: false, SameValueOnReplay: false; a second execution appends a
     * second event. The host deduplicates by (tenant, function, workflow, run,
     * step); an empty RunID means no dedup. Stream IDs are at most 255 UTF-8 bytes.
     * The event is stored in plaintext and recorded in the run's history.
     * The host caps the re-encoded request and encoded response at 32 KiB;
     * exceeding the request cap fails with too_large. Events also obey MaxEventSize
     * (default 1 MiB; plugins/eventstore/plugin.go). New appends are limited to
     * 50 writes/s per tenant (burst 50), with rate_limited on refusal. The tenant
     * quota is 100,000 events / 256 MiB of stored events, with quota on refusal;
     * this is a soft growth bound under concurrent appends. Stored-byte accounting
     * uses the database representation and differs by dialect. Returns the sequence.
     * The payload argument must be valid JSON text, including quotes for strings.
     * Null/empty text is refused; pass "null" for a JSON null. Malformed JSON reaches the host.
     * @param streamId stream identifier
     * @param eventJson raw JSON event text
     * @return typed EventstoreAppendResult
     * @throws RuntimeException if the plugin call fails
     */
    public EventstoreAppendResult eventstoreAppend(String streamId, String eventJson) {
        if (eventJson == null || eventJson.isEmpty()) {
            throw new IllegalArgumentException("eventJson must be valid JSON text; use \"null\" for JSON null");
        }
        StringBuilder sb = new StringBuilder("{");
        sb.append("\"stream_id\":\"").append(JsonHelper.escapeJson(streamId)).append("\"");
        sb.append(",\"event\":").append(eventJson);
        sb.append("}");
        String input = sb.toString();
        CleatResult<String> pluginResult = host.pluginCall("eventstore", "append", input);
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(eventstore.append) failed: " + pluginResult.getError());
        }
        return EventstoreAppendResult.fromJson(pluginResult.getValue());
    }

    /**
     * READ (plugins/auditlog/host_functions.go): commits synchronously before returning.
     * Idempotent: false, SameValueOnReplay: false (zero-valued registration).
     * Deduplicates by default using a step-based key; eventId overrides that key.
     * Details must be an object; absent and JSON null both mean no details.
     * @param eventType event label
     * @param details optional details object
     * @param eventId optional dedup override
     * @return typed AuditRecordEventResult
     * @throws RuntimeException if the plugin call fails
     */
    public AuditRecordEventResult auditRecordEvent(String eventType, Map<String, Object> details, String eventId) {
        StringBuilder sb = new StringBuilder("{");
        sb.append("\"event_type\":\"").append(JsonHelper.escapeJson(eventType)).append("\"");
        if (details != null) { sb.append(",\"details\":").append(JsonHelper.stringify(details)); }
        if (eventId != null && !eventId.isEmpty()) { sb.append(",\"event_id\":\"").append(JsonHelper.escapeJson(eventId)).append("\""); }
        sb.append("}");
        String input = sb.toString();
        CleatResult<String> pluginResult = host.pluginCall("audit-log", "record_event", input);
        if (pluginResult.isErr()) {
            throw new RuntimeException("plugin_call(audit-log.record_event) failed: " + pluginResult.getError());
        }
        return AuditRecordEventResult.fromJson(pluginResult.getValue());
    }
}
