package com.cleat.saga;

import cleat.HostCalls;
import cleat.CleatEntry;
import cleat.CleatResult;
import cleat.JsonHelper;
import cleat.JsonResult;

import java.util.LinkedHashMap;
import java.util.Map;

/**
 * Money Transfer Saga -- a stress test for cleat's Java SDK under TeaVM/WASM.
 *
 * Implements the classic saga compensation pattern for transferring money
 * between accounts:
 * <ol>
 *   <li>Withdraw from source account</li>
 *   <li>Deposit to destination account</li>
 *   <li>If deposit fails, compensate by reversing the withdrawal</li>
 * </ol>
 *
 * <strong>Stress test targets:</strong>
 * <ul>
 *   <li>Annotation processing ({@code @CleatEntry} on multiple methods)</li>
 *   <li>Manual JSON construction without a proper JSON library</li>
 *   <li>Manual JSON field extraction without {@code java.util.regex.Pattern}</li>
 *   <li>{@code durableDefer} for cleanup registration</li>
 *   <li>{@code setQueryState} / {@code pollCancellation} integration</li>
 *   <li>TeaVM's emulation of {@code StringBuilder}, {@code String.replace},
 *       and {@code String.format}</li>
 *   <li>Error handling and compensation orchestration</li>
 * </ul>
 */
public class MoneyTransfer {

    /**
     * Main money transfer saga entry point.
     * <p>
     * Expected input format (JSON, must be a String because
     * {@link cleat.JsonHelper#parse JsonHelper.parse} only supports String):
     * <pre>
     * {"from":"accountA","to":"accountB","amount":100,"currency":"USD"}
     * </pre>
     *
     * @param h     the {@link HostCalls} instance for durable orchestration
     * @param input the JSON-encoded transfer input string
     * @return the result as an object: {@code {"status":"completed",...}}, not
     *         a JSON string containing JSON. The generated export wrapper
     *         calls {@code JsonHelper.stringify(result)} exactly once on
     *         whatever this method returns, so the return value here must
     *         already be the real object (a {@code Map}), not a String that
     *         is itself JSON text -- stringify would then quote and escape
     *         it, double-encoding the result.
     */
    @CleatEntry(name = "transfer_money")
    public static Map<String, Object> transferMoney(HostCalls h, String input) {
        // ---- Phase 0: Initialize queryable state ----
        h.setQueryState("status", "started");
        h.cleatLog("Money transfer saga started");

        if (input == null || input.equals("{}") || input.isEmpty()) {
            h.setQueryState("status", "failed");
            h.setQueryState("error", "empty input");
            return errorResult("empty input");
        }

        // ---- Phase 1: Parse input (manual JSON field extraction) ----
        // JsonHelper.parse() only supports String.class, so we do our own
        // lightweight extraction. This also stress-tests TeaVM's char/string
        // handling because we avoid java.util.regex.Pattern entirely.
        String fromAccount = extractJsonString(input, "from");
        String toAccount = extractJsonString(input, "to");
        String amountStr = extractJsonNumber(input, "amount");
        String currency = extractJsonString(input, "currency");
        String description = extractJsonString(input, "description");

        if (fromAccount == null || toAccount == null || amountStr == null) {
            h.setQueryState("status", "failed");
            h.setQueryState("error", "missing required fields");
            return errorResult("required fields: from, to, amount");
        }

        if (fromAccount.equals(toAccount)) {
            h.setQueryState("status", "failed");
            h.setQueryState("error", "source and destination must differ");
            return errorResult("source and destination accounts must be different");
        }

        if (currency == null) {
            currency = "USD";
        }
        if (description == null) {
            description = "";
        }

        h.setQueryState("from", fromAccount);
        h.setQueryState("to", toAccount);
        h.setQueryState("amount", amountStr);
        h.setQueryState("currency", currency);

        // ---- Phase 2: Register deferred cleanup ----
        // durableDefer registers a deferred cleanup description with the host.
        // Note: The callback logic is a string description -- not executable
        // code. The host uses this description to coordinate cleanup if the
        // workflow fails or is cancelled.
        CleatResult<String> deferResult = h.cleatDefer(
            "release_funds:" + fromAccount + ":" + amountStr + ":" + currency);
        if (deferResult.isErr()) {
            h.cleatLog("Warning: durableDefer failed: " + deferResult.getError());
        } else {
            h.cleatLog("Deferred cleanup registered: " + deferResult.getValue());
        }

        // ---- Phase 3: Step 1 - Withdraw from source ----
        String withdrawRef = null;
        {
            h.setQueryState("phase", "withdraw");
            String withdrawReq = buildJson(
                "account", fromAccount,
                "amount", amountStr,
                "currency", currency,
                "description", description);

            h.cleatLog("Step 1/2: Withdrawing " + amountStr + " " + currency + " from " + fromAccount);

            CleatResult<String> withdrawResult =
                h.cleatCall("accounts", "Withdraw", withdrawReq);

            if (withdrawResult.isErr()) {
                h.setQueryState("status", "failed");
                h.setQueryState("phase", "failed:withdraw");
                h.setQueryState("error", "withdrawal failed: " + withdrawResult.getError());
                h.cleatLog("Step 1 failed: " + withdrawResult.getError());
                return errorResult("withdrawal failed: " + withdrawResult.getError());
            }

            withdrawRef = withdrawResult.getValue();
            h.setQueryState("withdraw_ref", withdrawRef);
            h.setQueryState("status", "withdrawn");
            h.cleatLog("Step 1 succeeded: ref=" + withdrawRef);
        }

        // ---- Phase 4: Check for cancellation after withdrawal ----
        {
            CleatResult<Boolean> cancelCheck = h.pollCancellation();
            if (cancelCheck.isOk() && cancelCheck.getValue() != null && cancelCheck.getValue()) {
                h.cleatLog("Cancellation detected after withdrawal, compensating...");

                // Compensate: deposit the funds back to the source account
                String compensationReq = buildJson(
                    "account", fromAccount,
                    "amount", amountStr,
                    "currency", currency,
                    "reason", "cancelled_after_withdraw",
                    "reference", "cancel-" + withdrawRef);

                CleatResult<String> compResult =
                    h.cleatCall("accounts", "Deposit", compensationReq);

                h.setQueryState("status", "cancelled");
                h.setQueryState("compensated", "true");
                if (compResult.isErr()) {
                    h.cleatLog("CRITICAL: Compensation also failed: " + compResult.getError());
                    // The saga is in an inconsistent state! Log it.
                    h.setQueryState("compensation_error",
                        "compensation failed: " + compResult.getError());
                    return errorResult("cancelled but compensation failed: "
                        + compResult.getError());
                }

                h.cleatLog("Compensation succeeded, funds returned to " + fromAccount);
                return resultObject(
                    "status", "cancelled",
                    "detail", "withdrawal reversed",
                    "from", fromAccount,
                    "amount", amountNumber(amountStr),
                    "currency", currency);
            }
        }

        // ---- Phase 5: Step 2 - Deposit to destination ----
        String depositRef = null;
        {
            h.setQueryState("phase", "deposit");
            String depositReq = buildJson(
                "account", toAccount,
                "amount", amountStr,
                "currency", currency,
                "reference", fromAccount + "_to_" + toAccount,
                "description", description);

            h.cleatLog("Step 2/2: Depositing " + amountStr + " " + currency + " to " + toAccount);

            CleatResult<String> depositResult =
                h.cleatCall("accounts", "Deposit", depositReq);

            if (depositResult.isErr()) {
                // SAGA COMPENSATION: Reverse the withdrawal by depositing
                // back to the source account. This is the core saga pattern.
                h.cleatLog("Step 2 failed, initiating compensation: "
                    + depositResult.getError());
                h.setQueryState("phase", "compensating");

                String compensateReq = buildJson(
                    "account", fromAccount,
                    "amount", amountStr,
                    "currency", currency,
                    "reason", "deposit_failed",
                    "reference", "compensate-" + withdrawRef);

                CleatResult<String> compensateResult =
                    h.cleatCall("accounts", "Deposit", compensateReq);

                if (compensateResult.isErr()) {
                    // Double failure -- the saga is in an inconsistent state.
                    // The funds were withdrawn from the source but not deposited
                    // to the destination AND the compensation to return the
                    // funds also failed.
                    h.cleatLog("CRITICAL: Double failure -- withdrawal not compensated: "
                        + compensateResult.getError());
                    h.setQueryState("status", "inconsistent");
                    h.setQueryState("error",
                        "deposit failed and compensation failed");
                    h.setQueryState("deposit_error", depositResult.getError());
                    h.setQueryState("compensation_error", compensateResult.getError());

                    return errorResult("INCONSISTENT STATE: deposit failed ("
                        + depositResult.getError()
                        + ") and compensation also failed ("
                        + compensateResult.getError() + ")");
                }

                // Compensation succeeded -- saga is consistent.
                h.cleatLog("Compensation succeeded, funds returned to " + fromAccount);
                h.setQueryState("status", "compensated");
                h.setQueryState("error", "deposit failed: " + depositResult.getError());
                h.setQueryState("compensated", "true");
                h.setQueryState("compensated_at", "after_deposit_failure");

                return resultObject(
                    "status", "compensated",
                    "error", "deposit failed: " + depositResult.getError(),
                    "from", fromAccount,
                    "to", toAccount,
                    "amount", amountNumber(amountStr),
                    "currency", currency,
                    "detail", "withdrawal reversed");
            }

            depositRef = depositResult.getValue();
            h.setQueryState("deposit_ref", depositRef);
            h.cleatLog("Step 2 succeeded: ref=" + depositRef);
        }

        // ---- Phase 6: Success ----
        h.setQueryState("status", "completed");
        h.setQueryState("phase", "done");
        h.cleatLog("Transfer completed: " + amountStr + " " + currency
            + " from " + fromAccount + " to " + toAccount);

        // withdrawRef/depositRef are themselves JSON text returned by the host
        // call (e.g. {"ref":"wd_abc123","status":"completed"}). Parse them
        // into objects so they nest as withdraw_ref/deposit_ref *objects*
        // below, rather than being embedded as an escaped JSON-in-a-string.
        Map<String, Object> withdrawRefObj = JsonHelper.parseObject(withdrawRef);
        Map<String, Object> depositRefObj = JsonHelper.parseObject(depositRef);

        return resultObject(
            "status", "completed",
            "from_account", fromAccount,
            "to_account", toAccount,
            "amount", amountNumber(amountStr),
            "currency", currency,
            "withdraw_ref", withdrawRefObj,
            "deposit_ref", depositRefObj,
            "description", description);
    }

    /**
     * Get the current status of a transfer.
     * <p>
     * This entry point demonstrates a query workflow that returns
     * information about the saga's current state. Note that cleat's
     * queryable state is written via {@code setQueryState} during the
     * main workflow; this method provides a secondary entry point.
     *
     * @param h     the {@link HostCalls} instance
     * @param input the JSON input (ignored in this simple example)
     * @return a status object (not a JSON string containing JSON -- see
     *         {@link #transferMoney(HostCalls, String)})
     */
    /** Sink for the spin loop, so the JIT and TeaVM cannot delete it. */
    private static long spinSink = 0;

    /**
     * A runaway workflow with cleanup outstanding.
     *
     * <p>For IMPROVEMENT-PLAN 3.35 phase 4: a workflow the HOST kills never
     * reaches the generated wrapper's drain, so the only thing that can run its
     * defers is the host calling __cleat_run_deferred. This entry point exists
     * to be killed.
     *
     * <p>Java is worth measuring separately from the other guests rather than
     * assuming it behaves the same. A TeaVM module initialises a whole runtime
     * through _start -- shadow stack, fiber system, thread-local globals -- and
     * whether a second export can still be called after the fence interrupts it
     * is a property of that runtime, not of wasmtime.
     */
    @CleatEntry(name = "spin_forever")
    public static Map<String, Object> spinForever(HostCalls h, String input) {
        h.deferFunc(() -> h.cleatCall(
            "inventory", "the_fenced_workflows_defer", "{}"));

        // Not `while (true)`: a provably infinite loop with a dead tail is
        // unreachable code. Reading the sink keeps the loop.
        while (spinSink >= 0) {
            spinSink += 1;
        }
        return resultObject("unreachable", Boolean.TRUE);
    }

    /**
     * Two defers, then one call of the workflow's own.
     *
     * <p>The Java counterpart of {@code testdata/deferfunc}'s {@code DeferOrder},
     * and it exists for one test: a DEFER SEGMENT run on this entry point must
     * record the two cleanup calls and NOT the body's.
     *
     * <p>That is the end-to-end half of IMPROVEMENT-PLAN 3.105. The SDK half --
     * {@code Memory.throwIfStopped} on every host call that can be refused --
     * was checked by unit tests on both sides of the boundary, but a guest that
     * decodes the sentinel and a host that emits it are two green half-tests
     * and no working feature until something crosses. This is the thing that
     * crosses.
     *
     * <p>The order is load-bearing and so is the body call's position. Both
     * defers are registered before the body calls anything, so a stop that
     * arrives at the body's call has a full defer table behind it -- which is
     * the case 3.81 measured going wrong, where the drain ran with its calls
     * refused and CONSUMED the cleanup rather than performing it. If the body
     * called first, an empty table would pass a test that proves nothing.
     *
     * <p>Cleanup operations are named rather than numbered because LIFO is the
     * assertion: "second" must reach the host before "first".
     */
    @CleatEntry(name = "defer_order")
    public static Map<String, Object> deferOrder(HostCalls h, String input) {
        h.deferFunc(() -> h.cleatCall("cleanup", "first", "{}"));
        h.deferFunc(() -> h.cleatCall("cleanup", "second", "{}"));

        // In a defer segment this throws SuspendSignal from inside cleatCall,
        // so nothing below runs and the generated wrapper returns
        // SUSPEND_SENTINEL without draining -- leaving the table for the host.
        // In an ordinary segment it is an ordinary call and everything below
        // runs, which is the control the test needs.
        h.cleatCall("work", "body", "{}");
        return resultObject("status", "ok");
    }

    /**
     * Marker carried by a refused defer registration. The Go test treats it as
     * PRECONDITION FAILED (UNMEASURED), never as a departure from the rule.
     */
    static final String DEFER_SUSPENSION_SETUP = "defer-suspension-rule setup:";

    private static void mustCall(HostCalls h, String service, String op) {
        CleatResult<String> r = h.cleatCall(service, op, "{}");
        if (r.isErr()) {
            throw new RuntimeException(service + "/" + op + ": " + r.getError());
        }
    }

    private static void mustDefer(HostCalls h, String which, Runnable body) {
        CleatResult<String> r = h.deferFunc(body);
        if (r.isErr()) {
            throw new RuntimeException(DEFER_SUSPENSION_SETUP + " deferFunc(" + which + ") refused: " + r.getError());
        }
    }

    /**
     * The defer-suspension rule's fixture (ABI.md 2.10c, cleat#4183): OLDER
     * calls cleanup/older; NEWER calls cleanup/newer_before, sleeps 60000 ms,
     * then calls cleanup/newer_after. Every call is checked. A refused call
     * already throws SuspendSignal from inside cleatCall. cleatSleepMs is the
     * one call with nothing to check: it throws SuspendSignal when the host
     * suspends and otherwise returns false, so its effect is read from the
     * suspension's Reason and from G1's ops lacking newer_after.
     */
    private static void registerDeferSuspensionDefers(HostCalls h) {
        mustDefer(h, "OLDER", () -> mustCall(h, "cleanup", "older"));
        mustDefer(h, "NEWER", () -> {
            mustCall(h, "cleanup", "newer_before");
            h.cleatSleepMs(60000);
            mustCall(h, "cleanup", "newer_after");
        });
    }

    @CleatEntry(name = "defer_suspends_in_drain")
    public static Map<String, Object> deferSuspendsInDrain(HostCalls h, String input) {
        registerDeferSuspensionDefers(h);
        mustCall(h, "work", "body");
        return resultObject("result", "done");
    }

    /** The same fixture, but the body throws a TerminalError after its call. Nothing catches it. */
    @CleatEntry(name = "defer_suspends_in_drain_after_terminal_error")
    public static Map<String, Object> deferSuspendsInDrainAfterTerminalError(HostCalls h, String input) {
        registerDeferSuspensionDefers(h);
        mustCall(h, "work", "body");
        throw new cleat.TerminalError("defer-suspension-rule: terminal");
    }

    /** The same fixture, but the body throws a RuntimeException after its call. Nothing catches it. */
    @CleatEntry(name = "defer_suspends_in_drain_after_exception")
    public static Map<String, Object> deferSuspendsInDrainAfterException(HostCalls h, String input) {
        registerDeferSuspensionDefers(h);
        mustCall(h, "work", "body");
        throw new RuntimeException("defer-suspension-rule: exception");
    }

    /**
     * Register an update handler and dispatch once.
     *
     * <p>The guest of {@code TestJavaUpdateHandlerRoundTrip} (cleat#4533). No other Java entry
     * point registers an update handler, so nothing ran a Java guest's handler against the
     * real engine, and cleat#4524 (the {@code completeUpdate} argument order) shipped with only
     * a Java test of the ordering itself: the import cannot be called off a WASM guest.
     *
     * <p>The handler's answer is a fixed object so the test can read it back from the caller's
     * promise. {@code dispatchUpdates()} is called by hand because this entry makes no other
     * host call that is a dispatch point; a real workflow reaches one at its first call, sleep
     * or wait.
     */
    @CleatEntry(name = "claim_update")
    public static Map<String, Object> claimUpdate(HostCalls h, String input) {
        h.registerUpdateHandler("claim", payload -> JsonResult.raw("{\"claimed\":true}"), null);
        h.dispatchUpdates();
        return resultObject("status", "done");
    }

    /** Counts the updates the handler of {@link #updateDuringWaitForEvent} applied. Static: one segment is one instance, and a replay re-applies. */
    private static int bumpsApplied = 0;

    /**
     * Register an update handler, wait for an external event, dispatch once more.
     *
     * <p>The guest of {@code TestJavaWaitForEventHandlesAnUpdateAtItsOwnWake} (cleat#4539, the Java half). It mirrors
     * {@code testdata/updatewaitforevent/main.go}, mode {@code ""}: a claim-shaped plugin function {@code claimplug/claim} and the
     * signal {@code __evt:claim}, with a 60 s budget. The dispatch after the wait is what lets the test tell an update handled at its
     * own wake from one handled when the wait returns.
     */
    @CleatEntry(name = "UpdateDuringWaitForEvent")
    public static Map<String, Object> updateDuringWaitForEvent(HostCalls h, String input) {
        h.registerUpdateHandler("bump", payload -> JsonResult.raw("{\"n\":" + (++bumpsApplied) + "}"), null);
        CleatResult<String> r = h.waitForEventMs("claimplug", "claim", "{}", new String[] {"__evt:claim"}, 60_000);
        h.dispatchUpdates();
        return resultObject("n", bumpsApplied, "event", r.isErr() ? "" : r.getValue(), "failed", r.isErr());
    }

    @CleatEntry(name = "get_transfer_status")
    public static Map<String, Object> getTransferStatus(HostCalls h, String input) {
        // This entry point demonstrates a read-only workflow.
        // It does not set any queryable state but returns a static response.
        // In a real implementation, this would look up state from the host.
        h.cleatLog("getTransferStatus called with input: " + input);
        return resultObject(
            "note", "Status is tracked via setQueryState during transfer_money. "
                + "Queryable state is host-side only.",
            "version", 1);
    }

    // ========================================================================
    // JSON helpers (no dependency on java.util.regex or external libraries)
    // ========================================================================

    /**
     * Extract a quoted JSON string field value without using regex.
     *
     * @param json  the JSON string
     * @param field the field name
     * @return the field's string value (unescaped), or null if not found
     */
    static String extractJsonString(String json, String field) {
        if (json == null || field == null) {
            return null;
        }
        String key = "\"" + field + "\":";
        int idx = json.indexOf(key);
        if (idx < 0) {
            return null;
        }
        int start = idx + key.length();
        // Skip whitespace
        while (start < json.length() && json.charAt(start) <= ' ') {
            start++;
        }
        if (start >= json.length()) {
            return null;
        }
        char first = json.charAt(start);
        if (first != '"') {
            return null; // Not a string value
        }
        start++; // Skip opening quote
        StringBuilder sb = new StringBuilder();
        for (int i = start; i < json.length(); i++) {
            char c = json.charAt(i);
            if (c == '\\') {
                // Handle escape sequences
                i++;
                if (i >= json.length()) {
                    break;
                }
                char next = json.charAt(i);
                switch (next) {
                    case '"':  sb.append('"');  break;
                    case '\\': sb.append('\\'); break;
                    case '/':  sb.append('/');  break;
                    case 'b':  sb.append('\b'); break;
                    case 'f':  sb.append('\f'); break;
                    case 'n':  sb.append('\n'); break;
                    case 'r':  sb.append('\r'); break;
                    case 't':  sb.append('\t'); break;
                    case 'u':
                        // Unicode escape: \\uXXXX
                        if (i + 4 < json.length()) {
                            String hex = json.substring(i + 1, i + 5);
                            try {
                                sb.append((char) Integer.parseInt(hex, 16));
                                i += 4;
                            } catch (NumberFormatException e) {
                                sb.append('?');
                                i += 4;
                            }
                        }
                        break;
                    default:
                        sb.append(next);
                        break;
                }
            } else if (c == '"') {
                break; // End of string
            } else {
                sb.append(c);
            }
        }
        return sb.toString();
    }

    /**
     * Extract a JSON number field value without using regex.
     *
     * @param json  the JSON string
     * @param field the field name
     * @return the field's number value as a string, or null if not found
     */
    static String extractJsonNumber(String json, String field) {
        if (json == null || field == null) {
            return null;
        }
        String key = "\"" + field + "\":";
        int idx = json.indexOf(key);
        if (idx < 0) {
            return null;
        }
        int start = idx + key.length();
        // Skip whitespace
        while (start < json.length() && json.charAt(start) <= ' ') {
            start++;
        }
        if (start >= json.length()) {
            return null;
        }
        char first = json.charAt(start);
        if (first == '"') {
            // Number might be quoted as a string
            start++;
            StringBuilder sb = new StringBuilder();
            for (int i = start; i < json.length(); i++) {
                char c = json.charAt(i);
                if (c == '"') break;
                sb.append(c);
            }
            String val = sb.toString().trim();
            return val.isEmpty() ? null : val;
        }
        if (first == '-' || first == '+' || (first >= '0' && first <= '9')) {
            StringBuilder sb = new StringBuilder();
            for (int i = start; i < json.length(); i++) {
                char c = json.charAt(i);
                if ((c >= '0' && c <= '9') || c == '.' || c == '-'
                    || c == '+' || c == 'e' || c == 'E') {
                    sb.append(c);
                } else {
                    break;
                }
            }
            String val = sb.toString().trim();
            return val.isEmpty() ? null : val;
        }
        return null;
    }

    /**
     * Build a simple flat JSON object from alternating key-value pairs.
     * Values are automatically quoted if they are not numeric or boolean.
     */
    static String buildJson(String... pairs) {
        StringBuilder sb = new StringBuilder("{");
        boolean first = true;
        for (int i = 0; i < pairs.length; i += 2) {
            if (!first) {
                sb.append(",");
            }
            first = false;
            String key = pairs[i];
            String value = (i + 1 < pairs.length) ? pairs[i + 1] : "";
            sb.append('"').append(escapeJSON(key)).append('"').append(':');
            if (isJsonNumber(value) || value.equals("true") || value.equals("false")
                || value.equals("null")) {
                sb.append(value);
            } else {
                sb.append('"').append(escapeJSON(value)).append('"');
            }
        }
        sb.append("}");
        return sb.toString();
    }

    /**
     * Build a workflow-return object as a {@link Map} from alternating
     * key/value pairs, values being anything {@code JsonHelper.stringify} can
     * serialize (a {@link String}, a nested {@code Map} such as the parsed
     * result of a host call, a {@link Number}, etc).
     * <p>
     * This is the return-value counterpart to {@link #buildJson}: it produces
     * the object itself rather than JSON text, so the generated export
     * wrapper's single {@code JsonHelper.stringify(result)} call is the only
     * place the object gets encoded. Encoding a value here (e.g. quoting a
     * nested host-call response as a string) would reintroduce the
     * double-encoding this method exists to avoid.
     */

    /**
     * Parse the amount into a JSON *number*, not a string.
     *
     * extractJsonNumber returns the raw text, and putting that String into the
     * result map serialised it as "100" rather than 100 -- a JSON string where
     * the input had a number. That silently changes the type a consumer sees,
     * and it slipped through because the shape assertion only checked the field
     * was present.
     *
     * Long when the value is integral so amounts do not gain a spurious ".0",
     * Double otherwise. Falls back to the raw text if it is not numeric at all,
     * which cannot normally happen because extractJsonNumber has already
     * matched a number -- but returning null here would drop the field.
     */
    static Object amountNumber(String raw) {
        if (raw == null) {
            return null;
        }
        try {
            if (raw.indexOf('.') < 0 && raw.indexOf('e') < 0 && raw.indexOf('E') < 0) {
                return Long.valueOf(raw);
            }
            return Double.valueOf(raw);
        } catch (NumberFormatException e) {
            return raw;
        }
    }

    static Map<String, Object> resultObject(Object... pairs) {
        Map<String, Object> map = new LinkedHashMap<>();
        for (int i = 0; i + 1 < pairs.length; i += 2) {
            map.put((String) pairs[i], pairs[i + 1]);
        }
        return map;
    }

    /**
     * Build a {@code {"error": "<message>"}} result object. Counterpart to
     * {@link JsonHelper#errorJson(String)}, which returns JSON text for use
     * inside the generated export wrapper's catch blocks; this returns the
     * object itself for use as a workflow return value.
     */
    static Map<String, Object> errorResult(String message) {
        return resultObject("error", message);
    }

    /**
     * Check if a string looks like a JSON number.
     */
    private static boolean isJsonNumber(String s) {
        if (s == null || s.isEmpty()) {
            return false;
        }
        int i = 0;
        if (s.charAt(i) == '-' || s.charAt(i) == '+') {
            i++;
        }
        if (i >= s.length()) {
            return false;
        }
        boolean hasDigit = false;
        while (i < s.length() && s.charAt(i) >= '0' && s.charAt(i) <= '9') {
            hasDigit = true;
            i++;
        }
        if (i < s.length() && s.charAt(i) == '.') {
            i++;
            while (i < s.length() && s.charAt(i) >= '0' && s.charAt(i) <= '9') {
                hasDigit = true;
                i++;
            }
        }
        if (hasDigit && i < s.length() && (s.charAt(i) == 'e' || s.charAt(i) == 'E')) {
            i++;
            if (i < s.length() && (s.charAt(i) == '-' || s.charAt(i) == '+')) {
                i++;
            }
            while (i < s.length() && s.charAt(i) >= '0' && s.charAt(i) <= '9') {
                i++;
            }
        }
        return hasDigit && i == s.length();
    }

    /**
     * Escape a string for safe embedding in a JSON string value.
     * Does NOT use java.util.regex.Pattern -- char-by-char iteration.
     *
     * Note: This method uses String.replace() for simplicity in the
     * multi-replacement case. Under TeaVM/WASM, String.replace(CharSequence,
     * CharSequence) may compile to Pattern.compile internally, which would
     * fail if TeaVM doesn't support java.util.regex. If the build fails,
     * this is a likely culprit.
     */
    static String escapeJSON(String s) {
        if (s == null) {
            return "null";
        }
        // Manual char-by-char escape -- NO use of String.replace() to
        // avoid any dependency on java.util.regex.Pattern.
        StringBuilder sb = new StringBuilder(s.length() + 16);
        for (int i = 0; i < s.length(); i++) {
            char c = s.charAt(i);
            switch (c) {
                case '"':  sb.append("\\\""); break;
                case '\\': sb.append("\\\\"); break;
                case '\b': sb.append("\\b");  break;
                case '\f': sb.append("\\f");  break;
                case '\n': sb.append("\\n");  break;
                case '\r': sb.append("\\r");  break;
                case '\t': sb.append("\\t");  break;
                default:
                    if (c < 0x20) {
                        sb.append("\\u");
                        sb.append(hexDigit((c >> 12) & 0xF));
                        sb.append(hexDigit((c >> 8) & 0xF));
                        sb.append(hexDigit((c >> 4) & 0xF));
                        sb.append(hexDigit(c & 0xF));
                    } else {
                        sb.append(c);
                    }
                    break;
            }
        }
        return sb.toString();
    }

    /**
     * Convert a nibble (0-15) to its hex digit character.
     */
    private static char hexDigit(int nibble) {
        if (nibble < 10) {
            return (char) ('0' + nibble);
        }
        return (char) ('a' + nibble - 10);
    }
}
