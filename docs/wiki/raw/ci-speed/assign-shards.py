#!/usr/bin/env python3
"""Assign the Linux suite's tests to shards, for ci.yml's job test.

  python3 assign-shards.py linux-test-packages-2026-12-15.tsv ../../../../scripts/linux-shards.txt --calibrate-from linux-test-packages-2026-12-14.tsv [--shards 7] [--compare]
  python3 assign-shards.py linux-test-packages-2026-12-14-heartbeat-next.tsv ../../../../scripts/linux-shards.txt --calibrate-from linux-test-packages-2026-12-14.tsv

(from docs/wiki/raw/ci-speed; the output is the same on every run. The header of
scripts/linux-shards.txt has the same command from the repository root, and
internal/cigate runs it.)

Input: a packages TSV (list-linux-tests.py): one line per (test, package) with
the lock flag and the seconds the test takes on the measurement VM. Output:
scripts/linux-shards.txt, one `<shard> <test>` line per test. Run it again and
it writes the same file.

--calibrate-from is required: the packages TSV the CI run's shards were measured
with. The constants C, A_LOCK and A_NL describe what CI ran, so they are taken
from that file; the new durations only predict. Calibrated from the input itself
instead, a change to a measured duration would move the model, not the
prediction, and the 2026-12-15 file would come out at 328 s, not 211 s.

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

Calibration (calibrate(), derived from the committed files each run; it prints
the three values): CI run 49280672165 (commit 3b27fdb, 2026-12-14) ran the shard
file linux-shards-measured-2026-12-14.txt. Its job, step and package times are
ci-run-49280672165-*.tsv next to this file.
- C = the mean of (test step - slowest package) over the eight shards.
- A_LOCK = the median of (step - C) / E(s) over the shards whose slowest
  package holds lock tests, so the lock sets the step.
- A_NL = the median of (slowest package on CI) / (that package's other time on
  the VM) over the shards whose slowest package holds no lock test (internal/client
  on shards 4 and 8; the light shards are dominated by a fixed cost of about 10
  to 20 s that this model leaves out).
- The duplicate names' splits are in list-linux-tests.py (SPLIT). The release-keys
  tests carry their macOS seconds (list-linux-tests.py, MAC_MINISIGN_SECONDS).

A test whose own step (C + its time at its factor) is longer than the target is
listed (the output says which); it cannot be split.
"""
import argparse
import os
import random
import statistics
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
REPO_ROOT = os.path.normpath(os.path.join(HERE, '..', '..', '..', '..'))
CI_RUN_PACKAGES = os.path.join(HERE, 'ci-run-49280672165-packages.tsv')
MEASURED_SHARDS = os.path.join(HERE, 'linux-shards-measured-2026-12-14.txt')
TARGET_STEP = 170.0

# Set by main() from calibrate().
C_SETUP = None
A_LOCK = None
A_NL = None


def load(path):
    tests = {}
    for line in open(path, encoding='utf-8'):
        if line.startswith('#') or line.startswith('test\t') or not line.strip():
            continue
        name, pkg, lock, secs, _basis, f = line.rstrip('\n').split('\t')
        tests.setdefault(name, {'file': f, 'parts': {}})
        tests[name]['parts'][pkg] = (int(lock), float(secs))
    return tests


def calibrate(tests):
    """C, A_LOCK and A_NL from CI run 49280672165 and the shards it ran (see the docstring)."""
    ci = {}  # shard -> {'step': s, 'pkgs': {package: CI seconds}}
    for line in open(CI_RUN_PACKAGES, encoding='utf-8'):
        if line.startswith('#') or line.startswith('shard\t') or not line.strip():
            continue
        shard, pkg, secs, step = line.split('\t')[:4]
        ci.setdefault(int(shard), {'step': float(step), 'pkgs': {}})['pkgs'][pkg] = float(secs)
    ran = {}  # shard -> test names, as the run had them
    for line in open(MEASURED_SHARDS, encoding='utf-8'):
        if line.startswith('#') or not line.strip():
            continue
        shard, name = line.rstrip('\n').split(' ', 1)
        ran.setdefault(int(shard), []).append(name)

    def lock_and_other(names):
        lock, other = {}, {}
        for name in names:
            for pkg, (is_lock, secs) in tests[name]['parts'].items():
                bucket = lock if is_lock else other
                bucket[pkg] = bucket.get(pkg, 0.0) + secs
        return lock, other

    slowest = {s: max(info['pkgs'].items(), key=lambda kv: kv[1]) for s, info in ci.items()}
    c = statistics.mean(ci[s]['step'] - slowest[s][1] for s in ci)
    lock_ratios, other_ratios = [], []
    for s, info in sorted(ci.items()):
        pkg, pkg_secs = slowest[s]
        lock, other = lock_and_other(ran[s])
        if pkg in lock:
            e = sum(lock.values())
            lock_ratios.append((info['step'] - c) / e)
        else:
            other_ratios.append(pkg_secs / other[pkg])
    return c, statistics.median(lock_ratios), statistics.median(other_ratios)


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


def fill_empty_shards(tests, where, shards, n, pinned):
    """A shard the optimum leaves empty takes the cheapest unpinned test of the shard with the most tests.

    The objective does not mind an empty shard (the lock tests fit in fewer), but
    internal/cigate fails a shard with no tests, and CI's job for it would run none.
    The donor is a shard far below the slowest, so the predicted step does not move.
    """
    for k in range(n):
        if any(s == k for s in where.values()):
            continue
        donor = max(range(n), key=lambda j: (sum(1 for s in where.values() if s == j), -j))
        movable = [t for t, s in where.items() if s == donor and t not in pinned]
        name = min(movable, key=lambda t: (sum(secs for _, secs in tests[t]['parts'].values()), t))
        shards[donor].apply(tests[name]['parts'], -1)
        shards[k].apply(tests[name]['parts'], +1)
        where[name] = k
    return where, shards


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
        # A test's packages run side by side, so its step is the slowest of them.
        one = C_SETUP + max(A_LOCK * s if l else A_NL * s for l, s in parts.values())
        if one > TARGET_STEP:
            print(f"over the {TARGET_STEP:.0f} s target on its own: {name} "
                  f"({sum(s for _, s in parts.values()):.0f} s measured): predicted step {one:.0f} s")


def repo_path(path):
    """The path from the repository root, with slashes, so the header's command runs there."""
    return os.path.relpath(os.path.abspath(path), REPO_ROOT).replace(os.sep, '/')


def command_line(ap, args):
    """The command that writes the output again: the arguments that differ from the defaults are named."""
    parts = ['python3', repo_path(os.path.join(HERE, 'assign-shards.py')), repo_path(args.packages),
             repo_path(args.out), '--calibrate-from', repo_path(args.calibrate_from)]
    for flag, dest in (('--shards', 'shards'), ('--minisign-shard', 'minisign_shard'), ('--restarts', 'restarts')):
        if getattr(args, dest) != ap.get_default(dest):
            parts += [flag, str(getattr(args, dest))]
    return ' '.join(parts)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('packages')
    ap.add_argument('out')
    ap.add_argument('--shards', type=int, default=7)
    ap.add_argument('--minisign-shard', type=int, default=5)
    ap.add_argument('--restarts', type=int, default=8)
    ap.add_argument('--compare', action='store_true', help='print the predicted step for 6, 7 and 8 shards')
    ap.add_argument('--calibrate-from', dest='calibrate_from', required=True,
                    help='the packages TSV the CI run was measured with (see the docstring)')
    args = ap.parse_args()

    tests = load(args.packages)
    global C_SETUP, A_LOCK, A_NL
    C_SETUP, A_LOCK, A_NL = calibrate(load(args.calibrate_from))
    print(f"calibration: C {C_SETUP:.2f} s, A_LOCK {A_LOCK:.4f}, A_NL {A_NL:.4f}")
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
    where, shards = fill_empty_shards(tests, where, shards, args.shards, pinned)
    report(tests, where, shards, args.shards)

    with open(args.out, 'w', encoding='utf-8') as f:
        f.write(f"# The Linux suite's tests in {args.shards} shards (ci.yml, job test): `<shard> <test>`.\n")
        f.write("# Every test that builds for Linux is on exactly one line; internal/cigate checks it.\n")
        f.write(f"# Balanced by docs/wiki/raw/ci-speed/assign-shards.py from {os.path.basename(args.packages)},\n")
        f.write(f"# calibrated from {os.path.basename(args.calibrate_from)} (the model is in the script's docstring).\n")
        f.write("# To write this file again, from the repository root (internal/cigate checks that\n")
        f.write("# this command gives this file):\n")
        f.write(f"#   {command_line(ap, args)}\n")
        f.write(f"# The release-keys tests are in shard {args.minisign_shard}, which installs minisign.\n")
        for name in sorted(where, key=lambda t: (where[t], t)):
            f.write(f"{where[name] + 1} {name}\n")
    return 0


if __name__ == '__main__':
    sys.exit(main())
