#!/bin/bash
# Build a macOS .app ("IBM 3483 Terminal.app") that starts this repo's
# bin/appwebibm3483, so the desktop terminal (IBM 3483 or 3472, chosen in the
# browser) opens with a double click and can be put in the Dock or found by
# Launchpad/Spotlight. Modelled on ../tsu/make-macos-app.bash.
#
# The bundle holds a COPY of the binary, a tiny launch script and an icon.
# build.bash runs this script after every build (the app goes to bin/); run
# it by hand to put a copy elsewhere, e.g. in ~/Applications.
#
# usage: tools/make-macos-app.bash [image] [dest-dir]
#   image     picture for the icon, JPG, PNG or SVG
#             (default: tools/appicon.svg)
#   dest-dir  where to put "IBM 3483 Terminal.app" (default: ~/Applications)
# Pass "" for either argument to keep its default.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
img=${1:-$repo/tools/appicon.svg}
dest=${2:-$HOME/Applications}
name="IBM 3483 Terminal"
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

# cp -p keeps the mode and the ad-hoc code signature go build puts on
# Apple Silicon binaries (the signature lives inside the file).
cp -p "$bin" "$app/Contents/MacOS/appwebibm3483"

# The launcher: appwebibm3483 re-execs itself in the background, opens the
# browser and exits by itself, so the script just runs it and returns.
# - Dock apps get a minimal PATH and no useful cwd, hence the path next to
#   the script and cd to $HOME.
# - There is no terminal to print to, so output is shown in an alert: on a
#   non-zero exit (the error), and on exit 0 with output, which is the case
#   where no browser could be opened and appwebibm3483 printed the URL to
#   open. A normal start is silent.
# - The text goes to osascript as an argument ("on run argv"), never pasted
#   into AppleScript source, so quotes or backslashes in it need no escaping.
# The heredoc is quoted: nothing in it is expanded at build time.
cat > "$app/Contents/MacOS/launch" <<'EOF'
#!/bin/bash
here=$(cd "$(dirname "$0")" && pwd)
cd "$HOME" || exit 1
status=0
out=$("$here/appwebibm3483" 2>&1) || status=$?
if [ "$status" -ne 0 ]; then
  title="IBM 3483 Terminal failed to start"
elif [ -n "$out" ]; then
  title="IBM 3483 Terminal"
else
  exit 0
fi
osascript - "$title" "$out" >/dev/null <<'AS'
on run argv
  display alert (item 1 of argv) message (item 2 of argv)
end run
AS
exit "$status"
EOF
chmod +x "$app/Contents/MacOS/launch"

# the version shown in Finder's Get Info is the emulator's own
version=$(sed -n 's/^const Number = "\(.*\)"$/\1/p' "$repo/internal/version/version.go")
cat > "$app/Contents/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key>            <string>$name</string>
  <key>CFBundleDisplayName</key>     <string>$name</string>
  <key>CFBundleIdentifier</key>      <string>local.appwebibm3483.launcher</string>
  <key>CFBundleExecutable</key>      <string>launch</string>
  <key>CFBundleIconFile</key>        <string>app.icns</string>
  <key>CFBundlePackageType</key>     <string>APPL</string>
  <key>CFBundleShortVersionString</key> <string>${version:-0}</string>
  <key>LSUIElement</key>             <true/>
</dict>
</plist>
EOF

# Make Finder/Dock notice the new icon instead of showing a cached one.
touch "$app"
/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister -f "$app" 2>/dev/null || true

echo "built $app"
