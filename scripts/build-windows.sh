#!/usr/bin/env bash
# Build the native Windows bridge binaries and checksums (no publish).
#
# Output:
#   dist/windows/bridge-windows-<arch>.exe (+ .sha256 sidecar)
#   dist/windows/SHA256SUMS          (aggregate of all exe sidecars)
#   dist/windows/VERSION
#
# ARCHES defaults to "amd64 arm64"; CI builds only amd64 on main pushes so the
# published artifact set is exactly `bridge-windows-amd64.exe` + checksum.
# VERSION is the version baked into the exe (ldflags main.Version). Main pushes
# pass the 7-char commit SHA (same convention as the Docker image tags).
# COMMIT is baked as main.Commit (ldflags); when unset the Go build info
# vcs.revision fallback still reports it, but CI passes it explicitly.
#
# Release mapping: tag windows-v<version>, assets named bridge-windows-<arch>.exe
# and .exe.sha256. The installer accepts -Version <tag> (or latest).
set -euo pipefail

cd "$(dirname "$0")/.."

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
COMMIT="${COMMIT:-$(git rev-parse HEAD 2>/dev/null || true)}"
OUT="${OUT:-dist/windows}"
ARCHES="${ARCHES:-amd64 arm64}"
mkdir -p "$OUT"

echo "windows-dist: version=$VERSION commit=${COMMIT:-unknown} out=$OUT arches=$ARCHES"
printf '%s\n' "$VERSION" > "$OUT/VERSION"

LDFLAGS="-s -w -X main.Version=$VERSION"
if [ -n "$COMMIT" ]; then
  LDFLAGS="$LDFLAGS -X main.Commit=$COMMIT"
fi

for arch in $ARCHES; do
  echo "  build GOOS=windows GOARCH=$arch"
  CGO_ENABLED=0 GOOS=windows GOARCH="$arch" \
    go build -trimpath -ldflags "$LDFLAGS" \
    -o "$OUT/bridge-windows-$arch.exe" ./cmd/bridge
  # sidecar: "<sha256>  <basename>" (installer reads the first whitespace field)
  (cd "$OUT" && sha256sum "bridge-windows-$arch.exe" > "bridge-windows-$arch.exe.sha256")
done

# Ship the PowerShell entry points next to the binaries so a release has one
# consistent asset set (installer + uninstaller + checksums).
cp deploy/windows/install-bridge.ps1 deploy/windows/uninstall-bridge.ps1 "$OUT/"

# Aggregate checksums: one file the CI job uploads next to the exe. Each line is
# "<sha256>  <asset name>" so it can be consumed by sha256sum -c or a PowerShell
# install step without re-deriving the sidecar name.
( cd "$OUT" && sha256sum bridge-windows-*.exe > SHA256SUMS )

if command -v file >/dev/null 2>&1; then
  file "$OUT"/bridge-windows-*.exe
fi
ls -lh "$OUT"
cat "$OUT/SHA256SUMS"
echo "windows-dist: done version=$VERSION"
