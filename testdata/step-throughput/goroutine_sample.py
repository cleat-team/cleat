#!/usr/bin/env python3
"""Where is the per-step flush waiting? Take goroutine dumps from a running worker and classify the goroutine that is inside the flush.

    goroutine_sample.py <host:port of the worker's --pprof-addr> [--dumps 80] [--interval 0.2]

The worker is started with a NON-STOCK flag for this (`run.py --role check --worker-arg=--pprof-addr=127.0.0.1:0 --n 20000 ...`;
the bound address is in the worker log's `pprof listening` line). Each dump is `GET /debug/pprof/goroutine?debug=2`, which stops the
world briefly, so the run under a sampler is slower than a stock run and its rate is NOT a headline figure.

For every dump it finds the goroutines whose stack contains a frame named flushEvent, recordEvent or hostSideEffect, counts the dumps in
which there is at least one (the share of instants at which the guest's step is inside the flush path), and counts, per dump, the top frame
of that goroutine: a goroutine blocked in `internal/poll.runtime_pollWait` is waiting on the network (here: PostgreSQL's answer).
It samples; it does not attribute CPU (a goroutine on a CPU and a goroutine in a syscall both show up as running).
"""
import argparse
import collections
import sys
import time
import urllib.request

MARKS = ("flushEvent", "recordEvent", "hostSideEffect")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("addr")
    ap.add_argument("--dumps", type=int, default=80)
    ap.add_argument("--interval", type=float, default=0.2)
    a = ap.parse_args()
    tops, chains = collections.Counter(), collections.Counter()
    dumps = with_flush = goroutines = 0
    for _ in range(a.dumps):
        try:
            text = urllib.request.urlopen("http://%s/debug/pprof/goroutine?debug=2" % a.addr, timeout=5).read().decode()
        except Exception as e:  # noqa: BLE001
            print("dump failed: %s" % e)
            break
        dumps += 1
        seen = False
        for g in text.split("\n\n"):
            if not any(m in g for m in MARKS):
                continue
            frames = [l for l in g.splitlines() if l and not l.startswith("\t") and not l.startswith("goroutine")]
            if not frames:
                continue
            seen = True
            goroutines += 1
            tops[frames[0].split("(")[0]] += 1
            chains[" <- ".join(f.split("(")[0].split("/")[-1] for f in frames[:6])] += 1
        with_flush += 1 if seen else 0
        time.sleep(a.interval)
    print("dumps taken: %d; dumps with a goroutine inside the flush path: %d; goroutines counted: %d" % (dumps, with_flush, goroutines))
    print("top frame of those goroutines:")
    for k, v in tops.most_common(8):
        print("  %3d  %s" % (v, k))
    print("most common stacks (top 6 frames):")
    for k, v in chains.most_common(5):
        print("  %3d  %s" % (v, k))
    return 0 if dumps else 1


if __name__ == "__main__":
    sys.exit(main())
