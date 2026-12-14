#!/usr/bin/env bash
# ci-passed.sh <commit>: exits 0 when a release may build that commit of main.
# Two things must hold (decided 2026-12-14):
#   - ci.yml passed on the commit: its newest push run, the one on main. A pull
#     request's run does not count: it tested a merge with the main of then.
#     The push run holds the full root, Windows and race suites, and runs the
#     pull request's Linux and Windows jobs again. It starts no Mac job of
#     ci.yml: the full Mac suite is nightly.yml's, below.
#   - nightly.yml passed: its newest run on main (scheduled or started by hand)
#     succeeded and finished within the last 24 hours. The nightly holds the
#     full macOS suite and the desktop app's Mac tests, the lab, race, Windows
#     and root suites, and TestE2E_Upgrade. The nightly need not have run on
#     this commit.
# The full macOS suite (macos.yml) runs by hand; nightly.yml runs it each
# night, and a release needs that nightly. It does not gate a release on its own.
# make release and both release workflows run this.
#
# The newest run of each decides, so a failed run is made good by running it
# again, not by an older green one.
set -euo pipefail
sha=${1:?usage: scripts/ci-passed.sh <commit>}
repo=${GITHUB_REPOSITORY:-$(gh repo view --json nameWithOwner --jq .nameWithOwner)}
failed=0

# The newest run of workflow file $1 that jq filter $2 keeps, one line:
# "<status> <conclusion> <url> <updated_at>", empty when there is none.
newest() {
	local wf=$1 keep=$2 runs
	if ! runs=$(gh api "repos/$repo/actions/workflows/$wf/runs?$3&per_page=50"); then
		return 1
	fi
	jq -r "[.workflow_runs[] | select($keep)] | sort_by(.created_at) | last // empty | \"\(.status) \(.conclusion) \(.html_url) \(.updated_at)\"" <<<"$runs"
}

# ci.yml: the push run on the commit.
if ! run=$(newest ci.yml '.event == "push"' "head_sha=$sha&branch=main"); then
	echo "ci.yml: could not read its runs"
	failed=1
else
	read -r status conclusion url _ <<<"$run" || true
	if [ -z "$run" ]; then
		echo "ci.yml: no push run on main for $sha"
		failed=1
	elif [ "$status" != completed ]; then
		echo "ci.yml: still running: $url"
		failed=1
	elif [ "$conclusion" != success ]; then
		echo "ci.yml: $conclusion: $url"
		failed=1
	else
		echo "ci.yml: passed: $url"
	fi
fi

# nightly.yml: the newest run on main, by hand or by the schedule, passed
# within the last 24 hours.
if ! run=$(newest nightly.yml '.event == "schedule" or .event == "workflow_dispatch"' "branch=main"); then
	echo "nightly.yml: could not read its runs"
	failed=1
else
	read -r status conclusion url updated <<<"$run" || true
	if [ -z "$run" ]; then
		echo "nightly.yml: no run on main"
		failed=1
	elif [ "$status" != completed ]; then
		echo "nightly.yml: still running: $url"
		failed=1
	elif [ "$conclusion" != success ]; then
		echo "nightly.yml: $conclusion: $url"
		failed=1
	elif ! jq -en --arg t "$updated" 'now - 86400 <= ($t | fromdateiso8601)' >/dev/null; then
		echo "nightly.yml: its newest run finished more than 24 hours ago ($updated): $url"
		failed=1
	else
		echo "nightly.yml: passed: $url"
	fi
fi

if [ "$failed" != 0 ]; then
	echo "==> CI has not passed on $sha: no release of it. A run cancelled for want of a Mac runner can be run again (gh run rerun <id> --failed)."
fi
exit "$failed"
