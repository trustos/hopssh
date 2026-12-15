#!/usr/bin/env python3
"""The Linux suite's tests, by package, with the time CI spends on each.

  python3 list-linux-tests.py <repo root> <durations.tsv> <out.tsv>

Writes one line per (test, package): test, package, lock, seconds, basis, file.

- The tests are the ones `go test ./...` builds for Linux (go list with
  GOOS=linux, which applies the build constraints), found by the same
  `func TestX(t *testing.T)` rule internal/cigate uses.
- lock is 1 when the test reaches e2etest.Start or StartBinary, the calls
  that take the machine-wide e2e lock (internal/e2etest/server.go takeTurn).
  It is a name-based call graph inside each package, so it may say 1 for a
  test that does not reach the lock on some path; it never says 0 for one that
  does.
- seconds: the elapsed time of the test in `go test -json` on Linux (durations
  TSV, measured on an arm64 VM, -p 1). A test that has two packages (the same
  name in both) is split by SPLIT below; the split is an estimate from CI's
  package times (see assign-shards.py), and its basis says so. A test with no
  measurement counts 1 s, a placeholder and not an estimate: a test added after
  the durations run is not thereby fast. The unmeasured internal/release tests
  took 29.5 s in one local run (a Mac, so not used here), against the 20 s
  charged to them, and TestPromoteCheck 5.3 s against 1 s. The layout's
  largest uncertainty is these rows (docs/wiki/open-questions.md, 2026-12-15).
  The release-keys tests take their seconds from MAC_MINISIGN_SECONDS, because
  the VM skipped them.
"""
import json
import os
import re
import subprocess
import sys

NEW_TEST_SECONDS = 1.0

# The release-keys tests skip when minisign or jq is missing, and the VM has
# neither, so its durations are 0 for them. These are the elapsed times on a Mac
# with minisign and jq (one run, 2026-12-14, `go test -run ^TestReleaseKeys_ -v
# ./internal/api`): each test's own time, or the longest of its subtests where
# the test reports 0 (its subtests run in parallel). They sum to 118 s, which is
# the package's wall in that run. CI runs them with minisign installed (shard 5).
MAC_MINISIGN_SECONDS = {
    'TestReleaseKeys_APIKey': 10.26,
    'TestReleaseKeys_APIKeyAskedAgain': 10.95,
    'TestReleaseKeys_APIKeyRefused': 0.49,
    'TestReleaseKeys_Failures': 8.17,
    'TestReleaseKeys_Idempotence': 10.26,
    'TestReleaseKeys_Interrupt': 9.67,
    'TestReleaseKeys_LoginChecks': 0.73,
    'TestReleaseKeys_LogoutFailure': 10.17,
    'TestReleaseKeys_Replace': 10.15,
    'TestReleaseKeys_SecretNotEchoed': 11.06,
    'TestReleaseKeys_ServerAddress': 10.31,
    'TestReleaseKeys_Success': 10.31,
    'TestReleaseKeys_Tools': 8.10,
    'TestReleaseKeys_VaultStates': 7.56,
}
MAC_MINISIGN_BASIS = 'Mac with minisign and jq, one run (the VM skipped these tests)'

# Duplicate names: the seconds of the first package, the rest is the second.
# internal/client's end-to-end tests run in-process (no e2e lock), the cmd/agent
# and internal/api ones start a hop-server (the lock).
SPLIT = {
    # The cmd/agent part of the 2026-12-14 durations was 178.0 s (CI shard 1,
    # before the server declared the beat interval). The heartbeat-next file
    # measured it at 18.61 s in the Linux container, and internal/client 34.32 s
    # (its total is the sum). Regenerate the 2026-12-14 packages file only with
    # the 178.0 split it was made with.
    'TestE2E_BlockIncoming': ('cmd/agent', 18.61,
        'split: cmd/agent 18.61 s measured on perf/heartbeat-next (container, -p 1); internal/client the rest, 34.32 s'),
    'TestE2E_Blocklist': ('internal/api', 2.0,
        'split: internal/api part 2 s (CI shard 4: api 17.4 s, 13.6 s of other api tests)'),
    'TestE2E_FirewallDelivery': ('internal/api', 1.0,
        'split: internal/api part 1 s (estimate: a hop-server test of this size)'),
    'TestE2E_FirewallTCPNetworkToAll': ('internal/api', 0.5,
        'split: internal/api part 0.5 s (estimate)'),
    'TestE2E_FirewallPreset': ('cmd/agent', 1.5,
        'split: cmd/agent part 1.5 s (estimate); the internal/api part is the rest'),
    'TestCAFingerprint_Deterministic': (None, 0.0, 'split: 0 s in both packages'),
}


def linux_packages(root):
    env = dict(os.environ, GOOS='linux', GOARCH='amd64')
    out = subprocess.run(
        ['go', 'list', '-mod=vendor', '-f',
         '{{.ImportPath}}|{{.Dir}}|{{join .TestGoFiles " "}}|{{join .XTestGoFiles " "}}|{{join .GoFiles " "}}',
         './...'],
        cwd=root, env=env, capture_output=True, text=True, check=True).stdout
    return [line.split('|') for line in out.splitlines()]


def main():
    root, durations_path, out_path = sys.argv[1:4]
    durations = {}
    for line in open(durations_path, encoding='utf-8'):
        if line.startswith('#') or line.startswith('test\t') or not line.strip():
            continue
        name, secs, _status, _pkgs = line.rstrip('\n').split('\t')
        durations[name] = float(secs)

    test_re = re.compile(r'^func (Test\w*)\(t \*testing\.T\)', re.M)
    func_re = re.compile(r'^func (?:\([^)]*\)\s*)?(\w+)\(', re.M)
    lock_call = re.compile(r'e2etest\.(Start|StartBinary)\(')
    call_re = re.compile(r'\b(\w+)\(')

    found = {}  # test -> {package: (lock, file)}
    for imp, d, tgf, xgf, gf in linux_packages(root):
        pkg = imp.replace('github.com/trustos/hopssh/', '')
        files = [os.path.join(d, f) for f in (tgf + ' ' + xgf).split()]
        all_files = files + [os.path.join(d, f) for f in gf.split()]
        if not files:
            continue
        tests = {}
        for f in files:
            src = open(f, encoding='utf-8').read()
            for m in test_re.finditer(src):
                tests.setdefault(m.group(1), os.path.relpath(f, root))
        if not tests:
            continue
        bodies = {}
        for f in all_files:
            src = open(f, encoding='utf-8').read()
            starts = list(func_re.finditer(src))
            for i, m in enumerate(starts):
                end = starts[i + 1].start() if i + 1 < len(starts) else len(src)
                bodies[m.group(1)] = bodies.get(m.group(1), '') + src[m.start():end]
        locked = {n for n, b in bodies.items() if lock_call.search(b)}
        changed = True
        while changed:
            changed = False
            for n, b in bodies.items():
                if n not in locked and set(call_re.findall(b)) & locked:
                    locked.add(n)
                    changed = True
        for t, f in tests.items():
            found.setdefault(t, {})[pkg] = (t in locked, f)

    rows = []
    for t in sorted(found):
        pk = found[t]
        if len(pk) == 1:
            (pkg, (lock, f)), = pk.items()
            secs = durations.get(t)
            basis = 'measured' if secs is not None else 'no measurement: 1 s'
            if secs is None:
                secs = NEW_TEST_SECONDS
            if t in MAC_MINISIGN_SECONDS:
                secs, basis = MAC_MINISIGN_SECONDS[t], MAC_MINISIGN_BASIS
            rows.append((t, pkg, lock, secs, basis, f))
            continue
        total = durations[t]
        split_pkg, split_secs, basis = SPLIT[t]
        for pkg, (lock, f) in sorted(pk.items()):
            secs = split_secs if pkg == split_pkg else total - split_secs
            if split_pkg is None:
                secs = 0.0
            rows.append((t, pkg, lock, secs, basis, f))
        assert abs(sum(r[3] for r in rows if r[0] == t) - total) < 1e-6, t

    with open(out_path, 'w', encoding='utf-8') as out:
        out.write(f"# The Linux suite's tests by package (list-linux-tests.py, durations {os.path.basename(durations_path)}).\n")
        out.write("# test, package, lock (1: reaches the e2e lock), seconds (from that durations file; its header says\n")
        out.write("# where and how it was run), basis, file.\n")
        out.write('# Duplicate names are split: see SPLIT in list-linux-tests.py.\n')
        out.write('test\tpackage\tlock\tseconds\tbasis\tfile\n')
        for t, pkg, lock, secs, basis, f in rows:
            out.write(f'{t}\t{pkg}\t{int(lock)}\t{secs:.2f}\t{basis}\t{f}\n')
    print(f'{len(found)} tests, {len(rows)} (test, package) lines, {sum(1 for r in rows if r[2])} lock lines')


if __name__ == '__main__':
    main()
