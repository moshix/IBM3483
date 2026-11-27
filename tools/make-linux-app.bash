#!/bin/bash
# Build the Linux desktop app: appwebibm3483 with its own window (GTK 3 +
# WebKitGTK 4.1, cmd/appwebibm3483/window_linux.c), packed with an icon, a
# .desktop menu entry and an installer into
#   <dest-dir>/IBM3483-<version>-linux-<arch>-app.tar.gz
# The window needs cgo and the GTK/WebKitGTK headers and libraries of the
# target system, which a Mac does not have. So the binary is compiled in a
# Linux container (Docker; on a Mac e.g. Colima or Docker Desktop); amd64
# on an Apple Silicon Mac runs emulated, which is slower but works.
#
# The container is Ubuntu 22.04: a binary linked against its glibc (2.35)
# also runs on every newer distribution (Ubuntu 22.04+, Debian 12+, Fedora
# 36+ ...). WebKitGTK cannot be linked statically, so the target system
# needs libwebkit2gtk-4.1-0 at run time; install.sh in the package checks
# for it. Without a display the app falls back to the browser / the URL.
#
# The ROMs must already be in internal/roms/files/ (build.bash copies them).
#
# usage: tools/make-linux-app.bash arch [dest-dir]
#   arch      amd64 or arm64
#   dest-dir  where the .tar.gz goes (default: bin)
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
arch=${1:-}
dest=${2:-$repo/bin}
case "$arch" in
  amd64 | arm64) ;;
  *) echo "usage: $0 amd64|arm64 [dest-dir]" >&2; exit 1 ;;
esac

# Check the inputs before starting a (slow) container build.
command -v docker >/dev/null || { echo "error: docker not found" >&2; exit 1; }
docker info >/dev/null 2>&1 || { echo "error: docker is not running (colima start?)" >&2; exit 1; }
ls "$repo"/internal/roms/files/*.bin >/dev/null 2>&1 ||
  { echo "error: no ROMs in internal/roms/files (run ./build.bash)" >&2; exit 1; }
version=$(sed -n 's/^const Number = "\(.*\)"$/\1/p' "$repo/internal/version/version.go")
[ -n "$version" ] || { echo "error: no version in internal/version/version.go" >&2; exit 1; }

mkdir -p "$dest"
dest=$(cd "$dest" && pwd)
# The work directory is inside dest, not in $TMPDIR: the container writes
# the binary into it, and Docker on a Mac (Colima) shares only the home
# folder with its VM, not /var/folders. dest must be such a shared folder.
work=$(mktemp -d "$dest/.linux-app.XXXXXX")
trap 'rm -rf "$work"' EXIT

# --- build image ----------------------------------------------------------
# One image per architecture with the C toolchain, the GTK/WebKitGTK dev
# packages and Go, made once and then reused (delete it with
# "docker rmi ibm3483-linux-build:<arch>" to get newer packages or Go).
# It is made with docker run + docker commit, not docker build: with the
# containerd image store (Docker 29) one tag holds both architectures and
# the legacy builder always takes the host's, ignoring --platform, while
# docker run honours it.
image="ibm3483-linux-build:$arch"
echo "  appwebibm3483: linux/$arch (cgo, WebKitGTK, in docker)"
if ! docker image inspect "$image" >/dev/null 2>&1; then
  echo "    making the build image $image (once)..."
  setup="ibm3483-linux-setup-$arch-$$"
  # the newest Go release; it also builds the older go.mod version
  docker run --platform "linux/$arch" --name "$setup" ubuntu:22.04 sh -ec '
    apt-get update -qq
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq \
      --no-install-recommends gcc libc6-dev pkg-config ca-certificates \
      curl libgtk-3-dev libwebkit2gtk-4.1-dev >/dev/null
    rm -rf /var/lib/apt/lists/*
    go=$(curl -fsSL "https://go.dev/VERSION?m=text" | head -1)
    curl -fsSL "https://go.dev/dl/$go.linux-'"$arch"'.tar.gz" |
      tar -xz -C /usr/local
    /usr/local/go/bin/go version' ||
    { docker rm -f "$setup" >/dev/null; echo "error: build image failed" >&2; exit 1; }
  docker commit \
    -c 'ENV PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin' \
    "$setup" "$image" >/dev/null
  docker rm "$setup" >/dev/null
fi

# --- compile --------------------------------------------------------------
# The repo is mounted read-only; only /out is written. Go's module and
# build caches live in a docker volume per architecture so a second build
# is fast. -buildvcs=false: the image has no git to read .git with. vet
# first, as build.bash's own vet (on the Mac) never sees window_linux.c.
# chown gives the binary to the user running this script.
docker run --rm --platform "linux/$arch" \
  -v "$repo:/src:ro" -v "$work:/out" \
  -v "ibm3483-gocache-$arch:/cache" \
  -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod \
  -e GOFLAGS=-buildvcs=false -e CGO_ENABLED=1 \
  -w /src "$image" sh -ec "
    go vet ./cmd/appwebibm3483/
    go build -trimpath -o /out/appwebibm3483 ./cmd/appwebibm3483/
    chown $(id -u):$(id -g) /out/appwebibm3483"

# --- package --------------------------------------------------------------
# IBM3483-<version>-linux-<arch>/ holds the binary, the icon and install.sh,
# which puts them where the desktop's menu finds them.
name="IBM3483-$version-linux-$arch"
pkg="$work/$name"
mkdir "$pkg"
mv "$work/appwebibm3483" "$pkg/"
cp "$repo/tools/appicon.svg" "$pkg/appwebibm3483.svg"

# The .desktop file is written by install.sh, as Exec= needs the absolute
# path of the installed binary. Icon and StartupWMClass are the program
# name that window_linux.c sets (g_set_prgname), so the dock/taskbar
# matches the running window to this menu entry and shows its icon.
cat > "$pkg/install.sh" <<'EOF'
#!/bin/sh
# Install the IBM3483 desktop app for this user (or system wide with
# PREFIX=/usr/local, run as root): the program, its icon and a menu
# entry. "./install.sh uninstall" removes them again.
set -eu
cd "$(dirname "$0")"
PREFIX=${PREFIX:-$HOME/.local}
bin="$PREFIX/bin/appwebibm3483"
icon="$PREFIX/share/icons/hicolor/scalable/apps/appwebibm3483.svg"
desktop="$PREFIX/share/applications/appwebibm3483.desktop"

if [ "${1:-}" = uninstall ]; then
  rm -f "$bin" "$icon" "$desktop"
  echo "removed IBM3483 from $PREFIX"
  exit 0
fi

# the window needs WebKitGTK 4.1 at run time
if ldd ./appwebibm3483 | grep -q 'not found'; then
  echo "warning: missing libraries:" >&2
  ldd ./appwebibm3483 | grep 'not found' >&2
  echo "  Debian/Ubuntu: sudo apt install libwebkit2gtk-4.1-0" >&2
  echo "  Fedora:        sudo dnf install webkit2gtk4.1" >&2
fi

mkdir -p "$(dirname "$bin")" "$(dirname "$icon")" "$(dirname "$desktop")"
cp appwebibm3483 "$bin"
chmod 755 "$bin"
cp appwebibm3483.svg "$icon"
cat > "$desktop" <<DESKTOP
[Desktop Entry]
Type=Application
Name=IBM3483
Comment=IBM 3483 / 3472 terminal emulator
Exec=$bin
Icon=appwebibm3483
Terminal=false
Categories=System;TerminalEmulator;
StartupWMClass=appwebibm3483
DESKTOP
# refresh the menu and icon caches where the tools exist
command -v update-desktop-database >/dev/null &&
  update-desktop-database "$(dirname "$desktop")" 2>/dev/null || true
command -v gtk-update-icon-cache >/dev/null &&
  gtk-update-icon-cache -q "$PREFIX/share/icons/hicolor" 2>/dev/null || true
echo "installed $bin"
echo "IBM3483 is now in the application menu"
EOF
chmod 755 "$pkg/install.sh"

# COPYFILE_DISABLE leaves out macOS ._* metadata files; tar keeps the modes
COPYFILE_DISABLE=1 tar -czf "$dest/$name-app.tar.gz" -C "$work" "$name"
echo "built $dest/$name-app.tar.gz"
