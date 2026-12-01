package cleat;

import static org.junit.jupiter.api.Assertions.*;

import java.io.IOException;
import java.net.URI;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import javax.tools.Diagnostic;
import javax.tools.DiagnosticCollector;
import javax.tools.JavaCompiler;
import javax.tools.JavaFileObject;
import javax.tools.SimpleJavaFileObject;
import javax.tools.ToolProvider;
import org.junit.jupiter.api.Test;

/**
 * cleat#4615. An update handler's result is a JSON document by construction.
 */
class JsonResultTest {

    @Test
    void ofEncodesAValueOnce() {
        Map<String, Object> approved = new HashMap<>();
        approved.put("approved", true);
        assertEquals("{\"approved\":true}", JsonResult.of(approved).document());
        // A string is encoded as a JSON string: of("done") is the document "done", not the text done.
        assertEquals("\"done\"", JsonResult.of("done").document());
        assertEquals("42", JsonResult.of(42).document());
        assertEquals("null", JsonResult.of(null).document());
        assertEquals("[1,2]", JsonResult.of(Arrays.asList(1, 2)).document());
        // Text that looks like JSON is still a string here, not a second document.
        assertEquals("\"{\\\"a\\\":1}\"", JsonResult.of("{\"a\":1}").document());
    }

    @Test
    void ofRefusesWhatIsNotEncodable() {
        assertThrows(IllegalArgumentException.class, () -> JsonResult.of(new Object()),
            "a POJO has no JSON form");
        // stringify would print NaN and Infinity, which are not JSON; of() checks its own output.
        IllegalArgumentException nan = assertThrows(IllegalArgumentException.class, () -> JsonResult.of(Double.NaN));
        assertTrue(nan.getMessage().contains("not encodable as JSON"), nan.getMessage());
        assertThrows(IllegalArgumentException.class, () -> JsonResult.of(Double.POSITIVE_INFINITY));
    }

    @Test
    void rawChecksAndDoesNotEncodeAgain() {
        for (String ok : new String[] {"{\"approved\":true}", "\"done\"", "42", "null", "[1,2]", " {\"a\" : 1} "}) {
            assertEquals(ok, JsonResult.raw(ok).document(), "raw must pass " + ok + " through unchanged");
        }
        for (String bad : new String[] {"done", "", "{\"a\":", "{'a':1}", "done\""}) {
            IllegalArgumentException e = assertThrows(IllegalArgumentException.class, () -> JsonResult.raw(bad),
                "raw accepted text that is not a JSON document: " + bad);
            assertTrue(e.getMessage().contains("JsonResult.of(value)"),
                "the error does not say what to use instead: " + e.getMessage());
        }
        assertThrows(IllegalArgumentException.class, () -> JsonResult.raw(null));
        // The pair that must not be confused: the same text through each.
        assertNotEquals(JsonResult.raw("\"a\"").document(), JsonResult.of("\"a\"").document());
    }

    @Test
    void noneIsNoResult() {
        assertEquals("", JsonResult.NONE.document(), "the no-result value is the empty document");
        assertEquals("", JsonResult.NONE.toString());
    }

    /**
     * The validity check is strict RFC 8259, because the host's gate is json.Valid and a
     * lenient check here would pass text the host then refuses, which is the failure this type
     * exists to move to the author's line.
     */
    @Test
    void theValidityCheckIsStrict() {
        String[] valid = {
            "{}", "[]", "\"\"", "\"a\"", "0", "-0", "1", "-12", "1.5", "1e5", "1E-5", "1.5e+3", "true", "false", "null",
            " {\"a\":[1,2,{\"b\":null}]} ", "\"\\u00e9\\n\\\"\\\\\\/\\b\\f\\r\\t\"", "[[],{},[[]]]", "\t\n\r 7 \t\n\r",
        };
        for (String v : valid) {
            assertTrue(JsonResult.isValidDocument(v), "must be valid: " + v);
        }
        String[] invalid = {
            "", "   ", "done", "{", "}", "[", "]", "{\"a\":}", "{\"a\":1,}", "[1,]", "[,1]", "{,}", "{\"a\" 1}", "{a:1}",
            "{\"a\":1 \"b\":2}", "[1 2]", "01", "-01", "1.", ".5", "+1", "-", "1e", "1e+", "0x10", "NaN", "Infinity", "-Infinity",
            "'a'", "\"a", "a\"", "\"\\x\"", "\"\\u12G4\"", "\"\\u12\"", "\"a\tb\"", "\"a\nb\"", "tru", "nul", "fals", "True",
            "TRUE", "null null", "{} {}", "{\"a\":1} x", "[] ,", "\"a\" \"b\"", "1 2", "\u00a01",
        };
        for (String v : invalid) {
            assertFalse(JsonResult.isValidDocument(v), "must be invalid: " + v.replace("\n", "\\n").replace("\t", "\\t"));
        }
        assertFalse(JsonResult.isValidDocument(null));
    }

    @Test
    void nestingIsBoundedInTheRefusingDirection() {
        assertTrue(JsonResult.isValidDocument(nested(500)), "500 levels must pass");
        assertFalse(JsonResult.isValidDocument(nested(600)), "past the bound it refuses rather than overflowing the stack");
    }

    private static String nested(int depth) {
        StringBuilder sb = new StringBuilder();
        for (int i = 0; i < depth; i++) {
            sb.append('[');
        }
        for (int i = 0; i < depth; i++) {
            sb.append(']');
        }
        return sb.toString();
    }

    // ---- the compile-time half: a handler that returns bare text does not compile ----

    private static final class Source extends SimpleJavaFileObject {
        private final String code;

        Source(String name, String code) {
            super(URI.create("string:///" + name.replace('.', '/') + Kind.SOURCE.extension), Kind.SOURCE);
            this.code = code;
        }

        @Override
        public CharSequence getCharContent(boolean ignoreEncodingErrors) throws IOException {
            return code;
        }
    }

    private static List<Diagnostic<? extends JavaFileObject>> compile(String className, String body) {
        JavaCompiler compiler = ToolProvider.getSystemJavaCompiler();
        assertNotNull(compiler, "PRECONDITION FAILED: no system Java compiler (the tests run on a JRE), so the compile-time half of this test measures nothing");
        String code = "package probe;\n"
            + "import cleat.HostCalls;\n"
            + "import cleat.JsonResult;\n"
            + "import java.util.function.Function;\n"
            + "public class " + className + " {\n"
            + "  static void register(HostCalls h) {\n"
            + "    h.registerUpdateHandler(\"u\", " + body + ", null);\n"
            + "  }\n"
            + "}\n";
        DiagnosticCollector<JavaFileObject> diags = new DiagnosticCollector<>();
        List<String> options = new ArrayList<>(Arrays.asList(
            "-classpath", System.getProperty("java.class.path"), "-proc:none", "-d", System.getProperty("java.io.tmpdir")));
        Boolean ok = compiler.getTask(null, null, diags, options, null, Arrays.asList(new Source("probe." + className, code))).call();
        List<Diagnostic<? extends JavaFileObject>> errors = new ArrayList<>();
        for (Diagnostic<? extends JavaFileObject> d : diags.getDiagnostics()) {
            if (d.getKind() == Diagnostic.Kind.ERROR) {
                errors.add(d);
            }
        }
        assertEquals(errors.isEmpty(), Boolean.TRUE.equals(ok), "the compiler's verdict and its error list disagree");
        return errors;
    }

    @Test
    void aHandlerReturningBareTextDoesNotCompile() {
        // The control: the same program with a JsonResult compiles, so the refusal below is about the line.
        List<Diagnostic<? extends JavaFileObject>> control = compile("Control", "p -> JsonResult.of(p)");
        assertTrue(control.isEmpty(), "PRECONDITION FAILED: the control handler does not compile, so the refusal below proves nothing: " + control);

        List<Diagnostic<? extends JavaFileObject>> bare = compile("Bare", "p -> \"done\"");
        assertFalse(bare.isEmpty(), "a handler returning bare text compiled, which is what JsonResult exists to prevent");
        String message = bare.get(0).getMessage(null);
        assertTrue(message.contains("String cannot be converted to cleat.JsonResult"), "refused for another reason: " + message);

        // And the old spelling of the same mistake, JSON text as a plain string: also refused.
        List<Diagnostic<? extends JavaFileObject>> text = compile("Text", "p -> \"{\\\"ok\\\":true}\"");
        assertFalse(text.isEmpty(), "a handler returning JSON text as a String compiled");
    }

    @Test
    void thereIsNoPublicConstructorOrFactoryThatTakesUncheckedText() {
        // Every public way to build a JsonResult must validate or encode. The set of public static
        // methods returning JsonResult is exactly {of, raw}, and the constructor is not public.
        List<String> factories = new ArrayList<>();
        for (java.lang.reflect.Method m : JsonResult.class.getDeclaredMethods()) {
            if (java.lang.reflect.Modifier.isPublic(m.getModifiers())
                && java.lang.reflect.Modifier.isStatic(m.getModifiers())
                && m.getReturnType() == JsonResult.class) {
                factories.add(m.getName());
            }
        }
        java.util.Collections.sort(factories);
        assertEquals(Arrays.asList("of", "raw"), factories,
            "a new public factory is a way to build a result without the JSON check");
        assertEquals(0, JsonResult.class.getConstructors().length, "a public constructor would let text in unchecked");
    }
}
