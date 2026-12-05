//go:build mysqlfeedmeasure

package engine

// cleat#4553 (MySQL). MEASUREMENT ONLY, in no CI build: //go:build mysqlfeedmeasure, like engine/mssql_claim_throughput_measure_test.go and
// cmd/cleat-worker/held_runs_gate_measure_test.go.
//
// It FAILS rather than skipping when CLEAT_TEST_MYSQL is unset, because a measurement that quietly skipped would be published as a number. A
// build-tagged file has no skip site, so it needs no scripts/skip-ledger.d/ fragment.
//
//   go test -tags mysqlfeedmeasure ./engine/ -run TestTheMySQLChangeFeedCounterCost -count=1 -v -timeout 900s
//
// It measures the design's section 9 rows that decide MySQL's tier: publish and finalize latency at 1, 16 and 64 writers, and claim and heartbeat
// throughput, in three configurations ALTERNATED three times in the SAME container (never one run each):
//
//   absent  a database built from migrations 001..017 -- no feed tables, no triggers
//   off     the full chain (018 applied), the switch at its shipped default: off
//   on      the full chain, change_feed_enable() called
//
// It reports the MEDIAN of the three alternations and the spread, and it is ONE machine and ONE container: the numbers describe the container named in
// the PR body, not a production deployment.

import (
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"
)

type feedCostConfig struct {
	name    string
	through int // 0 = the full chain
	enable  bool
}

func feedPercentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * p)
	return sorted[idx]
}

func feedMedian(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	c := append([]float64{}, xs...)
	sort.Float64s(c)
	return c[len(c)/2]
}

func feedSpread(xs []float64) (lo, hi float64) {
	if len(xs) == 0 {
		return 0, 0
	}
	c := append([]float64{}, xs...)
	sort.Float64s(c)
	return c[0], c[len(c)-1]
}

func TestTheMySQLChangeFeedCounterCost(t *testing.T) {
	if _, ok := mysqlChangeFeedDSN(t); !ok {
		t.Fatalf("MEASUREMENT, not a skip: CLEAT_TEST_MYSQL must be set to the MySQL this measurement names (it reads and writes private databases it creates and drops)")
	}
	configs := []feedCostConfig{
		{name: "absent", through: 17},
		{name: "off", through: 0},
		{name: "on", through: 0, enable: true},
	}
	writerCounts := []int{1, 16, 64}

	// samples[cfg][op][writers] = per-second figures across the alternations.
	perSec := map[string]map[string]map[int][]float64{}
	p50 := map[string]map[string]map[int][]float64{}
	p99 := map[string]map[string]map[int][]float64{}
	note := func(m map[string]map[string]map[int][]float64, cfg, op string, writers int, v float64) {
		if m[cfg] == nil {
			m[cfg] = map[string]map[int][]float64{}
		}
		if m[cfg][op] == nil {
			m[cfg][op] = map[int][]float64{}
		}
		m[cfg][op][writers] = append(m[cfg][op][writers], v)
	}

	for round := 1; round <= 3; round++ {
		for _, cfg := range configs {
			h := newFeedHarness(t, cfg.through)
			h.deployFeedDef("feed-cost", 1)
			if cfg.enable {
				h.enable()
			}

			for _, writers := range writerCounts {
				ops := 10
				if writers == 1 {
					ops = 20
				}

				// PublishQueryState: each writer owns one claimed run and publishes `ops` distinct states.
				ids := make([]string, writers)
				gens := make([]int64, writers)
				for i := range ids {
					ids[i] = fmt.Sprintf("cost-pub-%d-%d", round*100+writers, i)
					h.startRun(ids[i], "feed-cost", 1)
					wf, err := claimSpecific(t, h.ctx, h.store, ids[i], "w-cost")
					if err != nil {
						t.Fatalf("claim %s: %v", ids[i], err)
					}
					gens[i] = wf.Generation
				}
				lat := make([]time.Duration, 0, writers*ops)
				var mu sync.Mutex
				var wg sync.WaitGroup
				start := time.Now()
				for i := 0; i < writers; i++ {
					i := i
					wg.Add(1)
					go func() {
						defer wg.Done()
						for n := 0; n < ops; n++ {
							begin := time.Now()
							err := h.store.PublishQueryState(h.ctx, ids[i], "w-cost", gens[i], map[string]string{"n": fmt.Sprint(n)})
							if err != nil {
								t.Errorf("publish: %v", err)
								return
							}
							mu.Lock()
							lat = append(lat, time.Since(begin))
							mu.Unlock()
						}
					}()
				}
				wg.Wait()
				elapsed := time.Since(start)
				sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
				ps := float64(len(lat)) / elapsed.Seconds()
				fmt.Printf("MYSQLFEED|round=%d|cfg=%s|op=publish|writers=%d|p50_us=%d|p99_us=%d|per_s=%.1f\n",
					round, cfg.name, writers, feedPercentile(lat, 0.50).Microseconds(), feedPercentile(lat, 0.99).Microseconds(), ps)
				note(perSec, cfg.name, "publish", writers, ps)
				note(p50, cfg.name, "publish", writers, float64(feedPercentile(lat, 0.50).Microseconds()))
				note(p99, cfg.name, "publish", writers, float64(feedPercentile(lat, 0.99).Microseconds()))

				// FinalizeWorkflowSegment: a finalize is terminal, so every operation needs its own claimed run. ALL the fixtures are built before the
				// clock starts and before any goroutine runs: a fixture built inside the timing window would pay for the operation it is a fixture for.
				finLat := make([]time.Duration, 0, writers*ops)
				runIDs := make([][]string, writers)
				runGens := make([][]int64, writers)
				for i := 0; i < writers; i++ {
					runIDs[i] = make([]string, ops)
					runGens[i] = make([]int64, ops)
					for n := 0; n < ops; n++ {
						runIDs[i][n] = fmt.Sprintf("cost-fin-%d-%d-%d-%d", round*100+writers, i, n, time.Now().UnixNano()%1e6)
						h.startRun(runIDs[i][n], "feed-cost", 1)
						wf, err := claimSpecific(t, h.ctx, h.store, runIDs[i][n], "w-cost-fin")
						if err != nil {
							t.Fatalf("claim %s: %v", runIDs[i][n], err)
						}
						runGens[i][n] = wf.Generation
					}
				}
				finStart := make(chan struct{})
				for i := 0; i < writers; i++ {
					i := i
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-finStart
						for n := 0; n < ops; n++ {
							begin := time.Now()
							err := h.store.FinalizeWorkflowSegment(h.ctx, runIDs[i][n], "w-cost-fin", runGens[i][n], nil, "done", `{}`, "", "", map[string]string{"n": fmt.Sprint(n)}, time.Time{})
							if err != nil {
								t.Errorf("finalize: %v", err)
								return
							}
							mu.Lock()
							finLat = append(finLat, time.Since(begin))
							mu.Unlock()
						}
					}()
				}
				start = time.Now()
				close(finStart)
				wg.Wait()
				elapsed = time.Since(start)
				sort.Slice(finLat, func(i, j int) bool { return finLat[i] < finLat[j] })
				ps = float64(len(finLat)) / elapsed.Seconds()
				fmt.Printf("MYSQLFEED|round=%d|cfg=%s|op=finalize|writers=%d|p50_us=%d|p99_us=%d|per_s=%.1f\n",
					round, cfg.name, writers, feedPercentile(finLat, 0.50).Microseconds(), feedPercentile(finLat, 0.99).Microseconds(), ps)
				note(perSec, cfg.name, "finalize", writers, ps)
				note(p50, cfg.name, "finalize", writers, float64(feedPercentile(finLat, 0.50).Microseconds()))
				note(p99, cfg.name, "finalize", writers, float64(feedPercentile(finLat, 0.99).Microseconds()))
			}

			// Claim throughput: 200 runs, claimed once each, one worker.
			const claims = 200
			claimIDs := make([]string, claims)
			for i := range claimIDs {
				claimIDs[i] = fmt.Sprintf("cost-claim-%d-%d", round, i)
				h.startRun(claimIDs[i], "feed-cost", 1)
			}
			begin := time.Now()
			claimed := 0
			var hbGen int64
			for i, id := range claimIDs {
				wf, err := claimSpecific(t, h.ctx, h.store, id, "w-cost-claim")
				if err == nil {
					claimed++
					if i == 0 {
						hbGen = wf.Generation
					}
				}
			}
			ps := float64(claimed) / time.Since(begin).Seconds()
			// Latency is not sampled per operation here: the loop is sequential and per_s carries the cost. Say so rather than printing `0`, which reads
			// as a measured zero.
			fmt.Printf("MYSQLFEED|round=%d|cfg=%s|op=claim|writers=1|p50_us=not_measured|p99_us=not_measured|per_s=%.1f\n", round, cfg.name, ps)
			note(perSec, cfg.name, "claim", 1, ps)

			// Heartbeat: 200 heartbeats on the run the claim loop above already claimed (a second claim of the same run would fail -- it is running).
			if hbGen == 0 {
				t.Fatalf("the claim loop claimed nothing, so there is no run to heartbeat")
			}
			begin = time.Now()
			for i := 0; i < claims; i++ {
				if _, err := h.store.Heartbeat(h.ctx, claimIDs[0], "w-cost-claim", hbGen); err != nil {
					t.Fatalf("heartbeat: %v", err)
				}
			}
			ps = float64(claims) / time.Since(begin).Seconds()
			fmt.Printf("MYSQLFEED|round=%d|cfg=%s|op=heartbeat|writers=1|p50_us=not_measured|p99_us=not_measured|per_s=%.1f\n", round, cfg.name, ps)
			note(perSec, cfg.name, "heartbeat", 1, ps)

			// Close this configuration's pool before the next one opens: nine configurations over three alternations, each with a pool of up to 80
			// connections, would otherwise exhaust the server's max_connections (1040) and measure its connection queue rather than the feed.
			h.db.Close()
		}
	}

	fmt.Println("MYSQLFEED|SUMMARY (median of 3 alternations, spread min..max; one machine, one container)")
	for _, cfg := range configs {
		for _, op := range []string{"publish", "finalize", "claim", "heartbeat"} {
			for _, writers := range writerCounts {
				psSamples := perSec[cfg.name][op][writers]
				if len(psSamples) == 0 {
					continue
				}
				lo, hi := feedSpread(psSamples)
				line := fmt.Sprintf("MYSQLFEED|SUMMARY|cfg=%s|op=%s|writers=%d|per_s_median=%.1f|per_s_spread=%.1f..%.1f", cfg.name, op, writers, feedMedian(psSamples), lo, hi)
				if p50[cfg.name][op][writers] != nil {
					lo50, hi50 := feedSpread(p50[cfg.name][op][writers])
					lo99, hi99 := feedSpread(p99[cfg.name][op][writers])
					line += fmt.Sprintf("|p50_us_median=%.0f|p50_us_spread=%.0f..%.0f|p99_us_median=%.0f|p99_us_spread=%.0f..%.0f",
						feedMedian(p50[cfg.name][op][writers]), lo50, hi50, feedMedian(p99[cfg.name][op][writers]), lo99, hi99)
				}
				fmt.Println(line)
			}
		}
	}
}
