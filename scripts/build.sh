#!/usr/bin/env bash
# Membangun frontend (web/dist, di-embed) lalu binary Go untuk linux/windows × amd64/arm64 ke ./dist-release,
# plus SHA256SUMS. SQLite memakai modernc.org/sqlite (pure Go), jadi CGO_ENABLED=0 dan cross-compile tanpa toolchain C.
#
# Pemakaian: scripts/build.sh            (VERSION dari git describe)
#            VERSION=1.2.3 scripts/build.sh
#            SKIP_WEB=1 scripts/build.sh  (pakai web/dist yang sudah ada)
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
OUT_DIR="dist-release"
TARGETS=(linux/amd64 linux/arm64 windows/amd64 windows/arm64)

if [[ "${SKIP_WEB:-}" != "1" ]]; then
  echo "==> frontend (npm ci, test, build)"
  (cd web && npm ci && npm test && npm run build)
fi
if [[ ! -f web/dist/index.html ]]; then
  echo "error: web/dist/index.html missing; frontend build failed or was skipped" >&2
  exit 1
fi
# Plugin Vite menulis ulang web/dist/.gitkeep; pastikan tetap ada agar checkout bersih tetap bisa di-embed.
if [[ ! -f web/dist/.gitkeep ]]; then
  echo "error: web/dist/.gitkeep was removed by the frontend build" >&2
  exit 1
fi

rm -rf "$OUT_DIR"
mkdir -p "$OUT_DIR"

for target in "${TARGETS[@]}"; do
  os="${target%/*}"
  arch="${target#*/}"
  ext=""
  [[ "$os" == "windows" ]] && ext=".exe"
  out="$OUT_DIR/vaultory-${VERSION}-${os}-${arch}${ext}"
  echo "==> go build $os/$arch"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o "$out" ./cmd/vaultory
  echo "built $out"
done

echo "==> checksums"
(
  cd "$OUT_DIR"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum vaultory-* > SHA256SUMS
  else
    shasum -a 256 vaultory-* > SHA256SUMS
  fi
  cat SHA256SUMS
)
echo "done: $OUT_DIR (version $VERSION)"
