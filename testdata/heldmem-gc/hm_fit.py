#!/usr/bin/env python3
"""Fit Pss delta = shared + N x per-instance over the rows of raw.jsonl (cleat#4440). Pure python, no numpy.

Carried from the held-memory branch's hm_fit.py and changed: groups are keyed by (variant, mode, calls, churn_big, churn_small, mb); failed,
discarded and probe rows are excluded and COUNTED; a group with one distinct N never reaches fit() (1-point per-instance delta, no slope, no R2);
a two-point screen group prints "screen (2-point)" with no R2; guest_info fields (gen2_collections, loh_size, churn_ms ...) are printed per N.

  hm_fit.py raw.jsonl [more.jsonl ...]     print every group        hm_fit.py --self-test    run the built-in checks (exit 0 pass, 1 finding)
"""
import collections, json, sys

KIB = 1024.0


def fit(xs, ys):
    """Least squares y = a + b x. Needs at least two distinct x (the callers guarantee it). Returns a, b, R2, max |residual|."""
    n = len(xs)
    mx, my = sum(xs) / n, sum(ys) / n
    sxx = sum((x - mx) ** 2 for x in xs)
    sxy = sum((x - mx) * (y - my) for x, y in zip(xs, ys))
    b = sxy / sxx
    a = my - b * mx
    res = [y - (a + b * x) for x, y in zip(xs, ys)]
    sst = sum((y - my) ** 2 for y in ys)
    r2 = 1 - sum(r * r for r in res) / sst if sst else 1.0
    return a, b, r2, max(abs(r) for r in res)


def info(r, key):
    v = r.get(key)
    if isinstance(v, str):
        try:
            return json.loads(v)
        except ValueError:
            return {}
    return v or {}


def usable(r):
    return not (r.get("failed") or r.get("discarded") or r.get("probe"))


def completed(r):
    return r.get("held_check") == r["n"] and bool(info(r, "guest_info2"))


def delta(r, m):  # KiB of the metric between the baseline snapshot and the held one
    return r["held"][m] - r["base"][m]


def mean(v):
    return sum(v) / len(v) if v else float("nan")


def group_key(r):
    return (r.get("variant", "?"), r.get("mode"), r.get("calls"), r.get("churn_big_mb"), r.get("churn_small_mb"), r.get("mb"))


def summarize(rows):
    """Return the report as a list of lines."""
    out = []
    groups = collections.defaultdict(list)
    for r in rows:
        groups[group_key(r)].append(r)
    for key in sorted(groups, key=str):
        allr = groups[key]
        rs = [r for r in allr if usable(r)]
        excl = collections.Counter("failed" if r.get("failed") else "discarded" if r.get("discarded") else "probe" for r in allr if not usable(r))
        variant, mode, calls, big, small, mb = key
        head = f"=== {variant} {mode} calls={calls} churn_big={big} churn_small={small} mb={mb}"
        if excl:
            head += "  [excluded: " + ", ".join(f"{k}={v}" for k, v in sorted(excl.items())) + "]"
        out.append(head)
        if not rs:
            out.append("  UNMEASURED: no usable row in this group" + (" (probe rows only)" if excl.get("probe") else ""))
            continue
        ns = sorted({r["n"] for r in rs})
        reps = collections.Counter(r["n"] for r in rs)
        comp = sum(1 for r in rs if completed(r))
        per = lambda r: delta(r, "Pss") / r["n"] / KIB
        ch = [info(r, "guest_info").get("churn_ms") for r in rs]
        ch = [c for c in ch if c is not None]
        out.append(f"  rows={len(rs)} N={ns} reps={dict(sorted(reps.items()))} completed {comp} of {len(rs)}  mean churn_ms={mean(ch):.0f}")
        if len(ns) == 1:
            out.append(f"  single-N (1-point): per-instance Pss delta (held-base)/N = {mean([per(r) for r in rs]):.3f} MiB over {len(rs)} row(s) at N={ns[0]}; no slope, no intercept, no R2")
        elif ns == [4, 16] and all(c == 1 for c in reps.values()):
            sl = (mean([delta(r, "Pss") for r in rs if r["n"] == 16]) - mean([delta(r, "Pss") for r in rs if r["n"] == 4])) / 12 / KIB
            out.append(f"  screen (2-point): slope between N=4 and N=16 = {sl:.3f} MiB/instance (no R2: two points always fit exactly)")
            out.append("  raw Pss delta per instance: " + "  ".join(f"N={r['n']}:{per(r):.2f}" for r in sorted(rs, key=lambda r: r["n"])))
        else:
            xs = [r["n"] for r in rs]
            for m in ("Pss", "Rss"):
                a, b, r2, mr = fit(xs, [delta(r, m) for r in rs])
                out.append(f"  {m:3s} fit: shared={a / KIB:8.2f} MiB  per-instance={b / KIB:7.3f} MiB  R2={r2:.4f}  max|resid|={mr / KIB:.2f} MiB")
            byn = collections.defaultdict(list)
            for r in rs:
                byn[r["n"]].append(per(r))
            out.append("  Pss delta/N by N (mean, min..max): " + "  ".join(f"N={n}:{mean(v):.2f}({min(v):.2f}..{max(v):.2f})" for n, v in sorted(byn.items())))
            r16 = [delta(r, "Rss") / r["n"] / KIB for r in rs if r["n"] == 16]
            if r16:
                out.append(f"  RSS delta per instance at N=16: {mean(r16):.2f} MiB (mean of {len(r16)})")
        # the controls: gen2_collections is a per-run count (constant across N in these rows), so it is compared only at the same N of the same variant
        for n in ns:
            at = [r for r in rs if r["n"] == n]
            g = lambda k, src: [info(r, src).get(k) for r in at if info(r, src).get(k) is not None]
            out.append(f"  N={n:<2d} gen0/gen1/gen2_collections={mean(g('gen0_collections','guest_info')):.1f}/{mean(g('gen1_collections','guest_info')):.1f}/"
                       f"{mean(g('gen2_collections','guest_info')):.1f}  loh_size={mean(g('loh_size','guest_info')):.0f}  loh_after={mean(g('loh_after','guest_info2')):.0f}")
    probes = [r for r in rows if r.get("probe")]
    for r in sorted(probes, key=lambda r: r.get("variant", "")):
        out.append(f"=== probe {r.get('variant')}: {'FAILED ' + str(r.get('tail', ''))[-200:] if r.get('failed') else ''}")
        out.append(f"  info3 {r.get('guest_info3')}")
        out.append(f"  info4 {r.get('guest_info4')}")
    return out


def self_test():
    def snap(pss, rss):
        return {"Pss": pss, "Rss": rss}

    def row(n, per_mib=20, shared=100, **kw):
        base = snap(1000, 1000)
        held = snap(1000 + (shared + n * per_mib) * 1024, 1000 + (shared + n * per_mib + 1) * 1024)
        r = {"variant": "v", "mode": "hold", "calls": 0, "churn_big_mb": 256, "churn_small_mb": 0, "mb": 0, "n": n, "held_check": n, "base": base, "held": held,
             "guest_info": json.dumps({"churn_ms": 10.0, "gen2_collections": 3}), "guest_info2": "{\"x\": 1}"}
        r.update(kw)
        return r

    bad = []

    def check(cond, what):
        if not cond:
            bad.append(what)

    rows = [row(n) for n in (4, 8, 16, 32) for _ in range(2)]
    a, b, r2, mr = fit([r["n"] for r in rows], [delta(r, "Pss") for r in rows])
    check(abs(b / KIB - 20.0) < 0.001 and abs(r2 - 1) < 1e-9 and abs(a / KIB - 100) < 0.001, f"fit: got shared={a / KIB} per={b / KIB} r2={r2}")
    txt = "\n".join(summarize(rows))
    check("per-instance= 20.000 MiB" in txt and "completed 8 of 8" in txt, "the 4-N group does not report 20.000 completed 8 of 8:\n" + txt)
    # a failed, a discarded and a probe row are excluded and counted, and do not move the slope
    noisy = rows + [row(8, per_mib=500, failed=True), row(8, per_mib=500, discarded="swap"), row(8, per_mib=500, probe=1)]
    txt = "\n".join(summarize(noisy))
    check("per-instance= 20.000 MiB" in txt and "discarded=1" in txt and "failed=1" in txt, "excluded rows moved the fit or were not counted:\n" + txt)
    # a group whose rows all failed is UNMEASURED, with no slope
    txt = "\n".join(summarize([row(4, failed=True, variant="dead"), row(16, failed=True, variant="dead")]))
    check("UNMEASURED" in txt and "per-instance=" not in txt, "an all-failed group did not print UNMEASURED:\n" + txt)
    # a single-N group does not raise, prints mean 21.000 and no slope
    try:
        txt = "\n".join(summarize([row(1, per_mib=19, shared=1, variant="one"), row(1, per_mib=21, shared=1, variant="one")]))
        # the deltas are (shared + n*per)/n = 20 and 22 MiB
        check("single-N" in txt and "= 21.000 MiB" in txt and "per-instance=" not in txt and "R2=" not in txt, "single-N group wrong:\n" + txt)
    except ZeroDivisionError:
        check(False, "a single-N group raised ZeroDivisionError")
    # a two-point screen group is labelled and has no R2
    txt = "\n".join(summarize([row(4, variant="s"), row(16, variant="s")]))
    check("screen (2-point)" in txt and "R2=" not in txt, "screen group wrong:\n" + txt)
    # a group with 2 N but two readings each is a fit, not a screen
    txt = "\n".join(summarize([row(4, variant="f"), row(4, variant="f"), row(16, variant="f"), row(16, variant="f")]))
    check("R2=" in txt and "screen" not in txt, "a 2-N x 2-rep group was labelled a screen:\n" + txt)
    if bad:
        print("SELF-TEST FAILED:\n" + "\n".join(bad))
        return 1
    print("self-test passed")
    return 0


if __name__ == "__main__":
    if sys.argv[1:] == ["--self-test"]:
        sys.exit(self_test())
    if not sys.argv[1:]:
        print(__doc__)
        sys.exit(2)
    rows = [json.loads(l) for f in sys.argv[1:] for l in open(f) if l.strip()]
    print("\n".join(summarize(rows)))
