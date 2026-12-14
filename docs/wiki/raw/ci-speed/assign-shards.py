# Balanced assignment of the Linux test names to 8 shards (scripts/linux-shards.txt).
#   python3 assign-shards.py linux-test-durations-2026-12-14.tsv linux-test-names-2026-12-14.tsv ../../../../scripts/linux-shards.txt
# Durations: the elapsed time of each test in `go test -json` on Linux (arm64 VM,
# non-root, -p 1). Tests of 1 s and more: longest-processing-time greedy (one long
# test sets the floor of its shard). Smaller ones: dealt round-robin in name order,
# so every shard gets an even count of them. A name with no duration (a guard added
# after the run) counts 1 s. Release-keys tests are pinned to shard 5 (minisign, ci.yml).
import sys, collections
DUR, NAMES, OUT = sys.argv[1], sys.argv[2], sys.argv[3]
SHARDS, MINISIGN_SHARD, NEW_TEST_SECONDS = 8, 5, 1.0
dur = {}
for l in open(DUR):
    if l.startswith('#') or l.startswith('test\t') or not l.strip():
        continue
    t, secs, _status, _pkgs = l.rstrip('\n').split('\t')
    dur[t] = float(secs)
names = {}
for l in open(NAMES):
    if l.startswith('#') or not l.strip():
        continue
    n, f = l.rstrip('\n').split('\t')
    names.setdefault(n, f)
for n in names:
    dur.setdefault(n, NEW_TEST_SECONDS)
shard_of, load = {}, [0.0] * (SHARDS + 1)
for n, f in names.items():
    if f == 'internal/api/release_keys_test.go':
        shard_of[n] = MINISIGN_SHARD
        load[MINISIGN_SHARD] += dur[n]
big = sorted((n for n in names if n not in shard_of and dur[n] >= 1.0), key=lambda n: (-dur[n], n))
for n in big:
    s = min(range(1, SHARDS + 1), key=lambda k: (load[k], k))
    shard_of[n] = s
    load[s] += dur[n]
small = sorted(n for n in names if n not in shard_of)
for i, n in enumerate(small):
    s = i % SHARDS + 1
    shard_of[n] = s
    load[s] += dur[n]
with open(OUT, 'w') as f:
    f.write("# The Linux suite's tests in eight shards (ci.yml, job test): `<shard> <test>`.\n")
    f.write("# Every test that builds for Linux is on exactly one line; internal/cigate checks it.\n")
    f.write("# Balanced by the elapsed time of each test in a `go test -json` run of the\n")
    f.write("# repository on Linux (arm64 VM, non-root, -p 1, 2026-12-14). The release-keys tests\n")
    f.write("# are in shard 5, which installs minisign.\n")
    for n in sorted(shard_of, key=lambda n: (shard_of[n], n)):
        f.write(f"{shard_of[n]} {n}\n")
for s in range(1, SHARDS + 1):
    print(f"shard {s}: {sum(1 for v in shard_of.values() if v == s)} tests, {load[s]:.1f} s")
tot = sum(load)
print(f"total {tot:.1f} s over {len(shard_of)} tests; max shard {max(load):.1f} s; ideal {tot / SHARDS:.1f} s")
