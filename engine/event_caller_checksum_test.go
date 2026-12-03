package engine

import (
	"bytes"
	"strings"
	"testing"
)

// The literals in this file were MEASURED on develop 307cec13 (cleat#4514's base, no engine change between it and 34ec8c2b) with a scratch probe run BEFORE the
// first edit of that change, go1.27.4 darwin/arm64:
//
//	go test ./engine/ -run TestZZEventCallerGoldens -count=1 -v
//
// They were NOT computed with the code under test. A golden recomputed by the code under test agrees with itself whatever the code does.

// eventCallerGoldenUpdate, eventCallerGoldenDelivery and eventCallerGoldenSend are the three records the probe hashed.
func eventCallerGoldenUpdate() EventRecord {
	return EventRecord{Step: 1, EventType: EventTypeUpdateReceived, UpdateHandlerName: "bump", UpdatePayload: `{"i":0}`, UpdateRequestID: "k"}
}

func eventCallerGoldenDelivery() EventRecord {
	return EventRecord{Step: 2, EventType: EventTypeSignalReceived, SignalName: "go", SignalPayload: `{"n":1}`}
}

// eventCallerGoldenSend is a run-to-run SEND as engine/signaller.go records it (Service and Op are the real constants), which must never carry a caller.
func eventCallerGoldenSend() EventRecord {
	return EventRecord{Step: 3, EventType: EventTypeSignalReceived, SignalName: "go", SignalPayload: `{"n":1}`,
		Service: SignalEventService, Op: SignalOpSend, Response: "delivered", RunID: "run-b"}
}

const (
	eventCallerSubject = `{"sub":"key:k1"}`

	eventCallerOldUpdateSum   = "c9e2c1e2408593b4"
	eventCallerOldUpdatePay   = `{"update_handler_name":"bump","update_payload":"{\"i\":0}","update_request_id":"k"}`
	eventCallerOldDeliverySum = "cac909e2f4be3208"
	eventCallerOldDeliveryPay = `{"signal_name":"go","signal_payload":"{\"n\":1}"}`
	eventCallerOldSendSum     = "42ba69a4564a1df3"
	eventCallerOldSendPay     = `{"op":"send","outcome":"delivered","service":"signal","signal_name":"go","signal_payload":"{\"n\":1}"}`

	// The payloads a new writer produces for the same two records with Caller = eventCallerSubject, and the checksum the OLD decoder (one with no "caller" arm)
	// recomputes from those bytes. Equal to the no-caller sums above: the old decoder drops the key.
	eventCallerNewUpdatePay      = `{"caller":"{\"sub\":\"key:k1\"}","update_handler_name":"bump","update_payload":"{\"i\":0}","update_request_id":"k"}`
	eventCallerNewDeliveryPay    = `{"caller":"{\"sub\":\"key:k1\"}","signal_name":"go","signal_payload":"{\"n\":1}"}`
	eventCallerOldDecoderUpdate  = "c9e2c1e2408593b4"
	eventCallerOldDecoderDeliver = "cac909e2f4be3208"
)

// An event with no caller has exactly the checksum, and the payload bytes, it had before cleat#4514: for an update, a delivery and a run-to-run send.
func TestEventCallerAbsentKeepsTheChecksumMeasuredBeforeIt(t *testing.T) {
	for _, tc := range []struct {
		name         string
		rec          EventRecord
		wantSum, pay string
	}{
		{"update_received", eventCallerGoldenUpdate(), eventCallerOldUpdateSum, eventCallerOldUpdatePay},
		{"signal_received delivery", eventCallerGoldenDelivery(), eventCallerOldDeliverySum, eventCallerOldDeliveryPay},
		{"signal_received send", eventCallerGoldenSend(), eventCallerOldSendSum, eventCallerOldSendPay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := eventRecordToPayload(tc.rec)
			if err != nil {
				t.Fatal(err)
			}
			if string(payload) != tc.pay {
				t.Errorf("payload = %s, want the bytes measured before cleat#4514: %s", payload, tc.pay)
			}
			if got := computeEventChecksum(tc.rec, ""); got != tc.wantSum {
				t.Errorf("checksum = %s, want %s (measured on 307cec13): an event with no caller changed its checksum", got, tc.wantSum)
			}
		})
	}
}

// Setting Caller moves the checksum of the two types that carry it, puts the key in the payload as a JSON STRING, and the key reads back. Every other type
// never carries it. The delivery gate is Caller != "" alone, with no Op condition, by choice: no record site sets Caller on a send, and none is added here.
func TestEventCallerSetMovesTheChecksumAndIsInThePayload(t *testing.T) {
	for _, tc := range []struct {
		name    string
		rec     EventRecord
		oldSum  string
		wantPay string
	}{
		{"update_received", eventCallerGoldenUpdate(), eventCallerOldUpdateSum, eventCallerNewUpdatePay},
		{"signal_received delivery", eventCallerGoldenDelivery(), eventCallerOldDeliverySum, eventCallerNewDeliveryPay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := tc.rec
			rec.Caller = eventCallerSubject
			payload, err := eventRecordToPayload(rec)
			if err != nil {
				t.Fatal(err)
			}
			if string(payload) != tc.wantPay {
				t.Errorf("payload = %s, want %s", payload, tc.wantPay)
			}
			if got := computeEventChecksum(rec, ""); got == tc.oldSum {
				t.Errorf("checksum with a caller = %s, the same as without: a tampered caller would verify", got)
			}
			var back EventRecord
			back.Step, back.EventType = rec.Step, rec.EventType
			populateFromPayload(&back, payload)
			if back.Caller != eventCallerSubject {
				t.Errorf("Caller after a payload round trip = %q, want %q", back.Caller, eventCallerSubject)
			}
			if got, want := computeEventChecksum(back, ""), computeEventChecksum(rec, ""); got != want {
				t.Errorf("checksum recomputed from the decoded record = %s, want %s", got, want)
			}
			// Another JSON type under the key is ignored, never decoded and re-marshalled.
			var other EventRecord
			other.Step, other.EventType = rec.Step, rec.EventType
			populateFromPayload(&other, []byte(`{"caller":{"sub":"x"}}`))
			if other.Caller != "" {
				t.Errorf("a nested-object caller in a payload was decoded into %q; the decode reads only a string", other.Caller)
			}
		})
	}
	for _, et := range allEventTypesForCarrierAudit {
		if et == EventTypeSignalReceived || et == EventTypeUpdateReceived {
			continue
		}
		rec := EventRecord{Step: 1, EventType: et, Caller: eventCallerSubject}
		payload, err := eventRecordToPayload(rec)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(payload, []byte(`"caller"`)) {
			t.Errorf("%s carries a caller key: %s", et, payload)
		}
	}
}

// A worker without this change fails verification of an event that carries a caller. The DECODER half is MEASURED here: the old decoder's checksum
// (eventCallerOldDecoder*) was measured on 307cec13 by decoding the new writer's bytes with no "caller" arm, and it differs from the checksum the new writer
// stored. In-tree this asserts only that the stored (new) checksum and what an old decoder recomputes differ, and that the chain verifier then reports a
// mismatch; what it adds over the test above is the old-decoder literals. An old BINARY verifying a row a new worker wrote through a database is UNMEASURED:
// a 307cec13 worktree calling VerifyWorkflowEvents on a database this branch wrote would measure it. The maintainer waived this case (cleat#4514).
func TestEventCallerAWorkerWithoutTheFieldFailsVerification(t *testing.T) {
	for _, tc := range []struct {
		name       string
		rec        EventRecord
		oldDecoder string
	}{
		{"update_received", eventCallerGoldenUpdate(), eventCallerOldDecoderUpdate},
		{"signal_received delivery", eventCallerGoldenDelivery(), eventCallerOldDecoderDeliver},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := tc.rec
			rec.Caller = eventCallerSubject
			stored := computeEventChecksum(rec, "") // what a new writer stores
			if stored == tc.oldDecoder {
				t.Fatalf("the stored checksum %s equals what an old decoder recomputes: an old worker would not notice the caller", stored)
			}
			// What an old decoder reads from the new bytes is the record without its caller.
			oldRead := rec
			oldRead.Caller = ""
			err := verifyEventChain("wf", []EventRecord{oldRead}, map[int]string{rec.Step: stored}, nil)
			if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
				t.Fatalf("an old-decoded record verified against the new stored checksum: %v", err)
			}
			if got := computeEventChecksum(oldRead, ""); got != tc.oldDecoder {
				t.Errorf("a record without its caller hashes to %s, want the literal measured on 307cec13, %s", got, tc.oldDecoder)
			}
		})
	}
}
