package cleat;

import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;

/**
 * Mock implementation of the cleat HostCalls API for testing workflows
 * without WASM compilation or a running cleat host.
 *
 * <p>Every host call is recorded for later assertion. Pre-programmed
 * responses are returned when stubs are registered via the {@code register*}
 * methods.
 *
 * <p><strong>Design principle:</strong> Keeps the API simple and explicit.
 * TeaVM limits reflection, so this class avoids dynamic proxies and
 * reflective dispatch.
 *
 * <h2>Test Runner Pattern</h2>
 *
 * <pre>{@code
 * import cleat.TestHostCalls;
 * import cleat.TestHostCalls.CallRecord;
 * import static org.junit.jupiter.api.Assertions.*;
 *
 * class MyWorkflowTest {
 *     &#064;Test
 *     void testPlaceOrder() {
 *         TestHostCalls host = new TestHostCalls();
 *
 *         // Stub external service calls
 *         host.registerCallStub("inventory", "Reserve",
 *             "{\"reservationID\":\"r1\",\"totalCents\":5000}");
 *         host.registerCallStub("payments", "Charge",
 *             "{\"chargeID\":\"c1\"}");
 *
 *         // Run workflow
 *         String input = "{\"userID\":\"u1\",\"items\":[{\"sku\":\"s1\",\"qty\":2}]}";
 *         String result = placeOrderWorkflow(host, input);
 *
 *         // Assert
 *         assertTrue(host.assertCalled("inventory", "Reserve"));
 *         assertTrue(host.assertCalled("payments", "Charge"));
 *         assertFalse(host.assertCalled("shipping", "CreateShipment"));
 *     }
 * }
 * }</pre>
 *
 * <p>Mirrors Go {@code durabletest.TestEnv} at
 * durable/durabletest/durabletest.go and follows the same patterns as the
 * Rust {@code MockHostCalls} and AssemblyScript {@code MockHostCalls}.
 *
 * @see HostCalls
 */
public class TestHostCalls {

    // ========================================================================
    // Internal types
    // ========================================================================

    /**
     * A single recorded call through the test environment.
     */
    public static class CallRecord {
        /** The service name that was called. */
        public final String service;
        /** The operation name that was called. */
        public final String operation;
        /** The request JSON string. */
        public final String request;
        /** The response JSON string (empty on error). */
        public final String response;
        /** The error message (null on success). */
        public final String error;

        CallRecord(String service, String operation, String request,
                   String response, String error) {
            this.service = service;
            this.operation = operation;
            this.request = request;
            this.response = response;
            this.error = error;
        }
    }

    /** Internal stub entry for pre-configured call responses. */
    private static class CallStub {
        final String service;
        final String operation;
        final String response;
        final String error;
        final Integer code;
        final int consumeCount;

        CallStub(String service, String operation, String response,
                 String error, int consumeCount) {
            this(service, operation, response, error, null, consumeCount);
        }

        CallStub(String service, String operation, String response,
                 String error, Integer code, int consumeCount) {
            this.service = service;
            this.operation = operation;
            this.response = response;
            this.error = error;
            this.code = code;
            this.consumeCount = consumeCount;
        }
    }

    /** Internal record for a pending signal. */
    private static class PendingSignal {
        final String name;
        final String payload;

        PendingSignal(String name, String payload) {
            this.name = name;
            this.payload = payload;
        }
    }

    /** Internal record for a child workflow stub. */
    private static class ChildWorkflowStub {
        final String result;
        final String error;

        ChildWorkflowStub(String result, String error) {
            this.result = result;
            this.error = error;
        }
    }

    /** Internal record for a plugin call stub. */
    private static class PluginCallStub {
        final String pluginName;
        final String functionName;
        final String result;
        final String error;

        PluginCallStub(String pluginName, String functionName,
                       String result, String error) {
            this.pluginName = pluginName;
            this.functionName = functionName;
            this.result = result;
            this.error = error;
        }
    }

    // ========================================================================
    // State
    // ========================================================================

    // Call recording
    private final List<CallRecord> callHistory = new ArrayList<>();

    // Stubs
    private final List<CallStub> callStubs = new ArrayList<>();
    private final Map<String, ChildWorkflowStub> childWorkflowStubs = new HashMap<>();
    private final Map<String, String> childResults = new HashMap<>();
    private final Map<String, String> childErrors = new HashMap<>();
    private final List<PluginCallStub> pluginCallStubs = new ArrayList<>();

    // Signals
    private final List<PendingSignal> pendingSignals = new ArrayList<>();
    private final List<String> sentSignals = new ArrayList<>();

    // Promises
    private final Map<String, String> promises = new HashMap<>(); // promiseID -> status

    // Promise results/errors
    private final Map<String, String> promiseResults = new HashMap<>();
    private final Map<String, String> promiseErrors = new HashMap<>();

    // State
    private final Map<String, String> queryState = new HashMap<>();
    private final Map<String, String> workflowState = new HashMap<>();

    // Scope
    private String scopePrefix = "";

    // Time
    private long nowMs = 1704067200000L; // 2024-01-01T00:00:00Z

    // Version
    private int versionVal = 1;
    private int minVersionVal = 1;

    // Random
    private long[] randomSeq = new long[0];
    private int randomIdx = 0;

    // Counters
    private long deferCounter = 0;
    private long childRunIdCounter = 0;
    private long signalReplyCorrIdCounter = 0;

    // Cancellation
    private boolean cancelled = false;
    private String cancelReason = "";
    private boolean interruptRequested = false;

    // Retry simulation
    private int retrySimCount = 0;
    private final Map<String, Integer> retrySimAttempts = new HashMap<>();

    // Signal reply channels

    // Metadata
    private String workflowId = "test-workflow";
    private String runId = "test-run-001";
    boolean continueAsNewCalled = false;

    // ========================================================================
    // HostCalls API methods
    // ========================================================================

    /**
     * Make a recorded API call to an external service.
     * Returns a pre-programmed stub response if one is registered.
     */
    public CleatResult<String> cleatCall(String service, String operation, String requestJSON) {
        // Retry simulation
        if (retrySimCount > 0) {
            String key = service + "/" + operation;
            int attempt = retrySimAttempts.getOrDefault(key, 0);
            if (attempt < retrySimCount) {
                retrySimAttempts.put(key, attempt + 1);
                String errMsg = "simulated transient failure for " + key
                    + " (attempt " + (attempt + 1) + "/" + retrySimCount + ")";
                callHistory.add(new CallRecord(service, operation, requestJSON, "", errMsg));
                return CleatResult.err(errMsg);
            }
        }

        // Find matching stub
        for (int i = 0; i < callStubs.size(); i++) {
            CallStub stub = callStubs.get(i);
            if (stub.service.equals(service) && stub.operation.equals(operation)) {
                callStubs.remove(i);
                String resp = stub.response;
                String err = stub.error;
                callHistory.add(new CallRecord(service, operation, requestJSON, resp, err));
                if (err != null) {
                    return stub.code != null ? CleatResult.err(err, stub.code) : CleatResult.err(err);
                }
                return CleatResult.ok(resp);
            }
        }

        // No stub registered
        String errMsg = "no stub registered for " + service + "." + operation;
        callHistory.add(new CallRecord(service, operation, requestJSON, "", errMsg));
        return CleatResult.err(errMsg);
    }

    /**
     * Make a recorded call with a retry policy, with the request text taken as
     * given. The double has no retry loop: it answers from the same stubs as
     * {@link #cleatCall(String, String, String)}.
     */
    public CleatResult<String> cleatCallWithRetry(
            String service, String operation, String requestJSON, HostCalls.RetryPolicy policy) {
        return cleatCall(service, operation, requestJSON);
    }

    /**
     * Simulate workflow suspension for a duration.
     * Advances the simulated clock.
     */
    public boolean cleatSleep(long durationMs) {
        nowMs += durationMs;
        return false; // In mock mode, never suspend
    }

    /**
     * Get the current simulated wall-clock time.
     */
    public long now() {
        return nowMs;
    }

    /**
     * Get a deterministic random value from the pre-configured sequence.
     */
    public long random() {
        if (randomIdx < randomSeq.length) {
            return randomSeq[randomIdx++];
        }
        return 0;
    }

    /**
     * Log a message (no-op in test mode).
     */
    public void cleatLog(String message) {
        // No-op for testing
    }

    /**
     * Get the configured workflow definition version.
     */
    public int version() {
        return versionVal;
    }

    /**
     * Get the configured minimum supported version.
     */
    public int minVersion() {
        return minVersionVal;
    }

    /**
     * Register a deferred cleanup action.
     */
    public CleatResult<String> cleatDefer(String description) {
        deferCounter++;
        String deferId = "defer-" + deferCounter;
        return CleatResult.ok(deferId);
    }

    /**
     * Check whether cancellation has been requested.
     */
    public CleatResult<Boolean> pollCancellation() {
        return CleatResult.ok(cancelled);
    }

    /**
     * Check whether cancellation has been requested, and why. The reason is the
     * one given to {@link #setCancelled(boolean, String)}; {@code ""} when not
     * cancelled.
     */
    public CleatResult<HostCalls.Cancellation> pollCancellationWithReason() {
        return CleatResult.ok(new HostCalls.Cancellation(cancelled, cancelled ? cancelReason : ""));
    }

    /**
     * Whether an interrupt has been requested; see
     * {@link #setInterruptRequested(boolean)}.
     */
    public boolean interruptRequested() {
        return interruptRequested;
    }

    /**
     * Poll for a specific pending signal (non-blocking).
     */
    public CleatResult<String> pollSignal(String signalName) {
        for (int i = 0; i < pendingSignals.size(); i++) {
            PendingSignal sig = pendingSignals.get(i);
            if (sig.name.equals(signalName)) {
                pendingSignals.remove(i);
                return CleatResult.ok(sig.payload);
            }
        }
        return CleatResult.err("signal not found: " + signalName);
    }

    /**
     * Simulate continue-as-new.
     */
    public CleatResult<Void> continueAsNew(String newInputJSON) {
        this.continueAsNewCalled = true;
        return CleatResult.ok(null);
    }

    /**
     * Start a child workflow instance.
     */
    public CleatResult<String> childWorkflow(String name, String inputJSON) {
        childRunIdCounter++;
        String runId = "child-" + name + "-" + childRunIdCounter;

        // Check for a child workflow stub
        ChildWorkflowStub stub = childWorkflowStubs.get(name);
        if (stub != null) {
            if (stub.error != null) {
                childErrors.put(runId, stub.error);
            } else {
                childResults.put(runId, stub.result);
            }
        } else {
            // Default: auto-complete with empty result
            childResults.put(runId, "{\"status\":\"completed\"}");
        }

        return CleatResult.ok(runId);
    }

    /**
     * Wait for a child workflow to complete.
     */
    public CleatResult<String> awaitChild(String runID) {
        String err = childErrors.get(runID);
        if (err != null) {
            return CleatResult.err(err);
        }
        String result = childResults.get(runID);
        if (result != null) {
            return CleatResult.ok(result);
        }
        return CleatResult.ok("{\"status\":\"completed\"}");
    }

    /**
     * Wait for one or more external signals with a timeout.
     */
    public CleatResult<HostCalls.AwaitSignalsResult> awaitSignals(
            String[] signalNames, long timeoutMs) {
        for (int i = 0; i < pendingSignals.size(); i++) {
            PendingSignal sig = pendingSignals.get(i);
            if (contains(signalNames, sig.name)) {
                pendingSignals.remove(i);
                // Strip the reply envelope so the receiver sees the payload as
                // sent and gets the address separately. IMPROVEMENT-PLAN 3.220.
                String replyTo = "";
                String payload = sig.payload;
                String[] unwrapped = SignalEnvelope.decode(payload);
                if (unwrapped != null) {
                    replyTo = unwrapped[0];
                    payload = unwrapped[1];
                }
                return CleatResult.ok(
                    new HostCalls.AwaitSignalsResult(sig.name, payload, false, replyTo));
            }
        }

        // No matching signal — return timeout
        if (timeoutMs > 0) {
            nowMs += timeoutMs;
        }
        return CleatResult.ok(
            new HostCalls.AwaitSignalsResult("", "", true));
    }

    /**
     * Set a key-value pair in query state.
     */
    public void setQueryState(String key, String value) {
        queryState.put(scopedKey(key), value);
    }

    /**
     * Get a key-value pair from query state.
     */
    public CleatResult<String> getQueryState(String key) {
        String val = queryState.get(key);
        if (val != null) {
            return CleatResult.ok(val);
        }
        return CleatResult.err("query state key not found: " + key);
    }

    /**
     * Create a new cleat promise.
     */
    public CleatResult<String> createPromise(String name) {
        deferCounter++;
        String promiseId = "prom-" + name + "-" + deferCounter;
        promises.put(promiseId, "pending");
        return CleatResult.ok(promiseId);
    }

    /**
     * Wait for a cleat promise to resolve.
     */
    public CleatResult<HostCalls.AwaitPromiseResult> awaitPromise(
            String id, long timeoutMs) {
        String status = promises.get(id);
        if (status == null) {
            return CleatResult.err("promise not found: " + id);
        }

        if ("resolved".equals(status)) {
            String val = promiseResults.getOrDefault(id, "");
            return CleatResult.ok(new HostCalls.AwaitPromiseResult(val, false));
        }

        if ("rejected".equals(status)) {
            String err = promiseErrors.getOrDefault(id, "rejected");
            return CleatResult.err(err);
        }

        // Pending — advance time to simulate timeout
        nowMs += timeoutMs;
        return CleatResult.ok(new HostCalls.AwaitPromiseResult("", true));
    }

    /**
     * Register an update handler.
     */
    public void registerUpdateHandler(String name) {
        // No-op in mock mode — we just acknowledge it was called
    }

    // ------------------------------------------------------------------
    // Workflow updates
    //
    // The queue the engine keeps in workflow_update_requests, so a test can
    // enqueue an update and assert the handler ran, the workflow state changed,
    // and the caller's promise settled. A delivery leaves the queue only when
    // it is COMPLETED, mirroring the engine: the request row leaves 'pending'
    // on completion, not on delivery, so a handler that throws leaves the
    // update to be redelivered.
    // ------------------------------------------------------------------

    /** One update request waiting to be delivered. */
    public static final class PendingUpdate {
        public final String name;
        public final String payload;
        public final String requestId;
        public final String promiseId;

        PendingUpdate(String name, String payload, String requestId, String promiseId) {
            this.name = name;
            this.payload = payload;
            this.requestId = requestId;
            this.promiseId = promiseId;
        }
    }

    /**
     * One handled update. Exactly one of result and error is meaningful,
     * distinguished by error being non-empty.
     */
    public static final class UpdateOutcome {
        public final String name;
        public final String requestId;
        public final String result;
        public final String error;

        UpdateOutcome(String name, String requestId, String result, String error) {
            this.name = name;
            this.requestId = requestId;
            this.result = result;
            this.error = error;
        }
    }

    private final java.util.List<PendingUpdate> pendingUpdates = new java.util.ArrayList<>();
    private final java.util.List<UpdateOutcome> completedUpdates = new java.util.ArrayList<>();
    private final java.util.Map<String, java.util.function.Function<String, JsonResult>> updateHandlers =
        new java.util.HashMap<>();
    private final java.util.Map<String, java.util.function.Function<String, String>> updateValidators =
        new java.util.HashMap<>();
    private int updateCounter = 0;

    /** Register an update handler with an optional validator. */
    public void registerUpdateHandler(String name,
                                      java.util.function.Function<String, JsonResult> handler,
                                      java.util.function.Function<String, String> validator) {
        updateHandlers.put(name, handler);
        if (validator != null) {
            updateValidators.put(name, validator);
        }
    }

    /**
     * Make an update request pending, as POST /api/workflows/:id/update/:name
     * does. promiseId may be empty for a request with no caller waiting.
     *
     * @return the request id
     */
    public String enqueueUpdate(String name, String payload, String promiseId) {
        updateCounter++;
        String requestId = "upd-" + name + "-" + updateCounter;
        pendingUpdates.add(new PendingUpdate(name, payload, requestId, promiseId));
        return requestId;
    }

    /** The updates that have been handled, in order. */
    public java.util.List<UpdateOutcome> completedUpdates() {
        return new java.util.ArrayList<>(completedUpdates);
    }

    /**
     * Deliver and run every pending update.
     *
     * <p>Every path completes the request: an unregistered handler, a validator
     * that refuses and a handler that throws are all answers the caller is
     * entitled to. Leaving any of them uncompleted would leave the caller
     * holding a promise nothing settles, which is the defect updates exist to
     * end.
     */
    public void dispatchUpdates() {
        while (!pendingUpdates.isEmpty()) {
            PendingUpdate u = pendingUpdates.get(0);
            java.util.function.Function<String, JsonResult> handler = updateHandlers.get(u.name);
            if (handler == null) {
                settleUpdate(u, "", "cleat: no update handler registered for \"" + u.name + "\"");
                continue;
            }
            java.util.function.Function<String, String> validator = updateValidators.get(u.name);
            if (validator != null) {
                String refusal = validator.apply(u.payload);
                if (refusal != null && !refusal.isEmpty()) {
                    settleUpdate(u, "", refusal);
                    continue;
                }
            }
            try {
                JsonResult result = handler.apply(u.payload);
                settleUpdate(u, result == null ? "" : result.document(), "");
            } catch (RuntimeException e) {
                settleUpdate(u, "", String.valueOf(e.getMessage()));
            }
        }
    }

    private void settleUpdate(PendingUpdate u, String result, String error) {
        pendingUpdates.remove(0);
        completedUpdates.add(new UpdateOutcome(u.name, u.requestId, result, error));
        if (u.promiseId == null || u.promiseId.isEmpty()) {
            return;
        }
        if (error != null && !error.isEmpty()) {
            rejectPromise(u.promiseId, error);
        } else {
            resolvePromise(u.promiseId, result);
        }
    }

    /**
     * Call a plugin function via the host runtime.
     */
    public CleatResult<String> pluginCall(String pluginName, String functionName, String inputJson) {
        for (PluginCallStub stub : pluginCallStubs) {
            if (stub.pluginName.equals(pluginName)
                    && stub.functionName.equals(functionName)) {
                if (stub.error != null) {
                    return CleatResult.err("plugin_call(" + pluginName + "." + functionName + ") failed: " + stub.error);
                }
                return CleatResult.ok(stub.result);
            }
        }
        return CleatResult.err(
            "plugin_call failed: no stub registered for "
            + pluginName + "." + functionName);
    }

    /**
     * Get the current workflow ID.
     */
    public String currentWorkflowId() {
        return workflowId;
    }

    /**
     * Set the state key prefix for virtual object instances.
     */
    public String setScope(String objectType, String instanceKey) {
        String prev = scopePrefix;
        scopePrefix = (objectType != null && !objectType.isEmpty()
            && instanceKey != null && !instanceKey.isEmpty())
            ? "vo:" + objectType + ":" + instanceKey + ":"
            : "";
        return prev;
    }

    /**
     * Get the current virtual object scope.
     */
    public String[] getScope() {
        if (scopePrefix.isEmpty()) {
            return new String[]{"", ""};
        }
        String trimmed = scopePrefix.substring(0, scopePrefix.length() - 1);
        String[] parts = trimmed.split(":", 3);
        if (parts.length == 3 && "vo".equals(parts[0])) {
            return new String[]{parts[1], parts[2]};
        }
        return new String[]{"", ""};
    }

    /**
     * Remove the current scope.
     */
    public String clearScope() {
        String prev = scopePrefix;
        scopePrefix = "";
        return prev;
    }

    /**
     * Resolve a promise with a value.
     */
    public CleatResult<Void> resolvePromise(String id, String value) {
        if (promises.containsKey(id)) {
            promises.put(id, "resolved");
            promiseResults.put(id, value);
            return CleatResult.ok(null);
        }
        return CleatResult.err("promise not found: " + id);
    }

    /**
     * Reject a promise with an error.
     */
    public CleatResult<Void> rejectPromise(String id, String error) {
        if (promises.containsKey(id)) {
            promises.put(id, "rejected");
            promiseErrors.put(id, error);
            return CleatResult.ok(null);
        }
        return CleatResult.err("promise not found: " + id);
    }

    /**
     * Fire-and-forget cleat call.
     */
    public CleatResult<Void> cleatSend(String service, String operation, String requestJSON) {
        callHistory.add(new CallRecord(service, operation, requestJSON, "", null));
        return CleatResult.ok(null);
    }

    /**
     * Schedule a delayed invocation.
     */
    public CleatResult<Void> scheduleInvoke(String service, String operation,
                                              String requestJSON, long delayMs) {
        return CleatResult.ok(null);
    }

    // There is no registerQueryHandler here (removed 2026-08-09; the host call went in cleat#4108). See
    // docs/determinism.md, "Why there is no RegisterQueryHandler". Use
    // setQueryState instead.

    /**
     * Run a workflow in detached mode.
     */
    public CleatResult<Void> runDetached(String workflowName, String inputJSON) {
        return CleatResult.ok(null);
    }







    /**
     * Await all children workflows.
     */
    public CleatResult<String> awaitAllChildren(String[] runIDs) {
        StringBuilder sb = new StringBuilder("[");
        boolean first = true;
        for (String runId : runIDs) {
            String childResult = childResults.get(runId);
            if (!first) {
                sb.append(",");
            }
            sb.append("{\"runId\":\"").append(runId).append("\"");
            sb.append(",\"result\":");
            if (childResult != null) {
                sb.append(childResult);
            } else {
                sb.append("\"\"");
            }
            sb.append("}");
            first = false;
        }
        sb.append("]");
        return CleatResult.ok(sb.toString());
    }

    /**
     * Get the current run ID.
     */
    public String currentRunId() {
        return runId;
    }

    /**
     * Send a signal to a target workflow and wait for a response.
     */
    public CleatResult<String> sendSignalAndWait(
            String targetRunId, String signalName, String payload, long timeoutMs) {
        // Composed over this harness's own promises, exactly as the SDK
        // composes over the host's (IMPROVEMENT-PLAN 3.220). The version this
        // replaces minted a "corr-<target>-<name>-<n>" ID into a private
        // channel map -- a protocol that existed in no other environment, so a
        // receiver written against it could not work in a real workflow.
        CleatResult<String> promise = createPromise("__reply:" + signalName);
        if (promise.isErr()) {
            return CleatResult.err("sendSignalAndWait: create reply promise: " + promise.getError());
        }
        String replyTo = promise.getValue();

        CleatResult<Void> sent = signalWorkflow(
            targetRunId, signalName, SignalEnvelope.encode(replyTo, payload));
        if (sent.isErr()) {
            return CleatResult.err("sendSignalAndWait: send signal: " + sent.getError());
        }

        CleatResult<HostCalls.AwaitPromiseResult> awaited = awaitPromise(replyTo, timeoutMs);
        if (awaited.isErr()) {
            return CleatResult.err("sendSignalAndWait: await reply to signal \""
                + signalName + "\": " + awaited.getError());
        }
        if (awaited.getValue().timedOut) {
            return CleatResult.err("sendSignalAndWait: no reply to signal \"" + signalName
                + "\" from workflow \"" + targetRunId + "\" within " + timeoutMs + "ms");
        }
        return CleatResult.ok(awaited.getValue().result);
    }

    /**
     * Reply to a signal from within a handler.
     */
    public CleatResult<Void> replyToSignal(String correlationId, String response) {
        if (correlationId == null || correlationId.isEmpty()) {
            return CleatResult.err("replyToSignal: empty correlation ID. Pass "
                + "AwaitSignalsResult.replyTo from the signal being answered; it is empty "
                + "when the sender used signalWorkflow and is not waiting for a reply.");
        }
        return resolvePromise(correlationId, response);
    }

    /**
     * Send a signal to a target workflow (fire-and-forget).
     */
    public CleatResult<Void> signalWorkflow(
            String targetRunId, String signalName, String payload) {
        sentSignals.add(targetRunId + ":" + signalName);
        pendingSignals.add(new PendingSignal(signalName, payload));
        return CleatResult.ok(null);
    }

    // ========================================================================
    // Private helpers
    // ========================================================================

    private String scopedKey(String key) {
        return scopePrefix.isEmpty() ? key : scopePrefix + key;
    }

    private boolean contains(String[] arr, String value) {
        for (String s : arr) {
            if (s.equals(value)) {
                return true;
            }
        }
        return false;
    }

    // ========================================================================
    // Mock-specific configuration methods
    // ========================================================================

    /**
     * Register a pre-programmed response for a call to service.operation.
     */
    public void registerCallStub(String service, String operation, String response) {
        callStubs.add(new CallStub(service, operation, response, null, 1));
    }

    /**
     * Register a pre-programmed error for a call to service.operation.
     */
    public void registerCallError(String service, String operation, String error) {
        callStubs.add(new CallStub(service, operation, "", error, 1));
    }

    /**
     * Register a pre-programmed error that carries the host's call-error code,
     * as a failed host call does.
     */
    public void registerCallError(String service, String operation, String error, int code) {
        callStubs.add(new CallStub(service, operation, "", error, code, 1));
    }

    /**
     * Register a stub for a child workflow with the given name.
     */
    public void registerChildWorkflowStub(String name, String result) {
        childWorkflowStubs.put(name, new ChildWorkflowStub(result, null));
    }

    /**
     * Pre-set the result that a child workflow run will return.
     */
    public void registerChildResult(String runId, String result) {
        childResults.put(runId, result);
    }

    /**
     * Register a plugin call stub.
     */
    public void registerPluginCallStub(String pluginName, String functionName, String result) {
        pluginCallStubs.add(new PluginCallStub(pluginName, functionName, result, null));
    }

    /**
     * Deliver a signal immediately.
     */
    public void deliverSignal(String name, String payload) {
        pendingSignals.add(new PendingSignal(name, payload));
    }

    /**
     * Configure the random value sequence.
     */
    public void setRandomSeq(long[] seq) {
        this.randomSeq = seq;
        this.randomIdx = 0;
    }

    /**
     * Set the simulated clock time.
     */
    public void setTime(long ms) {
        this.nowMs = ms;
    }

    /**
     * Advance the simulated clock.
     */
    public void advanceTime(long ms) {
        this.nowMs += ms;
    }

    /**
     * Set the workflow version.
     */
    public void setVersion(int v) {
        this.versionVal = v;
    }

    /**
     * Set the minimum workflow version.
     */
    public void setMinVersion(int v) {
        this.minVersionVal = v;
    }

    /**
     * Configure cancellation simulation.
     */
    public void setCancelled(boolean cancelled, String reason) {
        this.cancelled = cancelled;
        this.cancelReason = reason;
    }

    /**
     * Configure the interrupt flag {@link #interruptRequested()} reads.
     */
    public void setInterruptRequested(boolean requested) {
        this.interruptRequested = requested;
    }

    /**
     * Configure retry simulation: fail the first n calls per (service, operation).
     */
    public void setRetrySimulation(int n) {
        this.retrySimCount = n;
        this.retrySimAttempts.clear();
    }

    /**
     * Set the workflow ID.
     */
    public void setWorkflowId(String id) {
        this.workflowId = id;
    }

    /**
     * Set the run ID.
     */
    public void setRunId(String id) {
        this.runId = id;
    }

    // ========================================================================
    // Query helpers
    // ========================================================================

    /**
     * Read a query state value set by the workflow via setQueryState.
     */
    public String readQueryState(String key) {
        return queryState.get(key);
    }

    // ========================================================================
    // Assertion helpers
    // ========================================================================

    /**
     * Return the number of times a call to the given service+operation was recorded.
     */
    public int callCount(String service, String operation) {
        int count = 0;
        for (CallRecord rec : callHistory) {
            if (rec.service.equals(service) && rec.operation.equals(operation)) {
                count++;
            }
        }
        return count;
    }

    /**
     * Assert that a call to the given service+operation was made.
     */
    public boolean assertCalled(String service, String operation) {
        return callCount(service, operation) > 0;
    }

    /**
     * Assert that a call to the given service+operation was NOT made.
     */
    public boolean assertNotCalled(String service, String operation) {
        return callCount(service, operation) == 0;
    }

    /**
     * Assert that a call was made exactly n times.
     */
    public boolean assertCallCount(String service, String operation, int expected) {
        return callCount(service, operation) == expected;
    }

    /**
     * Get a copy of the full call history.
     */
    public List<CallRecord> getCallHistory() {
        return new ArrayList<>(callHistory);
    }

    /**
     * Reset the entire test environment to its initial state.
     */
    public void reset() {
        callStubs.clear();
        callHistory.clear();
        pendingSignals.clear();
        queryState.clear();
        workflowState.clear();
        randomSeq = new long[0];
        randomIdx = 0;
        deferCounter = 0;
        childWorkflowStubs.clear();
        childResults.clear();
        childErrors.clear();
        pluginCallStubs.clear();
        promises.clear();
        promiseResults.clear();
        promiseErrors.clear();
        signalReplyCorrIdCounter = 0;
        sentSignals.clear();
        cancelled = false;
        cancelReason = "";
        interruptRequested = false;
        retrySimCount = 0;
        retrySimAttempts.clear();
        continueAsNewCalled = false;
        nowMs = 1704067200000L;
        versionVal = 1;
        minVersionVal = 1;
        childRunIdCounter = 0;
        workflowId = "test-workflow";
        runId = "test-run-001";
        scopePrefix = "";
    }
}
