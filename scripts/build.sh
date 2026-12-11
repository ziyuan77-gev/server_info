#!/usr/bin/env bash
# Cross-compile server + agent for Linux and Windows.
# Usage: ./scripts/build.sh [version]
set -euo pipefail

cd "$(dirname "$0")/.."

VERSION="${1:-${VERSION:-}}"
if [ -z "$VERSION" ]; then
  VERSION="$(git describe --tags --always --dirty 2>/dev/null || echo 1.0.0)"
fi
VERSION="${VERSION#v}"

GO="${GO:-go}"
if ! command -v "$GO" >/dev/null 2>&1; then
  for candidate in "/c/Users/$USER/tools-go/go/bin/go" "/usr/local/go/bin/go"; do
    if [ -x "$candidate" ]; then GO="$candidate"; break; fi
  done
fi
command -v "$GO" >/dev/null 2>&1 || { echo "go toolchain not found" >&2; exit 1; }

PKG="github.com/ziyuan77-gev/server_info/internal/protocol"
LDFLAGS="-s -w -X ${PKG}.Version=${VERSION}"
TARGETS="linux/amd64 linux/arm64 windows/amd64 windows/arm64"

mkdir -p dist
rm -f dist/serverinfo-server-* dist/serverinfo-agent-* dist/SHA256SUMS

for target in $TARGETS; do
  os="${target%/*}"
  arch="${target#*/}"
  ext=""
  [ "$os" = "windows" ] && ext=".exe"
  echo "==> building ${os}/${arch}"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" "$GO" build -trimpath -tags netgo \
    -ldflags "$LDFLAGS" -o "dist/serverinfo-server-${os}-${arch}${ext}" ./cmd/server
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" "$GO" build -trimpath -tags netgo \
    -ldflags "$LDFLAGS" -o "dist/serverinfo-agent-${os}-${arch}${ext}" ./cmd/agent
done

cp scripts/install.sh scripts/install.ps1 dist/
chmod +x dist/install.sh dist/serverinfo-* 2>/dev/null || true

( cd dist && sha256sum serverinfo-* install.sh install.ps1 > SHA256SUMS )

echo
echo "artifacts in ./dist:"
ls -lh dist | sed '1d'
echo
echo "Dashboard download URL: http://<server>:8080/download/<file>"
