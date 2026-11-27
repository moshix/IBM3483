#!/bin/bash
# Build a macOS .app ("IBM3483.app") that starts this repo's
# bin/appwebibm3483, so the desktop terminal (IBM 3483 or 3472, chosen on
# its page) opens in its own window with a double click and can be put in
# the Dock or found by Launchpad/Spotlight. Modelled on ../tsu/make-macos-app.bash.
#
# The bundle holds a COPY of the binary and an icon.
# build.bash runs this script after every build (the app goes to bin/); run
# it by hand to put a copy elsewhere, e.g. in ~/Applications.
#
# usage: tools/make-macos-app.bash [image] [dest-dir]
#   image     picture for the icon, JPG, PNG or SVG
#             (default: tools/appicon.svg)
#   dest-dir  where to put "IBM3483.app" (default: ~/Applications)
# Pass "" for either argument to keep its default.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
img=${1:-$repo/tools/appicon.svg}
dest=${2:-$HOME/Applications}
name="IBM3483"
app="$dest/$name.app"
bin=$repo/bin/appwebibm3483

# Check the inputs before touching anything, so a failed run never leaves a
# half-built or deleted app behind.
if [ "$(uname)" != Darwin ]; then
  echo "error: a .app can only be built on macOS" >&2
  exit 1
fi
if [ ! -f "$bin" ] || [ ! -x "$bin" ]; then
  echo "error: $bin is missing or not executable; run ./build.bash first" >&2
  exit 1
fi
if [ ! -f "$img" ]; then
  echo "error: icon image $img not found" >&2
  exit 1
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# --- icon -----------------------------------------------------------------
# sips cannot read SVG, so an SVG is first rendered to a 1024 px PNG by
# Quick Look (qlmanage writes "<basename>.png" into the output directory).
# The extension test is case-insensitive (logo.SVG works too).
src=$img
shopt -s nocasematch
if [[ $img == *.svg ]]; then
  qlmanage -t -s 1024 -o "$work" "$img" >/dev/null 2>&1 || true
  src="$work/$(basename "$img").png"
  if [ ! -s "$src" ]; then
    echo "error: could not render $img to PNG (qlmanage)" >&2
    exit 1
  fi
fi
shopt -u nocasematch

# macOS icons must be square. Crop the picture to a centred square of its
# shorter side, then render every size an .iconset needs (16..1024 px, with
# @2x variants) and let iconutil pack them into one .icns file.
w=$(sips -g pixelWidth "$src" | awk '/pixelWidth/ {print $2}')
h=$(sips -g pixelHeight "$src" | awk '/pixelHeight/ {print $2}')
if [ -z "$w" ] || [ -z "$h" ]; then
  echo "error: $img is not an image sips can read" >&2
  exit 1
fi
side=$(( w < h ? w : h ))
sips -s format png -c "$side" "$side" "$src" --out "$work/square.png" >/dev/null

set_dir="$work/app.iconset"
mkdir "$set_dir"
for s in 16 32 128 256 512; do
  sips -z $s $s "$work/square.png" --out "$set_dir/icon_${s}x${s}.png" >/dev/null
  d=$(( s * 2 ))
  sips -z $d $d "$work/square.png" --out "$set_dir/icon_${s}x${s}@2x.png" >/dev/null
done
iconutil -c icns "$set_dir" -o "$work/app.icns"

# --- bundle ---------------------------------------------------------------
mkdir -p "$dest"
rm -rf "$app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
cp "$work/app.icns" "$app/Contents/Resources/app.icns"

# cp -p keeps the mode; the bundle is signed as a whole below.
cp -p "$bin" "$app/Contents/MacOS/appwebibm3483"

# The binary itself is the bundle's executable (no launch script): it is a
# Cocoa app with its own window (window_darwin.m), so the Dock shows this
# bundle's icon and name while it runs, and closing the window quits it.
# Started from Finder its stdin is not a terminal, so it does not detach
# into the background (shouldDetach) and shows a startup error in an alert
# box itself, as there is no terminal to print to.

# the version shown in Finder's Get Info is the emulator's own
version=$(sed -n 's/^const Number = "\(.*\)"$/\1/p' "$repo/internal/version/version.go")
cat > "$app/Contents/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key>            <string>$name</string>
  <key>CFBundleDisplayName</key>     <string>$name</string>
  <key>CFBundleIdentifier</key>      <string>local.appwebibm3483.app</string>
  <key>CFBundleExecutable</key>      <string>appwebibm3483</string>
  <key>CFBundleIconFile</key>        <string>app.icns</string>
  <key>CFBundlePackageType</key>     <string>APPL</string>
  <key>CFBundleShortVersionString</key> <string>${version:-0}</string>
  <key>NSHighResolutionCapable</key> <true/>
  <key>LSMinimumSystemVersion</key>  <string>11.0</string>
  <!-- the window shows the terminal served over plain http on 127.0.0.1 -->
  <key>NSAppTransportSecurity</key>
  <dict><key>NSAllowsLocalNetworking</key> <true/></dict>
</dict>
</plist>
EOF

# Ad-hoc sign the finished bundle ("-" = no certificate). go build signs
# only the arm64 half of the universal binary, and nothing seals the
# bundle's Info.plist and icon; a downloaded app in that state can be
# rejected by macOS as "damaged". Signing must come last: any change to
# the bundle afterwards breaks the seal. This is not a Developer ID, so a
# downloaded copy still asks once (right click > Open) before it runs.
codesign --force --sign - "$app"

# Make Finder/Dock notice the new icon instead of showing a cached one.
touch "$app"
/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister -f "$app" 2>/dev/null || true

echo "built $app"
