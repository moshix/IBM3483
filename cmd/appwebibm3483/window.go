// Copyright 2026 by moshix. All rights reserved.

package main

import (
	"os"
	"strings"
	"time"
)

// appTitle names the window, the menu bar and error boxes.
const appTitle = "IBM3483"

// Default window size in points: the 4:3 screen at a readable size plus
// the controls below it. The macOS window remembers later resizes.
const windowW, windowH = 1100, 900

// uiMode is how the terminal is shown.
type uiMode int

const (
	modeWindow  uiMode = iota // the app's own window (default)
	modeBrowser               // -browser: the default web browser
	modeURL                   // -no-browser: only print the URL
)

// chooseUI picks the mode from the flags; without a window of its own
// (no cgo build, no display) it falls back to the browser.
func chooseUI(noBrowser, browser, windowOK bool) uiMode {
	switch {
	case noBrowser:
		return modeURL
	case browser || !windowOK:
		return modeBrowser
	default:
		return modeWindow
	}
}

// shouldDetach decides whether the launcher returns the shell prompt at
// once and runs the server copy of itself in the background (detach.go).
//   - window: only when started from a terminal. From Finder, the Dock or
//     a desktop menu (stdin is not a terminal) the process must stay the
//     one the desktop started, or it would see the app quit at once.
//   - browser / URL: as before, unless -idle-exit 0, which would leave a
//     background server nothing ever stops.
func shouldDetach(mode uiMode, foreground bool, idle time.Duration, stdinTTY bool) bool {
	if foreground {
		return false
	}
	if mode == modeWindow {
		return stdinTTY
	}
	return idle > 0
}

// stdinIsTerminal reports whether standard input is a terminal (started
// from a shell rather than from the desktop).
func stdinIsTerminal() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// dropPSN removes the -psn_... argument macOS can pass to an app started
// from Finder or the Dock (args[0], the program, is kept).
func dropPSN(args []string) []string {
	out := args[:1:1]
	for _, a := range args[1:] {
		if !strings.HasPrefix(a, "-psn_") {
			out = append(out, a)
		}
	}
	return out
}
