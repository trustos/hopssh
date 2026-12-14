#!/usr/bin/env bash
# dev-deploy.sh — Build the agent and replace the installed one on this Mac and,
# if you name it, on another Mac over ssh. For local testing.
# Usage: make dev-deploy
#
# Settings, all from the environment (no machine of anyone's is named here):
#   LAPTOP_HOST=<host>   another Mac to deploy to. Unset: that Mac is skipped.
#   LAPTOP_USER=<user>   its ssh user. Unset: ssh's default.
#   SKIP_LOCAL=1         leave this Mac alone.
#   SKIP_LAPTOP=1        leave LAPTOP_HOST alone.
#   DRY_RUN=1            print the commands, run none of them (no build, no sudo).
# Example: LAPTOP_HOST=mac.example.invalid LAPTOP_USER=me make dev-deploy
#
# On each Mac the replacement is the install script's (internal/api/distribution.go):
# the new agent is written beside the installed one (hop-agent.new), signed ad hoc,
# and renamed over it with mv -f; then launchd restarts the service. A copy onto
# the installed file itself is never used: the kernel keeps the signature it loaded
# for a running file, and every later start of the new bytes is refused
# (docs/wiki/incidents/2026-12-14-mbp-agent-copied-over-while-running.md).
set -euo pipefail

AGENT_PATH="/usr/local/bin/hop-agent"
AGENT_NEW="${AGENT_PATH}.new"
SERVICE="com.hopssh.agent"
PLIST="/Library/LaunchDaemons/${SERVICE}.plist"
LAPTOP_HOST="${LAPTOP_HOST:-}"
LAPTOP_SSH="${LAPTOP_USER:+${LAPTOP_USER}@}${LAPTOP_HOST}"
SKIP_LOCAL="${SKIP_LOCAL:-0}"
SKIP_LAPTOP="${SKIP_LAPTOP:-0}"
DRY_RUN="${DRY_RUN:-0}"

# run runs a command; in a dry run it only prints it.
run() {
    if [ "${DRY_RUN}" = 1 ]; then
        echo "    + $*"
    else
        "$@"
    fi
}

laptop_enabled() {
    [ "${SKIP_LAPTOP}" != 1 ] && [ -n "${LAPTOP_HOST}" ]
}

if [ "${SKIP_LOCAL}" = 1 ] && ! laptop_enabled; then
    echo "ERROR: nothing to deploy to: this Mac is skipped (SKIP_LOCAL=1) and no LAPTOP_HOST is set" >&2
    exit 1
fi

echo "==> Building agent..."
run make build

if [ "${SKIP_LOCAL}" != 1 ]; then
    echo "==> Deploying to this Mac..."
    # ditto --noextattr, not cp: a copy from the build directory keeps its xattrs,
    # and launchd's AMFI then refuses the LaunchDaemon (OS_REASON_CODESIGNING,
    # the 2026-12-10 MBP incident). The re-sign after the copy is the install script's.
    run sudo rm -f "${AGENT_NEW}"
    run sudo /usr/bin/ditto --noextattr hop-agent "${AGENT_NEW}"
    run sudo codesign --force --sign - "${AGENT_NEW}"
    run sudo mv -f "${AGENT_NEW}" "${AGENT_PATH}"
    # A service that is not loaded yet is bootstrapped from its plist instead.
    run sudo launchctl kickstart -k "system/${SERVICE}" 2>/dev/null || run sudo launchctl bootstrap system "${PLIST}"
    echo "    this Mac: done"
fi

if laptop_enabled; then
    echo "==> Deploying to ${LAPTOP_SSH}..."
    run scp -q hop-agent "${LAPTOP_SSH}:/tmp/hop-agent"
    # The same steps as above. scp strips the xattrs in transit, so cp is enough.
    # The expansion is on purpose: the paths are this script's constants.
    # shellcheck disable=SC2029
    run ssh "${LAPTOP_SSH}" "set -e
sudo rm -f ${AGENT_NEW}
sudo /bin/cp /tmp/hop-agent ${AGENT_NEW}
sudo chmod +x ${AGENT_NEW}
sudo codesign --force --sign - ${AGENT_NEW}
sudo mv -f ${AGENT_NEW} ${AGENT_PATH}
rm -f /tmp/hop-agent
sudo launchctl kickstart -k system/${SERVICE} 2>/dev/null || sudo launchctl bootstrap system ${PLIST}"
    echo "    ${LAPTOP_HOST}: done"
fi

if [ "${DRY_RUN}" = 1 ]; then
    echo "==> Dry run: nothing was built, copied or restarted."
    exit 0
fi

echo "==> Verifying..."
sleep 3
if [ "${SKIP_LOCAL}" != 1 ]; then
    echo "This Mac:  $("${AGENT_PATH}" version 2>&1)"
fi
if laptop_enabled; then
    # shellcheck disable=SC2029
    echo "${LAPTOP_HOST}: $(ssh "${LAPTOP_SSH}" "${AGENT_PATH} version" 2>&1)"
fi
echo "==> Done."
