#!/usr/bin/env python3
"""Loss-system model for the residency set (cleat#4425). Standard library only.

The held set is C servers, each wait is held for its duration and a newcomer
that finds all C busy is refused. That is the M/G/C/C loss system, and its
refused fraction is Erlang B(A, C) with A = arrival rate x mean hold,
whatever the shape of the hold-time distribution.

    loss.py --table        the simulation table the decision memo quotes
    loss.py --band LAM D C WINDOW WARMUP   1st-99th percentile of the refused
                           fraction for a fixed hold D (seconds)
    loss.py --self-test
"""
import argparse
import heapq
import math
import random
import sys


def erlang_b(a, c):
    b = 1.0
    for k in range(1, c + 1):
        b = a * b / (k + a * b)
    return b


def draw(kind, mean, rng, cap):
    if kind == "fixed":
        return mean
    if kind == "uniform":
        return rng.uniform(0.2 * mean, 1.8 * mean)
    while True:  # exp: truncated at the window, a longer wait is a window refusal
        x = rng.expovariate(1.0 / mean)
        if x <= cap:
            return x


def exp_scale(mean, cap):
    """The exponential scale whose mean, truncated at cap, equals `mean`.
    Needs mean < cap / 2 (a truncated exponential's mean tends to cap / 2)."""
    if mean >= cap / 2:
        raise ValueError("mean must be below cap/2 for a truncated exponential")
    lo, hi = mean, 1e9
    for _ in range(200):
        m = (lo + hi) / 2
        t = m - cap * math.exp(-cap / m) / (1 - math.exp(-cap / m))
        lo, hi = (m, hi) if t < mean else (lo, m)
    return (lo + hi) / 2


def simulate(policy, lam, kind, mean, cap, c, n, warmup, seed):
    """Poisson arrivals at lam per second. After `warmup` arrivals count n.
    policy: "refuse", or "evict-furthest" (the #4425 proposal: when the set is
    full, evict the held run that wakes last if that is later than the
    newcomer's wake, and admit the newcomer; otherwise refuse)."""
    rng = random.Random(seed)
    scale = exp_scale(mean, cap) if kind == "exp" else mean
    t = 0.0
    ends = []  # min-heap of wake times of held runs
    live = []  # wake times for evict-furthest, kept as a sorted view lazily
    refused = evicted = counted = 0
    for i in range(warmup + n):
        t += rng.expovariate(lam)
        while ends and ends[0] <= t:
            heapq.heappop(ends)
        hold = draw(kind, scale, rng, cap)
        wake = t + hold
        take = i >= warmup
        counted += take
        if len(ends) < c:
            heapq.heappush(ends, wake)
            continue
        if policy == "evict-furthest":
            far = max(ends)
            if far > wake:
                ends.remove(far)
                heapq.heapify(ends)
                heapq.heappush(ends, wake)
                evicted += take
                continue
        refused += take
    return {"arrivals": counted, "refused": refused, "evicted": evicted}


def r3(lam, c, mean, cap=20.0, n=50000, seeds=10):
    """Suspensions per 1000 attempts, refuse vs evict-furthest, for three hold
    distributions of one mean. Spread over `seeds` seeds is reported."""
    out = []
    for kind in ("fixed", "uniform", "exp"):
        rs, es = [], []
        for seed in range(1, seeds + 1):
            r = simulate("refuse", lam, kind, mean, cap, c, n, 2000, seed)
            e = simulate("evict-furthest", lam, kind, mean, cap, c, n, 2000, seed)
            rs.append(1000.0 * r["refused"] / r["arrivals"])
            es.append(1000.0 * (e["refused"] + e["evicted"]) / e["arrivals"])
        reds = [(a - b) for a, b in zip(rs, es)]
        rels = [(a - b) / a if a else 0.0 for a, b in zip(rs, es)]
        out.append({"dist": kind, "refuse_per_1000": sum(rs) / seeds, "evict_per_1000": sum(es) / seeds,
                    "abs_reduction": sum(reds) / seeds, "rel_reduction": sum(rels) / seeds,
                    "rel_min": min(rels), "rel_max": max(rels)})
    return out


def band(lam, hold, c, window, warmup, seeds=200):
    """1st and 99th percentile of the refused fraction in the measured window
    for a fixed hold, by time (the harness measures a time window)."""
    fr = []
    for seed in range(1, seeds + 1):
        rng = random.Random(seed)
        t, ends, att, ref = 0.0, [], 0, 0
        while t < warmup + window:
            t += rng.expovariate(lam)
            while ends and ends[0] <= t:
                heapq.heappop(ends)
            full = len(ends) >= c
            if not full:
                heapq.heappush(ends, t + hold)
            if t >= warmup and t < warmup + window:
                att += 1
                ref += full
        fr.append(ref / att if att else 0.0)
    fr.sort()
    return fr[int(0.01 * (seeds - 1))], fr[int(0.99 * (seeds - 1))]


def table():
    mean_hold, cap, arrivals, seeds = 5.0, 20.0, 20000, 6
    print("DERIVED (simulation): suspensions per 1000 attempts, refuse -> evict-furthest.")
    print(f"mean hold {mean_hold:g} s, truncated at {cap:g} s, {arrivals} arrivals x {seeds} seeds. Poisson arrivals.")
    print("C    rho   Erlang B   dist      refuse -> evict   rel. reduction [min..max]")
    for c in (8, 17, 21, 34, 68, 136, 204):
        for rho in (0.75, 0.9, 1.1):
            lam = rho * c / mean_hold
            for row in r3(lam, c, mean_hold, cap, arrivals, seeds):
                print(f"{c:<4} {rho:<5} {100*erlang_b(rho*c, c):6.2f}%   {row['dist']:<8} "
                      f"{row['refuse_per_1000']:6.1f} -> {row['evict_per_1000']:6.1f}   "
                      f"{100*row['rel_reduction']:5.1f}% [{100*row['rel_min']:.1f}..{100*row['rel_max']:.1f}]")


def self_test():
    assert erlang_b(1, 1) == 0.5
    assert abs(erlang_b(2, 2) - 0.4) < 1e-12
    assert abs(erlang_b(204, 204) - 0.0538) < 5e-4
    fr = []
    for seed in range(1, 41):
        r = simulate("refuse", 21 * 1.1 / 8.0, "fixed", 8.0, 1e9, 21, 20000, 3000, seed)
        fr.append(r["refused"] / r["arrivals"])
    mean = sum(fr) / len(fr)
    se = (sum((x - mean) ** 2 for x in fr) / (len(fr) - 1)) ** 0.5 / len(fr) ** 0.5
    assert abs(mean - erlang_b(1.1 * 21, 21)) < 3 * se + 1e-3, (mean, erlang_b(23.1, 21), se)
    e = simulate("evict-furthest", 21 * 1.1 / 8.0, "fixed", 8.0, 1e9, 21, 20000, 3000, 1)
    assert e["evicted"] == 0, "a fixed hold has no later-waking victim"
    e = simulate("evict-furthest", 21 * 1.1 / 5.0, "uniform", 5.0, 20.0, 21, 20000, 3000, 1)
    assert e["evicted"] > 0
    m = exp_scale(5.0, 20.0)
    rng = random.Random(7)
    draws = [draw("exp", m, rng, 20.0) for _ in range(200000)]
    assert abs(sum(draws) / len(draws) - 5.0) < 0.05, "truncated exponential mean"
    lo, hi = band(204 * 1.1 / 32.0, 32.0, 204, 240, 64, 40)
    assert lo < erlang_b(204 * 1.1, 204) < hi, (lo, hi)
    print("loss self-test passed")


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--table", action="store_true")
    p.add_argument("--band", nargs=5, type=float, metavar=("LAM", "D", "C", "WINDOW", "WARMUP"))
    p.add_argument("--self-test", action="store_true")
    a = p.parse_args()
    if a.self_test:
        self_test()
    elif a.table:
        table()
    elif a.band:
        lam, d, c, w, wu = a.band
        print(band(lam, d, int(c), w, wu))
    else:
        p.print_usage()
        return 3
    return 0


if __name__ == "__main__":
    sys.exit(main())
