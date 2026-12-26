package main

import (
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/plugin"
)

// Convert at egress after any redaction. Explicit field lists keep new storage
// fields out of responses until they are added to the declared type.
// Lists preserve nil and non-nil empty slices, with the existing redacted
// workflow path encoding a nil list as an empty array.
func workflowInstanceWireFrom(wf engine.WorkflowInstance) WorkflowInstanceWire {
	return WorkflowInstanceWire{
		ID:                    wf.ID,
		DefName:               wf.DefName,
		DefVersion:            wf.DefVersion,
		MinVersion:            wf.MinVersion,
		Status:                wf.Status,
		Input:                 wf.Input,
		Result:                wf.Result,
		Error:                 wf.Error,
		ErrorCode:             wf.ErrorCode,
		ErrorOp:               wf.ErrorOp,
		AssignedTo:            wf.AssignedTo,
		CompletedBy:           wf.CompletedBy,
		State:                 wf.State,
		StateUnreadable:       wf.StateUnreadable,
		StateVersion:          wf.StateVersion,
		NextWakeAt:            wf.NextWakeAt,
		TenantID:              wf.TenantID,
		CreatedAt:             wf.CreatedAt,
		CompletedAt:           wf.CompletedAt,
		CancellationRequested: wf.CancellationRequested,
		CancellationReason:    wf.CancellationReason,
		StartedAt:             wf.StartedAt,
		ParentWorkflowID:      wf.ParentWorkflowID,
		Generation:            wf.Generation,
		Priority:              wf.Priority,
		TraceID:               wf.TraceID,
		PendingTerminalStatus: wf.PendingTerminalStatus,
		ContinuedFrom:         wf.ContinuedFrom,
		ReclaimCount:          wf.ReclaimCount,
	}
}

func workflowInstanceWiresFrom(in []engine.WorkflowInstance, redact bool) []WorkflowInstanceWire {
	if in == nil && !redact {
		return nil
	}
	out := make([]WorkflowInstanceWire, len(in))
	for i, item := range in {
		if redact {
			item = engine.RedactWorkflowInstanceForEgress(item)
		}
		out[i] = workflowInstanceWireFrom(item)
	}
	return out
}

func eventRecordWireFrom(rec engine.EventRecord) EventRecordWire {
	return EventRecordWire{
		Step:                 rec.Step,
		EventType:            rec.EventType,
		TimestampMs:          rec.TimestampMs,
		CreatedAt:            rec.CreatedAt,
		Service:              rec.Service,
		Op:                   rec.Op,
		Request:              rec.Request,
		Response:             rec.Response,
		Err:                  rec.Err,
		ErrNonRetryable:      rec.ErrNonRetryable,
		ErrCode:              rec.ErrCode,
		RetriesExhausted:     rec.RetriesExhausted,
		ResolvedBy:           rec.ResolvedBy,
		DurationMs:           rec.DurationMs,
		SignalNames:          rec.SignalNames,
		TimeoutMs:            rec.TimeoutMs,
		SignalName:           rec.SignalName,
		SignalPayload:        rec.SignalPayload,
		DeferDescription:     rec.DeferDescription,
		DeferID:              rec.DeferID,
		InDeferPhase:         rec.InDeferPhase,
		InDeferSegment:       rec.InDeferSegment,
		PromiseName:          rec.PromiseName,
		PromiseID:            rec.PromiseID,
		PromiseResult:        rec.PromiseResult,
		PromiseError:         rec.PromiseError,
		FirstRead:            rec.FirstRead,
		WaitDeadlinesOwed:    rec.WaitDeadlinesOwed,
		WaitDeadlineMs:       rec.WaitDeadlineMs,
		ChildName:            rec.ChildName,
		ChildInput:           rec.ChildInput,
		RunID:                rec.RunID,
		ParentWorkflowID:     rec.ParentWorkflowID,
		ParentClosePolicy:    rec.ParentClosePolicy,
		NewInput:             rec.NewInput,
		NewVersion:           rec.NewVersion,
		PluginName:           rec.PluginName,
		PluginFunc:           rec.PluginFunc,
		PluginInput:          rec.PluginInput,
		PluginOutput:         rec.PluginOutput,
		PluginError:          rec.PluginError,
		Idempotent:           rec.Idempotent,
		SameValueOnReplay:    rec.SameValueOnReplay,
		StreamChunkIndex:     rec.StreamChunkIndex,
		StreamFinish:         rec.StreamFinish,
		StreamErrCode:        rec.StreamErrCode,
		StreamData:           rec.StreamData,
		UpdateHandlerName:    rec.UpdateHandlerName,
		UpdatePayload:        rec.UpdatePayload,
		UpdateResponse:       rec.UpdateResponse,
		UpdateError:          rec.UpdateError,
		UpdateRequestID:      rec.UpdateRequestID,
		UpdateInterruptsWait: rec.UpdateInterruptsWait,
		Caller:               rec.Caller,
		CancelPollOrdinal:    rec.CancelPollOrdinal,
		StateKey:             rec.StateKey,
		StateValue:           rec.StateValue,
		StateDelta:           rec.StateDelta,
		StateOp:              rec.StateOp,
		StateKeys:            rec.StateKeys,
		FetchMethod:          rec.FetchMethod,
		FetchURL:             rec.FetchURL,
		FetchHeaders:         rec.FetchHeaders,
		FetchBody:            rec.FetchBody,
		FetchResponse:        rec.FetchResponse,
		CronWorkflowName:     rec.CronWorkflowName,
		CronExpr:             rec.CronExpr,
		CronTimezone:         rec.CronTimezone,
		CronInput:            rec.CronInput,
		CronScheduleID:       rec.CronScheduleID,
		CronResult:           rec.CronResult,
		DetachedName:         rec.DetachedName,
		DetachedInput:        rec.DetachedInput,
		DetachedRunID:        rec.DetachedRunID,
		LockKey:              rec.LockKey,
		LockTTLMs:            rec.LockTTLMs,
		LockAcquired:         rec.LockAcquired,
		Attempt:              rec.Attempt,
		LockNotHeld:          rec.LockNotHeld,
		ReplacedStatus:       rec.ReplacedStatus,
		ReplacedErrorMsg:     rec.ReplacedErrorMsg,
		ReplacedErrorCode:    rec.ReplacedErrorCode,
		ReplacedErrorOp:      rec.ReplacedErrorOp,
		ReplacedCompletedAt:  rec.ReplacedCompletedAt,
		SideEffectResult:     rec.SideEffectResult,
		ScopeKey:             rec.ScopeKey,
		Message:              rec.Message,
		LogLevel:             rec.LogLevel,
		LogKV:                rec.LogKV,
	}
}

func eventRecordWiresFrom(in []engine.EventRecord) []EventRecordWire {
	if in == nil {
		return nil
	}
	out := make([]EventRecordWire, len(in))
	for i, item := range in {
		out[i] = eventRecordWireFrom(item)
	}
	return out
}

func promiseInfoWireFrom(p engine.PromiseInfo) PromiseInfoWire {
	return PromiseInfoWire{
		PromiseID:   p.PromiseID,
		PromiseName: p.PromiseName,
		Status:      p.Status,
		Result:      p.Result,
		ErrorMsg:    p.ErrorMsg,
		CreatedAt:   p.CreatedAt,
		ResolvedAt:  p.ResolvedAt,
	}
}

func promiseInfoWiresFrom(in []engine.PromiseInfo) []PromiseInfoWire {
	if in == nil {
		return nil
	}
	out := make([]PromiseInfoWire, len(in))
	for i, item := range in {
		out[i] = promiseInfoWireFrom(item)
	}
	return out
}

func scheduleWireFrom(s engine.Schedule) ScheduleWire {
	return ScheduleWire{
		Name:           s.Name,
		DefName:        s.DefName,
		EntryPoint:     s.EntryPoint,
		CronExpression: s.CronExpression,
		Input:          s.Input,
		DisabledAt:     s.DisabledAt,
		NextRunAt:      s.NextRunAt,
		LastRunAt:      s.LastRunAt,
		Timezone:       s.Timezone,
		MisfirePolicy:  s.MisfirePolicy,
		CatchUpLimit:   s.CatchUpLimit,
		OverlapPolicy:  s.OverlapPolicy,
		LastRunID:      s.LastRunID,
		TenantID:       s.TenantID,
	}
}

func scheduleWiresFrom(in []engine.Schedule) []ScheduleWire {
	if in == nil {
		return nil
	}
	out := make([]ScheduleWire, len(in))
	for i, item := range in {
		out[i] = scheduleWireFrom(item)
	}
	return out
}

func installLibraryResultWireFrom(res engine.InstallLibraryResult) InstallLibraryResultWire {
	var members []InstalledLibraryMemberWire
	if res.Members != nil {
		members = make([]InstalledLibraryMemberWire, len(res.Members))
		for i, member := range res.Members {
			members[i] = InstalledLibraryMemberWire{
				Name:     member.Name,
				Version:  member.Version,
				Exposure: member.Exposure,
			}
		}
	}
	return InstallLibraryResultWire{
		Library:               res.Library,
		BundleVersion:         res.BundleVersion,
		PreviousBundleVersion: res.PreviousBundleVersion,
		Members:               members,
		CapabilityCheck:       res.CapabilityCheck,
	}
}

func pluginStatusWireFrom(lp *plugin.LoadedPlugin) PluginStatusWire {
	info := lp.Plugin.Info()
	out := PluginStatusWire{
		PluginInfoWire: PluginInfoWire{
			Name:           info.Name,
			Version:        info.Version,
			Description:    info.Description,
			Author:         info.Author,
			Requires:       info.Requires,
			DatabaseAccess: info.DatabaseAccess,
		},
		Healthy: lp.Healthy,
	}
	if lp.Error != nil {
		out.Error = lp.Error.Error()
	}
	return out
}

func pluginStatuses(plugins []*plugin.LoadedPlugin) []PluginStatusWire {
	// Discovery historically encodes an empty plugin list as null.
	var out []PluginStatusWire
	for _, lp := range plugins {
		out = append(out, pluginStatusWireFrom(lp))
	}
	return out
}
