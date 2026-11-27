// Copyright 2026 by moshix. All rights reserved.

//go:build !cgo || !(darwin || linux)

package main

// Built without cgo (or for another system): no window of its own, the
// app falls back to the default browser as before.

import "errors"

func windowSupported() bool { return false }

func runWindow(url, title string, w, h int) error {
	return errors.New("this build has no window of its own (built without cgo)")
}

func closeWindow() {}

func showAlert(title, msg string) {}
