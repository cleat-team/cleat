package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

type workflowMemoryRead struct {
	name    string
	version int
}

type workflowMemoryStore struct {
	*mockStore
	reads       []workflowMemoryRead
	request     int
	readErr     error
	onRead      func(context.Context)
	digestReads int
}

func (s *workflowMemoryStore) LoadWorkflowMaxMemoryMB(ctx context.Context, name string, version int) (int, error) {
	s.reads = append(s.reads, workflowMemoryRead{name, version})
	if s.onRead != nil {
		s.onRead(ctx)
	}
	return s.request, s.readErr
}

func (s *workflowMemoryStore) GetWASMDigest(context.Context, string, int) (string, error) {
	s.digestReads++
	return engine.WASMDigest(memoryLimitTestWASM), nil
}

var memoryLimitTestWASM = []byte{0, 'a', 's', 'm', 1, 0, 0, 0}

type workflowMemoryBackend struct {
	guestStub
	requests   []int
	executions int
}

func (b *workflowMemoryBackend) PerExecutionWithMemoryLimit(_ time.Duration, request int) engine.WasmBackend {
	b.requests = append(b.requests, request)
	return b
}

func (b *workflowMemoryBackend) Execute(context.Context, []byte, string, json.RawMessage, engine.HostHandler) (*engine.ExecResult, error) {
	b.executions++
	return &engine.ExecResult{Result: "{}"}, nil
}

type memoryLimitDispatch struct {
	w                      *Worker
	store                  *workflowMemoryStore
	backend                *workflowMemoryBackend
	byteLoads, lengthReads int
	completed, failed      int
	releases               []memoryLimitRelease
}

type memoryLimitRelease struct {
	id, worker string
	generation int64
	wake       time.Time
}

func newMemoryLimitDispatch(t *testing.T, reader bool) *memoryLimitDispatch {
	t.Helper()
	f := &memoryLimitDispatch{backend: &workflowMemoryBackend{}}
	ms := &mockStore{
		loadWASMFn: func(context.Context, string, int) ([]byte, error) {
			f.byteLoads++
			return memoryLimitTestWASM, nil
		},
		getWASMLengthFn: func(context.Context, string, int) (int64, error) {
			f.lengthReads++
			return int64(len(memoryLimitTestWASM)), nil
		},
		releaseWorkflowFn: func(_ context.Context, id, worker string, generation int64, wake time.Time) error {
			f.releases = append(f.releases, memoryLimitRelease{id, worker, generation, wake})
			return nil
		},
		finalizeWorkflowSegmentFn: func(_ context.Context, _, _ string, _ int64, _ []engine.EventRecord, status, _, _, _ string, _ map[string]string, _ time.Time) error {
			if status != "done" {
				t.Errorf("unexpected final segment status %q", status)
			}
			f.completed++
			return nil
		},
		failWorkflowFn: func(context.Context, string, string, int64, string, string, string, map[string]string) error {
			f.failed++
			return nil
		},
	}
	f.store = &workflowMemoryStore{mockStore: ms}
	f.w = newTestWorker(ms)
	t.Cleanup(f.w.cancel)
	f.w.storeTenantID = tenantSelf
	f.w.wasmtimeBackend = f.backend
	var tenantStore engine.WorkflowStore = ms
	if reader {
		tenantStore = f.store
	}
	f.w.storeFactory = &recordingFactory{store: tenantStore}
	return f
}

func (f *memoryLimitDispatch) run(id string) {
	runExecuteWorkflow(f.w, &engine.WorkflowInstance{
		ID: id, TenantID: tenantOther, DefName: "test-def", DefVersion: 7, Generation: 3,
		Input: json.RawMessage(`{"__entry_point":"run"}`),
	})
}

func TestExecuteWorkflowReadsMemoryLimitOnWarmWasmCache(t *testing.T) {
	f := newMemoryLimitDispatch(t, true)
	f.w.wasmDiskCache = engine.NewWasmDiskCache(t.TempDir(), 100)
	wrongTenant := &workflowMemoryStore{mockStore: f.store.mockStore, request: 99}
	f.w.store = wrongTenant

	f.store.request = 32
	f.run("cold")
	f.store.request = 48
	f.run("memory")
	if f.byteLoads != 1 || f.lengthReads != 1 {
		t.Fatalf("memory hit: loads=%d, length checks=%d", f.byteLoads, f.lengthReads)
	}

	f.w.wasmCache.remove(wasmCacheKey(tenantOther, "test-def", 7))
	if got := f.w.wasmDiskCache.LookupDef(tenantOther, "test-def", 7); !slices.Equal(got, memoryLimitTestWASM) {
		t.Fatalf("disk cache is missing the unchanged definition: %x", got)
	}
	digestsBefore := f.store.digestReads
	f.store.request = 64
	f.run("disk")
	if f.byteLoads != 1 || f.lengthReads != 1 || f.store.digestReads != digestsBefore+1 {
		t.Errorf("disk hit: loads=%d, length checks=%d, digest checks during run=%d", f.byteLoads, f.lengthReads, f.store.digestReads-digestsBefore)
	}
	wantRead := workflowMemoryRead{"test-def", 7}
	if !slices.Equal(f.store.reads, []workflowMemoryRead{wantRead, wantRead, wantRead}) || len(wrongTenant.reads) != 0 {
		t.Errorf("claimed tenant reads=%v, worker tenant reads=%v", f.store.reads, wrongTenant.reads)
	}
	if !slices.Equal(f.backend.requests, []int{32, 48, 64}) || f.backend.executions != 3 || f.completed != 3 {
		t.Errorf("requests=%v, executions=%d, completed=%d", f.backend.requests, f.backend.executions, f.completed)
	}
}

func TestExecuteWorkflowMemoryLimitReadFailureReleasesClaim(t *testing.T) {
	for _, tc := range []struct {
		name string
		warm bool
		err  error
	}{
		{"missing cold", false, sql.ErrNoRows},
		{"missing warm", true, fmt.Errorf("read definition: %w", sql.ErrNoRows)},
		{"driver error warm", true, errors.New("connection unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMemoryLimitDispatch(t, true)
			if tc.warm {
				f.run("warmup")
			}
			before := time.Now()
			executions, completed, reads := f.backend.executions, f.completed, len(f.store.reads)
			loads, lengths, digests := f.byteLoads, f.lengthReads, f.store.digestReads
			f.store.readErr = tc.err
			f.run("blocked")
			if len(f.releases) != 1 {
				t.Fatalf("releases=%v, want one release", f.releases)
			}
			got := f.releases[0]
			if got.id != "blocked" || got.worker != f.w.id || got.generation != 3 || got.wake.Before(before.Add(defaultUnservableBackoff)) {
				t.Errorf("unexpected release: %+v", got)
			}
			if f.backend.executions != executions || f.completed != completed || f.failed != 0 {
				t.Errorf("metadata error reached guest or terminal write: executions=%d, completed=%d, failed=%d", f.backend.executions, f.completed, f.failed)
			}
			if f.byteLoads != loads || f.lengthReads != lengths || f.store.digestReads != digests ||
				!slices.Equal(f.store.reads[reads:], []workflowMemoryRead{{"test-def", 7}}) {
				t.Errorf("metadata error should stop before byte lookup: loads=%d, lengths=%d, digests=%d, reads=%v", f.byteLoads, f.lengthReads, f.store.digestReads, f.store.reads)
			}

			f.store.readErr = nil
			f.run("healthy")
			if f.backend.executions != executions+1 || f.completed != completed+1 || len(f.releases) != 1 {
				t.Errorf("healthy control: executions=%d, completed=%d, releases=%v", f.backend.executions, f.completed, f.releases)
			}
		})
	}
}

func TestExecuteWorkflowMemoryLimitReadStopsWithRun(t *testing.T) {
	for _, stop := range []string{"shutdown", "fenced"} {
		t.Run(stop, func(t *testing.T) {
			f := newMemoryLimitDispatch(t, true)
			f.store.readErr = context.Canceled
			f.store.onRead = func(context.Context) {
				if stop == "shutdown" {
					f.w.cancel()
				} else {
					f.w.fencedRuns.Store("stopped", int64(3))
				}
			}
			f.run("stopped")
			want := []memoryLimitRelease{{id: "stopped", worker: f.w.id, generation: 3}}
			if !slices.Equal(f.releases, want) {
				t.Errorf("releases = %+v, want %+v", f.releases, want)
			}
			if f.backend.executions != 0 || f.completed != 0 || f.failed != 0 {
				t.Errorf("stopped run executed or wrote an outcome: executions=%d, completed=%d, failed=%d", f.backend.executions, f.completed, f.failed)
			}
		})
	}
}

func TestExecuteWorkflowMemoryLimitDefaults(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reader bool
	}{
		{"absent reader", false},
		{"successful zero", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMemoryLimitDispatch(t, tc.reader)
			f.run("default")
			if !slices.Equal(f.backend.requests, []int{0}) || f.backend.executions != 1 || f.completed != 1 {
				t.Errorf("default execution: requests=%v, executions=%d, completed=%d", f.backend.requests, f.backend.executions, f.completed)
			}
			var want []workflowMemoryRead
			if tc.reader {
				want = []workflowMemoryRead{{"test-def", 7}}
			}
			if !slices.Equal(f.store.reads, want) {
				t.Errorf("definition reads=%v, want %v", f.store.reads, want)
			}
		})
	}
}
