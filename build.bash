#!/bin/bash
# Build webibm3483 (server) and appwebibm3483 (desktop app) for:
#   macOS universal (Intel + Apple Silicon in one binary, via lipo)
#   Linux amd64
#   Linux arm64
# Output: bin/<app>-<version>-<target>, plus bin/<app> (the macOS
# universal binary, for running on this Mac), plus "bin/IBM 3483
# Terminal.app": the desktop app with an icon, started by a double click in
# Finder (tools/make-macos-app.bash; drag it to Applications or the Dock).
#
# The IBM 3483 and 3472 ROMs are embedded: they are copied from this directory into
# internal/roms/files/ (gitignored) and picked up by go:embed.
# An app whose cmd/<app> directory does not exist yet is skipped with a
# warning (the programs are added stage by stage, see README.md).
# Requires Go; the macOS universal binary also needs lipo (Xcode command
# line tools), so run this script on a Mac.
set -euo pipefail
cd "$(dirname "$0")"

# the one version number of all programs lives in internal/version/version.go
VERSION="$(sed -n 's/^const Number = "\(.*\)"$/\1/p' internal/version/version.go)"
[ -n "$VERSION" ] || { echo "error: no version in internal/version/version.go" >&2; exit 1; }
LDFLAGS=""
# cmd/probe (headless boot / reverse-engineering tool) is not shipped:
# run it with go run ./cmd/probe or go build it by hand
APPS="webibm3483 appwebibm3483"
EMBED_ROMS="ibm3483ROM.bin ibm3472_part1.bin ibm3472_part2.bin"

command -v lipo >/dev/null || { echo "error: lipo not found (install the Xcode command line tools)" >&2; exit 1; }
for r in $EMBED_ROMS; do
  [ -f "$r" ] || { echo "error: ROM $r not found in $(pwd)" >&2; exit 1; }
  cp "$r" internal/roms/files/
done
echo "Embedding ROMs: $EMBED_ROMS"

echo "Vetting and testing..."
go vet ./...
go test -short ./...

BUILT=""
for app in $APPS; do
  if [ -d "cmd/$app" ]; then
    BUILT="$BUILT $app"
  else
    echo "warning: cmd/$app does not exist yet, skipping it" >&2
  fi
done

mkdir -p bin
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
rm -rf bin/* # build outputs only, including the .app bundle
# build GOOS GOARCH APP OUT: pure Go, no cgo, so it cross-compiles anywhere
build() {
  echo "  $3: $1/$2"
  GOOS="$1" GOARCH="$2" CGO_ENABLED=0 go build -trimpath -ldflags "$LDFLAGS" -o "$4" "./cmd/$3/"
}

for app in $BUILT; do
  build darwin amd64 "$app" "$tmp/$app-amd64"
  build darwin arm64 "$app" "$tmp/$app-arm64"
  lipo -create -output "bin/$app-$VERSION-macos-universal" "$tmp/$app-amd64" "$tmp/$app-arm64"
  # convenience copy for running on this Mac: bin/webibm3483, bin/appwebibm3483
  cp "bin/$app-$VERSION-macos-universal" "bin/$app"
  build linux amd64 "$app" "bin/$app-$VERSION-linux-amd64"
  build linux arm64 "$app" "bin/$app-$VERSION-linux-arm64"
done

# the clickable macOS app (Finder icon) around the desktop binary
if [ -x bin/appwebibm3483 ]; then
  echo "Building the macOS app..."
  tools/make-macos-app.bash "" bin
fi

echo ""
echo "Done:"
for app in $BUILT; do
  for t in macos-universal linux-amd64 linux-arm64; do
    f="bin/$app-$VERSION-$t"
    printf '  %-44s %s\n' "$f" "$(file -b "$f" | head -1 | cut -c1-60)"
  done
done
[ -d "bin/IBM 3483 Terminal.app" ] && printf '  %-44s %s\n' "bin/IBM 3483 Terminal.app" "macOS app (double-click)"
exit 0
