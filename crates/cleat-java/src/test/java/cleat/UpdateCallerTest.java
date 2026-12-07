package cleat;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.Deque;
import java.util.List;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;

/**
 * {@code HostCalls.updateCaller()} (cleat#4514).
 *
 * <p>Envelopes are built by string concatenation and never serialised, so the document is asserted byte for byte. {@code F} holds
 * a {@code }} and an escaped quote inside a string, nested braces and brackets, a space (a re-encode drops it) and {@code 1.0}.
 * Every case that has a caller asserts BOTH the subject and the document. The engine half of replay (the caller comes from the
 * history event and not the row) is held by the Go engine test and the TypeScript and C# engine tests: no SDK can read the store.
 */
class UpdateCallerTest {
    static final String F = "{\"sub\":\"a}b\\\"c\",\"n\":1.0,\"k\":[1, {\"x\":2}]}";
    static final String F_SUBJECT = "a}b\"c";

    private final HostCalls h = new HostCalls();
    private final List<String> completed = new ArrayList<>();

    @BeforeEach
    @AfterEach
    void reset() {
        HostCalls.resetUpdatesForTest();
    }

    static String env(String name, String id, String tail) {
        return "{\"name\":\"" + name + "\",\"payload\":\"{}\",\"request_id\":\"" + id + "\"" + tail + "}";
    }

    static String envCaller(String name, String id, String caller) {
        return env(name, id, ",\"caller\":" + caller);
    }

    /** Run the dispatch loop over these envelopes, oldest first. */
    private void run(String... envelopes) {
        Deque<String> q = new ArrayDeque<>(List.of(envelopes));
        HostCalls.dispatchUpdatesWith(
            () -> CleatResult.ok(q.isEmpty() ? "" : q.poll()),
            (id, result, err) -> completed.add(id + "|" + result + "|" + err));
    }

    private List<String> seen = new ArrayList<>();

    private static String show(HostCalls.UpdateCaller c) {
        return c == null ? "null" : c.subject + "<>" + c.document;
    }

    private void register(String name) {
        HostCalls.putUpdateHandlerForTest(name, p -> {
            seen.add(show(h.updateCaller()));
            return JsonResult.of("ok");
        }, null);
    }

    private static final String SEEN_F = F_SUBJECT + "<>" + F;

    @Test
    void theValidatorAndTheHandlerEachSeeTheDeliveredCaller() {
        HostCalls.putUpdateHandlerForTest("who", p -> {
            seen.add(show(h.updateCaller()));
            return JsonResult.of("ok");
        }, p -> {
            seen.add(show(h.updateCaller()));
            return null;
        });
        run(envCaller("who", "r1", F));
        assertEquals(List.of(SEEN_F, SEEN_F), seen);
        HostCalls.UpdateCaller c = new HostCalls.UpdateCaller(F_SUBJECT, F);
        assertEquals(F_SUBJECT, c.subject);
        assertEquals(F, c.document);
    }

    @Test
    void outsideAHandlerItIsNullEvenAfterADeliveryThatHadACaller() {
        assertNull(h.updateCaller());
        register("who");
        run(envCaller("who", "r1", F));
        assertEquals(List.of(SEEN_F), seen, "control: this delivery had a caller, so only the clear can make the next read null");
        assertNull(h.updateCaller());
    }

    @Test
    void theSecondOfTwoUpdatesWithoutACallerSeesNull() {
        register("who");
        run(envCaller("who", "r1", F), env("who", "r2", ""));
        assertEquals(List.of(SEEN_F, "null"), seen);
    }

    @Test
    void aRefusedUnregisteredOrFailedUpdateStillClearsTheCaller() {
        HostCalls.putUpdateHandlerForTest("refused", p -> JsonResult.of("x"), p -> "no");
        HostCalls.putUpdateHandlerForTest("failed", p -> {
            throw new RuntimeException("boom");
        }, null);
        for (String name : new String[] {"refused", "failed", "missing"}) {
            completed.clear();
            run(envCaller(name, "r1", F));
            assertEquals(1, completed.size(), name + " must still complete");
            assertNull(h.updateCaller(), name + " left the caller set");
        }
    }

    @Test
    void aSuspendSignalFromAHandlerPropagatesAndClears() {
        HostCalls.putUpdateHandlerForTest("stop", p -> {
            throw new SuspendSignal();
        }, null);
        assertThrows(SuspendSignal.class, () -> run(envCaller("stop", "r1", F)));
        assertNull(h.updateCaller());
        assertTrue(completed.isEmpty(), "a stop must not complete the request");
    }

    @Test
    void aNonObjectCallerDocumentIsNoCaller() {
        register("who");
        String[] docs = {"null", "[]", "\"s\"", "1"};
        for (int i = 0; i < docs.length; i++) {
            completed.clear();
            run(envCaller("who", "r" + i, docs[i]));
            assertEquals(1, completed.size(), docs[i] + ": the update must still be delivered and completed");
        }
        assertEquals(List.of("null", "null", "null", "null"), seen);
        // A caller span that does not walk as an object is no caller either. (The whole envelope is then malformed, which the
        // loop's own parse refuses before this point, as it always has; so this is asserted on the decoder.)
        assertNull(HostCalls.callerOf(envCaller("who", "r1", "{")));
        assertNull(HostCalls.callerOf(envCaller("who", "r1", "{\"sub\":\"a\"")));
    }

    @Test
    void aNonStringSubIsAnEmptySubject() {
        register("who");
        run(envCaller("who", "r1", "{\"sub\":5}"), envCaller("who", "r2", "{}"));
        assertEquals(List.of("<>{\"sub\":5}", "<>{}"), seen);
    }

    @Test
    void theSubjectDecodesEscapesAndNonAscii() {
        register("who");
        String doc = "{\"sub\":\"éé \\\\ \\u00e9 \\/\"}";
        run(envCaller("who", "r1", doc));
        assertEquals(List.of("éé \\ é /<>" + doc), seen);
    }

    @Test
    void aCallerWhoseTextHoldsTheEnvelopeKeysIsReadWhole() {
        String doc = "{\"sub\":\"key:a\",\"name\":\"X\",\"request_id\":\"Y\",\"caller\":{\"sub\":\"Z\"}}";
        HostCalls.putUpdateHandlerForTest("add", p -> {
            seen.add(show(h.updateCaller()));
            return JsonResult.of("ok");
        }, null);
        run(envCaller("add", "r1", doc));
        assertEquals(List.of("key:a<>" + doc), seen);
        assertEquals("r1|\"ok\"|", completed.get(0), "name and request_id are the envelope's own");
    }

    @Test
    void aCallerKeyNestedInAnotherValueIsNotTheCaller() {
        HostCalls.UpdateCaller c = HostCalls.callerOf(env("add", "r1", ",\"x\":{\"caller\":{\"sub\":\"WRONG\"}},\"caller\":" + F));
        assertEquals(F_SUBJECT, c.subject, "a depth-2 `caller` key was taken for the caller");
        assertEquals(F, c.document, "a depth-2 `caller` key was taken for the caller");
    }

    @Test
    void aDuplicateCallerKeyTakesTheLast() {
        HostCalls.UpdateCaller c = HostCalls.callerOf(env("add", "r1", ",\"caller\":{\"sub\":\"first\"},\"caller\":" + F));
        assertEquals(F_SUBJECT, c.subject);
        assertEquals(F, c.document);
    }

    @Test
    void aReplayedEnvelopeGivesTheSameCaller() {
        // The SDK half of replay only: the same envelope text dispatched in two "runs" gives equal values.
        List<String> first = new ArrayList<>();
        for (int round = 0; round < 2; round++) {
            HostCalls.resetUpdatesForTest();
            seen = new ArrayList<>();
            register("who");
            run(envCaller("who", "r1", F));
            if (round == 0) {
                first.addAll(seen);
            }
        }
        assertEquals(first, seen);
        assertEquals(List.of(SEEN_F), seen);
    }

    @Test
    void theLowLevelDecodeAloneNeverSetsIt() {
        assertEquals(F_SUBJECT, HostCalls.callerOf(envCaller("who", "r1", F)).subject);
        assertNull(h.updateCaller(), "decoding a delivery must not set the slot; only running it does");
    }
}
