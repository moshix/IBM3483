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
./build.bash          # vet, tests, then macOS universal + Linux amd64/arm64
./bin/appwebibm3483   # desktop app: opens the browser, quits 30 s after the tab
./bin/webibm3483 -listen :8050 -host myhost -port 23   # multi-user server
./bin/webibm3483 -listen :8050 -host myhost -port 23 -lock   # public server
```

On a Mac, `build.bash` also makes `bin/IBM 3483 Terminal.app`: the desktop
app with an icon, started by a double click in Finder (drag it to
Applications or the Dock). `tools/make-macos-app.bash [image] [dir]` builds
it again with another icon picture or in another folder (default
`~/Applications`).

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
- Settings are kept in the cookies ibm3483_settings and ibm3483_keymap.
- Not yet: OIA symbols (the status line is plain text), the APL
  character set beyond box drawing, the terminal's printer port.

Hardware notes are in code comments marked [C] confirmed, [L] likely,
[G] guess (internal/board).
