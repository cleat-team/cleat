//go:build cgo && stubtier

// Command stub-worker is a second implementation of the worker's HTTP contract,
// with an in-memory journal and a write-ahead file instead of a database. It is
// a spike (cleat#5003), built only with -tags stubtier, and never shipped.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

type config struct {
	driver, dataDir, migrateDir, apiAddr, benchSvcURL string
	poll                                              time.Duration
	residentMaxRuns                                   int
	migrateOnly                                       bool
	generateKeyFor                                    string
	createOrg, createTenant, org                      string
}

// validateAPIAddr admits only a loopback IP literal with port 0: the suite
// passes 127.0.0.1:0, and nothing else is needed. localhost is refused because a
// name can resolve to a non-loopback address; an empty host is every interface.
func validateAPIAddr(a string) (string, error) {
	if a == "" {
		return "127.0.0.1:0", nil
	}
	host, port, err := net.SplitHostPort(a)
	if err != nil {
		return "", fmt.Errorf("--api-addr %q: %w", a, err)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() || port != "0" {
		return "", fmt.Errorf("--api-addr %q: the stub binds only a loopback IP literal with port 0", a)
	}
	return a, nil
}

func parseFlags(args []string) (config, error) {
	var c config
	fs := flag.NewFlagSet("stub-worker", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&c.driver, "driver", "", "must be stub")
	fs.StringVar(&c.dataDir, "db", "", "data directory")
	fs.StringVar(&c.migrateDir, "migrate-db", "", "accepted, unused")
	fs.StringVar(&c.apiAddr, "api-addr", "", "loopback ip:0")
	fs.StringVar(&c.benchSvcURL, "bench-svc-url", "", "accepted, unused")
	fs.DurationVar(&c.poll, "poll", 100*time.Millisecond, "timer scan interval")
	fs.IntVar(&c.residentMaxRuns, "resident-max-runs", -1, "accepted, unused: the stub has no residency")
	fs.BoolVar(&c.migrateOnly, "migrate-only", false, "create the journal and default tenant, then exit")
	fs.StringVar(&c.generateKeyFor, "generate-api-key", "", "mint a key for a tenant id")
	fs.StringVar(&c.createOrg, "create-org", "", "create an org")
	fs.StringVar(&c.createTenant, "create-tenant", "", "create a tenant (with --org)")
	fs.StringVar(&c.org, "org", "", "org id for --create-tenant")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if c.driver != "stub" {
		return c, fmt.Errorf("--driver must be stub, got %q", c.driver)
	}
	if c.dataDir == "" {
		return c, errors.New("--db <dir> is required")
	}
	addr, err := validateAPIAddr(c.apiAddr)
	if err != nil {
		return c, err
	}
	c.apiAddr = addr
	return c, nil
}

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	cfg, err := parseFlags(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "stub-worker:", err)
		os.Exit(2) // an unknown flag exits 2 too, from the flag package: no silent acceptance
	}
	os.Exit(run(cfg))
}

func run(cfg config) int {
	s, err := newStore(cfg.dataDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "stub-worker: open journal:", err)
		return 1
	}
	fail := func(err error) int { fmt.Fprintln(os.Stderr, "stub-worker:", err); return 1 }
	switch {
	case cfg.migrateOnly:
		if err := s.seedDefaultTenant(); err != nil {
			return fail(err)
		}
		return 0
	case cfg.generateKeyFor != "":
		key, err := s.mintKey(cfg.generateKeyFor)
		if err != nil {
			return fail(err)
		}
		fmt.Println("Key:", key)
		return 0
	case cfg.createOrg != "":
		id, err := s.createOrg(cfg.createOrg)
		if err != nil {
			return fail(err)
		}
		fmt.Println("Org ID:", id)
		return 0
	case cfg.createTenant != "":
		id, err := s.createTenant(cfg.createTenant, cfg.org)
		if err != nil {
			return fail(err)
		}
		fmt.Println("Tenant ID:", id)
		return 0
	}
	return serve(cfg, s)
}

func serve(cfg config, s *store) int {
	caps, err := servedCapabilities()
	if err != nil {
		fmt.Fprintln(os.Stderr, "stub-worker: capabilities:", err)
		return 1
	}
	h, err := newHost()
	if err != nil {
		fmt.Fprintln(os.Stderr, "stub-worker:", err)
		return 1
	}
	ln, err := net.Listen("tcp", cfg.apiAddr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "stub-worker:", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	l := &loop{s: s, h: h, poll: cfg.poll, trace: os.Getenv("STUB_TIER_TRACE")}
	go l.run(ctx)
	srv := &http.Server{Handler: (&api{s: s, h: h, caps: caps}).handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); _ = srv.Close() }()
	slog.Info("HTTP API listening", "addr", ln.Addr().String(), "data", filepath.Base(cfg.dataDir))
	exit := make(chan int, 1)
	go func() { // a poisoned journal exits for recovery within one poll interval
		for ctx.Err() == nil {
			time.Sleep(cfg.poll)
			s.mu.Lock()
			p := s.j.poisoned
			s.mu.Unlock()
			if p {
				exit <- 1
				return
			}
		}
	}()
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("serve", "err", err)
			exit <- 1
		}
	}()
	select {
	case <-ctx.Done():
		return 0
	case code := <-exit:
		return code
	}
}
