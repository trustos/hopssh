#!/usr/bin/env bash
# ci-changes.sh: says which path-gated jobs of ci.yml run. It prints one line
# each for $GITHUB_OUTPUT: mac (the darwin gate and the Mac tests of the
# pull request), keys (the release-keys job), desktop (the macOS desktop job)
# and netlab (the lab's parts 2 and 3). On a pull request they follow the files
# the pull request changes (its merge commit against its base). On a push to
# main the three Mac gates are false: no Mac job of ci.yml runs there, because
# the release gate reads that run and a Mac runner that never came failed it
# (2026-12-14). A push runs no Mac test of ci.yml: the full Mac suite runs by hand
# (macos.yml) and each night (nightly.yml), the desktop app's Mac tests included
# in the nightly.
#
# The globs are shell patterns, matched with case: a `*` also matches `/`, so
# a pattern here may take a little more than GitHub's own `**` would. The
# guards in internal/cigate read these arrays and check that every file a
# gate has to take is in it.
set -euo pipefail

# Only a Mac builds these, or the Mac tests read them, or a test only a Mac runs.
# The Makefile holds the Mac test lists (MAC_PR_TESTS, MAC_KEYS_TESTS). The
# desktop app and its key are the desktop job's (desktop_globs): no Mac test of
# a pull request reads the key.
mac_globs=(
  '*_darwin*.go'
  'internal/client/clipboard.go'
  'internal/client/clipboard_library.go'
  'patches/darwin-*'
  'patches/read-loop.patch'
  'go.mod'
  'go.sum'
  'Makefile'
  'internal/api/distribution.go'
  'internal/api/install_script_run_test.go'
  'scripts/install.sh'
  'internal/selfupdate/selfupdate.go'
  'internal/selfupdate/resign_test.go'
  'internal/client/local_api.go'
  'internal/client/parallel_install_test.go'
  # The end-to-end test of MAC_PR_TESTS is defined here. No apostrophe in a
  # comment of this array: internal/cigate reads the quoted words.
  'internal/client/path_question_test.go'
  'internal/client/uninstall.go'
  'internal/client/uninstall_test.go'
  '.github/workflows/ci.yml'
)

# The release-keys tests (keys) run scripts/release-keys.sh under /bin/bash,
# which is 3.2 on a Mac: that is why they run on a Mac, in a job of their own.
# Their inputs are the script, their own file, and the pinned modules (the
# interrupt tests drive a pty with creack/pty, from go.mod and go.sum). They run
# in a checkout of their own (a fake one) for the rest. The Makefile and the
# workflow name them too, but a change to either is not a reason to pay for the
# job: Linux shard 5 runs all 14 on every pull request, and nightly.yml runs
# them on a Mac each night.
keys_globs=(
  'scripts/release-keys.sh'
  'internal/api/release_keys_test.go'
  'go.mod'
  'go.sum'
)

# The macOS desktop app's tests: its own code and the files its tests read.
desktop_globs=(
  'clients/desktop/*'
  'internal/api/distribution.go'
  'internal/client/local_api.go'
  '.github/workflows/ci.yml'
)

# What the lab (internal/netlab, scripts/netlab.sh) tests the paths of.
netlab_globs=(
  'patches/*'
  'go.mod'
  'internal/client/*'
  'internal/netlab/*'
  'internal/nebulacfg/*'
  'internal/portmap/*'
  'internal/mesh/*'
  'internal/api/renew.go'
  'internal/api/subnets.go'
  'cmd/agent/*'
  'cmd/server/*'
  'scripts/netlab.sh'
  'Makefile'
  '.github/workflows/ci.yml'
)

# A push starts no Mac job (see the header). The lab runs on it, as before.
if [ "${GITHUB_EVENT_NAME:-}" != pull_request ]; then
  echo "mac=false"
  echo "keys=false"
  echo "desktop=false"
  echo "netlab=true"
  exit 0
fi

# HEAD is the merge commit GitHub made for the pull request; HEAD^1 is its
# base. --no-renames: a file moved out of a gate's globs is a change too.
files=$(git diff --no-renames --name-only HEAD^1 HEAD)

# changed GLOB...: succeeds when a changed file matches one of the globs.
changed() {
  local f g
  while IFS= read -r f; do
    for g in "$@"; do
      # shellcheck disable=SC2254 # the glob is the pattern
      case "$f" in $g) return 0 ;; esac
    done
  done <<<"$files"
  return 1
}

# A pull request that changes no file (an empty diff) runs none of the gates.
flag() { if changed "$@"; then echo true; else echo false; fi; }

echo "mac=$(flag "${mac_globs[@]}")"
echo "keys=$(flag "${keys_globs[@]}")"
echo "desktop=$(flag "${desktop_globs[@]}")"
echo "netlab=$(flag "${netlab_globs[@]}")"
