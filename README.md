# IBM 3483 colour 3270 terminal in the browser

This project keeps the IBM 3483 colour 3270 coax display station alive
as a web app, the sibling of [ibm3486](../ibm3486) (twinax/5250). It
runs the terminal's **original firmware unmodified** in a Go 80186
emulator (the 8086 core of ../ibm3486; the firmware uses only 8086
instructions) and shows the result in a browser. The coax cable is
replaced by an **emulated 3274 control unit that talks TN3270** to the
host.

```
browser keys -> emulated keyboard -> terminal ROM -> coax POLL responses
             -> emulated 3274 (internal/controller) -> TN3270 -> host
host -> TN3270 (internal/tn3270) -> 3274 -> coax WRITE DATA etc.
     -> terminal ROM + video hardware -> browser
```

In CUT mode the control unit owns the 3270 data stream: it keeps the
host's presentation space, writes it into the terminal's regen buffer
(3270 buffer code plus extended attributes), keeps the status line (OIA)
and turns the keyboard's codes into 3270 keys.

## Building and running

```sh
./build.bash          # vet, tests, then all the binaries below into bin/
./release.bash        # publish bin/ as the GitHub release <version>
./bin/appwebibm3483   # desktop app in its own window; closing it quits
./bin/appwebibm3483 -browser   # the same in the default browser instead
./bin/webibm3483 -listen :8050 -host myhost -port 23   # multi-user server
./bin/webibm3483 -listen :8050 -host myhost -port 23 -lock   # public server
```

### What is in bin/

There are two programs, each built for macOS (one universal binary for
Intel and Apple Silicon) and for Linux amd64 and arm64:

- **`webibm3483`, the web server.** A multi-user server: anyone with a
  browser on the network opens its page (`-listen :8050`). It never shows
  a window and needs no libraries (pure Go). Use it on a server.
- **`appwebibm3483`, the desktop app.** It is for one user on their own
  machine: it serves the terminal on loopback (127.0.0.1) only and quits
  when you close it. There are two kinds of builds:
  - **with its own window** (the standalone apps below): the terminal
    runs in a window of its own with the system's web engine built in,
    no browser needed.
  - **without a window** (`appwebibm3483-<version>-linux-<arch>`): a plain
    pure-Go binary that opens the terminal in the default browser. It
    runs on any Linux, even without WebKitGTK installed.

| file in `bin/` | what it is |
|---|---|
| `webibm3483-<version>-macos-universal`, `-linux-amd64`, `-linux-arm64` | web server |
| `appwebibm3483-<version>-macos-universal` | macOS desktop app binary, own window |
| `IBM3483.app`, `IBM3483-<version>-macos-app.tar.gz` | macOS standalone app (the same, with icon) |
| `appwebibm3483-<version>-linux-amd64`, `-linux-arm64` | Linux desktop app, opens the browser |
| `IBM3483-<version>-linux-amd64-app.tar.gz`, `-arm64-app.tar.gz` | Linux standalone app, own window |
| `webibm3483`, `appwebibm3483` | copies of the macOS binaries, to run on this Mac |

### macOS standalone app

On a Mac, `build.bash` also makes `bin/IBM3483.app`: the desktop app with
an icon, started by a double click in Finder (drag it to Applications or
the Dock). `tools/make-macos-app.bash [image] [dir]` builds it again with
another icon picture or in another folder (default `~/Applications`).
For uploading (e.g. to a GitHub release, which takes files, not folders)
it is also packed as `bin/IBM3483-<version>-macos-app.tar.gz`; unpack it
with a double click or `tar -xzf`. The app is ad-hoc signed, not with an
Apple Developer ID, so on another Mac the first start needs a right
click > Open (or `xattr -dr com.apple.quarantine IBM3483.app`).

The desktop app's window is the system's own web engine built into the
program, no browser needed: Cocoa + WKWebView on macOS, GTK 3 + WebKitGTK
4.1 on Linux. That needs cgo and, for Linux, the GTK and WebKitGTK
libraries of a Linux system.

### Linux standalone app

`build.bash` builds the Linux app with its own window in a Linux
container, so it needs Docker (on a Mac e.g. `brew install colima docker`,
`colima start`). Without a running Docker it skips this step with a
warning (`NO_LINUX_APP=1` skips it on purpose). The amd64 build is slower
on an Apple Silicon Mac because it runs emulated. The first run also makes
a build image per architecture (Ubuntu 22.04 + WebKitGTK + Go). The result
is `bin/IBM3483-<version>-linux-<amd64|arm64>-app.tar.gz`, which holds the
binary, an icon and `install.sh`. `tools/make-linux-app.bash <arch> [dir]`
builds it alone.

On the Linux machine:

```sh
sudo apt install libwebkit2gtk-4.1-0     # Debian/Ubuntu; Fedora: webkit2gtk4.1
tar -xzf IBM3483-<version>-linux-amd64-app.tar.gz
IBM3483-<version>-linux-amd64/install.sh  # into ~/.local, adds a menu entry
IBM3483-<version>-linux-amd64/install.sh uninstall   # removes it again
```

`sudo PREFIX=/usr/local ./install.sh` installs it for all users. It
runs on glibc 2.35 or newer (Ubuntu 22.04+, Debian 12+, Fedora 36+).
Without a display (e.g. over ssh) it falls back to the browser or prints
the URL. To build it on Linux without Docker:

```sh
sudo apt install libgtk-3-dev libwebkit2gtk-4.1-dev   # Debian/Ubuntu
go build -o bin/appwebibm3483 ./cmd/appwebibm3483
```

### Releasing

`./release.bash` uploads every file in `bin/` to the GitHub release named
after the version (`internal/version/version.go`, e.g. `0.7.1`). It
creates the release on the current commit, which must be pushed first. If
the release exists, it replaces its files. It lists the files and asks
before it publishes. Options: `-t title`, `-n notes` or `-F notes-file`,
and `-y` to publish without asking. It needs `gh` (logged in).

The ROM (`ibm3483ROM.bin`, IBM firmware, not committed) is embedded by
`build.bash`; `-romdir DIR` loads it from a directory instead.

In the page: **Power on** (POST takes about 7 seconds), then **Connect**.
Settings: terminal colours or a mono phosphor, sound and key click,
codepage, 3270 key mapping, zoom; all kept by the browser. Copy with a
mouse selection and Cmd/Ctrl+C, paste with Cmd/Ctrl+V (typed through the
emulated keyboard).

The terminal's setup memory (battery-backed RAM 47000-47FFF) is kept in
`~/.config/ibm3483/nvram.bin`. The first start creates it with the
firmware's own factory defaults (POST mode 4).

## Tools

- `go run ./cmd/probe` (not built by `build.bash`): headless boot for
  reverse engineering and testing (`-terminal 3483|3472`): POST
  progress, hot spots, unmodelled hardware accesses, `-screen`/`-png`,
  `-stopat`, `-watch`, and `-connect host:port -keys KeyA,fn:Enter`
  to run the whole chain against a TN3270 host.
- `go run ./cmd/hostcheck -host h -port p`: TN3270 session alone.
- `tools/disasm3483.py`: the annotated ROM listing `ibm3483.listing`
  (`.venv/bin/python -I tools/disasm3483.py --listing ibm3483.listing
  --sym tools/ibm3483.sym ibm3483ROM.bin`), checked by
  `tools/test_disasm3483.py`.
- The same tool makes the IBM 3472 listing `ibm3472.listing`, with the
  symbols in `tools/ibm3472.sym` (`.venv/bin/python -I
  tools/disasm3483.py --model 3472 --listing ibm3472.listing --sym
  tools/ibm3472.sym ibm3472_part1.bin ibm3472_part2.bin`); check it with
  `tools/test_disasm3483.py --model 3472 --listing ibm3472.listing
  ibm3472_part1.bin ibm3472_part2.bin`.

## State

- Works: POST (keyboard and aux-port tests skipped: the browser always
  has a keyboard), the IBM logo screen, the terminal's own Setup
  (SETUP button or Alt+PA2), coax bring-up, host screens in colour with
  the terminal's own font, highlighting (reverse, underscore, blink),
  non-display (password) fields, APL box drawing, cursor shape and blink
  from Setup, typing and all 3270 keys, TN3270 and TN3270E.
- Models 2-5 (24x80, 32x80, 43x80, 27x132) are chosen in the terminal's
  Setup, as on a real 3483; the control unit announces the configured
  model to the host. Model 5 switches to 27x132 when the host asks for it.
- A new setup memory (first start) is a model 3 with a blinking block
  cursor on both terminals; the firmwares' own factory setup is model 2
  with a steady underline.
- IBM 3472 (chosen at power-on): in colour by default, with the 3483's
  colours (the 3472 was sold with a colour monitor; its ROM keeps the
  same colour attributes). Settings > Monitor switches to a green, white
  or amber monochrome screen at once.
- Local screen print (Print function, Ctrl+P, or PRINT under the screen)
  goes to the computer's print dialog.
- The status line (OIA) uses the terminal's own symbols: the boxed 4,
  online A and my-job indicator, the X with the clock, the operator
  between arrows, NUM, the insert caret.
- IND$FILE file transfer (TRANSFER under the screen while connected):
  send a file to TSO, VM/CMS or CICS or receive one, ASCII with CR/LF
  and character conversion or binary, with TSO and VM record format
  and space options. Open it with the host waiting for a command (TSO
  READY, ISPF option 6, CMS Ready): the IND$FILE command is typed into
  the input field. Files of any size are streamed both ways. The engine
  is ../tsu's (web3270), which follows suite3270. It speaks CUT (screen
  frames), and DFT (structured fields) for a host that sends them; the
  Query Reply does not offer DDM, so hosts choose CUT, as for a real
  3483 on a 3274. CUT frames are recognised as x3270 does (a skip field
  attribute at position 1919, keyboard restored). Cancel lets the host
  end IND$FILE cleanly; Cancel again stops waiting for it.
- `IBM3483_TRACE=<file>` (environment) appends every record to and from
  the host as hex, with the file transfer messages, to that file.
- Settings are kept in the cookies ibm3483_settings and ibm3483_keymap.
- Not yet: the APL character set beyond box drawing, the terminal's
  printer port.

Hardware notes are in code comments marked [C] confirmed, [L] likely,
[G] guess (internal/board).
