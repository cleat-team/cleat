// Command cleat-coverage-controller is the REFERENCE admission controller for the
// non-co-located schedule coverage guard (cleat#5142). It is not a production managed
// profile; see internal/schedulecoverage for what it does and what it does not.
//
//	cleat-coverage-controller --listen 127.0.0.1:8480 --registry registry.json --ledger-dir /var/lib/cleat-coverage
//
// CLEAT_COVERAGE_CONTROLLER_TOKEN is the bearer workers present (CLEAT_COVERAGE_ENROLLMENT_TOKEN
// on the worker side). Each registry engine target names an environment variable holding
// its cleat_coverage_mark_writer connection string; no connection string is ever logged.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/lib/pq"
	_ "github.com/microsoft/go-mssqldb"

	"github.com/google/uuid"

	sc "github.com/cleat-team/cleat/internal/schedulecoverage"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Getenv, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "cleat-coverage-controller:", err)
		os.Exit(1)
	}
}

// run serves until ctx is cancelled. It is called only from main and tests.
func run(ctx context.Context, args []string, getenv func(string) string, stderr io.Writer) error {
	fs := flag.NewFlagSet("cleat-coverage-controller", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", "", "address to listen on, e.g. 127.0.0.1:8480 (required; plain http, so keep it on loopback or behind a TLS terminator)")
	registryPath := fs.String("registry", "", "path to the registry JSON file (required)")
	ledgerDir := fs.String("ledger-dir", "", "directory for the durable ledger; keep it off storage snapshotted with the engine databases (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	token := getenv("CLEAT_COVERAGE_CONTROLLER_TOKEN")
	switch {
	case *listen == "":
		return errors.New("--listen is required")
	case *registryPath == "":
		return errors.New("--registry is required")
	case *ledgerDir == "":
		return errors.New("--ledger-dir is required")
	case token == "":
		return errors.New("CLEAT_COVERAGE_CONTROLLER_TOKEN is required")
	}
	logger := slog.New(slog.NewTextHandler(stderr, nil))

	reg, err := sc.LoadRegistry(*registryPath)
	if err != nil {
		return err
	}
	writers := map[uuid.UUID]sc.MarkWriter{}
	for _, t := range reg.Engines {
		dsn := getenv(t.MarkWriterDSNEnv)
		if dsn == "" {
			return fmt.Errorf("lineage %s: the environment variable named by mark_writer_dsn_env (%s) is empty", t.Lineage, t.MarkWriterDSNEnv)
		}
		// sql.Open does not connect, so one unreachable engine database does not stop
		// the controller or enrollments for unrelated aliases: that target's mark fails
		// (and the enrollment stays incomplete) when it is attempted.
		db, err := sql.Open(t.Dialect, dsn)
		if err != nil {
			return fmt.Errorf("lineage %s: the mark-writer connection string is not usable", t.Lineage)
		}
		defer db.Close()
		db.SetMaxOpenConns(2)
		writers[t.Lineage] = sc.SQLMarkWriter{DB: db, Dialect: t.Dialect}
	}
	ledger, err := sc.OpenFileLedger(*ledgerDir)
	if err != nil {
		return fmt.Errorf("ledger: %w", err)
	}
	defer ledger.Close()

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return errors.New("could not listen on --listen")
	}
	srv := &http.Server{
		Handler:           sc.NewHandler(sc.NewController(reg, ledger, writers), token),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
	}
	logger.Info("coverage controller listening", "addr", ln.Addr().String(), "engine_targets", len(reg.Engines), "plugin_targets", len(reg.Plugins))
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
		return nil
	}
}
