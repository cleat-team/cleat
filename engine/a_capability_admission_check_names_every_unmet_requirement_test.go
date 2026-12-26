package engine

// cleat#4946 slice 3b: CheckCapabilities and EnforceCapabilities over a fake source and a fake
// recorder. No database, no skips.

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

type fakeCapabilitySource struct {
	known map[string]CapabilityState
	err   error
	calls int
}

func (f *fakeCapabilitySource) ServedCapabilities(ctx context.Context, ids []string) (map[string]CapabilityState, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return f.known, nil
}

type fakeCapabilityRecorder struct {
	recorded []CapabilityOverride
	err      error
}

func (f *fakeCapabilityRecorder) RecordCapabilityAdmissionOverride(ctx context.Context, o CapabilityOverride) error {
	if f.err != nil {
		return f.err
	}
	f.recorded = append(f.recorded, o)
	return nil
}

func TestACapabilityAdmissionCheckNamesEveryUnmetRequirement(t *testing.T) {
	ctx := context.Background()

	t.Run("a served id is met", func(t *testing.T) {
		src := &fakeCapabilitySource{known: map[string]CapabilityState{
			"call.cleat_sleep": {Served: true},
		}}
		if err := CheckCapabilities(ctx, src, []string{"call.cleat_sleep"}); err != nil {
			t.Fatalf("err = %v, want nil", err)
		}
	})

	t.Run("a served and a disabled row for one id coexist, and the served row wins", func(t *testing.T) {
		src := &fakeCapabilitySource{known: map[string]CapabilityState{
			"call.cleat_fetch": {Served: true, Disabled: true, DisabledBy: []string{"--enable-workflow-fetch"}},
		}}
		if err := CheckCapabilities(ctx, src, []string{"call.cleat_fetch"}); err != nil {
			t.Fatalf("err = %v, want nil: a worker that served the id once makes it met", err)
		}
	})

	t.Run("only disabled rows is disabled-by-deployment, naming the source", func(t *testing.T) {
		src := &fakeCapabilitySource{known: map[string]CapabilityState{
			"call.cleat_fetch": {Disabled: true, DisabledBy: []string{"--enable-workflow-fetch"}},
		}}
		err := CheckCapabilities(ctx, src, []string{"call.cleat_fetch"})
		var unmet *UnmetCapabilitiesError
		if !errors.As(err, &unmet) || len(unmet.Missing) != 1 {
			t.Fatalf("err = %v, want one UnmetCapabilitiesError entry", err)
		}
		m := unmet.Missing[0]
		if m.ID != "call.cleat_fetch" || m.Code != CapabilityCodeDisabledByDeployment {
			t.Errorf("missing = %+v, want call.cleat_fetch / %s", m, CapabilityCodeDisabledByDeployment)
		}
		if !strings.Contains(m.Detail, "--enable-workflow-fetch") {
			t.Errorf("detail = %q, want the source named", m.Detail)
		}
	})

	t.Run("an id with no row is tier-lacks-capability", func(t *testing.T) {
		src := &fakeCapabilitySource{known: map[string]CapabilityState{}}
		err := CheckCapabilities(ctx, src, []string{"call.cleat_sleep"})
		var unmet *UnmetCapabilitiesError
		if !errors.As(err, &unmet) || len(unmet.Missing) != 1 {
			t.Fatalf("err = %v, want one UnmetCapabilitiesError entry", err)
		}
		if unmet.Missing[0].Code != CapabilityCodeTierLacks {
			t.Errorf("code = %q, want %q", unmet.Missing[0].Code, CapabilityCodeTierLacks)
		}
		if !errors.Is(err, ErrUnmetCapabilities) {
			t.Error("the error does not satisfy errors.Is(err, ErrUnmetCapabilities)")
		}
	})

	// The membership check, not a pair of flag tests: a present entry with neither flag must
	// refuse. Only a fake source can produce one (the real reader builds the state from rows
	// whose state a CHECK constrains), which is exactly why the branch has to be written out.
	t.Run("a present entry with neither flag is refused, not read as met", func(t *testing.T) {
		src := &fakeCapabilitySource{known: map[string]CapabilityState{
			"call.cleat_sleep": {},
		}}
		err := CheckCapabilities(ctx, src, []string{"call.cleat_sleep"})
		var unmet *UnmetCapabilitiesError
		if !errors.As(err, &unmet) || len(unmet.Missing) != 1 {
			t.Fatalf("err = %v, want a refusal: a zero-value CapabilityState is a missing served row", err)
		}
		if unmet.Missing[0].Code != CapabilityCodeTierLacks {
			t.Errorf("code = %q, want %q", unmet.Missing[0].Code, CapabilityCodeTierLacks)
		}
	})

	t.Run("every unmet id is listed, not only the first", func(t *testing.T) {
		src := &fakeCapabilitySource{known: map[string]CapabilityState{
			"call.a": {Served: true},
		}}
		err := CheckCapabilities(ctx, src, []string{"call.a", "call.b", "call.c"})
		var unmet *UnmetCapabilitiesError
		if !errors.As(err, &unmet) || len(unmet.Missing) != 2 {
			t.Fatalf("err = %v, want two entries", err)
		}
	})

	t.Run("a read error fails closed", func(t *testing.T) {
		src := &fakeCapabilitySource{err: errors.New("connection refused")}
		err := CheckCapabilities(ctx, src, []string{"call.cleat_sleep"})
		if !errors.Is(err, ErrCapabilityRecordUnavailable) {
			t.Fatalf("err = %v, want ErrCapabilityRecordUnavailable", err)
		}
	})

	t.Run("a nil source with ids to check fails closed", func(t *testing.T) {
		if err := CheckCapabilities(ctx, nil, []string{"call.cleat_sleep"}); !errors.Is(err, ErrCapabilityRecordUnavailable) {
			t.Fatalf("err = %v, want ErrCapabilityRecordUnavailable", err)
		}
	})

	t.Run("zero required ids never reads the source", func(t *testing.T) {
		src := &fakeCapabilitySource{err: errors.New("a read here would be reported")}
		if err := CheckCapabilities(ctx, src, nil); err != nil {
			t.Fatalf("err = %v, want nil", err)
		}
		if src.calls != 0 {
			t.Fatalf("the source was read %d time(s) for a zero-id set, want 0", src.calls)
		}
	})
}

func TestEnforceCapabilitiesHonoursTheOverrideOnlyWithItsRecord(t *testing.T) {
	ctx := context.Background()
	missing := &fakeCapabilitySource{known: map[string]CapabilityState{}}

	t.Run("no override refuses with the unmet error", func(t *testing.T) {
		rec := &fakeCapabilityRecorder{}
		err := EnforceCapabilities(ctx, missing, []string{"call.cleat_sleep"}, CapabilityEnforceOptions{Recorder: rec})
		if !errors.Is(err, ErrUnmetCapabilities) {
			t.Fatalf("err = %v, want ErrUnmetCapabilities", err)
		}
		if len(rec.recorded) != 0 {
			t.Errorf("%d override rows recorded for a deploy that did not ask for one", len(rec.recorded))
		}
	})

	t.Run("the override records once, carrying the missing ids and the actor, and warns", func(t *testing.T) {
		var buf bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
		t.Cleanup(func() { slog.SetDefault(prev) })

		rec := &fakeCapabilityRecorder{}
		err := EnforceCapabilities(ctx, missing, []string{"call.cleat_sleep"}, CapabilityEnforceOptions{
			AllowMissing: true, Recorder: rec,
			Override: CapabilityOverride{TenantID: "t-1", Definition: "def", Version: 3, Via: "rest", Actor: "alice"},
		})
		if err != nil {
			t.Fatalf("err = %v, want nil with the override", err)
		}
		if len(rec.recorded) != 1 {
			t.Fatalf("%d rows recorded, want exactly one", len(rec.recorded))
		}
		got := rec.recorded[0]
		if got.TenantID != "t-1" || got.Definition != "def" || got.Version != 3 || got.Via != "rest" || got.Actor != "alice" {
			t.Errorf("record = %+v, lost a field it was given", got)
		}
		if len(got.Missing) != 1 || got.Missing[0].ID != "call.cleat_sleep" {
			t.Errorf("record.Missing = %+v, want the missing id filled in from the check", got.Missing)
		}
		logged := buf.String()
		if !strings.Contains(logged, "call.cleat_sleep") || !strings.Contains(logged, "alice") || !strings.Contains(logged, "level=WARN") {
			t.Errorf("WARN line = %q, want the missing id and the actor at WARN", logged)
		}
	})

	t.Run("the override with no recorder refuses", func(t *testing.T) {
		err := EnforceCapabilities(ctx, missing, []string{"call.cleat_sleep"}, CapabilityEnforceOptions{AllowMissing: true})
		if !errors.Is(err, ErrCapabilityOverrideNotRecordable) {
			t.Fatalf("err = %v, want ErrCapabilityOverrideNotRecordable", err)
		}
	})

	t.Run("a recorder write error wraps the sentinel and records nothing", func(t *testing.T) {
		rec := &fakeCapabilityRecorder{err: errors.New("table is gone")}
		err := EnforceCapabilities(ctx, missing, []string{"call.cleat_sleep"}, CapabilityEnforceOptions{AllowMissing: true, Recorder: rec})
		if !errors.Is(err, ErrCapabilityOverrideNotRecordable) {
			t.Fatalf("err = %v, want it to wrap ErrCapabilityOverrideNotRecordable: a caller's errors.Is is how the gate answers 501", err)
		}
		if len(rec.recorded) != 0 {
			t.Errorf("%d rows recorded after a failed write", len(rec.recorded))
		}
	})

	t.Run("an override is never needed when every id is met", func(t *testing.T) {
		rec := &fakeCapabilityRecorder{}
		met := &fakeCapabilitySource{known: map[string]CapabilityState{"call.cleat_sleep": {Served: true}}}
		if err := EnforceCapabilities(ctx, met, []string{"call.cleat_sleep"}, CapabilityEnforceOptions{AllowMissing: true, Recorder: rec}); err != nil {
			t.Fatalf("err = %v, want nil", err)
		}
		if len(rec.recorded) != 0 {
			t.Errorf("%d override rows recorded for a deploy whose ids were all met", len(rec.recorded))
		}
	})

	t.Run("an unreadable record is never swallowed by the override", func(t *testing.T) {
		rec := &fakeCapabilityRecorder{}
		broken := &fakeCapabilitySource{err: errors.New("connection refused")}
		err := EnforceCapabilities(ctx, broken, []string{"call.cleat_sleep"}, CapabilityEnforceOptions{AllowMissing: true, Recorder: rec})
		if !errors.Is(err, ErrCapabilityRecordUnavailable) {
			t.Fatalf("err = %v, want ErrCapabilityRecordUnavailable: the override covers a missing id, not a failed check", err)
		}
	})
}
