#!/usr/bin/env bash
# ci-changes.sh: says which path-gated jobs of ci.yml run. It prints one line
# each for $GITHUB_OUTPUT: mac (the darwin gate and the Mac tests of the
# pull request), desktop (the macOS desktop job) and netlab (the lab's parts
# 2 and 3). On a pull request they follow the files the pull request changes
# (its merge commit against its base); on a push to main every job runs, so
# every answer is true.
#
# The globs are shell patterns, matched with case: a `*` also matches `/`, so
# a pattern here may take a little more than GitHub's own `**` would. The
# guards in internal/cigate read these arrays and check that every file a
# gate has to take is in it.
set -euo pipefail

# Only a Mac builds these, or the Mac tests read them, or a test only a Mac runs.
# The Makefile holds the Mac test list (MAC_PR_TESTS). The desktop app's own
# files are the desktop job's (desktop_globs), not this gate's; the one file
# of it a Go test on a Mac reads is the key.
mac_globs=(
  '*_darwin*.go'
  'internal/client/clipboard.go'
  'patches/darwin-*'
  'patches/read-loop.patch'
  'go.mod'
  'go.sum'
  'Makefile'
  'clients/desktop/src-tauri/updater.pub'
  'internal/api/distribution.go'
  'internal/api/install_script_run_test.go'
  'scripts/install.sh'
  'internal/selfupdate/selfupdate.go'
  'internal/selfupdate/resign_test.go'
  'scripts/release-keys.sh'
  'internal/api/release_keys_test.go'
  'internal/client/local_api.go'
  'internal/client/parallel_install_test.go'
  'internal/client/uninstall.go'
  'internal/client/uninstall_test.go'
  '.github/workflows/ci.yml'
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

if [ "${GITHUB_EVENT_NAME:-}" != pull_request ]; then
  echo "mac=true"
  echo "desktop=true"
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
echo "desktop=$(flag "${desktop_globs[@]}")"
echo "netlab=$(flag "${netlab_globs[@]}")"
