package cleat;

import static org.junit.jupiter.api.Assertions.*;
import org.junit.jupiter.api.Test;

/**
 * Unit tests for {@link CleatResult}.
 */
class CleatResultTest {

    @Test
    void testOk() {
        CleatResult<String> result = CleatResult.ok("hello");
        assertTrue(result.isOk());
        assertFalse(result.isErr());
        assertEquals("hello", result.getValue());
        assertNull(result.getError());
    }

    @Test
    void testErr() {
        CleatResult<Integer> result = CleatResult.err("something broke");
        assertFalse(result.isOk());
        assertTrue(result.isErr());
        assertNull(result.getValue());
        assertEquals("something broke", result.getError());
    }

    @Test
    void testOkNullValue() {
        CleatResult<String> result = CleatResult.ok(null);
        assertTrue(result.isOk());
        assertNull(result.getValue());
    }

    @Test
    void testOkWithVoid() {
        CleatResult<Void> result = CleatResult.ok(null);
        assertTrue(result.isOk());
        assertNull(result.getValue());
    }

    @Test
    void testUnwrapOrElseOk() {
        CleatResult<String> result = CleatResult.ok("value");
        assertEquals("value", result.unwrapOrElse("default"));
    }

    @Test
    void testUnwrapOrElseErr() {
        CleatResult<String> result = CleatResult.err("error");
        assertEquals("default", result.unwrapOrElse("default"));
    }

    @Test
    void testUnwrapOrElseNullValue() {
        CleatResult<String> result = CleatResult.ok(null);
        assertEquals("default", result.unwrapOrElse("default"));
    }

    @Test
    void testEquals() {
        CleatResult<String> a = CleatResult.ok("x");
        CleatResult<String> b = CleatResult.ok("x");
        assertEquals(a, b);
        assertEquals(a.hashCode(), b.hashCode());
    }

    @Test
    void testNotEquals() {
        CleatResult<String> a = CleatResult.ok("x");
        CleatResult<String> b = CleatResult.err("x");
        assertNotEquals(a, b);
        assertNotEquals(a.hashCode(), b.hashCode());
    }

    @Test
    void testToString() {
        assertEquals("Ok(value)", CleatResult.ok("value").toString());
        assertEquals("Err(error)", CleatResult.err("error").toString());
    }

    // ---- host call-error code (cleat#5208) ----

    @Test
    void testErrorCodeRoundTrips() {
        CleatResult<String> r = CleatResult.err("boom", 2);
        assertTrue(r.isErr());
        assertEquals(Integer.valueOf(2), r.getErrorCode());
        assertEquals("boom", r.getError());
        assertEquals("Err(boom)", r.toString());
    }

    @Test
    void testTextOnlyErrHasNullCode() {
        assertNull(CleatResult.err("x").getErrorCode());
        assertNull(CleatResult.ok("x").getErrorCode());
        assertFalse(CleatResult.err("x").isRetryable());
        assertFalse(CleatResult.ok("x").isRetryable());
    }

    @Test
    void testCodeZeroIsACodeNotNone() {
        CleatResult<String> r = CleatResult.err("cancelled before dispatch", 0);
        assertEquals(Integer.valueOf(0), r.getErrorCode());
        assertFalse(r.isRetryable());
    }

    /**
     * Copied from the engine's table, engine/callerrors.go guestCallErrorCodes
     * (Unknown 0 .. OutputWriteFailed 8): only Timeout (1) and Unavailable (2)
     * are retryable. There is no cross-language guard on this copy.
     */
    @Test
    void testIsRetryableMatchesTheEngineTable() {
        boolean[] retryable = {false, true, true, false, false, false, false, false, false};
        for (int code = 0; code < retryable.length; code++) {
            assertEquals(retryable[code], CleatResult.err("e", code).isRetryable(), "code " + code);
        }
    }

    @Test
    void testEqualsAndHashCodeIncludeTheCode() {
        assertNotEquals(CleatResult.err("e", 1), CleatResult.err("e", 3));
        assertNotEquals(CleatResult.err("e", 1), CleatResult.err("e"));
        assertEquals(CleatResult.err("e", 3), CleatResult.err("e", 3));
        assertEquals(CleatResult.err("e", 3).hashCode(), CleatResult.err("e", 3).hashCode());
    }

    @Test
    void testErrFromKeepsTextAndCode() {
        CleatResult<String> src = CleatResult.err("boom", 4);
        CleatResult<Integer> out = CleatResult.errFrom(src);
        assertEquals("boom", out.getError());
        assertEquals(Integer.valueOf(4), out.getErrorCode());
    }
}
