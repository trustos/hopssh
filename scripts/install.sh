#!/usr/bin/env bash
# hopssh install script — downloads pre-built binaries from GitHub Releases.
# This script is for first-time installs when no control plane exists yet.
# Once a control plane is running, use: curl -fsSL http://your-server:9473/install.sh | bash
#
# Usage (bash, not sh: where sh is dash, it may stop at the first line):
#   curl -fsSL https://github.com/trustos/hopssh/releases/latest/download/install.sh | bash                  # install hop-agent (default)
#   curl -fsSL https://github.com/trustos/hopssh/releases/latest/download/install.sh | bash -s -- --server     # install hop-server
#   curl -fsSL https://github.com/trustos/hopssh/releases/latest/download/install.sh | bash -s -- --all        # install both
#   curl -fsSL https://github.com/trustos/hopssh/releases/latest/download/install.sh | bash -s -- --version v0.2.0  # specific version
set -euo pipefail

GITHUB_REPO="trustos/hopssh"
COMPONENT="agent"
VERSION=""

while [ $# -gt 0 ]; do
  case "$1" in
    --server)  COMPONENT="server"; shift ;;
    --all)     COMPONENT="all"; shift ;;
    --version)
      VERSION="${2:-}"
      if ! printf '%s\n' "$VERSION" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$'; then
        echo "Error: --version takes a release tag such as v0.11.33."
        exit 1
      fi
      shift 2 ;;
    *)         echo "Unknown option: $1"; exit 1 ;;
  esac
done

# Detect OS
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$OS" in
  linux)  OS="linux" ;;
  darwin) OS="darwin" ;;
  mingw*|msys*|cygwin*)
          cat <<EOF
Error: This shell installer is Linux/macOS only.

On Windows, open PowerShell as Administrator and install hop-agent
from your control plane:
  irm http://<control-plane>:9473/install.ps1 | iex

Or download hop-agent-windows-<amd64|arm64>.exe directly:
  https://github.com/${GITHUB_REPO}/releases/latest

Then in an Administrator PowerShell or cmd.exe:
  .\hop-agent.exe enroll --endpoint http://<control-plane>:9473
  .\hop-agent.exe install

That registers hop-agent as a Windows service (SCM, LocalSystem,
auto-restart) and starts it.
EOF
          exit 1 ;;
  *)      echo "Error: Unsupported operating system: $OS"; echo "hopssh supports Linux, macOS, and Windows."; exit 1 ;;
esac

# Detect architecture
ARCH=$(uname -m)
case "$ARCH" in
  x86_64|amd64)   ARCH="amd64" ;;
  aarch64|arm64)   ARCH="arm64" ;;
  *)               echo "Error: Unsupported architecture: $ARCH"; echo "hopssh supports x86_64 and ARM64."; exit 1 ;;
esac

# Determine version
if [ -z "$VERSION" ]; then
  VERSION=$(curl -fsSL "https://api.github.com/repos/${GITHUB_REPO}/releases/latest" 2>/dev/null | grep -o '"tag_name": *"[^"]*"' | cut -d'"' -f4) || true
  if [ -z "$VERSION" ]; then
    echo "Error: Could not determine latest version from GitHub."
    echo "If rate limited, specify: --version v0.1.0"
    exit 1
  fi
fi

echo "==> Installing hopssh ${VERSION} (${OS}/${ARCH})"

DOWNLOAD_BASE="https://github.com/${GITHUB_REPO}/releases/download/${VERSION}"
INSTALL_DIR="/usr/local/bin"
SUDO=""
if [ "$(id -u)" -ne 0 ]; then
  if command -v sudo &>/dev/null; then
    SUDO="sudo"
  else
    echo "Error: Not running as root and sudo is not available."
    echo "Run as root or install sudo."
    exit 1
  fi
fi

# Download checksums once
if ! CHECKSUMS=$(curl -fsSL "${DOWNLOAD_BASE}/SHA256SUMS"); then
  echo "Error: Failed to download ${DOWNLOAD_BASE}/SHA256SUMS, so the download cannot be checked. Nothing was installed."
  exit 1
fi

# verify_checksum <file> <name> <checksums>
# Stops the install unless <checksums> (the text of SHA256SUMS) has a line
# for <name> and <file> hashes to it.
verify_checksum() {
  local file="$1" name="$2" checksums="$3" expected actual
  expected=$(printf '%s\n' "$checksums" | awk -v n="$name" '{ sub(/\r$/, "") } $2 == n || $2 == "*" n { print $1; exit }')
  if [ -z "$expected" ]; then
    rm -f "$file"
    echo "Error: SHA256SUMS has no checksum for ${name}. It was not installed."
    exit 1
  fi
  if command -v sha256sum >/dev/null 2>&1; then
    actual=$(sha256sum "$file" | awk '{print $1}') || actual=""
  elif command -v shasum >/dev/null 2>&1; then
    actual=$(shasum -a 256 "$file" | awk '{print $1}') || actual=""
  else
    rm -f "$file"
    echo "Error: neither sha256sum nor shasum is installed, so ${name} cannot be checked. It was not installed."
    exit 1
  fi
  if [ "$actual" != "$expected" ]; then
    rm -f "$file"
    echo "Error: Checksum verification failed for ${name}."
    echo "  Expected: ${expected}"
    echo "  Got:      ${actual}"
    echo "The download may be corrupted. It was not installed. Try again."
    exit 1
  fi
  echo "    Checksum verified."
}

install_binary() {
  local name="$1"
  local bin="hop-${name}-${OS}-${ARCH}"
  local url="${DOWNLOAD_BASE}/${bin}"
  local tmpfile
  tmpfile=$(mktemp)

  echo "==> Downloading ${bin}..."
  if ! curl -fsSL "${url}" -o "${tmpfile}"; then
    rm -f "${tmpfile}"
    echo "Error: Failed to download ${bin} from ${url}"
    echo "Check that version ${VERSION} exists at:"
    echo "  https://github.com/${GITHUB_REPO}/releases/tag/${VERSION}"
    exit 1
  fi

  # Nothing is installed unless it matches its published checksum.
  verify_checksum "${tmpfile}" "${bin}" "${CHECKSUMS}"

  $SUDO install -m 755 "${tmpfile}" "${INSTALL_DIR}/hop-${name}"
  rm -f "${tmpfile}"
  echo "    Installed: ${INSTALL_DIR}/hop-${name}"
}

case "$COMPONENT" in
  agent)
    install_binary "agent"
    echo ""
    echo "==> hop-agent installed!"
    if [ -f /etc/hop-agent/node.crt ] || [ -f "${HOME}/Library/Application Support/hopssh/node.crt" ] || [ -f "${HOME}/.config/hopssh/node.crt" ]; then
      echo ""
      echo "    Existing enrollment found. Restart the service to use the new version:"
      if command -v launchctl &>/dev/null; then
        echo "      sudo launchctl unload /Library/LaunchDaemons/com.hopssh.agent.plist"
        echo "      sudo launchctl load /Library/LaunchDaemons/com.hopssh.agent.plist"
      else
        echo "      sudo systemctl restart hop-agent"
      fi
    else
      echo ""
      echo "    Next: enroll this device into your network:"
      echo "      sudo hop-agent enroll --endpoint https://your-control-plane:9473"
      echo ""
      echo "    Or with a token from the dashboard:"
      echo "      echo '<token>' | sudo hop-agent enroll --token-stdin --endpoint https://your-control-plane:9473"
    fi
    ;;
  server)
    install_binary "server"
    echo ""
    echo "==> hop-server installed!"
    echo "    Next steps:"
    echo "      sudo hop-server install --endpoint http://YOUR_PUBLIC_IP:9473"
    ;;
  all)
    install_binary "agent"
    install_binary "server"
    echo ""
    echo "==> hop-agent and hop-server installed!"
    ;;
esac
