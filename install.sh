#!/usr/bin/env sh
# Install reelvault from the latest GitHub release after SHA-256 verification.
# Usage: curl -fsSL https://raw.githubusercontent.com/Taki7980/reelvault/main/install.sh | sh
# Env: REELVAULT_VERSION=X.Y.Z (default latest), REELVAULT_INSTALL_DIR (default: folder of existing reelvault on PATH, else ~/.local/bin)
set -eu

REPO="Taki7980/reelvault"

if [ -n "${REELVAULT_INSTALL_DIR:-}" ]; then
    INSTALL_DIR="$REELVAULT_INSTALL_DIR"
elif EXISTING="$(command -v reelvault 2>/dev/null || true)" && [ -n "$EXISTING" ]; then
    INSTALL_DIR="$(dirname "$EXISTING")"
else
    INSTALL_DIR="${HOME}/.local/bin"
fi

if [ -n "${REELVAULT_VERSION:-}" ]; then
    VERSION="${REELVAULT_VERSION#v}"
else
    VERSION="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"v\([^"]*\)".*/\1/p' | head -n1)"
fi

case "$VERSION" in
    [0-9]*.[0-9]*.[0-9]*) ;;
    *)
        echo "Error: unable to resolve a stable release version (got: ${VERSION})" >&2
        exit 1
        ;;
esac

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
case "$OS" in
    linux|darwin) ;;
    *)
        echo "Error: unsupported OS: $OS" >&2
        exit 1
        ;;
esac

ARCH="$(uname -m)"
case "$ARCH" in
    x86_64|amd64) ARCH="amd64" ;;
    arm64|aarch64) ARCH="arm64" ;;
    *)
        echo "Error: unsupported architecture: $ARCH" >&2
        exit 1
        ;;
esac

ASSET="reelvault-v${VERSION}-${OS}-${ARCH}"
BASE="https://github.com/${REPO}/releases/download/v${VERSION}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

curl -fsSL "${BASE}/SHA256SUMS" -o "${TMP}/SHA256SUMS"
curl -fsSL "${BASE}/${ASSET}" -o "${TMP}/${ASSET}"

EXPECTED="$(awk -v a="$ASSET" '{sub(/^\*/, "", $2); if ($2 == a) print tolower($1)}' "${TMP}/SHA256SUMS" | head -n1)"
if [ -z "$EXPECTED" ]; then
    echo "Error: no SHA-256 checksum listed for ${ASSET}" >&2
    exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
    ACTUAL="$(sha256sum "${TMP}/${ASSET}" | awk '{print tolower($1)}')"
elif command -v shasum >/dev/null 2>&1; then
    ACTUAL="$(shasum -a 256 "${TMP}/${ASSET}" | awk '{print tolower($1)}')"
else
    echo "Error: sha256sum or shasum is required to verify the download" >&2
    exit 1
fi

if [ "$EXPECTED" != "$ACTUAL" ]; then
    echo "Error: SHA-256 verification failed for ${ASSET}" >&2
    exit 1
fi

mkdir -p "$INSTALL_DIR"
chmod 0755 "${TMP}/${ASSET}"
mv -f "${TMP}/${ASSET}" "${INSTALL_DIR}/reelvault"

echo "Installed reelvault ${VERSION} to ${INSTALL_DIR}/reelvault (SHA-256 verified)"
case ":${PATH:-}:" in
    *":${INSTALL_DIR}:"*) ;;
    *)
        echo "Add ${INSTALL_DIR} to your PATH:"
        echo "  export PATH=\"${INSTALL_DIR}:\$PATH\""
        ;;
esac
echo "Run: reelvault        (launch interactive Vault TUI)"
echo "     reelvault update (upgrade to the latest GitHub release)"
