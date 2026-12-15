package cleat;

import javax.annotation.processing.AbstractProcessor;
import javax.annotation.processing.RoundEnvironment;
import javax.annotation.processing.SupportedAnnotationTypes;
import javax.annotation.processing.SupportedSourceVersion;
import javax.lang.model.SourceVersion;
import javax.lang.model.element.Element;
import javax.lang.model.element.ElementKind;
import javax.lang.model.element.ExecutableElement;
import javax.lang.model.element.TypeElement;
import javax.lang.model.element.VariableElement;
import javax.lang.model.type.TypeKind;
import javax.lang.model.type.TypeMirror;
import javax.tools.Diagnostic;
import javax.tools.FileObject;
import javax.tools.JavaFileObject;
import javax.tools.StandardLocation;
import java.io.IOException;
import java.io.PrintWriter;
import java.io.Writer;
import java.util.LinkedHashSet;
import java.util.Set;
import java.util.HashSet;
import java.util.HashMap;
import java.util.Map;

/**
 * Compile-time annotation processor for {@link CleatEntry @CleatEntry}.
 * <p>
 * For every method annotated with {@code @CleatEntry}, this processor
 * generates a companion class containing a WASM export wrapper that
 * conforms to the cleat ABI:
 * <pre>
 *   (argsPtr: i32, argsLen: i32, outPtr: i32, maxOutLen: i32) -> i64
 * </pre>
 * <p>
 * The generated class:
 * <ol>
 *   <li>Reads the input JSON from WASM linear memory</li>
 *   <li>Deserializes it into the method's parameter types</li>
 *   <li>Creates a {@link HostCalls} instance</li>
 *   <li>Invokes the user's workflow method</li>
 *   <li>Serializes the return value to JSON</li>
 *   <li>Writes the result to the output buffer</li>
 *   <li>Returns the packed {@code (errCode, actualLen)} result</li>
 * </ol>
 * <p>
 * If the workflow method throws an exception, the generated wrapper catches
 * it and returns an error JSON with {@code errCode = 1}.
 * <p>
 * <strong>Usage:</strong> The processor is automatically discovered via the
 * {@code META-INF/services/javax.annotation.processing.Processor} service
 * file.  No manual registration is needed.
 *
 * @see CleatEntry
 * @see HostCalls
 */
@SupportedAnnotationTypes("*")
@SupportedSourceVersion(SourceVersion.RELEASE_11)
public class CleatEntryProcessor extends AbstractProcessor {

    private final Set<String> generatedWrappers = new HashSet<>();

    /** Maps wrapper FQCN -> export name for aggregator generation. */
    private final Map<String, String> wrapperExportNames = new HashMap<>();

    /** FQCNs of all classes that contain at least one @CleatEntry method. */
    private final Set<String> workflowClasses = new LinkedHashSet<>();

    /** Whether the aggregator and WorkflowEntry have been generated. */
    private boolean aggregatorGenerated = false;

    /**
     * The name the HOST looks up to drain a killed workflow's defers.
     *
     * <p>Must stay equal to {@code deferRunnerExport} in
     * {@code engine/backend_wasmtime.go}. The two are pinned together by
     * {@code TestJavaExportsTheDeferRunner}, which asserts the generated
     * source against the engine's own constant rather than a second copy of
     * the literal -- a test with the string written out twice passes while
     * the halves drift apart.
     */
    private static final String DEFER_RUNNER_EXPORT = "__cleat_run_deferred";

    /** Whether {@link #generateDeferRunner()} produced a class this run. */
    private boolean generatedDeferRunner = false;

    @Override
    public boolean process(Set<? extends TypeElement> annotations, RoundEnvironment roundEnv) {
        if (!annotations.isEmpty()) {
            for (Element element : roundEnv.getElementsAnnotatedWith(CleatEntry.class)) {
                if (element.getKind() != ElementKind.METHOD) {
                    processingEnv.getMessager().printMessage(
                        Diagnostic.Kind.ERROR,
                        "@CleatEntry can only be applied to methods, not to "
                            + element.getKind().name().toLowerCase(),
                        element);
                    continue;
                }

                // B1: Validate the method is static.
                if (!element.getModifiers().contains(javax.lang.model.element.Modifier.STATIC)) {
                    processingEnv.getMessager().printMessage(
                        Diagnostic.Kind.ERROR,
                        "@CleatEntry method must be static: WASM exports are top-level functions without a 'this' reference. Add the 'static' modifier.",
                        element);
                    continue;
                }

                // B1: Validate the method is public.
                if (!element.getModifiers().contains(javax.lang.model.element.Modifier.PUBLIC)) {
                    processingEnv.getMessager().printMessage(
                        Diagnostic.Kind.ERROR,
                        "@CleatEntry method must be public: The generated export wrapper class must be able to invoke this method. Add the 'public' modifier.",
                        element);
                    continue;
                }

                ExecutableElement method = (ExecutableElement) element;
                TypeElement classElement = (TypeElement) method.getEnclosingElement();

                CleatEntry annotation = method.getAnnotation(CleatEntry.class);
                String exportName = annotation.name();
                if (exportName.isEmpty()) {
                    exportName = method.getSimpleName().toString();
                }

                generateExportWrapper(classElement, method, exportName);
                // Record the enclosing workflow class FQCN for direct
                // .class references in the generated WorkflowEntry.
                String wfPkg = processingEnv.getElementUtils()
                    .getPackageOf(classElement).getQualifiedName().toString();
                String clsName = classElement.getSimpleName().toString();
                String classFqcn = wfPkg.isEmpty() ? clsName : wfPkg + "." + clsName;
                workflowClasses.add(classFqcn);
            }
        }

        // Always generate the aggregator and WorkflowEntry at the end of
        // annotation processing, even when there are no @CleatEntry methods.
        // This ensures the TeaVM analysis root class always exists.
        if (roundEnv.processingOver() && !aggregatorGenerated) {
            if (!generatedWrappers.isEmpty()) {
                generateDeferRunner();
            }
            generateAggregator();
            generateWorkflowEntry();
            generateEntryPointManifest();
            aggregatorGenerated = true;
        }
        return true;
    }

    /**
     * Generate a Java source file that implements the WASM export wrapper
     * for the annotated workflow method.
     */
    private void generateExportWrapper(TypeElement classElement,
                                        ExecutableElement method,
                                        String exportName) {
        String packageName = processingEnv.getElementUtils()
            .getPackageOf(classElement).getQualifiedName().toString();
        String className = classElement.getSimpleName().toString();
        String methodName = method.getSimpleName().toString();
        String wrapperClassName = className + "_" + methodName + "_Export";

        // Analyze method parameters.  The first parameter must be HostCalls.
        var params = method.getParameters();

        // B1: Validate first parameter type is cleat.HostCalls.
        if (params.isEmpty()
            || !params.get(0).asType().toString().equals("cleat.HostCalls")) {
            processingEnv.getMessager().printMessage(
                Diagnostic.Kind.ERROR,
                "@CleatEntry method first parameter must be cleat.HostCalls, got "
                    + (params.isEmpty() ? "none" : params.get(0).asType().toString())
                    + ". The first parameter provides the HostCalls runtime API. Change it to 'cleat.HostCalls h'.",
                method);
            return;
        }

        int userParamCount = params.size() - 1; // Exclude HostCalls

        // Refuse more than one user parameter, with the reason.
        //
        // cleat#1636. There was no check at all: the count was taken, params.get(1)
        // was used, and the rest were ignored -- so the generated wrapper called
        // `Class.method(hostCalls, firstParam)` for a two-parameter method and the
        // author's first sight of the problem was an arity error inside generated
        // source they did not write.
        //
        // Rust refuses the same thing for the same reason and its message is the
        // model (crates/cleat-macro/src/entry.rs:79). The constraint is the ABI's,
        // not this SDK's: a WASM export receives one JSON payload.
        if (userParamCount > 1) {
            processingEnv.getMessager().printMessage(
                Diagnostic.Kind.ERROR,
                "@CleatEntry methods must have exactly one user parameter (beyond "
                    + "cleat.HostCalls).  Found " + userParamCount + ".  Reason: a WASM "
                    + "export receives a single JSON payload, so only one user parameter "
                    + "can be bound.  Combine them into a Map parameter and read the keys.",
                method);
            return;
        }

        // Determine return type
        String returnType = method.getReturnType().toString();
        boolean returnsVoid = "void".equals(returnType);

        // Determine the input type from the actual parameter type rather than
        // hardcoding "String".  This supports non-String workflow parameters.
        String inputType = "String";
        String paramName = "input";
        if (userParamCount >= 1) {
            VariableElement userParam = params.get(1); // index 0 is HostCalls
            TypeMirror paramTypeMirror = userParam.asType();
            inputType = paramTypeMirror.toString();
            paramName = userParam.getSimpleName().toString();

            // Validate that the parameter type is supported for JSON deserialization.
            if (!isSupportedParameterType(paramTypeMirror)) {
                processingEnv.getMessager().printMessage(
                    Diagnostic.Kind.ERROR,
                    "Unsupported parameter type '" + inputType + "' for parameter '"
                        + paramName + "' in method '" + method.getSimpleName()
                        + "'.  Supported types are exactly what JsonHelper.parse can "
                        + "decode: String, Object, Map, HashMap, List, ArrayList, and "
                        + "int/long/double/float/short/boolean with their boxed forms.  "
                        + "A custom type is NOT supported -- JsonHelper.parse throws "
                        + "UnsupportedOperationException for it.  Take a Map and read "
                        + "the fields, or take a String and parse it yourself.",
                    userParam);
            }
        }

        // If there are no user parameters, we don't need deserialization.
        boolean hasInput = userParamCount >= 1;
        if (userParamCount == 0) {
            paramName = null;
        }

        try {
            String qualifiedName = packageName.isEmpty()
                ? wrapperClassName
                : packageName + "." + wrapperClassName;

            JavaFileObject file = processingEnv.getFiler()
                .createSourceFile(qualifiedName);
            generatedWrappers.add(qualifiedName);
            wrapperExportNames.put(qualifiedName, exportName);

            try (PrintWriter out = new PrintWriter(file.openWriter())) {
                writeGeneratedClass(
                    out, packageName, wrapperClassName,
                    className, methodName, exportName,
                    inputType, paramName, returnType, returnsVoid, hasInput);
            }
        } catch (IOException e) {
            processingEnv.getMessager().printMessage(
                Diagnostic.Kind.ERROR,
                "Failed to generate export wrapper for " + className + "."
                    + methodName + ": " + e.getMessage(),
                method);
        }
    }

    /**
     * Write the generated export wrapper class source.
     */
    private void writeGeneratedClass(
            PrintWriter out,
            String packageName,
            String wrapperClassName,
            String className,
            String methodName,
            String exportName,
            String inputType,
            String paramName,
            String returnType,
            boolean returnsVoid,
            boolean hasInput) {

        // Package declaration
        if (!packageName.isEmpty()) {
            out.print("package ");
            out.print(packageName);
            out.println(";");
            out.println();
        }

        out.println("import org.teavm.interop.Export;");
        out.println("import cleat.HostCalls;");
        out.println("import cleat.Memory;");
        out.println("import cleat.JsonHelper;");
        out.println();

        // Class Javadoc
        out.println("/**");
        out.println(" * Generated WASM export wrapper for {@link " + className + "#" + methodName + "}.");
        out.println(" * <p>");
        out.println(" * Conforms to the cleat ABI export signature:");
        out.println(" * {@code (argsPtr: i32, argsLen: i32, outPtr: i32, maxOutLen: i32) -> i64}.");
        out.println(" * </p>");
        out.println(" * <p>Auto-generated by {@link cleat.CleatEntryProcessor}.</p>");
        out.println(" */");
        out.print("public class ");
        out.print(wrapperClassName);
        out.println(" {");
        out.println();

        // The @Export-annotated method
        out.print("    @Export(name = \"");
        out.print(escapeJavaString(exportName));
        out.println("\")");
        out.println("    public static long " + exportName
            + "(int argsPtr, int argsLen, int outPtr, int maxOutLen) {");
        out.println("        try {");

        if (hasInput) {
            out.println("            // Read input JSON from WASM linear memory.");
            out.println("            String inputJSON = Memory.readString(argsPtr, argsLen);");
            out.println();
            out.println("            // Deserialize the workflow input.");
            // ERASE GENERICS FOR THE CLASS LITERAL. `Map<String,Object>.class`
            // is not legal Java, so a parameterised parameter generated a
            // wrapper that did not compile -- reported at the generated file,
            // which the author did not write. A RAW Map always worked, which is
            // why this went unnoticed: the difference is invisible from the
            // workflow's own source. cleat#1636.
            //
            // The declaration keeps its generics so the workflow method still
            // type-checks against it; only the literal is erased. That makes the
            // assignment unchecked, which is what JsonHelper.parse already is.
            String classLiteralType = inputType;
            int typeArgs = classLiteralType.indexOf('<');
            if (typeArgs >= 0) {
                classLiteralType = classLiteralType.substring(0, typeArgs);
            }
            out.println("            @SuppressWarnings(\"unchecked\")");
            out.println("            " + inputType + " " + paramName + " = (" + inputType
                + ") JsonHelper.parse(inputJSON, " + classLiteralType + ".class);");
            out.println();
        }

        out.println("            // Create HostCalls instance for the workflow.");
        out.println("            HostCalls hostCalls = new HostCalls();");
        out.println();

        // Generate the method invocation
        out.print("            ");
        if (!returnsVoid) {
            out.print(returnType + " result = ");
        }
        out.print(className + "." + methodName + "(hostCalls");
        if (hasInput) {
            out.print(", " + paramName);
        }
        out.println(");");
        out.println();

        out.println();
        out.println("            // Run the workflow's own defers before reporting, so");
        out.println("            // anything they record lands inside this segment. A defer");
        out.println("            // that itself suspends throws SuspendSignal, which the");
        out.println("            // handler below catches -- suspension wins over the result,");
        out.println("            // exactly as when the workflow body suspends. 3.73.");
        out.println("            cleat.Defer.runDeferred();");
        out.println();

        if (!returnsVoid) {
            out.println("            // Serialize the result to JSON.");
            out.println("            String resultJSON = JsonHelper.stringify(result);");
        } else {
            out.println("            // Return an empty success JSON for void methods.");
            out.println("            String resultJSON = \"{}\";");
        }

        out.println();
        out.println("            // Write result JSON to the output buffer.");
        out.println("            int written = Memory.writeString(outPtr, maxOutLen, resultJSON);");
        out.println("            return Memory.encodeExportResult(0, written);");
        out.println();

        // Catch block — TerminalError first (non-retryable), then general Exception.
        // Suspension first: it is not a failure and must not be caught by the
        // Exception handler below, which would turn a suspended workflow into
        // one that "failed" with the message "cleat: workflow suspended".
        //
        // IMPROVEMENT-PLAN 3.74. This branch did not exist, so no generated
        // wrapper could ever return the sentinel the host checks for
        // (engine/backend_wasmtime.go: `if raw == (1 << 62)`). The host half
        // was ready; the guest half was missing.
        out.println("        } catch (cleat.SuspendSignal e) {");
        out.println("            return cleat.Memory.SUSPEND_SENTINEL;");
        out.println("        } catch (cleat.TerminalError e) {");
        out.println("            // Cleanup exists for the run that did not finish the way it");
        out.println("            // meant to, so defers run on the error paths too. This is a GUEST");
        out.println("            // drain (ABI.md 2.10c, R1): it runs in an ordinary segment after the");
        out.println("            // body threw, so a defer that suspends here suspends the segment.");
        out.println("            // The wake replays the body, which throws again, and the error is");
        out.println("            // reported then. Before cleat#4183 this path drained through the");
        out.println("            // host's entry, which swallowed the suspension and went on to");
        out.println("            // return the error code.");
        out.println("            try {");
        out.println("                cleat.Defer.runDeferred();");
        out.println("            } catch (cleat.SuspendSignal s) {");
        out.println("                return cleat.Memory.SUSPEND_SENTINEL;");
        out.println("            }");
        out.println("            String errorJSON = JsonHelper.errorJson(");
        out.println("                e.getMessage() != null ? e.getMessage() : \"Terminal error\");");
        out.println("            int written = Memory.writeString(outPtr, maxOutLen, errorJSON);");
        out.println("            return Memory.encodeExportResult(cleat.Memory.TERMINAL_ERROR_CODE, written);");
        out.println("        } catch (Exception e) {");
        out.println("            // The same rule as the TerminalError handler above (ABI.md 2.10c, R1).");
        out.println("            try {");
        out.println("                cleat.Defer.runDeferred();");
        out.println("            } catch (cleat.SuspendSignal s) {");
        out.println("                return cleat.Memory.SUSPEND_SENTINEL;");
        out.println("            }");
        out.println("            // Catch all exceptions and return as error JSON.");
        out.println("            String errorJSON = JsonHelper.errorJson(");
        out.println("                e.getMessage() != null ? e.getMessage() : \"Unknown error\");");
        out.println("            int written = Memory.writeString(outPtr, maxOutLen, errorJSON);");
        out.println("            return Memory.encodeExportResult(1, written);");
        out.println("        }");
        out.println("    }");
        out.println();

        // Utility method for escapeJavaString isn't needed as a helper
        // in the generated class — we use JsonHelper.escapeJson instead.
        out.println("}");
    }

    /**
     * The types {@link JsonHelper#parse} can decode, by fully-qualified name.
     * <p>
     * THIS LIST IS THE DECODER'S, NOT THIS PROCESSOR'S, and that is the whole
     * point of cleat#1636. Two hand-maintained sets drifted apart in opposite
     * directions: this check accepted every reference type, including POJOs
     * that {@code JsonHelper.parse} throws {@code UnsupportedOperationException}
     * for at run time, while rejecting the primitives {@code float} and
     * {@code short}, which it decodes perfectly well.
     * <p>
     * A typed parameter therefore compiled cleanly, passed this check, and
     * failed on the first start with a message telling the author to hand-parse.
     * <p>
     * {@code CleatEntryProcessorConformanceTest} derives both sets from their
     * real implementations -- this list, and {@code JsonHelper.parse} actually
     * invoked -- and fails on any disagreement, so the two cannot drift apart
     * again without a red test.
     */
    private static final java.util.Set<String> DECODABLE_TYPES =
        java.util.Collections.unmodifiableSet(new java.util.HashSet<>(java.util.Arrays.asList(
            "java.lang.String",
            "java.lang.Integer", "java.lang.Long", "java.lang.Double",
            "java.lang.Float", "java.lang.Short", "java.lang.Boolean",
            "java.lang.Object",
            "java.util.Map", "java.util.HashMap",
            "java.util.List", "java.util.ArrayList")));

    /**
     * The primitives {@link JsonHelper#parse} can decode.
     * <p>
     * {@code float} and {@code short} are here because the decoder handles them
     * ({@code JsonHelper.java:96,105}); they were absent from this check and so
     * refused at compile time, which is the second half of cleat#1636 and the
     * direction nobody was looking for.
     */
    private static final java.util.Set<String> DECODABLE_PRIMITIVES =
        java.util.Collections.unmodifiableSet(new java.util.HashSet<>(java.util.Arrays.asList(
            "int", "long", "double", "float", "short", "boolean")));

    /**
     * Returns true if the given type is one {@link JsonHelper#parse} can decode.
     * <p>
     * A type this returns false for is refused at compile time, with a
     * diagnostic naming what to use instead. Previously any reference type
     * returned true and the refusal arrived at run time, inside a generated
     * wrapper the author did not write.
     * </p>
     */
    private static boolean isSupportedParameterType(TypeMirror type) {
        TypeKind kind = type.getKind();
        if (kind == TypeKind.VOID || kind == TypeKind.ARRAY) {
            return false;
        }
        return isSupportedParameterTypeByName(type.toString(), kind.isPrimitive());
    }

    /**
     * The rule behind {@link #isSupportedParameterType}, reachable without a
     * {@code TypeMirror}.
     * <p>
     * A {@code TypeMirror} exists only during annotation processing, so a test
     * cannot ask the real check anything. This split exists so
     * {@code EntryParameterTypesMatchTheDecoderTest} can compare THIS rule
     * against {@code JsonHelper.parse} actually invoked, rather than against a
     * copy of the rule -- and a copy is exactly how the two sets drifted apart
     * in cleat#1636.
     * <p>
     * Package-private on purpose. It is not API; it is the seam that makes the
     * production rule testable, and that test asserts this method still exists.
     */
    static boolean isSupportedParameterTypeByName(String typeName, boolean primitive) {
        if (primitive) {
            return DECODABLE_PRIMITIVES.contains(typeName);
        }
        // Erase generic arguments: Map<String,Object> must match java.util.Map.
        int lt = typeName.indexOf('<');
        if (lt >= 0) {
            typeName = typeName.substring(0, lt);
        }
        return DECODABLE_TYPES.contains(typeName);
    }

    /**
     * Escape a string for embedding in Java source code (literal strings).
     */
    private static String escapeJavaString(String s) {
        if (s == null || s.isEmpty()) {
            return "";
        }
        StringBuilder sb = new StringBuilder(s.length());
        for (int i = 0; i < s.length(); i++) {
            char c = s.charAt(i);
            switch (c) {
                case '\\':
                    sb.append("\\\\");
                    break;
                case '"':
                    sb.append("\\\"");
                    break;
                case '\n':
                    sb.append("\\n");
                    break;
                case '\r':
                    sb.append("\\r");
                    break;
                case '\t':
                    sb.append("\\t");
                    break;
                default:
                    sb.append(c);
                    break;
            }
        }
        return sb.toString();
    }

    /**
     * Generate the WASM export the HOST calls to drain a killed workflow's
     * defers. IMPROVEMENT-PLAN 3.35 phase 4 / 3.73 piece 4.
     *
     * <p>The wrappers above drain the defer table when a workflow RETURNS,
     * which covers every workflow that gets to return. A workflow the host
     * killed -- execution fence, instruction limit, memory ceiling -- never
     * reaches one, and its cleanup would simply never happen: the lock stays
     * held, the charge stays uncompensated.
     * {@code runGuestDefersAfterKill} in {@code engine/backend_wasmtime.go}
     * looks this export up by name on the killed instance; before it existed
     * that lookup returned null for every Java guest and the host's kill-path
     * cleanup silently did nothing.
     *
     * <p>Generated once per compilation, not once per entry point: it is one
     * export for the whole module, and emitting it per wrapper would be a
     * duplicate-export failure the moment a module declares two workflows.
     *
     * <p>It calls {@link Defer#runDeferredForHost()} rather than
     * {@link Defer#runDeferred()}, which is the difference that matters. The
     * wrapper needs {@link SuspendSignal} to escape so its segment suspends;
     * this caller must swallow it, because nothing resumes a host drain: a
     * suspension escaping here would turn the host's cleanup call into a trap.
     *
     * <p>This is the ONLY caller of {@code runDeferredForHost()} in generated
     * code. It continues past a body that suspends and runs the bodies after
     * it (ABI.md 2.10c, R2). The wrapper's own drains, on the success path and
     * on both error handlers, are guest drains and call {@code runDeferred()}.
     */
    private void generateDeferRunner() {
        try {
            JavaFileObject file = processingEnv.getFiler()
                .createSourceFile("cleat.generated.CleatDeferRunner");

            try (PrintWriter out = new PrintWriter(file.openWriter())) {
                out.println("package cleat.generated;");
                out.println();
                out.println("import org.teavm.interop.Export;");
                out.println();
                out.println("/**");
                out.println(" * Auto-generated by CleatEntryProcessor. The host's entry point");
                out.println(" * for running the defers of a workflow it killed.");
                out.println(" */");
                out.println("public final class CleatDeferRunner {");
                out.println();
                out.println("    private CleatDeferRunner() {");
                out.println("        // static only");
                out.println("    }");
                out.println();
                out.println("    /**");
                out.println("     * Run outstanding defer bodies; return how many ran.");
                out.println("     * <p>");
                out.println("     * Idempotent: the table is drained before the first body");
                out.println("     * runs, so a guest that already ran its defers returns 0.");
                out.println("     */");
                out.println("    @Export(name = \"" + DEFER_RUNNER_EXPORT + "\")");
                out.println("    public static long " + DEFER_RUNNER_EXPORT + "() {");
                out.println("        return (long) cleat.Defer.runDeferredForHost();");
                out.println("    }");
                out.println("}");
            }
            generatedDeferRunner = true;
        } catch (IOException e) {
            processingEnv.getMessager().printMessage(
                Diagnostic.Kind.ERROR,
                "Failed to generate CleatDeferRunner: " + e.getMessage(),
                (Element) null);
        }
    }

    /**
     * Generate the CleatEntryIndex source file that references all
     * generated export wrapper classes.
     * <p>
     * This class is generated in the {@code cleat.generated} package.
     * Its {@code WRAPPER_CLASSES} field references all generated wrapper
     * classes via {@code .class} literals, which prevents TeaVM from
     * tree-shaking them during WASM compilation.
     */
    private void generateAggregator() {
        try {
            JavaFileObject file = processingEnv.getFiler()
                .createSourceFile("cleat.generated.CleatEntryIndex");

            try (PrintWriter out = new PrintWriter(file.openWriter())) {
                out.println("package cleat.generated;");
                out.println();
                out.println("/**");
                out.println(" * Auto-generated by CleatEntryProcessor. References all");
                out.println(" * generated WASM export wrapper classes via Class<?>[] to");
                out.println(" * prevent TeaVM tree-shaking. Also exposes entry point");
                out.println(" * metadata via getEntries().");
                out.println(" */");
                out.println("public class CleatEntryIndex {");
                out.println();
                out.println("    /**");
                out.println("     * Class references to all generated export wrappers.");
                out.println("     * Kept as a static field accessed by WorkflowEntry to");
                out.println("     * prevent TeaVM tree-shaking.");
                out.println("     */");
                out.println("    public static final Class<?>[] WRAPPER_CLASSES = new Class<?>[] {");
                for (String fqcn : generatedWrappers) {
                    out.print("        ");
                    out.print(fqcn);
                    out.println(".class,");
                }
                if (generatedDeferRunner) {
                    // Not an entry point, and deliberately not in getEntries()
                    // below -- but it needs the same protection from TeaVM's
                    // dead-code elimination, because nothing in the guest calls
                    // it. Its only caller is the host, after it has killed the
                    // workflow, and a tree-shaken export is indistinguishable
                    // from one that was never generated.
                    out.println("        cleat.generated.CleatDeferRunner.class,");
                }
                out.println("    };");
                out.println();
                out.println("    /**");
                out.println("     * Return the list of exported @CleatEntry entry point");
                out.println("     * names. Useful for runtime introspection and testing.");
                out.println("     */");
                out.println("    public static String[] getEntries() {");
                if (generatedWrappers.isEmpty()) {
                    out.println("        return new String[0];");
                } else {
                    out.println("        return new String[] {");
                    for (String fqcn : generatedWrappers) {
                        String exportName = wrapperExportNames.get(fqcn);
                        out.print("            \"");
                        out.print(escapeJavaString(exportName != null ? exportName : ""));
                        out.println("\",");
                    }
                    out.println("        };");
                }
                out.println("    }");
                out.println("}");
            }
        } catch (IOException e) {
            processingEnv.getMessager().printMessage(
                Diagnostic.Kind.ERROR,
                "Failed to generate CleatEntryIndex: " + e.getMessage(),
            (Element) null);
        }
    }

    /**
     * Emit the sidecar manifest {@code cleat build} reads to embed the
     * {@code cleat_entry_points} WASM custom section (cleat#2145).
     * <p>
     * Written unconditionally, even with zero {@code @CleatEntry} methods --
     * same reasoning as {@link #generateAggregator}'s {@code getEntries()}
     * returning an empty array rather than nothing: "manifest missing"
     * downstream must mean only one thing, an annotation processor old
     * enough to predate this mechanism, never "zero entry points", which is
     * a distinct, later error ({@code wasm.Metadata.Validate}).
     * <p>
     * {@code wrapperExportNames} is exactly the list {@link #generateAggregator}
     * already writes into {@code CleatEntryIndex.getEntries()} -- this is not
     * a second, separate computation of what got exported, it is the same
     * one this processor already made deciding what to generate a wrapper
     * for, written where {@code cleat build} (a separate Go process; it
     * cannot call into the compiled class to ask {@code getEntries()}) can
     * read it without running a JVM.
     * <p>
     * {@link StandardLocation#CLASS_OUTPUT} with an empty package name
     * places the resource at the build's class output root (Gradle:
     * {@code build/classes/java/main/}), alongside the {@code .class} files
     * {@code generateWasm} compiles from -- not inside {@code build/wasm/}
     * or {@code build/generated/teavm/}, which don't exist yet at annotation
     * -processing time.
     */
    private void generateEntryPointManifest() {
        try {
            FileObject file = processingEnv.getFiler().createResource(
                StandardLocation.CLASS_OUTPUT, "", "cleat-entry-points.txt");
            try (Writer out = file.openWriter()) {
                for (String fqcn : generatedWrappers) {
                    String exportName = wrapperExportNames.get(fqcn);
                    if (exportName != null) {
                        out.write(exportName);
                        out.write("\n");
                    }
                }
            }
        } catch (IOException e) {
            processingEnv.getMessager().printMessage(
                Diagnostic.Kind.ERROR,
                "Failed to write cleat-entry-points.txt: " + e.getMessage(),
                (Element) null);
        }
    }

    /**
     * Generate the WorkflowEntry class that the TeaVM compiler uses as its
     * static analysis root.
     * <p>
     * This class provides both indirect references (via CleatEntryIndex)
     * and direct {@code .class} references to every workflow class that
     * contains {@code @CleatEntry} methods.  The chain of references
     * prevents TeaVM from removing the exports and workflow logic during
     * dead-code elimination.
     * <p>
     * The generated class is placed in the {@code cleat} package and set as
     * {@code mainClass} in the TeaVM Gradle configuration.
     */
    private void generateWorkflowEntry() {
        try {
            JavaFileObject file = processingEnv.getFiler()
                .createSourceFile("cleat.WorkflowEntry");

            try (PrintWriter out = new PrintWriter(file.openWriter())) {
                out.println("package cleat;");
                out.println();
                out.println("/**");
                out.println(" * Auto-generated analysis root for TeaVM WASM compilation.");
                out.println(" * References all @CleatEntry workflow classes and their");
                out.println(" * generated export wrappers to prevent tree-shaking.");
                out.println(" */");
                out.println("public class WorkflowEntry {");
                out.println();

                // Indirect reference via CleatEntryIndex (preserves export wrappers).
                out.println("    /**");
                out.println("     * Static reference to CleatEntryIndex.WRAPPER_CLASSES");
                out.println("     * prevents TeaVM from tree-shaking the export wrappers.");
                out.println("     */");
                out.println("    @SuppressWarnings(\"unused\")");
                out.println("    private static final Class<?>[] AGGREGATOR_REF =");
                out.println("        cleat.generated.CleatEntryIndex.WRAPPER_CLASSES;");
                out.println();

                // Direct .class references to each workflow class (belt-and-suspenders).
                out.println("    /**");
                out.println("     * Direct references to all classes that contain");
                out.println("     * @CleatEntry methods. Prevents TeaVM from");
                out.println("     * tree-shaking the user's workflow logic.");
                out.println("     */");
                out.println("    @SuppressWarnings(\"unused\")");
                out.println("    private static final Class<?>[] WORKFLOW_CLASSES = new Class<?>[] {");
                for (String fqcn : workflowClasses) {
                    out.print("        ");
                    out.print(fqcn);
                    out.println(".class,");
                }
                out.println("    };");
                out.println();

                // main method for TeaVM reachability analysis root.
                out.println("    /**");
                out.println("     * Main entry point for TeaVM reachability analysis.");
                out.println("     * References all workflow classes to ensure they");
                out.println("     * survive tree-shaking during WASM compilation.");
                out.println("     *");
                out.println("     * @param args unused");
                out.println("     */");
                out.println("    public static void main(String[] args) {");
                out.println("        java.util.Arrays.stream(WORKFLOW_CLASSES).forEach(c -> {");
                out.println("            System.out.println(\"Cleat workflow: \" + c.getName());");
                out.println("        });");
                out.println("    }");
                out.println();

                out.println("    private WorkflowEntry() {}");
                out.println("}");
            }
        } catch (IOException e) {
            processingEnv.getMessager().printMessage(
                Diagnostic.Kind.ERROR,
                "Failed to generate WorkflowEntry: " + e.getMessage(),
            (Element) null);
        }
    }
}
