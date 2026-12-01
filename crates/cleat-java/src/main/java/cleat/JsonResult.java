package cleat;

/**
 * What an update handler returns: a JSON document, or nothing (cleat#4615).
 *
 * <p>The host fails an update whose result is not a JSON document (cleat#4611), so this
 * type makes that failure a compile error instead of a message the author reads at run
 * time. It is a class with a private constructor and not a {@code String}, on purpose:
 * {@code return "done";} from a {@code Function<String, JsonResult>} does not compile,
 * and there is no constructor that takes text and does not check it. The two honest
 * spellings:
 *
 * <pre>{@code
 * return JsonResult.of(Map.of("approved", true));   // a value, encoded once
 * return JsonResult.of("done");                     // the document "done"
 * return JsonResult.raw("{\"approved\":true}");     // JSON text you already have, checked
 * return JsonResult.NONE;                           // no result: the caller's promise resolves with null
 * }</pre>
 *
 * <p>{@code of("done")} and {@code raw("done")} are different on purpose: the first is the
 * JSON string {@code "done"}, the second is an error, because {@code done} is not JSON.
 * A handler that has JSON text wraps it once with {@code raw}; it is never encoded a
 * second time.
 *
 * <p>Returning {@code null} from a handler is the same as {@link #NONE}.
 */
public final class JsonResult {

    /** No result. The caller's promise resolves with {@code null}. */
    public static final JsonResult NONE = new JsonResult("");

    /** Deeper than this is refused by {@link #raw(String)} (the host accepts more; this errs toward refusing). */
    private static final int MAX_DEPTH = 512;

    private final String document;

    private JsonResult(String document) {
        this.document = document;
    }

    /**
     * Encode a value as the result, once. Supported: {@code String}, {@code Map},
     * {@code List}, {@code Boolean}, {@code Number} and {@code null} (the document
     * {@code null}); see {@link JsonHelper#stringify(Object)}.
     *
     * @throws IllegalArgumentException if the value is not encodable as JSON (an
     *         unsupported type, or a NaN or infinite number)
     */
    public static JsonResult of(Object value) {
        String encoded = JsonHelper.stringify(value);
        if (!isValidDocument(encoded)) {
            throw new IllegalArgumentException(
                "cleat: an update handler's result is not encodable as JSON: " + quote(encoded));
        }
        return new JsonResult(encoded);
    }

    /**
     * Wrap text that is already a JSON document, after checking that it is one. The text is
     * not encoded again: {@code raw("\"a\"")} is the document {@code "a"}, where
     * {@code of("\"a\"")} is the document {@code "\"a\""}.
     *
     * @throws IllegalArgumentException if the text is not a JSON document (use
     *         {@link #of(Object)} to encode a value)
     */
    public static JsonResult raw(String json) {
        if (!isValidDocument(json)) {
            throw new IllegalArgumentException(
                "cleat: JsonResult.raw was given text that is not a JSON document: " + quote(json)
                    + " (use JsonResult.of(value) to encode a value)");
        }
        return new JsonResult(json);
    }

    /** The document, or the empty string for no result. This is what the SDK hands the host. */
    public String document() {
        return document;
    }

    @Override
    public String toString() {
        return document;
    }

    private static String quote(String s) {
        return s == null ? "null" : "\"" + JsonHelper.escapeJson(s) + "\"";
    }

    // ---- a strict JSON (RFC 8259) validity check, with no regex so it is safe under TeaVM ----
    //
    // JsonHelper's own parser is written to read the SDK's envelopes and is lenient (it is not
    // a validator), and the host's gate is json.Valid, so this checks the same rules the host
    // does: one value, only whitespace around it, numbers without leading zeros or a bare
    // sign, only the escapes JSON defines, no raw control characters inside a string.

    static boolean isValidDocument(String s) {
        if (s == null) {
            return false;
        }
        int[] pos = {0};
        skipWhitespace(s, pos);
        if (!value(s, pos, 0)) {
            return false;
        }
        skipWhitespace(s, pos);
        return pos[0] == s.length();
    }

    private static void skipWhitespace(String s, int[] pos) {
        while (pos[0] < s.length()) {
            char c = s.charAt(pos[0]);
            if (c != ' ' && c != '\t' && c != '\n' && c != '\r') {
                return;
            }
            pos[0]++;
        }
    }

    private static boolean value(String s, int[] pos, int depth) {
        if (depth > MAX_DEPTH || pos[0] >= s.length()) {
            return false;
        }
        char c = s.charAt(pos[0]);
        switch (c) {
            case '{':
                return object(s, pos, depth);
            case '[':
                return array(s, pos, depth);
            case '"':
                return string(s, pos);
            case 't':
                return literal(s, pos, "true");
            case 'f':
                return literal(s, pos, "false");
            case 'n':
                return literal(s, pos, "null");
            default:
                return number(s, pos);
        }
    }

    private static boolean literal(String s, int[] pos, String word) {
        if (!s.startsWith(word, pos[0])) {
            return false;
        }
        pos[0] += word.length();
        return true;
    }

    private static boolean object(String s, int[] pos, int depth) {
        pos[0]++; // {
        skipWhitespace(s, pos);
        if (pos[0] < s.length() && s.charAt(pos[0]) == '}') {
            pos[0]++;
            return true;
        }
        while (true) {
            skipWhitespace(s, pos);
            if (pos[0] >= s.length() || s.charAt(pos[0]) != '"' || !string(s, pos)) {
                return false;
            }
            skipWhitespace(s, pos);
            if (pos[0] >= s.length() || s.charAt(pos[0]) != ':') {
                return false;
            }
            pos[0]++;
            skipWhitespace(s, pos);
            if (!value(s, pos, depth + 1)) {
                return false;
            }
            skipWhitespace(s, pos);
            if (pos[0] >= s.length()) {
                return false;
            }
            char c = s.charAt(pos[0]++);
            if (c == '}') {
                return true;
            }
            if (c != ',') {
                return false;
            }
        }
    }

    private static boolean array(String s, int[] pos, int depth) {
        pos[0]++; // [
        skipWhitespace(s, pos);
        if (pos[0] < s.length() && s.charAt(pos[0]) == ']') {
            pos[0]++;
            return true;
        }
        while (true) {
            skipWhitespace(s, pos);
            if (!value(s, pos, depth + 1)) {
                return false;
            }
            skipWhitespace(s, pos);
            if (pos[0] >= s.length()) {
                return false;
            }
            char c = s.charAt(pos[0]++);
            if (c == ']') {
                return true;
            }
            if (c != ',') {
                return false;
            }
        }
    }

    private static boolean string(String s, int[] pos) {
        pos[0]++; // opening quote
        while (pos[0] < s.length()) {
            char c = s.charAt(pos[0]++);
            if (c == '"') {
                return true;
            }
            if (c < 0x20) {
                return false; // a raw control character
            }
            if (c == '\\') {
                if (pos[0] >= s.length()) {
                    return false;
                }
                char e = s.charAt(pos[0]++);
                if (e == 'u') {
                    for (int k = 0; k < 4; k++) {
                        if (pos[0] >= s.length() || !isHex(s.charAt(pos[0]++))) {
                            return false;
                        }
                    }
                } else if ("\"\\/bfnrt".indexOf(e) < 0) {
                    return false;
                }
            }
        }
        return false; // unterminated
    }

    private static boolean isHex(char c) {
        return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F');
    }

    private static boolean number(String s, int[] pos) {
        int i = pos[0];
        if (i < s.length() && s.charAt(i) == '-') {
            i++;
        }
        if (i >= s.length()) {
            return false;
        }
        char c = s.charAt(i);
        if (c == '0') {
            i++;
        } else if (c >= '1' && c <= '9') {
            while (i < s.length() && isDigit(s.charAt(i))) {
                i++;
            }
        } else {
            return false;
        }
        if (i < s.length() && s.charAt(i) == '.') {
            i++;
            int digits = i;
            while (i < s.length() && isDigit(s.charAt(i))) {
                i++;
            }
            if (i == digits) {
                return false;
            }
        }
        if (i < s.length() && (s.charAt(i) == 'e' || s.charAt(i) == 'E')) {
            i++;
            if (i < s.length() && (s.charAt(i) == '+' || s.charAt(i) == '-')) {
                i++;
            }
            int digits = i;
            while (i < s.length() && isDigit(s.charAt(i))) {
                i++;
            }
            if (i == digits) {
                return false;
            }
        }
        pos[0] = i;
        return true;
    }

    private static boolean isDigit(char c) {
        return c >= '0' && c <= '9';
    }
}
