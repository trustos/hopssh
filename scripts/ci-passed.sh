#!/usr/bin/env bash
# ci-passed.sh <commit>: exits 0 when CI (ci.yml) and the macOS workflow
# (macos.yml) both passed on that commit of main. A release builds only a
# commit they tested: since 2026-12-02 the release workflows no longer run the
# tests again (27 minutes in each of the two). make release and both release
# workflows run this.
#
# The newest run of each workflow on the commit decides, so a failed run is
# made good by running it again, not by an older green one. A pull request's
# run does not count: it tested a merge with the main of then.
set -euo pipefail
sha=${1:?usage: scripts/ci-passed.sh <commit>}
repo=${GITHUB_REPOSITORY:-$(gh repo view --json nameWithOwner --jq .nameWithOwner)}
failed=0
for wf in ci.yml macos.yml; do
	if ! runs=$(gh api "repos/$repo/actions/workflows/$wf/runs?head_sha=$sha&branch=main&per_page=50"); then
		echo "$wf: could not read its runs"
		failed=1
		continue
	fi
	if ! run=$(jq -r '[.workflow_runs[] | select(.event != "pull_request")] | sort_by(.created_at) | last // empty | "\(.status) \(.conclusion) \(.html_url)"' <<<"$runs"); then
		echo "$wf: could not read its runs"
		failed=1
		continue
	fi
	read -r status conclusion url <<<"$run"
	if [ -z "$run" ]; then
		echo "$wf: no run on main for $sha"
		failed=1
	elif [ "$status" != completed ]; then
		echo "$wf: still running: $url"
		failed=1
	elif [ "$conclusion" != success ]; then
		echo "$wf: $conclusion: $url"
		failed=1
	else
		echo "$wf: passed: $url"
	fi
done
if [ "$failed" != 0 ]; then
	echo "==> CI has not passed on $sha: no release of it. A run cancelled for want of a Mac runner can be run again (gh run rerun <id> --failed)."
fi
exit "$failed"
