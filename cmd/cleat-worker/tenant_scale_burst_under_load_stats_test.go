//go:build tenantscale

package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// cleat#4712, the burst under load: the pure statistics of tenant_scale_burst_under_load_test.go. Nothing
// here touches a database, so every rule is unit-tested below.

// ulInterval is one tick's span as integer microsecond offsets from the window start both workers share.
// PassEnd marks a tick that completed a pass. The published rows carry these integers, and the overlap is
// computed from the same numbers, so a reader can re-derive it from the rows.
type ulInterval struct {
	S, E    int64
	PassEnd bool
}

// ulOverlap is the fraction of a's total tick time during which some tick of b was also running. Ticks
// within one worker do not overlap each other.
func ulOverlap(a, b []ulInterval) float64 {
	var tot, ov int64
	for _, x := range a {
		tot += x.E - x.S
		for _, y := range b {
			s, e := x.S, x.E
			if y.S > s {
				s = y.S
			}
			if y.E < e {
				e = y.E
			}
			if e > s {
				ov += e - s
			}
		}
	}
	if tot <= 0 {
		return 0
	}
	return float64(ov) / float64(tot)
}

// ulFormatIvs prints "s-e,s-ep,..." ("p" marks a tick that completed a pass).
func ulFormatIvs(v []ulInterval) string {
	p := make([]string, len(v))
	for i, x := range v {
		p[i] = fmt.Sprintf("%d-%d", x.S, x.E)
		if x.PassEnd {
			p[i] += "p"
		}
	}
	return strings.Join(p, ",")
}

// ulParseIvs is the inverse of ulFormatIvs. It rejects e < s, a start that does not increase, and any
// malformed token.
func ulParseIvs(s string) ([]ulInterval, error) {
	if s == "" {
		return nil, nil
	}
	var out []ulInterval
	for _, tok := range strings.Split(s, ",") {
		pe := strings.HasSuffix(tok, "p")
		tok = strings.TrimSuffix(tok, "p")
		se := strings.Split(tok, "-")
		if len(se) != 2 {
			return nil, fmt.Errorf("malformed interval %q", tok)
		}
		a, err1 := strconv.ParseInt(se[0], 10, 64)
		b, err2 := strconv.ParseInt(se[1], 10, 64)
		if err1 != nil || err2 != nil || a < 0 {
			return nil, fmt.Errorf("malformed interval %q", tok)
		}
		if b < a {
			return nil, fmt.Errorf("interval %q ends before it starts", tok)
		}
		if n := len(out); n > 0 && a <= out[n-1].S {
			return nil, fmt.Errorf("interval %q does not start after the previous one", tok)
		}
		out = append(out, ulInterval{a, b, pe})
	}
	return out, nil
}

const ulMinOverlap = 0.5 // an M window counts only if at least half of one worker's tick time overlapped the other's

// ulInf is what a failed query ranks as: above every success.
const ulInf = time.Duration(math.MaxInt64)

// ulCens returns the sorted successes followed by errs copies of ulInf, so a failed query counts as the
// slowest query in the window instead of vanishing from it.
func ulCens(lats []time.Duration, errs int) []time.Duration {
	out := append([]time.Duration(nil), lats...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	for i := 0; i < errs; i++ {
		out = append(out, ulInf)
	}
	return out
}

// ulUs prints a duration in microseconds, or "inf" for a censored one.
func ulUs(d time.Duration) string {
	if d >= ulInf/2 {
		return "inf"
	}
	return fmt.Sprint(d.Microseconds())
}

type ulV struct {
	Verdict, Attribution string
	ShapeSupport         bool
	Spread, Diff         time.Duration
}

// ulVerdict decides one arm against a baseline. base and treat are per-window p99s; pooledC and pooledT the
// pooled p99s. kpOK is the instrument gate: a known-positive that did not rise above the control spread makes
// every verdict UNMEASURED, whatever the numbers say. hostShared (host CPU busy in most treatment windows)
// is attribution only: it can never support a shape.
func ulVerdict(arm string, kpOK bool, ctrl, treat []time.Duration, pooledC, pooledT time.Duration, hostShared, interleaved bool) ulV {
	if !kpOK {
		return ulV{Verdict: "UNMEASURED", Attribution: "instrument_gate_failed"}
	}
	if arm == "M" && !interleaved {
		return ulV{Verdict: "UNMEASURED", Attribution: "workers_not_interleaved"}
	}
	if len(ctrl) < 3 || len(treat) < 3 {
		return ulV{Verdict: "UNMEASURED", Attribution: "fewer_than_3_windows"}
	}
	mn := func(v []time.Duration) time.Duration {
		m := v[0]
		for _, x := range v {
			if x < m {
				m = x
			}
		}
		return m
	}
	mx := func(v []time.Duration) time.Duration {
		m := v[0]
		for _, x := range v {
			if x > m {
				m = x
			}
		}
		return m
	}
	r := ulV{Spread: mx(ctrl) - mn(ctrl), Diff: pooledT - pooledC}
	switch {
	case mn(treat) > mx(ctrl) && r.Diff > r.Spread:
		r.Verdict = "harm_shown" // every treatment window's p99 above every baseline window's, and the pooled gap above the spread
	case r.Diff > r.Spread || mx(treat) > mx(ctrl):
		// weak by construction: with 4 windows a side, one treatment window above every baseline window
		// happens by chance about half the time under no effect, so most possible_harm rows carry no information
		r.Verdict = "possible_harm"
	default:
		r.Verdict = "none_shown"
	}
	r.Attribution = "database_or_shared_host_or_same_process_client_upper_bound"
	if hostShared {
		r.Attribution = "host_cpu_shared"
	}
	r.ShapeSupport = r.Verdict == "harm_shown" && !hostShared
	return r
}

// ulWin is one measured window. Every window is kept; pairing by round happens in ulPair.
type ulWin struct {
	Round     int           // 0..rounds-1; -1 for the trailing control and the KP window
	Kind      string        // control | S | B | M | KP
	Warm      bool          // logins < 0 (not measurable: PG) or logins_in_window < N/100
	Logins    int64         // as measured, -1 when the dialect cannot count them
	P99       time.Duration // CENSORED p99 (failed queries rank as ulInf)
	Lats      []time.Duration
	Errs      int
	HostBusy  bool // LoadKnown && host_load1 > 0.8*ncpu
	LoadKnown bool // false is published as host_load1=unknown
	Overlap   float64
	// PassEnds1/2 count the ticks that completed a pass, per worker. An M window's tick overlap (Overlap) is
	// computed over ticks; a tick completing a pass in BOTH workers is a stronger interleaving and is
	// published separately (m_pairs_pass_end_both) rather than folded into eligibility.
	PassEnds1, PassEnds2 int
}

type ulDropped struct {
	Round              int
	Side, Kind, Reason string
	P99                time.Duration
	Logins             int64
}

type ulPaired struct {
	Rounds                               []int
	Base, Treat                          []time.Duration // per-window censored p99, index-aligned with Rounds
	PooledBase, PooledTreat              []time.Duration // sorted censored latencies of the kept windows only
	Dropped                              []ulDropped
	DroppedCold, DroppedMissing          int
	TreatBusy, BaseBusy                  int
	TreatUnknownLoad, BaseUnknownLoad    int
	BaseErrs, TreatErrs, TreatErrWindows int
	BaseN, TreatN                        int // successful queries in kept windows
	Empty                                int
	MinOverlap                           float64
	MPassBoth                            int // kept M windows in which both workers recorded a pass-ending tick
}

// ulPair keeps round r only when both the base window and the arm window of round r exist and (unless
// includeCold) are warm. includeCold=true is used only for the verdict_incl_cold sensitivity field.
func ulPair(wins []ulWin, base, arm string, rounds int, includeCold bool) ulPaired {
	by := func(r int, k string) *ulWin {
		for i := range wins {
			if wins[i].Round == r && wins[i].Kind == k {
				return &wins[i]
			}
		}
		return nil
	}
	p := ulPaired{MinOverlap: -1}
	// The trailing control (Round -1) is a further baseline window for base "control"; it pairs with nothing,
	// so it is added to the baseline side only through the spread below.
	for r := 0; r < rounds; r++ {
		b, a := by(r, base), by(r, arm)
		if b == nil || a == nil {
			p.DroppedMissing++
			for _, w := range []*ulWin{b, a} {
				if w != nil {
					side := "treat"
					if w == b {
						side = "base"
					}
					p.Dropped = append(p.Dropped, ulDropped{r, side, w.Kind, "missing", w.P99, w.Logins})
				}
			}
			continue
		}
		if !includeCold && (!b.Warm || !a.Warm) {
			p.DroppedCold++
			p.Dropped = append(p.Dropped, ulDropped{r, "base", b.Kind, "cold", b.P99, b.Logins}, ulDropped{r, "treat", a.Kind, "cold", a.P99, a.Logins})
			continue
		}
		p.Rounds = append(p.Rounds, r)
		p.Base = append(p.Base, b.P99)
		p.Treat = append(p.Treat, a.P99)
		p.PooledBase = append(p.PooledBase, ulCens(b.Lats, b.Errs)...)
		p.PooledTreat = append(p.PooledTreat, ulCens(a.Lats, a.Errs)...)
		p.BaseN += len(b.Lats)
		p.TreatN += len(a.Lats)
		if a.HostBusy {
			p.TreatBusy++
		}
		if b.HostBusy {
			p.BaseBusy++
		}
		if !a.LoadKnown {
			p.TreatUnknownLoad++
		}
		if !b.LoadKnown {
			p.BaseUnknownLoad++
		}
		p.BaseErrs += b.Errs
		p.TreatErrs += a.Errs
		if a.Errs > 0 {
			p.TreatErrWindows++
		}
		for _, w := range []*ulWin{b, a} {
			if len(w.Lats)+w.Errs == 0 {
				p.Empty++
			}
		}
		if arm == "M" && a.PassEnds1 > 0 && a.PassEnds2 > 0 {
			p.MPassBoth++
		}
		if arm == "M" && a.Overlap >= 0 && (p.MinOverlap < 0 || a.Overlap < p.MinOverlap) {
			p.MinOverlap = a.Overlap
		}
	}
	sort.Slice(p.PooledBase, func(i, j int) bool { return p.PooledBase[i] < p.PooledBase[j] })
	sort.Slice(p.PooledTreat, func(i, j int) bool { return p.PooledTreat[i] < p.PooledTreat[j] })
	return p
}

// ulKPOK: exactly one KP window, its p99 above the largest p99 of every WARM control window (round or
// trailing), no load-generator error in it, and no stress-query error. A missing KP window is false, not a panic.
func ulKPOK(wins []ulWin, kpStressErrs int64) (ok bool, kpP99, ctrlMax time.Duration) {
	var kp []ulWin
	for _, w := range wins {
		switch {
		case w.Kind == "KP":
			kp = append(kp, w)
		case w.Kind == "control" && w.Warm && w.P99 > ctrlMax:
			ctrlMax = w.P99
		}
	}
	if len(kp) != 1 {
		return false, 0, ctrlMax
	}
	kpP99 = kp[0].P99
	return kpP99 > ctrlMax && kp[0].Errs == 0 && kpStressErrs == 0, kpP99, ctrlMax
}

// ulDecide is the one decision both the primary verdict and verdict_incl_cold go through. First match wins.
func ulDecide(arm, base string, kpOK bool, p ulPaired) ulV {
	switch {
	case !kpOK:
		return ulV{Verdict: "UNMEASURED", Attribution: "instrument_gate_failed"}
	case arm == "M" && !(len(p.Rounds) > 0 && p.MinOverlap >= ulMinOverlap):
		return ulV{Verdict: "UNMEASURED", Attribution: "workers_not_interleaved"}
	case p.Empty > 0:
		return ulV{Verdict: "UNMEASURED", Attribution: "empty_window"}
	case p.BaseErrs > 0:
		return ulV{Verdict: "UNMEASURED", Attribution: "baseline_errors"}
	}
	hostShared := (p.TreatBusy+p.TreatUnknownLoad)*2 > len(p.Treat)
	baseShared := base == "control" && (p.BaseBusy+p.BaseUnknownLoad)*2 > len(p.Base)
	v := ulVerdict(arm, true, p.Base, p.Treat, pctSorted(p.PooledBase), pctSorted(p.PooledTreat), hostShared, true)
	if v.Verdict == "UNMEASURED" {
		return v
	}
	if v.Verdict == "none_shown" {
		switch {
		case p.TreatErrs > 0:
			v.Verdict, v.Attribution = "possible_harm", "treat_errors"
		case baseShared:
			v.Verdict, v.Attribution = "possible_harm", "host_cpu_shared_base"
		}
	}
	switch {
	case p.TreatUnknownLoad+p.BaseUnknownLoad > 0:
		v.Attribution, v.ShapeSupport = "host_load_unknown", false
	case hostShared:
		v.Attribution, v.ShapeSupport = "host_cpu_shared", false
	case baseShared:
		v.Attribution, v.ShapeSupport = "host_cpu_shared_base", false
	case p.TreatErrs > 0 && v.Verdict != "harm_shown":
		v.Attribution = "treat_errors"
	}
	return v
}

func pctSorted(v []time.Duration) time.Duration { return pct(v, 0.99) }

// ulParseLoad1 reads the one-minute load from /proc/loadavg text. ok is false on anything that is not a
// finite non-negative number.
func ulParseLoad1(s string) (float64, bool) {
	f := strings.Fields(s)
	if len(f) == 0 {
		return 0, false
	}
	return ulFiniteNonNeg(f[0])
}

// ulParseVMLoadavg reads `sysctl -n vm.loadavg` text, "{ 1.23 1.00 0.90 }".
func ulParseVMLoadavg(s string) (float64, bool) {
	f := strings.Fields(strings.Trim(strings.TrimSpace(s), "{}"))
	if len(f) == 0 {
		return 0, false
	}
	return ulFiniteNonNeg(f[0])
}

func ulFiniteNonNeg(s string) (float64, bool) {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	return v, true
}

// ulLoad1 is the host's one-minute load average; ok is false when it could not be read.
func ulLoad1() (float64, bool) {
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		return ulParseLoad1(string(b))
	}
	out, err := exec.Command("sysctl", "-n", "vm.loadavg").Output()
	if err != nil {
		return 0, false
	}
	return ulParseVMLoadavg(string(out))
}

// ---- unit tests ----

func ms(v ...int) []time.Duration {
	o := make([]time.Duration, len(v))
	for i, x := range v {
		o[i] = time.Duration(x) * time.Millisecond
	}
	return o
}

func TestULoadOverlapZeroAndFull(t *testing.T) {
	a := []ulInterval{{0, 10, false}, {20, 30, false}}
	if got := ulOverlap(a, []ulInterval{{10, 20, false}, {30, 40, false}}); got != 0 {
		t.Fatalf("back-to-back non-overlapping workers: overlap %v, want 0", got)
	}
	if got := ulOverlap(a, a); got != 1 {
		t.Fatalf("identical intervals: overlap %v, want 1", got)
	}
	if got := ulOverlap(a, []ulInterval{{5, 25, false}}); got != 0.5 {
		t.Fatalf("half-covered: overlap %v, want 0.5", got)
	}
}

func TestULoadVerdictGates(t *testing.T) {
	ctrl, harm := ms(10, 11, 12, 10), ms(30, 31, 29, 32)
	cases := []struct {
		name         string
		arm          string
		kp, il, host bool
		treat        []time.Duration
		pooledT      time.Duration
		want         string
		shape        bool
	}{
		{"qualifying harm", "B", true, true, false, harm, 31 * time.Millisecond, "harm_shown", true},
		{"same harm, failed known-positive", "B", false, true, false, harm, 31 * time.Millisecond, "UNMEASURED", false},
		{"M arm, same harm, failed known-positive", "M", false, true, false, harm, 31 * time.Millisecond, "UNMEASURED", false},
		{"harm, host cpu shared never supports a shape", "B", true, true, true, harm, 31 * time.Millisecond, "harm_shown", false},
		{"M arm without interleaving does not qualify", "M", true, false, false, harm, 31 * time.Millisecond, "UNMEASURED", false},
		{"inside the spread", "B", true, true, false, ms(10, 12, 11, 11), 11 * time.Millisecond, "none_shown", false},
		{"one window out, rest within", "B", true, true, false, ms(10, 11, 40, 11), 14 * time.Millisecond, "possible_harm", false},
		{"two windows is too few", "B", true, true, false, ms(30, 31), 30 * time.Millisecond, "UNMEASURED", false},
	}
	for _, c := range cases {
		got := ulVerdict(c.arm, c.kp, ctrl, c.treat, 11*time.Millisecond, c.pooledT, c.host, c.il)
		if got.Verdict != c.want || got.ShapeSupport != c.shape {
			t.Errorf("%s: got verdict=%s shape=%v, want %s/%v", c.name, got.Verdict, got.ShapeSupport, c.want, c.shape)
		}
	}
}

// ulMk builds n identical latencies.
func ulMk(n int, d time.Duration) []time.Duration {
	o := make([]time.Duration, n)
	for i := range o {
		o[i] = d
	}
	return o
}

// ulW builds a warm, load-known window whose latencies are all d.
func ulW(round int, kind string, d time.Duration, errs int) ulWin {
	l := ulMk(400-errs, d)
	return ulWin{Round: round, Kind: kind, Warm: true, Logins: -1, Lats: l, Errs: errs, LoadKnown: true, Overlap: -1,
		P99: pct(ulCens(l, errs), 0.99)}
}

// ulSet is a clean 4-round series: control 10 ms, treatment d, a KP window of 500 ms.
func ulSet(arm string, d time.Duration) []ulWin {
	var w []ulWin
	for r := 0; r < 4; r++ {
		c := ulW(r, "control", 10*time.Millisecond, 0)
		c.P99 += time.Duration(r) * 100 * time.Microsecond // a small spread
		w = append(w, c, ulW(r, arm, d, 0))
	}
	w = append(w, ulW(-1, "control", 10*time.Millisecond, 0), ulW(-1, "KP", 500*time.Millisecond, 0))
	return w
}

func TestULoadPairDropsColdAndIncompleteRounds(t *testing.T) {
	w := ulSet("B", 11*time.Millisecond)
	for i := range w {
		if w[i].Round == 1 && w[i].Kind == "control" {
			w[i].Warm, w[i].Logins = false, 500
		}
		if w[i].Round == 3 && w[i].Kind == "B" {
			w[i].Kind = "gone"
		}
		if w[i].Round == 2 && w[i].Kind == "B" {
			w[i].Lats = ulMk(400, 77*time.Millisecond) // the only place the sentinel appears
			w[i].Lats[0] = 123456 * time.Microsecond
		}
	}
	p := ulPair(w, "control", "B", 4, false)
	if fmt.Sprint(p.Rounds) != "[0 2]" || p.DroppedCold != 1 || p.DroppedMissing != 1 || len(p.Base) != len(p.Treat) {
		t.Fatalf("rounds=%v cold=%d missing=%d", p.Rounds, p.DroppedCold, p.DroppedMissing)
	}
	var sawBaseCold, sawTreatCold bool
	for _, d := range p.Dropped {
		if d.Round == 1 && d.Reason == "cold" && d.Side == "base" {
			sawBaseCold = true
		}
		if d.Round == 1 && d.Reason == "cold" && d.Side == "treat" && d.Kind == "B" {
			sawTreatCold = true
		}
	}
	if !sawBaseCold || !sawTreatCold {
		t.Fatalf("dropped rows lack the cold pair: %+v", p.Dropped)
	}
	// round 1's windows are dropped, so their latencies are absent from the pools (round 2 is kept here)
	pi := ulPair(w, "control", "B", 4, true)
	if fmt.Sprint(pi.Rounds) != "[0 1 2]" {
		t.Fatalf("includeCold rounds=%v, want [0 1 2]", pi.Rounds)
	}
	// a window with Logins=-1 is warm by construction of ulW
	if !w[0].Warm {
		t.Fatal("Logins=-1 must be warm")
	}
}

func TestULoadKPGate(t *testing.T) {
	w := ulSet("B", 11*time.Millisecond)
	if ok, _, _ := ulKPOK(w, 0); !ok {
		t.Fatal("clean series: KP gate must pass")
	}
	if ok, _, _ := ulKPOK(w, 1); ok {
		t.Fatal("a stress-query error must fail the gate")
	}
	lowKP := ulSet("B", 11*time.Millisecond)
	lowKP[len(lowKP)-1] = ulW(-1, "KP", 10*time.Millisecond, 0)
	if ok, _, _ := ulKPOK(lowKP, 0); ok {
		t.Fatal("KP p99 not above the control max must fail")
	}
	errKP := ulSet("B", 11*time.Millisecond)
	errKP[len(errKP)-1] = ulW(-1, "KP", 500*time.Millisecond, 1)
	if ok, _, _ := ulKPOK(errKP, 0); ok {
		t.Fatal("a load error in the KP window must fail")
	}
	if ok, _, _ := ulKPOK(w[:len(w)-1], 0); ok {
		t.Fatal("no KP window must be false, without a panic")
	}
	cold := ulSet("B", 11*time.Millisecond)
	cold[0].Warm, cold[0].P99 = false, 9*time.Second
	if ok, _, _ := ulKPOK(cold, 0); !ok {
		t.Fatal("a cold control with a huge p99 must not block the gate")
	}
	harm := ulSet("B", 30*time.Millisecond)
	harm[len(harm)-1] = ulW(-1, "KP", 10*time.Millisecond, 0)
	ok, _, _ := ulKPOK(harm, 0)
	if v := ulDecide("B", "control", ok, ulPair(harm, "control", "B", 4, false)); v.Verdict != "UNMEASURED" || v.Attribution != "instrument_gate_failed" {
		t.Fatalf("failed KP with harm inputs: %+v", v)
	}
}

func TestULoadDecideShowsHarmAndNone(t *testing.T) {
	h := ulSet("B", 30*time.Millisecond)
	if v := ulDecide("B", "control", true, ulPair(h, "control", "B", 4, false)); v.Verdict != "harm_shown" || !v.ShapeSupport {
		t.Fatalf("clear harm: %+v", v)
	}
	n := ulSet("B", 10*time.Millisecond)
	if v := ulDecide("B", "control", true, ulPair(n, "control", "B", 4, false)); v.Verdict != "none_shown" {
		t.Fatalf("no effect: %+v", v)
	}
}

func TestULoadErrorsCensorAndGate(t *testing.T) {
	// treatment: 395 successes at 1 ms + 5 failures; the success-only p99 favours the treatment
	var w []ulWin
	for r := 0; r < 4; r++ {
		c := ulW(r, "control", 2*time.Millisecond, 0)
		c.P99 += time.Duration(r) * 50 * time.Microsecond
		tr := ulWin{Round: r, Kind: "B", Warm: true, Logins: -1, LoadKnown: true, Overlap: -1, Errs: 5, Lats: ulMk(395, time.Millisecond)}
		tr.P99 = pct(ulCens(tr.Lats, tr.Errs), 0.99)
		w = append(w, c, tr)
	}
	p := ulPair(w, "control", "B", 4, false)
	if p.Treat[0] != ulInf {
		t.Fatalf("5 failures in 400 must censor the window p99 to inf, got %v", p.Treat[0])
	}
	v := ulDecide("B", "control", true, p)
	if v.Verdict != "harm_shown" || p.TreatErrs != 20 || ulUs(v.Diff+0) == "" {
		t.Fatalf("failures must read as harm: %+v errs=%d", v, p.TreatErrs)
	}
	if ulUs(ulInf) != "inf" {
		t.Fatal("inf must print as inf")
	}
	// 399 successes + 1 failure: p99 index 395 of 400 is a success, so the success-only reading is none_shown,
	// and the failure must still floor it to possible_harm.
	var w2 []ulWin
	for r := 0; r < 4; r++ {
		c := ulW(r, "control", 2*time.Millisecond, 0)
		c.P99 += time.Duration(r) * 50 * time.Microsecond
		tr := ulW(r, "B", time.Millisecond, 1)
		w2 = append(w2, c, tr)
	}
	if v := ulDecide("B", "control", true, ulPair(w2, "control", "B", 4, false)); v.Verdict != "possible_harm" || v.Attribution != "treat_errors" {
		t.Fatalf("one failure under the burst is never none_shown: %+v", v)
	}
	// a failure in a baseline window voids the comparison
	w3 := append([]ulWin(nil), w2...)
	w3[0] = ulW(0, "control", 2*time.Millisecond, 1)
	if v := ulDecide("B", "control", true, ulPair(w3, "control", "B", 4, false)); v.Attribution != "baseline_errors" || v.Verdict != "UNMEASURED" {
		t.Fatalf("baseline failure: %+v", v)
	}
	// a kept window with no query at all
	w4 := append([]ulWin(nil), w2...)
	w4[1] = ulWin{Round: 0, Kind: "B", Warm: true, Logins: -1, LoadKnown: true, Overlap: -1}
	if v := ulDecide("B", "control", true, ulPair(w4, "control", "B", 4, false)); v.Attribution != "empty_window" {
		t.Fatalf("empty window: %+v", v)
	}
}

func TestULoadBaseBusyAndUnknown(t *testing.T) {
	mk := func(base string, busyCtrl, unknownCtrl int) ulPaired {
		w := ulSet("B", 10*time.Millisecond)
		if base == "S" {
			for i := range w {
				if w[i].Kind == "control" {
					w[i].Kind = "S"
				}
			}
		}
		n := 0
		for i := range w {
			if w[i].Kind == base && w[i].Round >= 0 {
				if n < busyCtrl {
					w[i].HostBusy = true
				} else if n < busyCtrl+unknownCtrl {
					w[i].LoadKnown = false
				}
				n++
			}
		}
		return ulPair(w, base, "B", 4, false)
	}
	if v := ulDecide("B", "control", true, mk("control", 3, 0)); v.Verdict != "possible_harm" || v.Attribution != "host_cpu_shared_base" || v.ShapeSupport {
		t.Fatalf("3 of 4 busy control windows: %+v", v)
	}
	if v := ulDecide("B", "S", true, mk("S", 3, 0)); v.Verdict != "none_shown" {
		t.Fatalf("S is busy by design: %+v", v)
	}
	if v := ulDecide("B", "control", true, mk("control", 2, 0)); v.Verdict != "none_shown" {
		t.Fatalf("2 of 4 is not a majority: %+v", v)
	}
	if v := ulDecide("B", "control", true, mk("control", 1, 2)); v.Verdict != "possible_harm" || v.Attribution != "host_load_unknown" {
		t.Fatalf("unknown load counts toward busy: %+v", v)
	}
}

func TestULoadInclColdUsesDecide(t *testing.T) {
	w := ulSet("B", 10*time.Millisecond)
	for i := range w {
		if w[i].Round == 1 && w[i].Kind == "control" {
			w[i].Warm, w[i].Logins, w[i].Errs = false, 500, 1
			w[i].Lats = w[i].Lats[:399]
		}
	}
	if v := ulDecide("B", "control", true, ulPair(w, "control", "B", 4, false)); v.Verdict != "none_shown" {
		t.Fatalf("primary (round 1 dropped): %+v", v)
	}
	if v := ulDecide("B", "control", true, ulPair(w, "control", "B", 4, true)); v.Attribution != "baseline_errors" {
		t.Fatalf("incl cold: %+v", v)
	}
}

func TestULoadHostLoadUnknown(t *testing.T) {
	if v, ok := ulParseLoad1("0.52 0.40 0.30 1/200 7"); !ok || v != 0.52 {
		t.Fatal("good loadavg")
	}
	for _, s := range []string{"", "abc 1 2", "-1 0 0", "NaN 0 0", "Inf 0 0"} {
		if _, ok := ulParseLoad1(s); ok {
			t.Errorf("%q must not parse", s)
		}
	}
	if v, ok := ulParseVMLoadavg("{ 1.23 1.00 0.90 }"); !ok || v != 1.23 {
		t.Fatal("good vm.loadavg")
	}
	for _, s := range []string{"{ }", "x", ""} {
		if _, ok := ulParseVMLoadavg(s); ok {
			t.Errorf("%q must not parse", s)
		}
	}
	w := ulSet("B", 30*time.Millisecond)
	for i := range w {
		if w[i].Kind == "B" && w[i].Round == 0 {
			w[i].LoadKnown = false
		}
	}
	if v := ulDecide("B", "control", true, ulPair(w, "control", "B", 4, false)); v.Attribution != "host_load_unknown" || v.ShapeSupport {
		t.Fatalf("unknown load: %+v", v)
	}
}

func TestULoadIntervalsRoundTrip(t *testing.T) {
	a := []ulInterval{{0, 18734, false}, {18790, 37011, true}}
	b := []ulInterval{{5000, 30000, true}}
	pa, err := ulParseIvs(ulFormatIvs(a))
	if err != nil || fmt.Sprint(pa) != fmt.Sprint(a) {
		t.Fatalf("round trip: %v %v", pa, err)
	}
	pb, _ := ulParseIvs(ulFormatIvs(b))
	if ulOverlap(pa, pb) != ulOverlap(a, b) {
		t.Fatal("overlap from parsed rows must equal overlap from originals")
	}
	for _, bad := range []string{"5-3", "a-b", "10-20,5-30", "1-2-3", "x"} {
		if _, err := ulParseIvs(bad); err == nil {
			t.Errorf("%q must be an error", bad)
		}
	}
	// zero-overlap M windows -> not eligible -> UNMEASURED workers_not_interleaved
	w := ulSet("M", 30*time.Millisecond)
	for i := range w {
		if w[i].Kind == "M" {
			w[i].Overlap = ulOverlap([]ulInterval{{0, 10, false}}, []ulInterval{{10, 20, false}})
		}
	}
	if v := ulDecide("M", "control", true, ulPair(w, "control", "M", 4, false)); v.Attribution != "workers_not_interleaved" {
		t.Fatalf("zero overlap: %+v", v)
	}
}

// ulSlots is the number of arrival slots a generator owns inside the window: worker i's slots are
// i*gap/workers + k*gap, and only those before the window's end count.
func ulSlots(workers, qpsEach int, window time.Duration) int {
	gap := time.Second / time.Duration(qpsEach)
	n := 0
	for i := 0; i < workers; i++ {
		for off := time.Duration(i) * gap / time.Duration(workers); off < window; off += gap {
			n++
		}
	}
	return n
}

// A saturated window: every query stalls until its context is cancelled. Every scheduled slot is still
// offered, every one is a failure, the percentile is censored, and the window ends at the horizon plus the
// drain, not at the outer test timeout.
func TestULoadSaturatedWindowAccountsEverySlot(t *testing.T) {
	old := ulDrain
	ulDrain = 150 * time.Millisecond
	defer func() { ulDrain = old }()
	g := &ulLoad{workers: 3, qpsEach: 50, rows: 10, do: func(ctx context.Context, _ bool, _ int) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	window := 400 * time.Millisecond
	t0 := time.Now()
	lats, errs, offered := g.run(1, window, func() { time.Sleep(window) })
	if el := time.Since(t0); el > window+ulDrain+500*time.Millisecond {
		t.Fatalf("the window was held open for %v, want about %v", el, window+ulDrain)
	}
	want := ulSlots(3, 50, window)
	if offered != want {
		t.Fatalf("offered %d, want every scheduled slot (%d)", offered, want)
	}
	if errs != offered || len(lats) != 0 {
		t.Fatalf("errs=%d lats=%d offered=%d: every slot of a stalled window must be a failure", errs, len(lats), offered)
	}
	cens := ulCens(lats, errs)
	if len(cens) != offered || pct(cens, 0.99) <= 0 {
		t.Fatalf("the censored sample has %d of %d slots, p99 %v", len(cens), offered, pct(cens, 0.99))
	}
}

// A healthy window offers exactly its scheduled slots and fails none.
func TestULoadHealthyWindowOffersEverySlot(t *testing.T) {
	g := &ulLoad{workers: 2, qpsEach: 50, rows: 10, do: func(context.Context, bool, int) error { return nil }}
	window := 400 * time.Millisecond
	lats, errs, offered := g.run(1, window, func() { time.Sleep(window) })
	if want := ulSlots(2, 50, window); offered != want || errs != 0 || len(lats) != want {
		t.Fatalf("offered=%d errs=%d lats=%d, want %d offered and none failed", offered, errs, len(lats), want)
	}
}

func TestULoadMPassBothCountsOnlyWindowsWithBothPassEnds(t *testing.T) {
	ws := ulSet("M", 3*time.Millisecond)
	for i := range ws {
		if ws[i].Kind == "M" {
			ws[i].Overlap = 1
			if ws[i].Round == 0 {
				ws[i].PassEnds1, ws[i].PassEnds2 = 1, 1
			}
			if ws[i].Round == 1 {
				ws[i].PassEnds1 = 2
			}
		}
	}
	p := ulPair(ws, "control", "M", 4, false)
	if len(p.Rounds) == 0 || p.MPassBoth != 1 {
		t.Fatalf("rounds=%v MPassBoth=%d, want exactly the one window with a pass end in both workers", p.Rounds, p.MPassBoth)
	}
}

// A window whose work ends before the arrival horizon: the slots still pending when the workers stop are
// offered and failed, not dropped from the percentile.
func TestULoadPendingSlotsAtStopAreOfferedAndFailed(t *testing.T) {
	g := &ulLoad{workers: 2, qpsEach: 50, rows: 10, do: func(context.Context, bool, int) error { return nil }}
	window := 600 * time.Millisecond
	lats, errs, offered := g.run(1, window, func() { time.Sleep(150 * time.Millisecond) })
	if want := ulSlots(2, 50, window); offered != want {
		t.Fatalf("offered %d, want every scheduled slot (%d), including those pending at the stop", offered, want)
	}
	if errs == 0 || len(lats)+errs != offered {
		t.Fatalf("errs=%d lats=%d offered=%d: the pending slots must be failures, and nothing may vanish", errs, len(lats), offered)
	}
}
