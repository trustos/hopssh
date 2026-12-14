#!/usr/bin/env python3
"""Assign the Linux suite's tests to shards, for ci.yml's job test.

  python3 assign-shards.py linux-test-packages-2026-12-14.tsv ../../../../scripts/linux-shards.txt [--shards 7] [--compare]

(from docs/wiki/raw/ci-speed; the output is the same on every run)

Input: linux-test-packages-2026-12-14.tsv (list-linux-tests.py): one line per
(test, package) with the lock flag and the seconds the test takes on the
measurement VM. Output: scripts/linux-shards.txt, one `<shard> <test>` line per
test. Run it again and it writes the same file.

Model of one shard's test step on CI (ubuntu-latest, 4 vCPU; go test -p 4):
- The packages of a shard run side by side, each one's tests in turn. The
  e2e tests that start a hop-server take one machine-wide lock
  (internal/e2etest takeTurn), so the lock tests of all packages in a shard run
  one after another. The step takes at least the sum of those, and at least
  each package's own sum:
      W(s) = max( A_LOCK * E(s),  max_p [ A_NL * NL(s,p) + A_LOCK * L(s,p) ] )
  where E(s) is the lock time of the shard, L(s,p) the lock time of package p in
  the shard and NL(s,p) its other time.
- Step on CI = C + W(s). C is the build and the setup inside the step.

Calibration, from CI run 49280672165 (commit 3b27fdb, 2026-12-14; its job, step
and package times are in ci-run-49280672165-*.tsv next to this file):
- C = 40 s: the test step minus the slowest package's time, for the eight
  shards (31, 37, 36, 31, 43, 42, 45, 44 s; median 40).
- A_LOCK = 1.07: (step - C) / E(s) for the six shards whose step the lock
  sets (shards 1, 2, 3, 5, 6, 7: 1.11, 1.05, 0.95, 1.32, 0.93, 1.08; median
  1.07). Shard 8 is set by internal/client, not the lock.
- A_NL = 1.20: CI time / measured time of the packages without the lock
  (internal/client: 1.13 to 1.18 on the heavy shards 4 and 8; the light
  shards are dominated by a fixed cost of about 10 to 20 s that this model
  leaves out).
- The duplicate names' splits are in list-linux-tests.py (SPLIT).

A test longer than the target (C + W <= 170 s) cannot be split, so it is listed
(--compare and the output say which).
"""
import argparse
import random
import sys

C_SETUP = 40.0
A_LOCK = 1.07
A_NL = 1.20
TARGET_STEP = 170.0


def load(path):
    tests = {}
    for line in open(path, encoding='utf-8'):
        if line.startswith('#') or line.startswith('test\t') or not line.strip():
            continue
        name, pkg, lock, secs, _basis, f = line.rstrip('\n').split('\t')
        tests.setdefault(name, {'file': f, 'parts': {}})
        tests[name]['parts'][pkg] = (int(lock), float(secs))
    return tests


class Shard:
    def __init__(self):
        self.E = 0.0
        self.Q = {}
        self.L = {}

    def apply(self, parts, sign):
        for pkg, (lock, secs) in parts.items():
            self.Q[pkg] = self.Q.get(pkg, 0.0) + sign * secs
            if lock:
                self.E += sign * secs
                self.L[pkg] = self.L.get(pkg, 0.0) + sign * secs

    def w(self):
        m = A_LOCK * self.E
        for pkg, q in self.Q.items():
            lk = self.L.get(pkg, 0.0)
            m = max(m, A_NL * (q - lk) + A_LOCK * lk)
        return m


def objective(shards):
    ws = [s.w() for s in shards]
    return (max(ws), sum(w * w for w in ws))


def solve(tests, n, pinned, seed):
    rnd = random.Random(seed)
    shards = [Shard() for _ in range(n)]
    where = {}
    for name, shard in pinned.items():
        shards[shard].apply(tests[name]['parts'], +1)
        where[name] = shard
    free = [name for name in tests if name not in pinned]
    weight = {name: sum(s for _, s in tests[name]['parts'].values()) for name in free}
    rnd.shuffle(free)
    free.sort(key=lambda t: -weight[t])
    for name in free:
        parts = tests[name]['parts']
        best = None
        for k in range(n):
            shards[k].apply(parts, +1)
            cand = (shards[k].w(), k)
            shards[k].apply(parts, -1)
            if best is None or cand < best:
                best = cand
        shards[best[1]].apply(parts, +1)
        where[name] = best[1]

    improved = True
    while improved:
        improved = False
        cur = objective(shards)
        worst = max(range(n), key=lambda k: (shards[k].w(), -k))
        movable = sorted(t for t, k in where.items() if k == worst and t not in pinned)
        for name in movable:
            parts = tests[name]['parts']
            for k in range(n):
                if k == worst:
                    continue
                shards[worst].apply(parts, -1)
                shards[k].apply(parts, +1)
                if objective(shards) < cur:
                    where[name] = k
                    improved = True
                    break
                shards[k].apply(parts, -1)
                shards[worst].apply(parts, +1)
            if improved:
                break
        if improved:
            continue
        for name in movable:
            pa = tests[name]['parts']
            for other in sorted(where):
                k = where[other]
                if k == worst or other in pinned:
                    continue
                pb = tests[other]['parts']
                shards[worst].apply(pa, -1)
                shards[k].apply(pa, +1)
                shards[k].apply(pb, -1)
                shards[worst].apply(pb, +1)
                if objective(shards) < cur:
                    where[name], where[other] = k, worst
                    improved = True
                    break
                shards[worst].apply(pb, -1)
                shards[k].apply(pb, +1)
                shards[k].apply(pa, -1)
                shards[worst].apply(pa, +1)
            if improved:
                break
    return where, shards


def best_of(tests, n, pinned, restarts):
    best = None
    for seed in range(restarts):
        where, shards = solve(tests, n, pinned, seed)
        ob = objective(shards)
        if best is None or ob < best[0]:
            best = (ob, where, shards)
    return best


def report(tests, where, shards, n):
    for k in range(n):
        names = [t for t, s in where.items() if s == k]
        lock = [t for t in names if any(l for l, _ in tests[t]['parts'].values())]
        print(f"shard {k + 1}: {len(names):4d} tests, lock tests {len(lock):2d}, "
              f"E {shards[k].E:6.1f} s, W {shards[k].w():6.1f} s, predicted step {C_SETUP + shards[k].w():5.0f} s")
    worst = max(range(n), key=lambda k: shards[k].w())
    print(f"predicted test step, slowest shard: {C_SETUP + shards[worst].w():.0f} s (shard {worst + 1})")
    for name in sorted(tests):
        parts = tests[name]['parts']
        if any(l for l, _ in parts.values()):
            one = C_SETUP + A_LOCK * sum(s for l, s in parts.values() if l)
            if one > TARGET_STEP:
                print(f"over the {TARGET_STEP:.0f} s target on its own: {name} "
                      f"({sum(s for _, s in parts.values()):.0f} s measured): predicted step {one:.0f} s")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('packages')
    ap.add_argument('out')
    ap.add_argument('--shards', type=int, default=7)
    ap.add_argument('--minisign-shard', type=int, default=5)
    ap.add_argument('--restarts', type=int, default=8)
    ap.add_argument('--compare', action='store_true', help='print the predicted step for 6, 7 and 8 shards')
    args = ap.parse_args()

    tests = load(args.packages)
    pinned = {}
    for name, t in tests.items():
        if t['file'] == 'internal/api/release_keys_test.go':
            pinned[name] = args.minisign_shard - 1
    if args.compare:
        for n in (6, 7, 8):
            ob, where, shards = best_of(tests, n, pinned, args.restarts)
            print(f"{n} shards: predicted slowest test step {C_SETUP + ob[0]:.0f} s")
        print()

    ob, where, shards = best_of(tests, args.shards, pinned, args.restarts)
    report(tests, where, shards, args.shards)

    with open(args.out, 'w', encoding='utf-8') as f:
        f.write(f"# The Linux suite's tests in {args.shards} shards (ci.yml, job test): `<shard> <test>`.\n")
        f.write("# Every test that builds for Linux is on exactly one line; internal/cigate checks it.\n")
        f.write("# Balanced by docs/wiki/raw/ci-speed/assign-shards.py from linux-test-packages-2026-12-14.tsv\n")
        f.write("# (the model is in its docstring); running it again writes this file.\n")
        f.write(f"# The release-keys tests are in shard {args.minisign_shard}, which installs minisign.\n")
        for name in sorted(where, key=lambda t: (where[t], t)):
            f.write(f"{where[name] + 1} {name}\n")
    return 0


if __name__ == '__main__':
    sys.exit(main())
