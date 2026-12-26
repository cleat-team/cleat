// Command st-rtt is the round-trip probe of the step-throughput benchmark (cleat#4885). It runs the same statements the engine's per-step flush
// runs, with no engine, no WASM and no row-level security, from wherever it is started, so that run.py can compare the host path to PostgreSQL
// with the in-container path and separate the client-to-server path's cost from the rest of a step.
//
//	st-rtt --dsn <dsn> --n 1000 [--tag <text>]
//
// It prints one JSON object. The three loops are select1 (SELECT 1), select_param (SELECT $1::bigint) and step_shape (the per-step flush's
// five calls on one transaction: BEGIN, set_config($1), a primary-key SELECT with a $1 argument, an INSERT with arguments, COMMIT). Each is
// timed with the Go monotonic clock, one pinned connection, no concurrency.
//
// Round trips are MEASURED, not declared. lib/pq sends a query that has arguments as Parse/Describe/Sync, waits, then Bind/Execute/Sync, waits
// (two round trips; it does that unless binary_parameters is set, and the worker does not set it), and a query without arguments as one simple
// query (one round trip). The connection is wrapped so that every Write to the socket is counted; lib/pq writes once before each wait, so
// writes per iteration is round trips per iteration. A loop that silently became one round trip would report 1 here, and run.py refuses the
// row unless step_shape reads 8, the count the engine's own flush makes (flushEventUngated: 1 + 2 + 2 + 2 + 1).
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"slices"
	"sync/atomic"
	"time"

	"github.com/lib/pq"
)

// writes counts Write calls on every connection the probe opens (it opens one).
var writes atomic.Int64

type countingConn struct{ net.Conn }

func (c countingConn) Write(b []byte) (int, error) {
	writes.Add(1)
	return c.Conn.Write(b)
}

type countingDialer struct{ d net.Dialer }

func (c countingDialer) Dial(network, address string) (net.Conn, error) {
	return c.DialContext(context.Background(), network, address)
}

func (c countingDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	d := c.d
	d.Timeout = timeout
	conn, err := d.Dial(network, address)
	if err != nil {
		return nil, err
	}
	return countingConn{conn}, nil
}

func (c countingDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := c.d.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return countingConn{conn}, nil
}

type loopResult struct {
	N              int     `json:"n"`
	RoundTrips     float64 `json:"round_trips_per_iter"` // MEASURED: socket writes per recorded iteration
	Expected       int     `json:"expected_round_trips"` // READ from lib/pq and the engine's flush; run.py compares the two
	TotalS         float64 `json:"total_s"`
	MeanUs         float64 `json:"mean_us"`
	P50Us          float64 `json:"p50_us"`
	P99Us          float64 `json:"p99_us"`
	MaxUs          float64 `json:"max_us"`
	First100MeanUs float64 `json:"first100_mean_us"`
	Last100MeanUs  float64 `json:"last100_mean_us"`
}

func summarise(d []time.Duration, trips float64, expected int) loopResult {
	us := make([]float64, len(d))
	var total float64
	for i, x := range d {
		us[i] = float64(x.Nanoseconds()) / 1e3
		total += us[i]
	}
	mean := func(a []float64) float64 {
		var s float64
		for _, v := range a {
			s += v
		}
		return s / float64(len(a))
	}
	k := min(100, len(us))
	first, last := mean(us[:k]), mean(us[len(us)-k:])
	slices.Sort(us)
	q := func(p float64) float64 { return us[int(p*float64(len(us)-1))] }
	return loopResult{N: len(d), RoundTrips: trips, Expected: expected, TotalS: total / 1e6, MeanUs: total / float64(len(us)), P50Us: q(0.5), P99Us: q(0.99),
		MaxUs: us[len(us)-1], First100MeanUs: first, Last100MeanUs: last}
}

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "st-rtt: "+format+"\n", a...)
	os.Exit(1)
}

func main() {
	dsn := flag.String("dsn", "", "connection string")
	n := flag.Int("n", 1000, "iterations per loop")
	tag := flag.String("tag", "run", "value written to the probe table")
	flag.Parse()
	if *dsn == "" || *n < 1 {
		fail("--dsn and --n >= 1 are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 110*time.Second)
	defer cancel()
	connector, err := pq.NewConnector(*dsn)
	if err != nil {
		fail("dsn: %v", err)
	}
	connector.Dialer(countingDialer{})
	db := sql.OpenDB(connector)
	defer db.Close()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		fail("connect: %v", err)
	}
	defer conn.Close()
	for _, s := range []string{
		`CREATE TABLE IF NOT EXISTS st_rtt_seed (id int PRIMARY KEY, v bigint)`,
		`INSERT INTO st_rtt_seed VALUES (1, 42) ON CONFLICT DO NOTHING`,
		`CREATE TABLE IF NOT EXISTS st_rtt_probe (id bigserial PRIMARY KEY, run text, v bigint)`,
	} {
		if _, err := conn.ExecContext(ctx, s); err != nil {
			fail("setup: %v", err)
		}
	}
	sel1 := func() error {
		var x int
		return conn.QueryRowContext(ctx, `SELECT 1`).Scan(&x)
	}
	selParam := func() error {
		var x int64
		return conn.QueryRowContext(ctx, `SELECT $1::bigint`, int64(7)).Scan(&x)
	}
	// The five calls are separate statements on one transaction, as flushEventUngated issues them: BEGIN (no arguments, 1 round trip),
	// set_config with $1 (2), the event_count SELECT with $1 (2), the INSERT with arguments (2), COMMIT (1) = 8. A single semicolon-joined
	// string with arguments would be refused by the extended protocol, and without arguments it would run as one simple-protocol round trip:
	// a different measurement.
	stepShape := func() error {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT set_config('st.tenant', $1, true)`, "t"); err != nil {
			_ = tx.Rollback()
			return err
		}
		var v int64
		if err := tx.QueryRowContext(ctx, `SELECT v FROM st_rtt_seed WHERE id = $1`, 1).Scan(&v); err != nil {
			_ = tx.Rollback()
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO st_rtt_probe(run, v) VALUES ($1, $2)`, *tag, v); err != nil {
			_ = tx.Rollback()
			return err
		}
		return tx.Commit()
	}
	loops := []struct {
		name  string
		trips int
		f     func() error
	}{{"select1", 1, sel1}, {"select_param", 2, selParam}, {"step_shape", 8, stepShape}}
	out := map[string]any{"tag": *tag}
	for _, l := range loops {
		for i := 0; i < 50; i++ { // unrecorded warm-up
			if err := l.f(); err != nil {
				fail("%s warm-up: %v", l.name, err)
			}
		}
		d := make([]time.Duration, 0, *n)
		w0 := writes.Load()
		for i := 0; i < *n; i++ {
			t := time.Now()
			if err := l.f(); err != nil {
				fail("%s: %v", l.name, err)
			}
			d = append(d, time.Since(t))
		}
		out[l.name] = summarise(d, float64(writes.Load()-w0)/float64(*n), l.trips)
	}
	_ = json.NewEncoder(os.Stdout).Encode(out)
}
