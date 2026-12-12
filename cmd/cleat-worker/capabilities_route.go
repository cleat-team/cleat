package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/cleat-team/cleat/contract"
	"github.com/cleat-team/cleat/deploy/capabilities"
	"github.com/cleat-team/cleat/engine"
)

// handleCapabilities serves GET /api/admin/capabilities: the operator-contract view
// of what THIS process claims to serve, now (cleat#4946 slice 1).
//
// The body is contract.ServedAdvertisement, a declared wire type with json tags. It is
// rebuilt per request because the change feed's availability is a database setting an
// administrator may flip without a restart (design E25), so it is never cached at
// startup.
func (s *apiServer) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.worker == nil {
		slog.Error("capabilities route: the api server has no worker")
		s.writeError(w, http.StatusNotImplemented, "the capability advertisement is unavailable on this server")
		return
	}

	shape, err := processShape(s.store, s.factory)
	if err != nil {
		// An empty dialect would flow into unavailable {kind: dialect, name: ""}, a
		// nonsense claim. Refuse the request rather than build a form from it.
		slog.Error("capabilities route: the database dialect could not be read", "error", err)
		s.writeError(w, http.StatusNotImplemented, "the worker's database dialect could not be read, so its capability shape is unknown")
		return
	}

	reg, err := loadedRegistry()
	if err != nil {
		slog.Error("capabilities route: the embedded registry could not be read", "error", err)
		s.writeError(w, http.StatusNotImplemented, "the capability registry could not be read")
		return
	}
	ad, err := embeddedFileAd()
	if err != nil {
		slog.Error("capabilities route: the embedded advertisement could not be read", "error", err)
		s.writeError(w, http.StatusNotImplemented, "the capability advertisement could not be read")
		return
	}

	// Set explicitly, NOT left at its zero value: a worker started with
	// --enable-workflow-fetch on must report call.cleat_fetch as served, and the
	// flag-off case cannot tell a wired field from an unwired one.
	shape.WorkflowFetchEnabled = s.worker.workflowFetch
	reader := s.readChangeFeedSwitch
	served, err := contract.BuildServed(reg, ad, shape,
		effectiveLimits(s.worker, s.maxBodySize, s.maxPriorityMagnitude),
		func() (bool, error) {
			// The read is lazy: BuildServed invokes this only when the change-feed row
			// is applicable, i.e. on an unsharded PostgreSQL worker. MySQL, SQL Server
			// and a sharded worker never send a PostgreSQL-shaped SELECT here.
			if reader == nil {
				return false, fmt.Errorf("%w: no change-feed switch reader is configured", errSwitchUnread)
			}
			v, err := reader(r.Context())
			if err != nil {
				return false, fmt.Errorf("%w: %v", errSwitchUnread, err)
			}
			return v, nil
		})
	if err != nil {
		slog.Error("capabilities route: could not build the served advertisement", "error", err)
		if errors.Is(err, errSwitchUnread) {
			s.writeError(w, http.StatusNotImplemented, "the change-feed switch state could not be read")
		} else {
			s.writeError(w, http.StatusNotImplemented, "the capability advertisement could not be built")
		}
		return
	}
	s.writeJSON(w, http.StatusOK, served)
}

// errSwitchUnread marks a change-feed switch read failure, so the handler can answer
// with the message that names the cause rather than a generic build failure.
var errSwitchUnread = errors.New("change-feed switch unread")

// processShape resolves the shape facts the served form is judged against: the
// database dialect and whether this is a sharded worker. The handler and startup both
// call it, so they cannot disagree about the shape.
func processShape(store engine.WorkflowStore, factory engine.StoreFactory) (contract.Shape, error) {
	var dialect string
	if factory != nil {
		dialect = string(factory.Dialect())
	}
	if dialect == "" {
		return contract.Shape{}, errors.New("the database dialect could not be read")
	}
	sharded := false
	if store != nil {
		_, sharded = store.(*engine.ShardedStore)
	}
	if !sharded && factory != nil {
		_, sharded = factory.(*shardedStoreFactory)
	}
	return contract.Shape{Dialect: dialect, Sharded: sharded}, nil
}

// serveCapabilityAdvertisement validates the embedded file form against the embedded
// registry at startup. It refuses (returns an error) on R1, R3, R4, R7 and R10, and
// reports R2 without refusing: advertising less than the registry is true, and
// refusing would leave a tier under construction unable to run at all
// (tier-capabilities.md §7.1).
//
// The built Served form is deliberately unused. Startup validates the FILE form; E25
// requires the route to rebuild the served form per request with the real database
// switch, so taking startup's build as the advertisement would freeze a value an
// administrator can flip without a restart. R4(i) and R4(ii) hold whichever state the
// change-feed id takes, so the constant-false reader cannot turn a valid form into a
// refusal.
func serveCapabilityAdvertisement(worker *Worker, store engine.WorkflowStore, factory engine.StoreFactory, maxBodySize int64, maxPriorityMagnitude int) error {
	shape, err := processShape(store, factory)
	if err != nil {
		return err
	}
	reg, err := loadedRegistry()
	if err != nil {
		return err
	}
	ad, err := embeddedFileAd()
	if err != nil {
		return err
	}
	res, err := contract.Serve(reg, ad, shape,
		effectiveLimits(worker, maxBodySize, maxPriorityMagnitude),
		func() (bool, error) { return false, nil })
	if err != nil {
		return err
	}
	if len(res.NonConforming) > 0 {
		slog.Warn("the capability advertisement is non-conforming",
			"missing", strings.Join(res.NonConforming, ", "))
	}
	return nil
}

// loadedRegistry and embeddedFileAd parse the immutable embedded data once and share
// the result between startup and the route. Startup calls both first, so by the time a
// request is served they are cached; an error after a successful startup is
// unreachable, and is answered with the same 501 convention as a switch-read failure.
var (
	loadedRegistry = sync.OnceValues(func() (*contract.Registry, error) {
		return contract.Load()
	})
	embeddedFileAd = sync.OnceValues(func() (*contract.FileAdvertisement, error) {
		return contract.ParseAdvertisement(capabilities.Bytes())
	})
)

// changeFeedSwitchReader returns the reader the capabilities route injects. The
// empty-schema rule is the shard check's (change_feed_sharded_check.go); it is
// inlined here because shardSchema takes a shardMigrationTarget.
func changeFeedSwitchReader(db *sql.DB, schema string) func(context.Context) (bool, error) {
	if schema == "" {
		schema = "public"
	}
	return func(ctx context.Context) (bool, error) {
		return changeFeedEnabledIn(ctx, db, schema)
	}
}

// effectiveLimits is the served form's limits: the values this process actually runs,
// not the file form's defaults. A zero value cannot reach the wire as "0s"
// (--wasm-instance-timeout documents 0 as "use the engine default"), and a nil or
// non-positive memory limit becomes the engine's default.
func effectiveLimits(worker *Worker, maxBodySize int64, maxPriorityMagnitude int) contract.Limits {
	l := contract.Limits{
		MaxBodySize:          maxBodySize,
		MaxPriorityMagnitude: maxPriorityMagnitude,
		WasmMemoryMaxMB:      int(engine.DefaultWasmtimeMemoryLimitBytes >> 20),
		WasmInstanceTimeout:  engine.DefaultWasmtimeExecutionTimeout.String(),
	}
	if worker == nil {
		return l
	}
	l.MaxQueued = worker.maxQueued
	if worker.wasmMemoryMaxMB != nil && *worker.wasmMemoryMaxMB > 0 {
		l.WasmMemoryMaxMB = *worker.wasmMemoryMaxMB
	}
	if worker.wasmInstanceTimeout > 0 {
		l.WasmInstanceTimeout = worker.wasmInstanceTimeout.String()
	}
	return l
}
