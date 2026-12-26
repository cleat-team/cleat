package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/unix"
)

func TestTenantProvisionSaveFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, provisionReply("created", provisionTestKeyID))
	}))
	defer srv.Close()
	configureProvisionTest(t, srv.URL)
	for _, tc := range []struct {
		name      string
		operation string
		fault     error
	}{
		{"partial write", "could not write key file", unix.ENOSPC},
		{"file sync", "could not sync key file", unix.EIO},
		{"directory sync EINVAL", "could not sync key file directory", unix.EINVAL},
		{"directory sync ENOTSUP", "could not sync key file directory", unix.ENOTSUP},
		{"file close", "could not close key file", unix.EIO},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "key")
			ops := tenantKeyOSOps()
			switch tc.name {
			case "partial write":
				ops.write = func(w io.Writer, key tenantKeyFile) error {
					fmt.Fprint(w, `{"tenant_id":`)
					return tc.fault
				}
			case "file sync":
				ops.sync = func(f *os.File) error {
					if f.Name() == path {
						return tc.fault
					}
					return f.Sync()
				}
			case "file close":
				ops.close = func(r *tenantKeyReservation) error {
					r.close()
					return tc.fault
				}
			default:
				ops.sync = func(f *os.File) error {
					if f.Name() == filepath.Dir(path) {
						return tc.fault
					}
					return f.Sync()
				}
			}
			res := invokeTenantProvisionWithOps(path, ops)
			res.check(t, 3, "", wantTenantUnsaved)
			if !strings.Contains(res.stderr, tc.operation+" "+fmt.Sprintf("%q", path)) ||
				strings.Contains(res.stderr, provisionTestKeyID) || strings.Contains(res.stderr, "confirm-tenant") {
				t.Fatal("save failure did not identify the operation safely")
			}
			requireNoReservation(t, path)
		})
	}
}

func invokeTenantProvisionWithOps(path string, ops tenantKeySaveOps) provisionCommandResult {
	return captureProvision(func(stdout, stderr *bytes.Buffer) int {
		return provisionTenantWithSaveOps(context.Background(), provisionArgs(path), stdout, stderr, ops)
	})
}

type tenantAnnouncementRecorder struct {
	bytes.Buffer
	onWrite func()
}

func (w *tenantAnnouncementRecorder) Write(p []byte) (int, error) {
	w.onWrite()
	return w.Buffer.Write(p)
}

func TestTenantProvisionAnnouncesAfterDurableSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, provisionReply("created", provisionTestKeyID))
	}))
	defer srv.Close()
	configureProvisionTest(t, srv.URL)
	var events []string
	ops := tenantKeyOSOps()
	write := ops.write
	ops.write = func(w io.Writer, k tenantKeyFile) error {
		events = append(events, "write")
		return write(w, k)
	}
	ops.sync = func(f *os.File) error {
		events = append(events, "sync "+filepath.Base(f.Name()))
		return f.Sync()
	}
	ops.close = func(r *tenantKeyReservation) error {
		events = append(events, "close")
		return r.close()
	}
	stdout := &tenantAnnouncementRecorder{onWrite: func() { events = append(events, "announce") }}
	var stderr bytes.Buffer
	code := provisionTenantWithSaveOps(context.Background(), provisionArgs(path), stdout, &stderr, ops)
	provisionCommandResult{code, stdout.String(), stderr.String()}.check(t, 0, "outcome created", "")
	want := []string{"write", "sync key", "sync " + filepath.Base(filepath.Dir(path)), "close", "announce", "announce"}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("durability and announcement order = %v, want %v", events, want)
	}
}

func TestTenantProvisionCleanupPreservesChangedPaths(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		code     int
		nonempty bool
	}{
		{"keyless replacement", 200, provisionReply("replayed", ""), 0, false},
		{"refusal replacement", 403, "", 1, false},
		{"ambiguous nonempty reservation", 502, "", 4, true},
		{"failed write replacement", 201, provisionReply("created", provisionTestKeyID), 3, false},
		{"successful write to replaced path", 201, provisionReply("created", provisionTestKeyID), 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "key")
			contents := "keep me"
			if tc.name == "keyless replacement" {
				// An empty replacement passes the size guard. Only the inode
				// check distinguishes it from the original reservation.
				contents = ""
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !tc.nonempty {
					if err := os.Rename(path, path+".original"); err != nil {
						t.Error("could not move the reservation")
					}
				}
				if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
					t.Error("could not change the output path")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			configureProvisionTest(t, srv.URL)
			ops := tenantKeyOSOps()
			if tc.name == "failed write replacement" {
				ops.write = func(io.Writer, tenantKeyFile) error { return unix.EIO }
			}
			res := invokeTenantProvisionWithOps(path, ops)
			wantOut := ""
			if tc.code == 0 {
				wantOut = "nothing written"
			}
			res.check(t, tc.code, wantOut, "warning: left key output path "+fmt.Sprintf("%q", path))
			after, err := os.ReadFile(path)
			if err != nil || string(after) != contents {
				t.Fatal("cleanup touched the changed path")
			}
		})
	}
}

func TestTenantProvisionRetriesAnUnsavedKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == tenantProvisionRoute {
			if attempts.Add(1) == 1 {
				w.WriteHeader(http.StatusCreated)
				fmt.Fprint(w, provisionReply("created", provisionTestKeyID))
			} else {
				fmt.Fprint(w, provisionReply("replayed", provisionTestOther))
			}
			return
		}
		var body struct {
			KeyID string `json:"key_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.URL.Path != tenantProvisionRoute+"/"+provisionTestTenant+"/confirm" {
			t.Error("unexpected confirm request")
			w.WriteHeader(http.StatusBadRequest)
		} else if body.KeyID != provisionTestOther || attempts.Load() != 2 {
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"reason":"no_provisional_key"}`)
		} else {
			fmt.Fprint(w, confirmReply(provisionTestOther, false))
		}
	}))
	defer srv.Close()
	configureProvisionTest(t, srv.URL)
	ops := tenantKeyOSOps()
	ops.write = func(io.Writer, tenantKeyFile) error { return unix.ENOSPC }
	invokeTenantProvisionWithOps(path, ops).check(t, 3, "", wantTenantUnsaved)
	invokeTenantConfirm(confirmArgs(path)).check(t, 2, "", "could not open key file")
	invokeTenantProvision(provisionArgs(path)).check(t, 0, "key "+provisionTestOther+", outcome replayed", "")
	stale := filepath.Join(t.TempDir(), "stale")
	writeProvisionFixture(t, stale, provisionKeyFixture(provisionTestTenant, provisionTestKeyID))
	invokeTenantConfirm(confirmArgs(stale)).check(t, 1, "", "this key was replaced or lapsed")
	invokeTenantConfirm(confirmArgs(path)).check(t, 0, "tenant key confirmed", "")
}

func TestTenantKeyFileReadsOnlyCompleteRegularFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "key")
	valid := provisionKeyFixture(provisionTestTenant, provisionTestKeyID)
	for _, data := range [][]byte{
		nil, append(bytes.Clone(valid), []byte("{}")...),
		provisionKeyFixture(defaultTenantID, provisionTestKeyID),
		provisionKeyFixture(provisionTestTenant, "invalid"),
		append(bytes.Clone(valid), bytes.Repeat([]byte(" "), 8<<10)...),
	} {
		writeProvisionFixture(t, path, data)
		if _, err := readTenantKeyFile(path); err == nil {
			t.Fatal("accepted an invalid key file")
		}
	}
	writeProvisionFixture(t, path, valid)
	fifo := filepath.Join(dir, "fifo")
	if err := unix.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	// Keep a writer available even if the nonblocking open is mutated away.
	fd, err := unix.Open(fifo, unix.O_RDWR|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if _, err := readTenantKeyFile(fifo); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatal("expected the FIFO to be rejected as a non-regular file")
	}
	key, err := readTenantKeyFile(path)
	if err != nil || key != (tenantKeyFile{provisionTestTenant, provisionTestKeyID, provisionTestSecret}) {
		t.Fatal("complete key file could not be read")
	}
}
