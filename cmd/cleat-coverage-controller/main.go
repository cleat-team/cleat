// Command cleat-coverage-controller is the REFERENCE admission controller for the
// non-co-located schedule coverage guard (cleat#5142). It is not a production managed
// profile; see internal/schedulecoverage for what it does and what it does not.
//
//	cleat-coverage-controller --listen 127.0.0.1:8480 --registry registry.json --ledger-dir /var/lib/cleat-coverage
//
// CLEAT_COVERAGE_CONTROLLER_TOKEN is the bearer workers present (CLEAT_COVERAGE_ENROLLMENT_TOKEN
// on the worker side). Each registry engine target names an environment variable holding
// its cleat_coverage_mark_writer connection string; no connection string is ever logged.
//
// The generation lifecycle (activate, revoke, prepare and recover) is served only when
// CLEAT_COVERAGE_OPERATOR_TOKEN is set, a bearer of its own that must differ from the
// worker's. A target that can be activated also names publisher_dsn_env (the
// cleat_coverage_publisher login) and reader_dsn_env (a runtime-role login), and the
// registry names deployment_id. A target that admits co-located workers names
// admission_token_env, the per-lineage credential those workers present to the admission
// routes (CLEAT_COVERAGE_ADMISSION_TOKEN on the worker side); it must differ from both
// tokens above and from every other lineage's. --fence-command is the program that fences a binding:
// without one every revoke and recovery refuses, because nothing could be fenced.
package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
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

// sameSecret compares two credentials without branching on where they differ.
func sameSecret(a, b string) bool {
	x, y := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(x[:], y[:]) == 1
}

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
	fenceCommand := fs.String("fence-command", "", "program run as <kind> <deployment> <lineage> <incarnation|-> to fence a binding; exit 0 means fenced (without it revoke and recovery refuse)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	token := getenv("CLEAT_COVERAGE_CONTROLLER_TOKEN")
	operatorToken := getenv("CLEAT_COVERAGE_OPERATOR_TOKEN")
	switch {
	case *listen == "":
		return errors.New("--listen is required")
	case *registryPath == "":
		return errors.New("--registry is required")
	case *ledgerDir == "":
		return errors.New("--ledger-dir is required")
	case token == "":
		return errors.New("CLEAT_COVERAGE_CONTROLLER_TOKEN is required")
	case operatorToken != "" && sameSecret(operatorToken, token):
		return errors.New("CLEAT_COVERAGE_OPERATOR_TOKEN must differ from CLEAT_COVERAGE_CONTROLLER_TOKEN: the worker credential must not open the lifecycle routes")
	}
	logger := slog.New(slog.NewTextHandler(stderr, nil))

	reg, err := sc.LoadRegistry(*registryPath)
	if err != nil {
		return err
	}
	writers := map[uuid.UUID]sc.MarkWriter{}
	publishers := map[uuid.UUID]sc.PermitPublisher{}
	readers := map[uuid.UUID]sc.EvidenceReader{}
	admissionTokens := map[uuid.UUID]string{}
	open := func(t *sc.EngineTarget, envName, what string) (*sql.DB, error) {
		dsn := getenv(envName)
		if dsn == "" {
			return nil, fmt.Errorf("lineage %s: the environment variable named by %s (%s) is empty", t.Lineage, what, envName)
		}
		db, err := sql.Open(t.Dialect, dsn)
		if err != nil {
			return nil, fmt.Errorf("lineage %s: the %s connection string is not usable", t.Lineage, what)
		}
		db.SetMaxOpenConns(2)
		return db, nil
	}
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
		if t.PublisherDSNEnv != "" {
			pdb, err := open(t, t.PublisherDSNEnv, "publisher_dsn_env")
			if err != nil {
				return err
			}
			defer pdb.Close()
			publishers[t.Lineage] = sc.SQLPermitPublisher{DB: pdb, Dialect: t.Dialect}
		}
		if t.ReaderDSNEnv != "" {
			rdb, err := open(t, t.ReaderDSNEnv, "reader_dsn_env")
			if err != nil {
				return err
			}
			defer rdb.Close()
			readers[t.Lineage] = sc.SQLEvidenceReader{DB: rdb, Dialect: t.Dialect}
		}
		if t.AdmissionTokenEnv != "" {
			// A credential this lineage's workers present to admit. It is never logged, and
			// an empty one refuses start: a registry that names a credential nobody holds
			// would silently admit no worker.
			tok := getenv(t.AdmissionTokenEnv)
			if tok == "" {
				return fmt.Errorf("lineage %s: the environment variable named by admission_token_env (%s) is empty", t.Lineage, t.AdmissionTokenEnv)
			}
			if sameSecret(tok, token) || (operatorToken != "" && sameSecret(tok, operatorToken)) {
				return fmt.Errorf("lineage %s: the admission token (%s) must differ from the worker and operator tokens", t.Lineage, t.AdmissionTokenEnv)
			}
			admissionTokens[t.Lineage] = tok
		}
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
	ctl := sc.NewController(reg, ledger, writers)
	cfg := sc.LifecycleConfig{Deployment: reg.Deployment, Publishers: publishers, Readers: readers}
	if *fenceCommand != "" {
		cfg.Fencer = sc.CommandFencer{Path: *fenceCommand}
	}
	if err := ctl.EnableLifecycle(cfg); err != nil {
		return err
	}
	handler := sc.NewServer(ctl, token, operatorToken)
	if len(admissionTokens) > 0 {
		if err := handler.EnableAdmissions(ctx, admissionTokens); err != nil {
			return err
		}
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
	}
	logger.Info("coverage controller listening", "addr", ln.Addr().String(), "engine_targets", len(reg.Engines), "plugin_targets", len(reg.Plugins), "admission_targets", len(admissionTokens))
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
