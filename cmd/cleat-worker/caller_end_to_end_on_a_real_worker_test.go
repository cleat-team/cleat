package main

// cleat#4514, end to end on the real binary and PostgreSQL: an HTTP-origin update and an
// HTTP-origin signal each record the caller the request authenticated as on the history event, and
// each leaves the audit row joined to the request row it wrote.
//
// This is the only place the WHOLE path is exercised: the handler writes the caller on the request
// row, the poll site copies it onto the event, and the history API returns it -- none of which a
// mock store can show, because only a running engine polls.
//
// PostgreSQL only, on purpose. The MySQL and SQL Server store halves are measured by their own CI
// tests (#4772, #4773); the CI jobs that run ./cmd/cleat-worker are PostgreSQL-only, so an
// end-to-end arm on the other two would skip everywhere it ran.

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// callerAuditRow is one audit row's two joinable columns.
type callerAuditRow struct {
	userID   string
	metadata []byte
}

// callerSubject is the subject an API-key request authenticates as (auth.KeySubjectPrefix).
func callerSubject(keyID string) string { return "key:" + keyID }

// callerDoc is the caller document the store records and the poll copies onto the event.
func callerDoc(subject string) string { return `{"sub":"` + subject + `"}` }

// decodeCallerNote decodes an audit row's metadata. json.Marshal sorts a map's keys, so the
// assertions below compare decoded values and never the document's byte order.
func decodeCallerNote(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("audit metadata is not a JSON object: %q: %v", raw, err)
	}
	return doc
}

// TestHandlerCallerARealWorkerRecordsTheCallerAndJoinsTheAuditRow drives the two routes against a
// real worker with a real API key, then reads the event from /history and the request row and the
// audit row from the scratch database.
//
// SKIP: PostgreSQL is not configured. In CI both jobs that run this package set CLEAT_TEST_DB, so
// the skip is a local-environment fact, recorded in scripts/skip-baseline.txt.
func TestHandlerCallerARealWorkerRecordsTheCallerAndJoinsTheAuditRow(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the worker binary")
	}
	pg := deployDialect{"postgres", "CLEAT_TEST_POSTGRES", "postgres"}
	if pg.admin() == "" {
		t.Skipf("%s and CLEAT_TEST_DB are unset, skipping PostgreSQL", pg.env)
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "cleat-worker")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cleat-worker")
	build.Dir = repoRoot
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/cleat-worker: %v\n%s", err, out)
	}
	wasmDir := t.TempDir()
	cb := exec.Command("go", "run", "./cmd/cleat", "build", "--target", "go", "-o", wasmDir, "./testdata/updatedispatch")
	cb.Dir = repoRoot
	if out, err := cb.CombinedOutput(); err != nil {
		t.Fatalf("cleat build of the fixture: %v\n%s", err, out)
	}
	files, _ := filepath.Glob(filepath.Join(wasmDir, "*.wasm"))
	if len(files) != 1 {
		t.Fatalf("PRECONDITION FAILED: cleat build produced %d .wasm files, want 1", len(files))
	}
	wasmBytes, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}

	ownerDSN, db := deployScratch(t, pg)
	if code, out := runWorker(t, bin, nil, "--driver=postgres", "--db="+ownerDSN, "--migrate-only"); code != 0 {
		t.Fatalf("--migrate-only exited %d:\n%s", code, out)
	}
	appDSN := pgAppRoleDSN(t, db, ownerDSN)

	// Key A is minted by the binary; the default tenant is the one it names.
	code, minted := runWorker(t, bin, nil, "--driver=postgres", "--db="+ownerDSN,
		"--generate-api-key", "00000000-0000-0000-0000-000000000000")
	if code != 0 {
		t.Fatalf("--generate-api-key exited %d:\n%s", code, minted)
	}
	m := regexp.MustCompile(`(?m)^Key:\s*(\S+)`).FindStringSubmatch(minted)
	if m == nil {
		t.Fatalf("PRECONDITION FAILED: --generate-api-key printed no `Key:` line:\n%s", minted)
	}
	keyASecret := m[1]

	cmd := exec.Command(bin, "--driver=postgres", "--db="+appDSN, "--migrate-db="+ownerDSN,
		"--api-addr=127.0.0.1:0")
	cmd.Env = os.Environ()
	var out syncBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	defer func() { _ = cmd.Process.Kill(); <-exited }()

	httpc := &http.Client{Timeout: 10 * time.Second}
	var base string
	healthy := false
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline) && !healthy; {
		select {
		case <-exited:
			t.Fatalf("the worker exited before it served:\n%s", tail(out.String(), 4000))
		default:
		}
		if a := boundAPIAddr(out.String()); a != "" {
			base = "http://" + a
		}
		if base != "" {
			if resp, err := httpc.Get(base + "/healthz"); err == nil {
				resp.Body.Close()
				healthy = resp.StatusCode == http.StatusOK
			}
		}
		if !healthy {
			time.Sleep(300 * time.Millisecond)
		}
	}
	if !healthy {
		t.Fatalf("the worker did not become healthy:\n%s", tail(out.String(), 4000))
	}

	do := func(key, method, path, body string) (int, string) {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, base+path, rd)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpc.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(b))
	}
	doKeyed := func(key, idemKey, method, path, body string) (int, string) {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, base+path, rd)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", idemKey)
		resp, err := httpc.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(b))
	}

	// 1. The keys, and their ids. GET /api/keys lists the tenant's own keys; key A is the one
	// --generate-api-key minted. Key B is a second key of the SAME tenant, minted for the
	// rotation case.
	var keyAList struct {
		Keys []struct {
			KeyID string `json:"key_id"`
		} `json:"keys"`
	}
	if s, b := do(keyASecret, "GET", "/api/keys", ""); s != http.StatusOK {
		t.Fatalf("PRECONDITION FAILED: GET /api/keys = %d %s", s, b)
	} else if err := json.Unmarshal([]byte(b), &keyAList); err != nil || len(keyAList.Keys) != 1 {
		t.Fatalf("PRECONDITION FAILED: want exactly one key, got %s (%v)", b, err)
	}
	keyAID := keyAList.Keys[0].KeyID
	var mintedB struct {
		Key struct {
			KeyID  string `json:"key_id"`
			Secret string `json:"secret"`
		} `json:"key"`
	}
	if s, b := do(keyASecret, "POST", "/api/keys", `{"description":"rotation"}`); s != http.StatusCreated {
		t.Fatalf("PRECONDITION FAILED: minting key B = %d %s", s, b)
	} else if err := json.Unmarshal([]byte(b), &mintedB); err != nil || mintedB.Key.Secret == "" || mintedB.Key.KeyID == "" {
		t.Fatalf("PRECONDITION FAILED: key B's mint response = %s (%v)", b, err)
	}
	keyBSecret, keyBID := mintedB.Key.Secret, mintedB.Key.KeyID
	if keyAID == keyBID {
		t.Fatalf("PRECONDITION FAILED: the two keys have the same id %q", keyAID)
	}

	// 2. Start the fixture. testdata/updatedispatch registers a `bump` update handler and waits in
	// 20 one-second slices for a signal named `never`, IGNORING what the wait returns, so a
	// delivered signal is recorded as an event and the run carries on instead of finishing.
	//
	// That is load-bearing here and not a preference. finalize_workflow_status PURGES a `done`
	// workflow's event_history (READ: engine/db.go's completeWorkflow doc, "a 'done' workflow's
	// events ARE purged at finalize"), so the obvious fixture -- one that ends on the `done` signal
	// -- has no history to read a moment after the signal is delivered. MEASURED while writing this
	// test: the run's event_history went from 56 rows to 0 in the seconds after its `done` signal.
	const def = "update-dispatch"
	pl, _ := json.Marshal(map[string]string{"name": def, "wasm_bytes_base64": base64.StdEncoding.EncodeToString(wasmBytes)})
	if s, b := do(keyASecret, "POST", "/api/definitions", string(pl)); s != http.StatusCreated && s != http.StatusOK {
		t.Fatalf("PRECONDITION FAILED: deploying %s = %d %s", def, s, b)
	}
	s, b := do(keyASecret, "POST", "/api/workflows/"+def+"/start", `{"input":{}}`)
	if s != http.StatusCreated {
		t.Fatalf("start = %d %s", s, b)
	}
	var started struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(b), &started); err != nil || started.ID == "" {
		t.Fatalf("start's response = %s (%v)", b, err)
	}
	runID := started.ID

	// readHistory decodes /history once. waitEvent polls it until an event of type want appears.
	readHistory := func() ([]map[string]any, bool) {
		t.Helper()
		s, b := do(keyASecret, "GET", "/api/workflows/"+runID+"/history", "")
		if s != http.StatusOK {
			return nil, false
		}
		var events []map[string]any
		if err := json.Unmarshal([]byte(b), &events); err != nil {
			return nil, false
		}
		return events, true
	}
	waitEvent := func(want string) map[string]any {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			events, ok := readHistory()
			if !ok {
				continue
			}
			for _, e := range events {
				if e["type"] == want {
					return e
				}
			}
		}
		t.Fatalf("no %q event appeared in /history within the run's 20-slice life\n--- worker tail ---\n%s", want, tail(out.String(), 4000))
		return nil
	}

	updatePath := "/api/workflows/" + runID + "/update/bump"
	signalPath := "/api/workflows/" + runID + "/signal"
	const idemKey = "caller-rotation-case"

	// 3. Send everything that needs a LIVE run first, before the slices run out: the update, the
	// keyless signal whose delivery event this arm reads, and the keyed `rotate` signal (which the
	// fixture never awaits, so its row stays and can be joined).
	if s, b := do(keyASecret, "POST", updatePath, `{"by":1}`); s != http.StatusAccepted {
		t.Fatalf("update bump = %d %s", s, b)
	}
	if s, b := do(keyASecret, "POST", signalPath, `{"signal_name":"never"}`); s != http.StatusOK {
		t.Fatalf("keyless never signal = %d %s", s, b)
	}
	if s, b := doKeyed(keyASecret, idemKey, "POST", signalPath, `{"signal_name":"rotate"}`); s != http.StatusOK {
		t.Fatalf("keyed rotate signal = %d %s", s, b)
	}

	// 4. THE EVENTS, read while the run is alive. An HTTP-origin update and an HTTP-origin signal
	// each carry the subject the request authenticated as.
	updateEvent := waitEvent("update_received")
	if got, want := updateEvent["caller"], callerDoc(callerSubject(keyAID)); got != want {
		t.Errorf("the update_received event's caller = %v, want %q -- the handler must record the request's subject and the poll must copy it", got, want)
	}
	signalEvent := waitEvent("signal_received")
	if got, want := signalEvent["caller"], callerDoc(callerSubject(keyAID)); got != want {
		t.Errorf("the signal_received event's caller = %v, want %q -- the keyless delivery path must record the caller too", got, want)
	}

	// 5. THE ROTATION CASE can be settled while the run is still alive or after it ends: it is the
	// idempotency key's answer, not the run's. The same key sent by a DIFFERENT subject is still
	// `already`, and nothing compares callers. Mutant: refuse when the caller differs -- the
	// 200/idempotent_replay:true assertion goes red.
	if s, b := doKeyed(keyBSecret, idemKey, "POST", signalPath, `{"signal_name":"rotate"}`); s != http.StatusOK {
		t.Fatalf("the rotation replay = %d %s, want 200: a repeat with a different subject is still the same signal (design row 6)", s, b)
	} else if !strings.Contains(b, `"idempotent_replay":true`) {
		t.Errorf("the rotation replay did not answer idempotent_replay:true: %s", b)
	}

	// auditRows reads the audit rows for one path and one subject, in chain order.
	auditRows := func(path, subject string) []callerAuditRow {
		t.Helper()
		rows, err := db.Query(`SELECT user_id, metadata FROM audit_events WHERE path = $1 AND user_id = $2 ORDER BY seq ASC`, path, subject)
		if err != nil {
			t.Fatalf("reading audit_events for %s / %s: %v", path, subject, err)
		}
		defer rows.Close()
		var got []callerAuditRow
		for rows.Next() {
			var r callerAuditRow
			var uid sql.NullString
			if err := rows.Scan(&uid, &r.metadata); err != nil {
				t.Fatal(err)
			}
			r.userID = uid.String
			got = append(got, r)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return got
	}
	// waitAudit polls until exactly want rows exist (it fails on more, so a duplicate is never
	// silently tolerated). The audit queue retries a failed append for up to 60s
	// (plugins/auditlog/queue.go's defaultRetryDeadline), so the bound is generous and the failure
	// says how long it waited.
	waitAudit := func(path, subject string, want int) []callerAuditRow {
		t.Helper()
		start := time.Now()
		var last []callerAuditRow
		for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
			last = auditRows(path, subject)
			if len(last) >= want {
				if len(last) > want {
					t.Errorf("%s: %d audit rows for %s, want exactly %d", path, len(last), subject, want)
				}
				return last
			}
		}
		t.Fatalf("waited %s and only %d of %d audit rows appeared for %s on %s\n--- worker tail ---\n%s",
			time.Since(start).Round(time.Second), len(last), want, subject, path, tail(out.String(), 4000))
		return nil
	}

	// 6. THE UPDATE'S AUDIT JOIN: the row's update_request_id is the request row's id, which is the
	// id inside the event's composite key. The two share a NAME and not a VALUE.
	updRows := waitAudit(updatePath, callerSubject(keyAID), 1)
	updateNote := decodeCallerNote(t, updRows[0].metadata)
	noted, _ := updateNote["update_request_id"].(string)
	if noted == "" {
		t.Fatalf("the update's audit row carries no update_request_id: %q", updRows[0].metadata)
	}
	if len(updateNote) != 1 {
		t.Errorf("the update's audit note carries %d keys (%v); only the request id is known", len(updateNote), updateNote)
	}
	var rowCount int
	if err := db.QueryRow(`SELECT count(*) FROM workflow_update_requests WHERE workflow_id = $1 AND update_name = 'bump'`, runID).Scan(&rowCount); err != nil {
		t.Fatal(err)
	}
	if rowCount != 1 {
		t.Fatalf("PRECONDITION FAILED: %d workflow_update_requests rows for the bump update, want exactly 1", rowCount)
	}
	var rowRequestID string
	if err := db.QueryRow(`SELECT request_id FROM workflow_update_requests WHERE workflow_id = $1 AND update_name = 'bump'`, runID).Scan(&rowRequestID); err != nil {
		t.Fatal(err)
	}
	composite, _ := updateEvent["update_request_id"].(string)
	extracted := callerExtractRequestID(t, composite)
	if noted != rowRequestID || extracted != rowRequestID {
		t.Errorf("the join does not close: audit note names %q, the row is %q, the event's key %q yields %q",
			noted, rowRequestID, composite, extracted)
	}

	// 7. THE SIGNALS' AUDIT NOTES. Two deliveries under key A: the keyless `never` (its row was
	// deleted when the guest consumed it, so the audit note is the ONLY durable copy of that link)
	// and the keyed `rotate` (the guest never awaits it, so its row stays and the note can be joined
	// to it).
	//
	// Both notes carry delivered_to, because a receipt says where a signal was STORED, not what the
	// guest has consumed; the discriminator is the row: `rotate`'s signal id is still in
	// workflow_signals, and `never`'s is not.
	var signalRowCount int
	if err := db.QueryRow(`SELECT count(*) FROM workflow_signals WHERE workflow_id = $1 AND signal_name = 'rotate'`, runID).Scan(&signalRowCount); err != nil {
		t.Fatal(err)
	}
	if signalRowCount != 1 {
		t.Fatalf("PRECONDITION FAILED: %d workflow_signals rows for rotate, want exactly 1", signalRowCount)
	}
	var rotateID int64
	if err := db.QueryRow(`SELECT id FROM workflow_signals WHERE workflow_id = $1 AND signal_name = 'rotate'`, runID).Scan(&rotateID); err != nil {
		t.Fatal(err)
	}

	sigRows := waitAudit(signalPath, callerSubject(keyAID), 2)
	rotateMeta, ok := callerFindSignalAudit(t, sigRows, func(note map[string]any) bool {
		id, _ := note["signal_id"].(float64)
		return int64(id) == rotateID
	})
	if !ok {
		t.Fatalf("no signal audit row names the rotate row's id %d: %v", rotateID, sigRows)
	}
	rotateNote := decodeCallerNote(t, rotateMeta)
	if got := rotateNote["delivered_to"]; got != runID {
		t.Errorf("the rotate signal's audit note names delivered_to %v, want %q", got, runID)
	}

	// The keyless delivery: a DIFFERENT positive signal id -- never "a row exists with the right
	// shape". If its note were never written the count stays at 1 and waitAudit times out red.
	keylessNote := callerOtherSignalAudit(t, sigRows, func(note map[string]any) bool {
		id, _ := note["signal_id"].(float64)
		return id > 0 && int64(id) != rotateID
	})
	if keylessNote == nil {
		t.Fatalf("no keyless-delivery audit row: the two key-A rows are %v; the delivery's note was never written", sigRows)
	}
	if got := keylessNote["delivered_to"]; got != runID {
		t.Errorf("the keyless signal's audit note names delivered_to %v, want the run it was delivered to %q", got, runID)
	}

	// 8. THE REPLAY NOTES NOTHING: key B's row exists (the request was audited) but carries no join.
	replayRows := waitAudit(signalPath, callerSubject(keyBID), 1)
	replayNote := decodeCallerNote(t, replayRows[0].metadata)
	if _, has := replayNote["signal_id"]; has {
		t.Errorf("the replay's audit note carries a signal_id (%v); a replay delivers nothing", replayNote)
	}
	if _, has := replayNote["delivered_to"]; has {
		t.Errorf("the replay's audit note carries delivered_to (%v); a replay delivers nothing", replayNote)
	}
	// The replay must not have been noted against key A as a third delivery.
	if got := len(auditRows(signalPath, callerSubject(keyAID))); got != 2 {
		t.Errorf("after the replay there are %d key-A signal audit rows, want 2 -- the replay must not be noted under key A", got)
	}
}

// callerFindSignalAudit returns the first row whose decoded note satisfies pred.
func callerFindSignalAudit(t *testing.T, rows []callerAuditRow, pred func(map[string]any) bool) ([]byte, bool) {
	t.Helper()
	for _, r := range rows {
		if pred(decodeCallerNote(t, r.metadata)) {
			return r.metadata, true
		}
	}
	return nil, false
}

// callerOtherSignalAudit is callerFindSignalAudit's complement, returning the decoded note of the
// first row satisfying pred, or nil.
func callerOtherSignalAudit(t *testing.T, rows []callerAuditRow, pred func(map[string]any) bool) map[string]any {
	t.Helper()
	for _, r := range rows {
		if note := decodeCallerNote(t, r.metadata); pred(note) {
			return note
		}
	}
	return nil
}

// callerExtractRequestID applies the procedure docs/reference/audit-log.md documents for reading a
// request id out of an update event's composite key: `u3:<len(name)>:<name><len(request id)>:<request id><promise id>`.
// An older key without the `u3:` prefix carries no request id and cannot be joined; this test only
// ever sees the current form.
func callerExtractRequestID(t *testing.T, key string) string {
	t.Helper()
	rest, ok := strings.CutPrefix(key, "u3:")
	if !ok {
		t.Fatalf("the event's update_request_id %q has no u3: prefix, so it carries no request id", key)
	}
	readField := func(s string) (string, string) {
		colon := strings.IndexByte(s, ':')
		if colon < 0 {
			t.Fatalf("malformed composite key %q: no ':' after a length", key)
		}
		n, err := strconv.Atoi(s[:colon])
		if err != nil || n < 0 || colon+1+n > len(s) {
			t.Fatalf("malformed composite key %q: length field %q", key, s[:colon])
		}
		return s[colon+1 : colon+1+n], s[colon+1+n:]
	}
	_, rest = readField(rest) // the update name
	requestID, _ := readField(rest)
	return requestID
}
