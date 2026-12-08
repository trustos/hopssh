#!/usr/bin/env bash
# release-mark-latest.sh TAG
#
# Makes TAG GitHub's latest release once all its Go files are up
# (SHA256SUMS, its signature, every file it names, install.sh) and no newer release is
# latest. GitHub's latest is what the installs that skip a control plane
# use: the README's releases/latest/download/install.sh, scripts/install.sh
# and hop-agent update without a control plane. Downloads through a control
# plane do not depend on it (internal/api/distribution.go).
#
# Every upload in release.yml and release-desktop.yml sets
# make_latest: false, and both end with this script: the one that finishes
# last makes the release latest. Before, the first job to publish made it
# latest; on 2026-12-01 that was the desktop build of v0.11.34, whose
# binaries came 43 minutes later.
#
# Needs gh with GH_TOKEN, and GH_REPO or a checkout of the repository.
set -euo pipefail

tag=${1:-}
if [[ ! $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "usage: release-mark-latest.sh vX.Y.Z (got \"$tag\")" >&2
  exit 2
fi

uploaded=$(gh release view "$tag" --json assets --jq '.assets[] | "\(.state) \(.name)"' |
  awk '$1 == "uploaded" { print $2 }')
has() { grep -Fxq -- "$1" <<<"$uploaded"; }

missing=""
for f in SHA256SUMS SHA256SUMS.minisig install.sh; do
  has "$f" || missing="$missing $f"
done
if has SHA256SUMS; then
  # "<hash>  <name>", or "<hash> *<name>" for a binary-mode line.
  names=$(gh release download "$tag" --pattern SHA256SUMS --output - | awk 'NF == 2 { sub(/^\*/, "", $2); print $2 }')
  if [ -z "$names" ]; then
    missing="$missing (SHA256SUMS names no file)"
  fi
  while IFS= read -r f; do
    if [ -n "$f" ] && ! has "$f"; then
      missing="$missing $f"
    fi
  done <<<"$names"
fi
if [ -n "$missing" ]; then
  echo "$tag is not complete yet, so it is not made latest. Missing:$missing"
  exit 0
fi

# Only gh's "release not found" means no release is latest. Any other
# failure (a 502, a rate limit) says nothing, and taking it for "none" would
# let a rerun of an old release take latest back from a newer one.
err=$(mktemp)
trap 'rm -f "$err"' EXIT
if ! latest=$(gh release view --json tagName --jq .tagName 2>"$err"); then
  if ! grep -Fxq 'release not found' "$err"; then
    echo "Could not find out which release is latest, so $tag is not made latest:" >&2
    cat "$err" >&2
    exit 1
  fi
  latest=
fi
if [ "$latest" = "$tag" ]; then
  echo "$tag is already the latest release."
  exit 0
fi
if [ -n "$latest" ] && [ "$(printf '%s\n%s\n' "$latest" "$tag" | sort -V | tail -n 1)" != "$tag" ]; then
  echo "$latest is newer than $tag and stays the latest release."
  exit 0
fi

gh release edit "$tag" --latest
echo "$tag is now the latest release (was ${latest:-none})."
