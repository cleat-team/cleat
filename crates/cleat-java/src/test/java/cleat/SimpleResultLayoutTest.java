package cleat;

import static org.junit.jupiter.api.Assertions.*;

import java.util.concurrent.atomic.AtomicInteger;
import org.junit.jupiter.api.Test;

/**
 * cleat#4039. {@code cleat_fetch}, {@code cleat_json_parse} and
 * {@code cleat_json_stringify} return through the engine's {@code packSimpleResult}
 * (engine/memory.go): output length in bits 32-63, error code in bits 0-7. The Java
 * wrappers decoded them with the {@code cleat_call} decoder, whose length is bits
 * 40-63, so the length read as {@code written >> 8}: 0 for any answer under 256
 * bytes, a truncation above. Every fetch failed.
 *
 * <p>These tests hand the decode the value the engine really packs and record the
 * length it asks the reader for. A test that only pinned the two layouts would pass
 * on the old code, because both layouts were always correct -- the defect was which
 * one a wrapper used. That is why the decode lives in {@code HostCalls.simpleTextResult}
 * and {@code HostCalls.fetchResult}, which the wrappers call, and why these go through
 * them.
 */
class SimpleResultLayoutTest {

    /** What {@code packSimpleResult(errCode, extra)} returns on the host. */
    private static long packSimple(int errCode, int extra) {
        return ((long) extra << 32) | (errCode & 0xFFL);
    }

    private static final String FETCH_ANSWER =
            "{\"status\":200,\"headers\":{\"X-A\":\"b\"},\"body\":\"hello\"}";

    /** A reader that records the length it was asked for and serves the first len chars of text. */
    private static final class Reader implements java.util.function.IntFunction<String> {
        final String text;
        final AtomicInteger asked = new AtomicInteger(-1);

        Reader(String text) {
            this.text = text;
        }

        @Override
        public String apply(int len) {
            asked.set(len);
            return text.substring(0, Math.min(len, text.length()));
        }
    }

    @Test
    void aFetchAnswerUnder256BytesIsDecodedToItsRealLength() {
        assertTrue(FETCH_ANSWER.length() < 256, "the case is the short one the old decoder zeroed");
        Reader r = new Reader(FETCH_ANSWER);

        CleatResult<HostCalls.FetchResult> res = HostCalls.fetchResult(packSimple(0, FETCH_ANSWER.length()), r);

        assertEquals(FETCH_ANSWER.length(), r.asked.get(), "the length the host packed at bits 32-63");
        assertTrue(res.isOk(), "expected a decoded fetch, got: " + res.errorOrNull());
        assertEquals(200, res.getValue().statusCode);
        assertEquals("hello", res.getValue().body);
    }

    @Test
    void aFetchAnswerOver256BytesIsNotTruncated() {
        StringBuilder body = new StringBuilder();
        for (int i = 0; i < 400; i++) {
            body.append('x');
        }
        String answer = "{\"status\":200,\"headers\":{},\"body\":\"" + body + "\"}";
        Reader r = new Reader(answer);

        CleatResult<HostCalls.FetchResult> res = HostCalls.fetchResult(packSimple(0, answer.length()), r);

        assertEquals(answer.length(), r.asked.get());
        assertTrue(res.isOk(), "expected a decoded fetch, got: " + res.errorOrNull());
        assertEquals(400, res.getValue().body.length());
    }

    @Test
    void aFetchRefusalCarriesTheHostsMessageNotAnEmptyOne() {
        String msg = "fetch denied: host not allowed";
        Reader r = new Reader(msg);

        CleatResult<HostCalls.FetchResult> res = HostCalls.fetchResult(packSimple(1, msg.length()), r);

        assertTrue(res.isErr());
        assertEquals(msg, res.getError());
    }

    @Test
    void jsonParseAndStringifyShareTheLayout() {
        String canonical = "{\"a\":1}";
        Reader r = new Reader(canonical);

        CleatResult<String> res = HostCalls.simpleTextResult(packSimple(0, canonical.length()), r);

        assertEquals(canonical.length(), r.asked.get());
        assertTrue(res.isOk());
        assertEquals(canonical, res.getValue());
    }

    /**
     * The engine's {@code JsonParse} and {@code JsonStringify} refuse with a bare
     * {@code packSimpleResult(1)}: error code 1 and length 0 (engine/lifecycle.go), so there
     * is no host message to carry. The wrappers used to return {@code err("")} for every real
     * failure (cleat#4062, cleat#5406). They now return the fallback that
     * {@code HostCalls.jsonTextResult} builds. This test used to be named
     * {@code aJsonErrorCarriesTheHostsMessage} and packed a length of 12, which the host does
     * not send (cleat#4062). The fetch error row above pins the pass-through that does exist.
     */
    @Test
    void aBareJsonErrorFromTheHostGetsTheWrappersFallback() {
        for (String op : JSON_OPS) {
            Reader reader = new Reader("");
            CleatResult<String> res = HostCalls.jsonTextResult(packSimple(1, 0), reader, op);

            assertEquals(0, reader.asked.get(), op);
            assertTrue(res.isErr(), op);
            assertEquals(expectedFallback(op, 1), res.getError(), op);
        }
    }

    @Test
    void aJsonErrorWithAHostMessageKeepsItVerbatim() {
        String msg = "invalid character 'x' at offset 3";
        for (String op : JSON_OPS) {
            Reader reader = new Reader(msg);
            CleatResult<String> res = HostCalls.jsonTextResult(packSimple(1, msg.length()), reader, op);

            assertEquals(msg.length(), reader.asked.get(), op);
            assertTrue(res.isErr(), op);
            assertEquals(msg, res.getError(), op);
        }
    }

    @Test
    void aJsonErrorWhoseOutputIsOnlyNulsGetsTheFallback() {
        for (String op : JSON_OPS) {
            CleatResult<String> res = HostCalls.jsonTextResult(packSimple(1, 3), new Reader("\0\0\0"), op);

            assertTrue(res.isErr(), op);
            assertEquals(expectedFallback(op, 1), res.getError(), op);
        }
    }

    @Test
    void aJsonErrorKeepsTheTextBeforeTheFirstNul() {
        for (String op : JSON_OPS) {
            CleatResult<String> res = HostCalls.jsonTextResult(packSimple(1, 6), new Reader("bad\0xx"), op);

            assertTrue(res.isErr(), op);
            assertEquals("bad", res.getError(), op);
        }
    }

    @Test
    void aJsonErrorCarriesTheHostsErrorCodeInTheFallback() {
        for (String op : JSON_OPS) {
            CleatResult<String> res = HostCalls.jsonTextResult(packSimple(7, 0), new Reader(""), op);

            assertTrue(res.isErr(), op);
            assertEquals(expectedFallback(op, 7), res.getError(), op);
        }
    }

    @Test
    void aJsonSuccessIsNotTouchedByTheFallback() {
        String canonical = "{\"a\":1}";
        for (String op : JSON_OPS) {
            CleatResult<String> res =
                    HostCalls.jsonTextResult(packSimple(0, canonical.length()), new Reader(canonical), op);
            assertTrue(res.isOk(), op);
            assertEquals(canonical, res.getValue(), op);

            CleatResult<String> empty = HostCalls.jsonTextResult(packSimple(0, 0), new Reader(""), op);
            assertTrue(empty.isOk(), op);
            assertEquals("", empty.getValue(), op);
        }
    }

    private static final String[] JSON_OPS = {"jsonParse", "jsonStringify"};

    /**
     * The fallback spelled out literally. It does not call a production builder: if it did, a
     * change to the wording would move both sides and stay green.
     */
    private static String expectedFallback(String op, int code) {
        return op + "() failed: host returned error code " + code
                + ". Check that the input is valid JSON and that the input and the result each fit in the "
                + Memory.OUT_BUF_SIZE + "-byte buffer.";
    }

    /**
     * The same literals as {@code TestPackSimpleResultLayoutIsPinned} in engine/, which pins
     * them against {@code packSimpleResult} itself. The Java {@code packSimple} above is a
     * copy of the formula, so on its own it would move with the engine and stay green
     * (cleat#4062): the two tests agree through these constants.
     */
    static final long ENGINE_LEN51_OK = 0x0000003300000000L;

    static final long ENGINE_BARE_ERR = 1L;

    @Test
    void packSimpleMatchesTheEnginesPinnedLayout() {
        assertEquals(ENGINE_LEN51_OK, packSimple(0, 51));
        assertEquals(ENGINE_BARE_ERR, packSimple(1, 0));
    }

    @Test
    void aZeroLengthSuccessIsAnEmptyString() {
        CleatResult<String> res = HostCalls.simpleTextResult(packSimple(0, 0), new Reader(""));

        assertTrue(res.isOk());
        assertEquals("", res.getValue());
    }
}
