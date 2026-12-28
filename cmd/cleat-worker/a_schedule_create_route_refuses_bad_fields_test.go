package main

// cleat#5316 (part 1): the schedule create route refuses a bad cron
// expression, an unknown timezone and a bad misfire or overlap policy with a
// 400 that quotes the validator's own message, and it does so BEFORE the store
// is asked to write anything.
//
// The validators are unit-tested in engine/cron_test.go. That says nothing
// about the route: a handler that stopped calling one of them, or that
// swallowed its message, would leave every engine test green and silently
// accept a schedule the scheduler later "repairs" (a bad cron falls back to
// firing daily, an unloadable timezone to UTC). This file pins the route.
//
// The pre-existing TestAPISchedulesCreate_Validation covers only the
// missing-required-field 400s, and asserts the status alone.
//
// "Nothing written" is asserted against the store double from
// schedules_honour_the_idempotency_key_test.go: its create() appends to `seen`
// on every call, so len(seen) == 0 means CreateSchedule was never reached. It
// is a double, not a database row.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// scheduleRefusalBody builds a valid create body and applies one override, so
// every refusal case is refused by the one field it makes bad and by nothing
// else. The body is marshalled, never hand-quoted.
func scheduleRefusalBody(t *testing.T, override map[string]any) string {
	t.Helper()
	body := map[string]any{"name": "nightly", "cron": "0 3 * * *", "def_name": "w"}
	for k, v := range override {
		body[k] = v
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	return string(b)
}

func TestScheduleCreateRouteRefusesBadFieldsAndWritesNothing(t *testing.T) {
	cases := []struct {
		name     string
		override map[string]any
		// validate returns the validator's error for the bad value. nil for
		// the two checks the route makes inline, which have no validator.
		validate func() error
		// fragment is a literal piece of the message. Equality with the
		// validator's text alone would still pass if the message were changed
		// or emptied, because the expectation is read from the same function.
		fragment string
	}{
		{
			name:     "cron with the wrong field count",
			override: map[string]any{"cron": "not a cron"},
			validate: func() error { return engine.ValidateCronExpr("not a cron") },
			fragment: `has 3 field(s), want 5`,
		},
		{
			name:     "cron with a field value out of range",
			override: map[string]any{"cron": "61 * * * *"},
			validate: func() error { return engine.ValidateCronExpr("61 * * * *") },
			fragment: `minute field: "61" is outside the allowed range 0-59`,
		},
		{
			name:     "unknown timezone",
			override: map[string]any{"timezone": "Mars/Olympus"},
			validate: func() error { return engine.ValidateTimezone("Mars/Olympus") },
			fragment: `cron: timezone "Mars/Olympus"`,
		},
		{
			name:     "bad misfire policy",
			override: map[string]any{"misfire_policy": "sometimes"},
			validate: func() error { return engine.ValidateMisfirePolicy("sometimes") },
			fragment: `cron: misfire policy "sometimes"`,
		},
		{
			name:     "bad overlap policy",
			override: map[string]any{"overlap_policy": "sometimes"},
			validate: func() error { return engine.ValidateOverlapPolicy("sometimes") },
			fragment: `cron: overlap policy "sometimes"`,
		},
		{
			name:     "negative catch_up_limit",
			override: map[string]any{"catch_up_limit": -1},
			fragment: "catch_up_limit must not be negative",
		},
		{
			name:     "missing cron",
			override: map[string]any{"cron": ""},
			fragment: "name, cron, and def_name are required",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// What the route must say. For a validator-backed case, a nil
			// error means the "bad" value is not bad (a zone that exists, say)
			// and the case would pass vacuously, so it is fatal.
			want := tc.fragment
			if tc.validate != nil {
				verr := tc.validate()
				if verr == nil {
					t.Fatalf("the validator accepts the value this case calls bad; the case would pass vacuously")
				}
				want = verr.Error()
				if !strings.Contains(want, tc.fragment) {
					t.Fatalf("validator message %q no longer contains %q; update the fragment deliberately", want, tc.fragment)
				}
			}

			ks := newKeyedScheduleStore()
			api := newTestAPIServer(ks.mockStore)
			code, got := postSchedule(t, api, "", scheduleRefusalBody(t, tc.override))

			if code != 400 {
				t.Fatalf("status = %d, want exactly 400 (body %v)", code, got)
			}
			msg, _ := got["error"].(string)
			if msg != want {
				t.Errorf("error = %q, want the validator's message %q", msg, want)
			}
			if !strings.Contains(msg, tc.fragment) {
				t.Errorf("error = %q, want it to contain %q", msg, tc.fragment)
			}
			if ks.made != 0 || len(ks.seen) != 0 {
				t.Errorf("CreateSchedule was reached on a refused request: made=%d calls=%d", ks.made, len(ks.seen))
			}
		})
	}

	// The positive control. Without it the cases above would also pass if the
	// harness could not report a write at all, and it shows the validators
	// admit valid non-empty values. Each body gets a fresh store: the double
	// refuses a second create under one name with a 409.
	t.Run("a valid request with every field set is created", func(t *testing.T) {
		ks := newKeyedScheduleStore()
		api := newTestAPIServer(ks.mockStore)
		code, got := postSchedule(t, api, "", scheduleRefusalBody(t, map[string]any{
			"cron":           "30 4 * * 1-5",
			"timezone":       "Europe/London",
			"misfire_policy": "skip",
			"overlap_policy": "skip",
			"catch_up_limit": 0,
		}))
		if code != 201 {
			t.Fatalf("status = %d, want 201 (body %v)", code, got)
		}
		if ks.made != 1 || len(ks.seen) != 1 {
			t.Errorf("made=%d calls=%d, want 1 and 1", ks.made, len(ks.seen))
		}
	})
}
