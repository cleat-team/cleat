package com.cleat.hostcalls;

/**
 * Whether a whole string is exactly one JSON value, which is the rule the Go and Python script guests apply
 * ({@code json.Valid} and {@code json.loads}) and which {@code cleat.JsonHelper.parse} does not: it returns the first
 * value it reads and never checks it consumed the input, so {@code "12 apples"} parses as {@code 12} and
 * {@code "1e999"} as {@code Infinity}. A guest that decoded those would state a number where the other two state
 * a string (cleat#4193, design section 3.4).
 *
 * <p>The accepted set is also a SUBSET of what {@code JsonHelper.parse} can decode: an integer token must fit a signed
 * 64-bit long, because the SDK reads it with {@code Long.parseLong} and that throws for anything larger. Such a
 * document is refused here and the guest states its text, rather than the step reporting {@code raised} for a result
 * the host answered.
 *
 * <p>JDK-only, and run as a single-file program by the runner before the guest is built
 * ({@code java StrictJson.java}); {@link #main} is its self-test and exits 1 naming the first row that disagrees.
 */
public final class StrictJson {

    private final String s;
    private int i;

    private StrictJson(String s) {
        this.s = s;
    }

    /** True when {@code text} is exactly one RFC 8259 value, with only whitespace around it. */
    public static boolean isDocument(String text) {
        if (text == null || text.isEmpty()) {
            return false;
        }
        StrictJson p = new StrictJson(text);
        try {
            p.skipSpace();
            p.value(0);
            p.skipSpace();
            return p.i == text.length();
        } catch (IllegalArgumentException e) {
            return false;
        }
    }

    private void skipSpace() {
        while (i < s.length()) {
            char c = s.charAt(i);
            if (c == ' ' || c == '\t' || c == '\n' || c == '\r') {
                i++;
            } else {
                break;
            }
        }
    }

    private IllegalArgumentException bad() {
        return new IllegalArgumentException("not JSON at " + i);
    }

    private void value(int depth) {
        if (depth > 200 || i >= s.length()) {
            throw bad();
        }
        char c = s.charAt(i);
        if (c == '{') {
            object(depth);
        } else if (c == '[') {
            array(depth);
        } else if (c == '"') {
            string();
        } else if (c == 't') {
            literal("true");
        } else if (c == 'f') {
            literal("false");
        } else if (c == 'n') {
            literal("null");
        } else {
            number();
        }
    }

    private void literal(String word) {
        if (!s.startsWith(word, i)) {
            throw bad();
        }
        i += word.length();
    }

    private void object(int depth) {
        i++;
        skipSpace();
        if (i < s.length() && s.charAt(i) == '}') {
            i++;
            return;
        }
        while (true) {
            skipSpace();
            if (i >= s.length() || s.charAt(i) != '"') {
                throw bad();
            }
            string();
            skipSpace();
            if (i >= s.length() || s.charAt(i) != ':') {
                throw bad();
            }
            i++;
            skipSpace();
            value(depth + 1);
            skipSpace();
            if (i >= s.length()) {
                throw bad();
            }
            char c = s.charAt(i++);
            if (c == '}') {
                return;
            }
            if (c != ',') {
                throw bad();
            }
        }
    }

    private void array(int depth) {
        i++;
        skipSpace();
        if (i < s.length() && s.charAt(i) == ']') {
            i++;
            return;
        }
        while (true) {
            skipSpace();
            value(depth + 1);
            skipSpace();
            if (i >= s.length()) {
                throw bad();
            }
            char c = s.charAt(i++);
            if (c == ']') {
                return;
            }
            if (c != ',') {
                throw bad();
            }
        }
    }

    private void string() {
        i++;
        while (i < s.length()) {
            char c = s.charAt(i++);
            if (c == '"') {
                return;
            }
            if (c < 0x20) {
                throw bad();
            }
            if (c == '\\') {
                if (i >= s.length()) {
                    throw bad();
                }
                char e = s.charAt(i++);
                if (e == 'u') {
                    for (int k = 0; k < 4; k++) {
                        if (i >= s.length() || Character.digit(s.charAt(i), 16) < 0) {
                            throw bad();
                        }
                        i++;
                    }
                } else if ("\"\\/bfnrt".indexOf(e) < 0) {
                    throw bad();
                }
            }
        }
        throw bad();
    }

    private void number() {
        int start = i;
        if (i < s.length() && s.charAt(i) == '-') {
            i++;
        }
        if (i >= s.length()) {
            throw bad();
        }
        if (s.charAt(i) == '0') {
            i++;
        } else if (s.charAt(i) >= '1' && s.charAt(i) <= '9') {
            digits();
        } else {
            throw bad();
        }
        boolean floating = false;
        if (i < s.length() && s.charAt(i) == '.') {
            floating = true;
            i++;
            if (digits() == 0) {
                throw bad();
            }
        }
        if (i < s.length() && (s.charAt(i) == 'e' || s.charAt(i) == 'E')) {
            floating = true;
            i++;
            if (i < s.length() && (s.charAt(i) == '+' || s.charAt(i) == '-')) {
                i++;
            }
            if (digits() == 0) {
                throw bad();
            }
        }
        String token = s.substring(start, i);
        if (floating) {
            double d = Double.parseDouble(token);
            if (Double.isInfinite(d) || Double.isNaN(d)) {
                throw bad();
            }
        } else {
            try {
                Long.parseLong(token);
            } catch (NumberFormatException e) {
                throw bad();
            }
        }
    }

    private int digits() {
        int n = 0;
        while (i < s.length() && s.charAt(i) >= '0' && s.charAt(i) <= '9') {
            i++;
            n++;
        }
        return n;
    }

    /** The self-test: every row names its input, and the first disagreement is printed and exits 1. */
    public static void main(String[] args) {
        String[] accepted = {
            "{\"a\":[2]}", "\"s\"", "-0.5e3", " [1] ", "{}", "[]", "null", "true", "0", "\"\"",
            "9223372036854775807", "-9223372036854775808", "{\"a\":{\"b\":[1,2.5,\"x\\u0041\\n\"]}}",
        };
        String[] refused = {
            "", "12 apples", "true story", "1e999", "-1e999", "{\"a\":1} x", "[1,]", "{\"a\":1,}", "01", "1.", ".5", "+1",
            "NaN", "Infinity", "\"unterminated", "{'a':1}", "[1] [2]", "9223372036854775808", "{\"n\": 9223372036854775808}",
            "\"bad\\q\"", "\"\\u12\"", "tru", "{\"a\" 1}", "--1",
        };
        for (String row : accepted) {
            if (!isDocument(row)) {
                System.err.println("StrictJson refused a document: " + row);
                System.exit(1);
            }
        }
        for (String row : refused) {
            if (isDocument(row)) {
                System.err.println("StrictJson accepted a non-document: " + row);
                System.exit(1);
            }
        }
        System.out.println("StrictJson: " + accepted.length + " accepted, " + refused.length + " refused: ok");
    }
}
