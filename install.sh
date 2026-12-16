#!/bin/sh
# Install the reposwarm CLI from a GitHub release.
#
#   curl -fsSL https://raw.githubusercontent.com/reposwarm/reposwarm-cli/main/install.sh | sh
#
# Environment:
#   INSTALL_DIR                where to put the binary (default: $HOME/.local/bin)
#   REPOSWARM_VERSION          install this release (e.g. 1.3.200) instead of the latest
#   REPOSWARM_ALLOW_UNVERIFIED=1
#                              allow a pinned release older than v$FIRST_SUMS_VERSION,
#                              which has no SHA256SUMS file, to install unchecked
#   REPOSWARM_RELEASES_URL     release base URL (default: GitHub; used by tests)
#
# The binary is checked against the release's SHA256SUMS file before it is
# installed. A missing file, a missing line or a wrong hash stops the install.
set -eu

REPO="reposwarm/reposwarm-cli"
RELEASES_URL="${REPOSWARM_RELEASES_URL:-https://github.com/${REPO}/releases}"
INSTALL_DIR="${INSTALL_DIR:-$HOME/.local/bin}"
# First release whose workflow publishes SHA256SUMS.
FIRST_SUMS_VERSION="1.3.192"

fail() {
  echo "failed" >&2
  echo "❌ $*" >&2
  exit 1
}

# Detect OS and arch
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
ARCH=$(uname -m)

case "$ARCH" in
  x86_64|amd64) ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *) echo "❌ Unsupported architecture: $ARCH" >&2; exit 1 ;;
esac

case "$OS" in
  darwin|linux) ;;
  *) echo "❌ Unsupported OS: $OS" >&2; exit 1 ;;
esac

BINARY="reposwarm-${OS}-${ARCH}"

if command -v sha256sum >/dev/null 2>&1; then
  hash_file() { sha256sum "$1" | awk '{print $1}'; }
elif command -v shasum >/dev/null 2>&1; then
  hash_file() { shasum -a 256 "$1" | awk '{print $1}'; }
else
  echo "❌ Need sha256sum or shasum to check the download; neither was found." >&2
  exit 1
fi

# 1 when version $1 is older than version $2 (both x.y.z), else 0.
older_than() {
  echo "$1 $2" | awk '{
    split($1, a, "."); split($2, b, ".")
    for (i = 1; i <= 3; i++) {
      if (a[i] + 0 < b[i] + 0) { print 1; exit }
      if (a[i] + 0 > b[i] + 0) { print 0; exit }
    }
    print 0
  }'
}

TMP=$(mktemp -d)
PART=""
trap 'rm -rf "$TMP"; [ -z "$PART" ] || rm -f "$PART"' EXIT
# Run the EXIT trap on Ctrl-C and kill too, so no partial file is left.
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

# Resolve the tag first, so the binary and SHA256SUMS come from the same release.
FROM_LATEST=0
if [ -n "${REPOSWARM_VERSION:-}" ]; then
  VERSION="${REPOSWARM_VERSION#v}"
else
  FROM_LATEST=1
  LATEST=$(curl -fsSL -o /dev/null -w '%{url_effective}' "${RELEASES_URL}/latest" 2>/dev/null) ||
    { echo "❌ Could not find the latest release. Check ${RELEASES_URL}" >&2; exit 1; }
  VERSION="${LATEST##*/}"
  VERSION="${VERSION#v}"
fi
if ! echo "$VERSION" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$'; then
  echo "❌ Not a release version: $VERSION" >&2
  exit 1
fi
BASE="${RELEASES_URL}/download/v${VERSION}"

printf "Installing reposwarm v%s (%s/%s)... " "$VERSION" "$OS" "$ARCH"

# Download into the install directory itself, so the final mv is a rename on
# the same file system: an interrupted install never leaves a half-written
# reposwarm, and the old binary stays until the new one is checked.
mkdir -p "$INSTALL_DIR" || fail "Could not create ${INSTALL_DIR}"
# A run killed with SIGKILL cannot clean up; drop its leftovers (only our own
# temp-file pattern, only plain files older than an hour).
find "$INSTALL_DIR" -maxdepth 1 -type f -name '.reposwarm.download.*' -mmin +60 -exec rm -f {} + 2>/dev/null || true
PART=$(mktemp "$INSTALL_DIR/.reposwarm.download.XXXXXX") ||
  fail "Could not write to ${INSTALL_DIR}"
curl -fsSL "${BASE}/${BINARY}" -o "$PART" 2>/dev/null ||
  fail "Could not download ${BINARY} for v${VERSION}. Check ${RELEASES_URL}"

if curl -fsSL "${BASE}/SHA256SUMS" -o "$TMP/SHA256SUMS" 2>/dev/null; then
  # "<hash>  <name>" or "<hash> *<name>"; CRLF and extra spaces are fine.
  WANT=$(tr -d '\r' < "$TMP/SHA256SUMS" | awk -v f="$BINARY" '
    { n = $2; sub(/^\*/, "", n) }
    NF == 2 && n == f { print tolower($1) }' | sort -u)
  case "$WANT" in
    "") fail "SHA256SUMS for v${VERSION} has no line for ${BINARY}. Not installing." ;;
    *[!0-9a-f]*) fail "SHA256SUMS for v${VERSION} has more than one or a bad hash for ${BINARY}. Not installing." ;;
  esac
  [ "${#WANT}" -eq 64 ] ||
    fail "SHA256SUMS for v${VERSION} has a bad hash for ${BINARY}. Not installing."
  GOT=$(hash_file "$PART")
  [ "$GOT" = "$WANT" ] ||
    fail "Checksum mismatch for ${BINARY} v${VERSION}: expected ${WANT}, got ${GOT}. Not installing."
  CHECKED="sha256 checked"
elif [ "$(older_than "$VERSION" "$FIRST_SUMS_VERSION")" = 1 ] && [ "${REPOSWARM_ALLOW_UNVERIFIED:-}" = 1 ]; then
  echo ""
  echo "⚠️  v${VERSION} predates SHA256SUMS; installing it UNCHECKED (REPOSWARM_ALLOW_UNVERIFIED=1)." >&2
  CHECKED="NOT checked"
elif [ "$FROM_LATEST" = 1 ]; then
  # The latest release is published in steps (binaries, then SHA256SUMS), and
  # main can be ahead of the newest release that has SHA256SUMS.
  fail "Could not download SHA256SUMS for v${VERSION}, the latest release, so it cannot be checked. Not installing.
   A new release may still be publishing: retry in a few minutes."
elif [ "$(older_than "$VERSION" "$FIRST_SUMS_VERSION")" = 1 ]; then
  fail "v${VERSION} is older than v${FIRST_SUMS_VERSION} and has no SHA256SUMS, so it cannot be checked.
   Install a newer release, or set REPOSWARM_ALLOW_UNVERIFIED=1 to install it unchecked."
else
  fail "Could not download SHA256SUMS for v${VERSION}, so the binary cannot be checked. Not installing."
fi

chmod 755 "$PART"
mv -f "$PART" "$INSTALL_DIR/reposwarm" || fail "Could not install to ${INSTALL_DIR}/reposwarm"
PART=""

echo "done"
echo ""
echo "  ✅ reposwarm v${VERSION} installed to ${INSTALL_DIR}/reposwarm (${CHECKED})"
echo ""
echo "  Get started:"
echo "    reposwarm config init              Set up API connection"
echo "    reposwarm status                   Check connection"
echo "    reposwarm repos list               List tracked repositories"
echo "    reposwarm discover                 Auto-discover CodeCommit repos"
echo "    reposwarm results list             Browse investigation results"
echo "    reposwarm investigate <repo>       Start an investigation"
echo ""
echo "  All commands support --json for agent/script consumption."
echo "  Run 'reposwarm help' for the full command list."
echo ""
echo "  Make sure ${INSTALL_DIR} is in your PATH:"
echo "    export PATH=\"${INSTALL_DIR}:\$PATH\""
echo ""
