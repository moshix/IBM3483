#!/bin/bash
# Build webibm3483 (server) and appwebibm3483 (desktop app) for:
#   macOS universal (Intel + Apple Silicon in one binary, via lipo)
#   Linux amd64
#   Linux arm64
# Output: bin/<app>-<version>-<target>, plus bin/<app> (the macOS
# universal binary, for running on this Mac), plus "bin/IBM3483.app": the
# desktop app with an icon and its own window, started by a double click
# in Finder (tools/make-macos-app.bash; drag it to Applications or the
# Dock), plus bin/IBM3483-<version>-macos-app.tar.gz: that app packed into
# one file for uploading (a GitHub release takes files, not folders),
# plus bin/IBM3483-<version>-linux-<amd64|arm64>-app.tar.gz: the Linux
# desktop app with its own window (WebKitGTK), an icon, a menu entry and
# install.sh (tools/make-linux-app.bash; needs Docker, e.g. Colima, and is
# skipped with a warning without it, or when NO_LINUX_APP=1 is set).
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
# build GOOS GOARCH APP OUT [CGO]: pure Go by default, so it cross-compiles
# anywhere. CGO=1 is used for the macOS desktop app only: its own window
# (Cocoa + WKWebView, cmd/appwebibm3483/window_darwin.m) needs cgo, and the
# Mac's clang builds both arm64 and amd64 (Go passes -arch to it).
build() {
  if [ "${5:-0}" = 1 ]; then echo "  $3: $1/$2 (cgo)"; else echo "  $3: $1/$2"; fi
  GOOS="$1" GOARCH="$2" CGO_ENABLED="${5:-0}" go build -trimpath -ldflags "$LDFLAGS" -o "$4" "./cmd/$3/"
}

for app in $BUILT; do
  # only the desktop app has a window of its own (needs cgo); the plain
  # Linux binaries made here cannot link GTK/WebKitGTK, so they stay pure Go
  # and open the browser instead. They run without any libraries; the
  # Linux app with the window is built in Docker below.
  cgo=0
  [ "$app" = appwebibm3483 ] && cgo=1
  build darwin amd64 "$app" "$tmp/$app-amd64" "$cgo"
  build darwin arm64 "$app" "$tmp/$app-arm64" "$cgo"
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
  # Pack the app for upload. -C bin stores it as IBM3483.app/..., so
  # unpacking gives the app itself; tar keeps the file modes (executable)
  # and the ad-hoc code signature embedded in the binary. COPYFILE_DISABLE
  # leaves out macOS ._* metadata files, which would be clutter.
  COPYFILE_DISABLE=1 tar -czf "bin/IBM3483-$VERSION-macos-app.tar.gz" -C bin IBM3483.app
fi

# The Linux desktop app with its own window: compiled in a Linux container
# because cgo needs the target's GTK/WebKitGTK (tools/make-linux-app.bash).
# Optional: without a running Docker the plain Linux binaries remain.
LINUX_APPS=""
if [ -d cmd/appwebibm3483 ] && [ "${NO_LINUX_APP:-0}" != 1 ]; then
  if command -v docker >/dev/null && docker info >/dev/null 2>&1; then
    echo "Building the Linux apps..."
    for arch in amd64 arm64; do
      tools/make-linux-app.bash "$arch" bin
      LINUX_APPS="$LINUX_APPS bin/IBM3483-$VERSION-linux-$arch-app.tar.gz"
    done
  else
    echo "warning: docker is not running, skipping the Linux apps" >&2
  fi
fi

echo ""
echo "Done:"
for app in $BUILT; do
  for t in macos-universal linux-amd64 linux-arm64; do
    f="bin/$app-$VERSION-$t"
    printf '  %-44s %s\n' "$f" "$(file -b "$f" | head -1 | cut -c1-60)"
  done
done
[ -d "bin/IBM3483.app" ] && printf '  %-44s %s\n' "bin/IBM3483.app" "macOS app (double-click)"
tgz="bin/IBM3483-$VERSION-macos-app.tar.gz"
[ -f "$tgz" ] && printf '  %-44s %s\n' "$tgz" "the macOS app for upload"
for f in $LINUX_APPS; do
  printf '  %-44s %s\n' "$f" "Linux app (WebKitGTK window)"
done
exit 0
