package cleat;

import static org.junit.jupiter.api.Assertions.*;
import org.junit.jupiter.api.Test;
import java.util.Map;

class PluginStorageWrappersTest {
    private static class FakeHost extends HostCalls {
        String plugin;
        String function;
        Map<String, Object> input;
        String response = "{}";
        boolean fail;

        @Override
        public CleatResult<String> pluginCall(String plugin, String function, String input) {
            this.plugin = plugin;
            this.function = function;
            this.input = JsonHelper.parseObject(input);
            return fail ? CleatResult.err("refused") : CleatResult.ok(response);
        }

        void expect(String plugin, String function, String input) {
            assertEquals(plugin, this.plugin);
            assertEquals(function, this.function);
            assertEquals(JsonHelper.parseObject(input), this.input);
        }
    }

    @Test
    void getPayloadDoesNotShadowMetadata() {
        FakeHost h = new FakeHost();
        h.response = "{\"found\":true,\"value\":{\"version\":99,\"size\":99,\"too_large\":true},\"version\":3,\"size\":14}";
        Plugins.KvstoreGetResult result = new Plugins(h).kvstoreGet("k\"\\\n");
        h.expect("kvstore", "get", "{\"key\":\"k\\\"\\\\\\n\"}");
        assertTrue(result.found);
        assertFalse(result.tooLarge);
        assertEquals(3, result.version);
        assertEquals(14, result.size);
        assertEquals(99L, ((Number) JsonHelper.parseObject(result.valueJson).get("version")).longValue());
        assertEquals("\"abc\"", Plugins.KvstoreGetResult.fromJson("{\"found\":true,\"value\":\"abc\"}").valueJson);
        assertEquals("", Plugins.KvstoreGetResult.fromJson("{\"found\":true,\"value\":null}").valueJson);
        assertFalse(Plugins.KvstoreGetResult.fromJson("{\"found\":false}").found);
        Plugins.KvstoreGetResult large = Plugins.KvstoreGetResult.fromJson("{\"found\":true,\"too_large\":true,\"size\":40000}");
        assertTrue(large.tooLarge);
        assertEquals(40000, large.size);
        assertEquals("", large.valueJson);
    }

    @Test
    void listMetadataAndCursor() {
        FakeHost h = new FakeHost();
        h.response = "{\"entries\":[{\"key\":\"k\",\"version\":3,\"size\":14},{\"size\":40000,\"too_large\":true}],\"next\":\"opaque\"}";
        Plugins p = new Plugins(h);
        Plugins.KvstoreListResult result = p.kvstoreList("pre", 2, "cursor");
        h.expect("kvstore", "list", "{\"prefix\":\"pre\",\"limit\":2,\"after\":\"cursor\"}");
        assertEquals("opaque", result.next);
        assertEquals(2, result.entries.size());
        assertEquals("k", result.entries.get(0).key);
        assertEquals(3, result.entries.get(0).version);
        assertEquals(14, result.entries.get(0).size);
        assertTrue(result.entries.get(1).tooLarge);
        assertEquals("", result.entries.get(1).key);
        h.response = "{\"entries\":[]}";
        assertTrue(p.kvstoreList(null, 0, "").entries.isEmpty());
        h.expect("kvstore", "list", "{}");
        p.kvstoreList(null, 1, null);
        h.expect("kvstore", "list", "{\"limit\":1}");
    }

    @Test
    void putPreservesNullAndVersionCondition() {
        FakeHost h = new FakeHost();
        h.response = "{\"written\":false,\"conflict\":true,\"current_version\":3,\"found\":true}";
        Plugins p = new Plugins(h);
        Plugins.KvstorePutResult result = p.kvstorePut("k", "null", 0L);
        h.expect("kvstore", "put", "{\"key\":\"k\",\"value\":null,\"expected_version\":0}");
        assertFalse(result.written);
        assertFalse(result.created);
        assertTrue(result.found && result.conflict);
        assertEquals(3, result.currentVersion);
        h.response = "{\"written\":true,\"created\":true,\"version\":1,\"found\":true}";
        result = p.kvstorePut("k", "\"abc\"", null);
        h.expect("kvstore", "put", "{\"key\":\"k\",\"value\":\"abc\"}");
        assertTrue(result.written && result.created && result.found);
        assertFalse(result.conflict);
        assertEquals(1, result.version);
        assertThrows(IllegalArgumentException.class, () -> p.kvstorePut("k", null, null));
        assertThrows(IllegalArgumentException.class, () -> p.kvstorePut("k", "", null));
    }

    @Test
    void deleteReturnsDeletedOnly() {
        FakeHost h = new FakeHost();
        h.response = "{\"deleted\":true}";
        assertTrue(new Plugins(h).kvstoreDelete("k").deleted);
        h.expect("kvstore", "delete", "{\"key\":\"k\"}");
    }

    @Test
    void eventPayloadDoesNotShadowCursor() {
        FakeHost h = new FakeHost();
        h.response = "{\"events\":[{\"sequence\":8,\"event\":{\"next\":7,\"size\":99,\"too_large\":true},\"created_at\":\"now\"},{\"sequence\":9,\"created_at\":\"then\",\"too_large\":true,\"size\":40000}],\"next\":9}";
        Plugins p = new Plugins(h);
        Plugins.EventstoreReadResult result = p.eventstoreRead("s", 7, 2, 32000);
        h.expect("eventstore", "read", "{\"stream_id\":\"s\",\"from_sequence\":7,\"limit\":2,\"max_bytes\":32000}");
        assertEquals(9, result.next);
        assertEquals(8, result.events.get(0).sequence);
        assertEquals("now", result.events.get(0).createdAt);
        assertFalse(result.events.get(0).tooLarge);
        assertEquals(0, result.events.get(0).size);
        Map<String, Object> payload = JsonHelper.parseObject(result.events.get(0).eventJson);
        assertEquals(7, ((Number) payload.get("next")).longValue());
        assertEquals(99, ((Number) payload.get("size")).longValue());
        assertTrue(result.events.get(1).tooLarge);
        assertEquals("", result.events.get(1).eventJson);
        assertEquals(40000, result.events.get(1).size);
        h.response = "{\"events\":[]}";
        assertEquals(0, p.eventstoreRead("s", 0, 0, 0).next);
        h.expect("eventstore", "read", "{\"stream_id\":\"s\"}");
    }

    @Test
    void appendSendsJsonNull() {
        FakeHost h = new FakeHost();
        h.response = "{\"sequence\":10}";
        Plugins p = new Plugins(h);
        assertEquals(10, p.eventstoreAppend("s", "null").sequence);
        h.expect("eventstore", "append", "{\"stream_id\":\"s\",\"event\":null}");
        assertThrows(IllegalArgumentException.class, () -> p.eventstoreAppend("s", null));
        assertThrows(IllegalArgumentException.class, () -> p.eventstoreAppend("s", ""));
    }

    @Test
    void auditUsesPresentInputAndDefaultDedup() {
        FakeHost h = new FakeHost();
        h.response = "{\"recorded\":true}";
        Plugins p = new Plugins(h);
        assertTrue(p.auditRecordEvent("label", null, null).recorded);
        h.expect("audit-log", "record_event", "{\"event_type\":\"label\"}");
        p.auditRecordEvent("label", Map.of(), "id");
        h.expect("audit-log", "record_event", "{\"event_type\":\"label\",\"details\":{},\"event_id\":\"id\"}");
    }

    @Test
    void hostErrorPropagates() {
        FakeHost h = new FakeHost();
        h.fail = true;
        RuntimeException error = assertThrows(RuntimeException.class, () -> new Plugins(h).kvstoreGet("k"));
        assertTrue(error.getMessage().contains("refused"));
    }
}
