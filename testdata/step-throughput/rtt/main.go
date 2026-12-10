// Command st-rtt is the round-trip probe of the step-throughput benchmark (cleat#4885). It runs the same statements the engine's per-step flush
// runs, with no engine, no WASM and no row-level security, from wherever it is started, so that run.py can compare the host path to PostgreSQL
// with the in-container path and separate the client-to-server path's cost from the rest of a step.
//
//	st-rtt --dsn <dsn> --n 1000 [--tag <text>]
//
// It prints one JSON object. The three loops are select1 (SELECT 1, one round trip), select_param (SELECT $1::bigint) and step_shape (the
// per-step flush's five calls on one transaction: BEGIN, set_config, a primary-key SELECT, an INSERT, COMMIT). Each is timed with the Go
// monotonic clock, one pinned connection, no concurrency.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"
	"time"

	_ "github.com/lib/pq"
)

type loopResult struct {
	N              int     `json:"n"`
	RoundTrips     int     `json:"round_trips_per_iter"`
	TotalS         float64 `json:"total_s"`
	MeanUs         float64 `json:"mean_us"`
	P50Us          float64 `json:"p50_us"`
	P99Us          float64 `json:"p99_us"`
	MaxUs          float64 `json:"max_us"`
	First100MeanUs float64 `json:"first100_mean_us"`
	Last100MeanUs  float64 `json:"last100_mean_us"`
}

func summarise(d []time.Duration, trips int) loopResult {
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
	return loopResult{N: len(d), RoundTrips: trips, TotalS: total / 1e6, MeanUs: total / float64(len(us)), P50Us: q(0.5), P99Us: q(0.99),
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
	db, err := sql.Open("postgres", *dsn)
	if err != nil {
		fail("open: %v", err)
	}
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
	// The five calls are separate round trips on one transaction, as flushEventUngated issues them. A single semicolon-joined string with
	// arguments would be refused by the extended protocol, and without arguments it would run as one simple-protocol round trip: a different
	// measurement.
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
		if err := tx.QueryRowContext(ctx, `SELECT v FROM st_rtt_seed WHERE id = 1`).Scan(&v); err != nil {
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
	}{{"select1", 1, sel1}, {"select_param", 1, selParam}, {"step_shape", 5, stepShape}}
	out := map[string]any{"tag": *tag}
	for _, l := range loops {
		for i := 0; i < 50; i++ { // unrecorded warm-up
			if err := l.f(); err != nil {
				fail("%s warm-up: %v", l.name, err)
			}
		}
		d := make([]time.Duration, 0, *n)
		for i := 0; i < *n; i++ {
			t := time.Now()
			if err := l.f(); err != nil {
				fail("%s: %v", l.name, err)
			}
			d = append(d, time.Since(t))
		}
		out[l.name] = summarise(d, l.trips)
	}
	_ = json.NewEncoder(os.Stdout).Encode(out)
}
