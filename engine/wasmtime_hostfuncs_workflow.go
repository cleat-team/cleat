//go:build cgo

package engine

import (
	"context"

	"github.com/bytecodealliance/wasmtime-go/v51"
)

func (b *wasmtimeBackend) registerCleatDefer(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_defer") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_defer", func(caller *wasmtime.Caller,
		descPtr, descLen, deferIDPtr, deferIDMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		desc, ok := wasmtimeReadPayload(buf, descPtr, descLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		return h.DurableDefer(ctxWithMem(context.Background(), buf), nil, desc, uint32(deferIDPtr), uint32(deferIDMaxLen))
	})
}

// registerCleatDeferPhase registers cleat_defer_phase, which reports that the
// guest has started or finished draining its defer table.
//
// It takes no memory and returns no value the guest uses -- there is nothing to
// read and nothing to write -- so unlike its neighbours it needs no buffer.
// cleat#1155.
func (b *wasmtimeBackend) registerCleatDeferPhase(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_defer_phase") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_defer_phase", func(caller *wasmtime.Caller,
		on int32) int64 {
		return b.handler.SetDeferPhase(context.Background(), on != 0)
	})
}

func (b *wasmtimeBackend) registerCleatPollCancellation(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_poll_cancellation") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_poll_cancellation", func(caller *wasmtime.Caller,
		reasonPtr, reasonMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		return h.PollCancellation(ctxWithMem(context.Background(), buf), nil, uint32(reasonPtr), uint32(reasonMaxLen))
	})
}

func (b *wasmtimeBackend) registerCleatPollSignal(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_poll_signal") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_poll_signal", func(caller *wasmtime.Caller,
		namePtr, nameLen, payloadPtr, payloadMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		name, ok := wasmtimeReadServiceName(buf, namePtr, nameLen)
		if !ok {
			return errBadParamInt64
		}
		return h.PollSignal(ctxWithMem(context.Background(), buf), nil, name, uint32(payloadPtr), uint32(payloadMaxLen))
	})
}

func (b *wasmtimeBackend) registerCleatContinueAsNew(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_continue_as_new") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_continue_as_new", func(caller *wasmtime.Caller,
		inputPtr, inputLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		newInput, ok := wasmtimeReadStringValidated(buf, inputPtr, inputLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		return h.ContinueAsNew(context.Background(), nil, newInput)
	})
}

func (b *wasmtimeBackend) registerCleatContinueAsNewVersioned(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_continue_as_new_versioned") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_continue_as_new_versioned", func(caller *wasmtime.Caller,
		inputPtr, inputLen int32, newVersion int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		newInput, ok := wasmtimeReadStringValidated(buf, inputPtr, inputLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		return h.ContinueAsNewWithVersion(context.Background(), nil, newInput, int(newVersion))
	})
}

func (b *wasmtimeBackend) registerCleatChildWorkflow(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_child_workflow") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_child_workflow", func(caller *wasmtime.Caller,
		namePtr, nameLen, inputPtr, inputLen, runIDPtr, runIDMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		wfName, ok := wasmtimeReadServiceName(buf, namePtr, nameLen)
		if !ok {
			return errBadParamInt64
		}
		wfInput, ok := wasmtimeReadStringValidated(buf, inputPtr, inputLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		return h.ChildWorkflow(ctxWithMem(context.Background(), buf), nil, wfName, wfInput, uint32(runIDPtr), uint32(runIDMaxLen))
	})
}

func (b *wasmtimeBackend) registerCleatChildWorkflowWithOptions(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_child_workflow_with_options") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_child_workflow_with_options", func(caller *wasmtime.Caller,
		namePtr, nameLen, inputPtr, inputLen int32, version int64, priority int64,
		policyPtr, policyLen, runIDPtr, runIDMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		wfName, ok := wasmtimeReadServiceName(buf, namePtr, nameLen)
		if !ok {
			return errBadParamInt64
		}
		wfInput, ok := wasmtimeReadStringValidated(buf, inputPtr, inputLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		// parentClosePolicy may be empty (default). Zero-length is valid.
		var parentClosePolicy string
		if policyLen > 0 {
			policy, ok := wasmtimeReadServiceName(buf, policyPtr, policyLen)
			if !ok {
				return errBadParamInt64
			}
			parentClosePolicy = policy
		}
		return h.ChildWorkflowWithOptions(ctxWithMem(context.Background(), buf), nil, wfName, wfInput, version, priority, parentClosePolicy, uint32(runIDPtr), uint32(runIDMaxLen))
	})
}

func (b *wasmtimeBackend) registerCleatAwaitChild(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_await_child") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_await_child", func(caller *wasmtime.Caller,
		runIDPtr, runIDLen, resultPtr, resultMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		runID, ok := wasmtimeReadServiceName(buf, runIDPtr, runIDLen)
		if !ok {
			return errBadParamInt64
		}
		return h.AwaitChild(ctxWithMem(context.Background(), buf), nil, runID, uint32(resultPtr), uint32(resultMaxLen))
	})
}

func (b *wasmtimeBackend) registerCleatAwaitAllChildren(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_await_all_children") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_await_all_children", func(caller *wasmtime.Caller,
		idsPtr, idsLen, resultsPtr, resultsMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		runIDsJSON, ok := wasmtimeReadStringValidated(buf, idsPtr, idsLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		return h.AwaitAllChildren(ctxWithMem(context.Background(), buf), nil, runIDsJSON, uint32(resultsPtr), uint32(resultsMaxLen))
	})
}

func (b *wasmtimeBackend) registerCleatCallRetry(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_call_retry") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_call_retry", func(caller *wasmtime.Caller,
		svcPtr, svcLen, opPtr, opLen, reqPtr, reqLen int32,
		maxAttempts, initialIntervalMs, backoffCoefficient100x, maxIntervalMs int64,
		nonRetryPtr, nonRetryLen int32,
		respPtr, respMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return badParamDurableCall
		}
		service, ok := wasmtimeReadServiceName(buf, svcPtr, svcLen)
		if !ok {
			return badParamDurableCall
		}
		op, ok := wasmtimeReadServiceName(buf, opPtr, opLen)
		if !ok {
			return badParamDurableCall
		}
		req, ok := wasmtimeReadPayload(buf, reqPtr, reqLen, int32(MaxWasmStringLen))
		if !ok {
			return badParamDurableCall
		}
		nonRetryableErrorsJSON, ok := wasmtimeReadPayload(buf, nonRetryPtr, nonRetryLen, int32(MaxWasmStringLen))
		if !ok {
			return badParamDurableCall
		}
		return h.DurableCallWithRetry(ctxWithMem(context.Background(), buf), nil, service, op, req,
			maxAttempts, initialIntervalMs, backoffCoefficient100x, maxIntervalMs,
			nonRetryableErrorsJSON, uint32(respPtr), uint32(respMaxLen))
	})
}

func (b *wasmtimeBackend) registerCleatAwaitSignals(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_await_signals") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_await_signals", func(caller *wasmtime.Caller,
		namesPtr, namesLen int32, timeoutMs int64,
		sigNamePtr, sigNameMaxLen, payloadPtr, payloadMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		names, ok := wasmtimeReadStringValidated(buf, namesPtr, namesLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		callCtx := ctxWithMem(contextWithGuestMemoryBytes(context.Background(), b.chargeableMemoryBytes(buf)), buf)
		return h.DurableAwaitSignals(callCtx, nil, names, timeoutMs,
			uint32(sigNamePtr), uint32(sigNameMaxLen), uint32(payloadPtr), uint32(payloadMaxLen))
	})
}

func (b *wasmtimeBackend) registerCleatWaitForEvent(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_wait_for_event") {
		return nil
	}

	// b.hostFunc, never a raw linker.FuncWrap: it brackets the guest's epoch
	// budget around the call (check-hostfunc-budget.sh).
	return b.hostFunc(linker, "env", "cleat_wait_for_event", func(caller *wasmtime.Caller,
		pluginPtr, pluginLen, funcPtr, funcLen, inputPtr, inputLen, namesPtr, namesLen int32,
		timeoutMs int64, outPtr, outMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		pluginName, ok := wasmtimeReadServiceName(buf, pluginPtr, pluginLen)
		if !ok {
			return errBadParamInt64
		}
		functionName, ok := wasmtimeReadServiceName(buf, funcPtr, funcLen)
		if !ok {
			return errBadParamInt64
		}
		inputJSON, ok := wasmtimeReadPayload(buf, inputPtr, inputLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		signalNames, ok := wasmtimeReadStringValidated(buf, namesPtr, namesLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		w, ok := h.(eventWaiter)
		if !ok {
			return errBadParamInt64
		}
		callCtx := ctxWithMem(contextWithGuestMemoryBytes(context.Background(), b.chargeableMemoryBytes(buf)), buf)
		return w.WaitForEvent(callCtx, nil, pluginName, functionName,
			inputJSON, signalNames, timeoutMs, uint32(outPtr), uint32(outMaxLen))
	})
}

// registerCleatWaitForEventResumable registers cleat_wait_for_event_resumable (cleat#4539, ABI.md 2.61): cleat_wait_for_event plus the absolute deadline and the attempt to resume at.
func (b *wasmtimeBackend) registerCleatWaitForEventResumable(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_wait_for_event_resumable") {
		return nil
	}
	return b.hostFunc(linker, "env", "cleat_wait_for_event_resumable", func(caller *wasmtime.Caller,
		pluginPtr, pluginLen, funcPtr, funcLen, inputPtr, inputLen, namesPtr, namesLen int32,
		timeoutMs, deadlineMs, startAttempt int64, outPtr, outMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		pluginName, ok := wasmtimeReadServiceName(buf, pluginPtr, pluginLen)
		if !ok {
			return errBadParamInt64
		}
		functionName, ok := wasmtimeReadServiceName(buf, funcPtr, funcLen)
		if !ok {
			return errBadParamInt64
		}
		inputJSON, ok := wasmtimeReadPayload(buf, inputPtr, inputLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		signalNames, ok := wasmtimeReadStringValidated(buf, namesPtr, namesLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		w, ok := h.(eventWaiter)
		if !ok {
			return errBadParamInt64
		}
		callCtx := ctxWithMem(contextWithGuestMemoryBytes(context.Background(), b.chargeableMemoryBytes(buf)), buf)
		return w.WaitForEventResumable(callCtx, nil, pluginName, functionName,
			inputJSON, signalNames, timeoutMs, deadlineMs, startAttempt, uint32(outPtr), uint32(outMaxLen))
	})
}

func (b *wasmtimeBackend) registerCleatSetQueryState(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("set_query_state") {
		return nil
	}

	return b.hostFunc(linker, "env", "set_query_state", func(caller *wasmtime.Caller,
		keyPtr, keyLen, valPtr, valLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		key, ok := wasmtimeReadServiceName(buf, keyPtr, keyLen)
		if !ok {
			return errBadParamInt64
		}
		val, ok := wasmtimeReadPayload(buf, valPtr, valLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		return h.SetQueryState(context.Background(), nil, key, val)
	})
}

func (b *wasmtimeBackend) registerCleatCallHeartbeat(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_call_heartbeat") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_call_heartbeat", func(caller *wasmtime.Caller,
		svcPtr, svcLen, opPtr, opLen, reqPtr, reqLen int32,
		heartbeatIntervalMs int64,
		respPtr, respMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return badParamDurableCall
		}
		service, ok := wasmtimeReadServiceName(buf, svcPtr, svcLen)
		if !ok {
			return badParamDurableCall
		}
		op, ok := wasmtimeReadServiceName(buf, opPtr, opLen)
		if !ok {
			return badParamDurableCall
		}
		req, ok := wasmtimeReadPayload(buf, reqPtr, reqLen, int32(MaxWasmStringLen))
		if !ok {
			return badParamDurableCall
		}
		return h.DurableCallWithHeartbeat(ctxWithMem(context.Background(), buf), nil, service, op, req, heartbeatIntervalMs, uint32(respPtr), uint32(respMaxLen))
	})
}

func (b *wasmtimeBackend) registerCleatRegisterUpdateHandler(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_register_update_handler") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_register_update_handler", func(caller *wasmtime.Caller,
		namePtr, nameLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		name, ok := wasmtimeReadServiceName(buf, namePtr, nameLen)
		if !ok {
			return errBadParamInt64
		}
		return h.RegisterUpdateHandler(context.Background(), nil, name)
	})
}

func (b *wasmtimeBackend) registerCleatPollUpdate(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_poll_update") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_poll_update", func(caller *wasmtime.Caller,
		outPtr, outMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		return h.DurablePollUpdate(ctxWithMem(context.Background(), buf), nil, uint32(outPtr), uint32(outMaxLen))
	})
}

func (b *wasmtimeBackend) registerCleatCompleteUpdate(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_complete_update") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_complete_update", func(caller *wasmtime.Caller,
		reqIDPtr, reqIDLen, resultPtr, resultLen, errPtr, errLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		requestID, ok := wasmtimeReadPayload(buf, reqIDPtr, reqIDLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		result, ok := wasmtimeReadPayload(buf, resultPtr, resultLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		errMsg, ok := wasmtimeReadPayload(buf, errPtr, errLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		return h.DurableCompleteUpdate(context.Background(), nil, requestID, result, errMsg)
	})
}

func (b *wasmtimeBackend) registerCleatSignalWorkflow(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_signal_workflow") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_signal_workflow", func(caller *wasmtime.Caller,
		targetPtr, targetLen, sigPtr, sigLen, payloadPtr, payloadLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		targetRunID, ok := wasmtimeReadServiceName(buf, targetPtr, targetLen)
		if !ok {
			return errBadParamInt64
		}
		signalName, ok := wasmtimeReadServiceName(buf, sigPtr, sigLen)
		if !ok {
			return errBadParamInt64
		}
		payload, ok := wasmtimeReadPayload(buf, payloadPtr, payloadLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		return h.SignalWorkflow(context.Background(), nil, targetRunID, signalName, payload)
	})
}

func (b *wasmtimeBackend) registerCleatSetScope(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_set_scope") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_set_scope", func(caller *wasmtime.Caller,
		objTypePtr, objTypeLen, instKeyPtr, instKeyLen int32,
		prevScopePtr, prevScopeMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		// Both empty clears the scope; see scope.go.
		objType, ok := wasmtimeReadOptionalServiceName(buf, objTypePtr, objTypeLen)
		if !ok {
			return errBadParamInt64
		}
		instKey, ok := wasmtimeReadOptionalServiceName(buf, instKeyPtr, instKeyLen)
		if !ok {
			return errBadParamInt64
		}
		return h.SetScope(ctxWithMem(context.Background(), buf), nil, objType, instKey, uint32(prevScopePtr), uint32(prevScopeMaxLen))
	})
}

func (b *wasmtimeBackend) registerCleatGetScope(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_get_scope") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_get_scope", func(caller *wasmtime.Caller,
		objTypePtr, objTypeMaxLen, instKeyPtr, instKeyMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		return h.GetScope(ctxWithMem(context.Background(), buf), nil, uint32(objTypePtr), uint32(objTypeMaxLen), uint32(instKeyPtr), uint32(instKeyMaxLen))
	})
}

func (b *wasmtimeBackend) registerCleatSideEffect(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_side_effect") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_side_effect", func(caller *wasmtime.Caller,
		resultPtr, resultLen, outPtr, outMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		result, ok := wasmtimeReadPayload(buf, resultPtr, resultLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		return h.SideEffect(ctxWithMem(context.Background(), buf), nil, result, uint32(outPtr), uint32(outMaxLen))
	})
}

func (b *wasmtimeBackend) registerCleatSideEffectRecorded(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_side_effect_recorded") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_side_effect_recorded", func(caller *wasmtime.Caller,
		outPtr, outMaxLen int32) int64 {
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		return b.handler.SideEffectRecorded(ctxWithMem(context.Background(), buf), nil, uint32(outPtr), uint32(outMaxLen))
	})
}

func (b *wasmtimeBackend) registerCleatRegisterQueryHandler(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_register_query_handler") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_register_query_handler", func(caller *wasmtime.Caller,
		namePtr, nameLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		name, ok := wasmtimeReadServiceName(buf, namePtr, nameLen)
		if !ok {
			return errBadParamInt64
		}
		return h.RegisterQueryHandler(context.Background(), nil, name)
	})
}

func (b *wasmtimeBackend) registerCleatRunDetached(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_run_detached") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_run_detached", func(caller *wasmtime.Caller,
		namePtr, nameLen, inputPtr, inputLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		name, ok := wasmtimeReadServiceName(buf, namePtr, nameLen)
		if !ok {
			return errBadParamInt64
		}
		inputJSON, ok := wasmtimeReadStringValidated(buf, inputPtr, inputLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		return h.RunDetached(context.Background(), nil, name, inputJSON)
	})
}

// registerCleatStartDetached is cleat_run_detached with the run id written back
// (cleat#1154).
//
// BOTH ARE REGISTERED. The old name cannot simply grow two parameters: an
// arity mismatch is a hard link error on this backend, measured in
// IMPROVEMENT-PLAN 3.55 as `incompatible import type for
// env::cleat_create_promise`, and every deployed workflow binary imports
// cleat_run_detached with four. hostabi_runtime_parity_test.go requires this
// registration to match engine/imports.go's.
func (b *wasmtimeBackend) registerCleatStartDetached(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_start_detached") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_start_detached", func(caller *wasmtime.Caller,
		namePtr, nameLen, inputPtr, inputLen, runIDPtr, runIDMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		name, ok := wasmtimeReadServiceName(buf, namePtr, nameLen)
		if !ok {
			return errBadParamInt64
		}
		inputJSON, ok := wasmtimeReadStringValidated(buf, inputPtr, inputLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		return h.StartDetached(ctxWithMem(context.Background(), buf), nil, name, inputJSON,
			uint32(runIDPtr), uint32(runIDMaxLen))
	})
}

func (b *wasmtimeBackend) registerCleatPollChild(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_poll_child") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_poll_child", func(caller *wasmtime.Caller,
		runIDPtr, runIDLen, resultPtr, resultMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		runID, ok := wasmtimeReadServiceName(buf, runIDPtr, runIDLen)
		if !ok {
			return errBadParamInt64
		}
		return h.PollChild(ctxWithMem(context.Background(), buf), nil, runID, uint32(resultPtr), uint32(resultMaxLen))
	})
}

func (b *wasmtimeBackend) registerCleatAwaitAnyChild(linker *wasmtime.Linker) error {
	if b.skipIfNotNeeded("cleat_await_any_child") {
		return nil
	}

	return b.hostFunc(linker, "env", "cleat_await_any_child", func(caller *wasmtime.Caller,
		idsPtr, idsLen, resultPtr, resultMaxLen int32) int64 {
		h := b.handler
		buf, _, err := callerMemBuf(caller)
		if err != nil {
			return errBadParamInt64
		}
		runIDsJSON, ok := wasmtimeReadStringValidated(buf, idsPtr, idsLen, int32(MaxWasmStringLen))
		if !ok {
			return errBadParamInt64
		}
		return h.AwaitAnyChild(ctxWithMem(context.Background(), buf), nil, runIDsJSON, uint32(resultPtr), uint32(resultMaxLen))
	})
}
