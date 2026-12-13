package wasmtest

import (
	"reflect"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

func TestAnEngineRecordSurvivesTheHarnessHistoryRoundTrip(t *testing.T) {
	var record engine.EventRecord
	fields := reflect.ValueOf(&record).Elem()
	for i := range fields.NumField() {
		field := fields.Field(i)
		name := fields.Type().Field(i).Name
		switch {
		case field.Type() == reflect.TypeFor[time.Time]():
			field.Set(reflect.ValueOf(time.Unix(int64(i+1), 0).UTC()))
		case field.Kind() == reflect.String:
			field.SetString(name)
		case field.Kind() == reflect.Bool:
			field.SetBool(true)
		case field.CanInt():
			field.SetInt(int64(i + 1))
		case field.CanUint():
			field.SetUint(uint64(i + 1))
		case field.CanFloat():
			field.SetFloat(float64(i+1) + 0.5)
		default:
			// A new field type needs a populated sample to exercise its preservation.
			t.Fatalf("no sample for EventRecord.%s of type %s", name, field.Type())
		}
	}

	event := eventFromEngine(record)
	if event.Step != record.Step || event.EventType != EventType(record.EventType) ||
		event.Service != record.Service || event.Op != record.Op || event.ScopeKey != record.ScopeKey {
		t.Fatalf("unexpected SDK fields: step=%d kind=%q service=%q op=%q scope=%q",
			event.Step, event.EventType, event.Service, event.Op, event.ScopeKey)
	}
	replayed := reflect.ValueOf(event.toEngine())
	for i := range fields.NumField() {
		if got, want := replayed.Field(i).Interface(), fields.Field(i).Interface(); !reflect.DeepEqual(got, want) {
			t.Errorf("round trip changed %s: got %v, want %v", fields.Type().Field(i).Name, got, want)
		}
	}

	event.Service = "edited"
	if got := event.toEngine().Service; got != event.Service {
		t.Errorf("replay service = %q, want %q", got, event.Service)
	}
}
