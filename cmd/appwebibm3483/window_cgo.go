// Copyright 2026 by moshix. All rights reserved.

//go:build cgo && (darwin || linux)

package main

// The app's own window: Cocoa + WKWebView on macOS (window_darwin.m), GTK 3
// + WebKitGTK 4.1 on Linux (window_linux.c). Both are the system's web
// engine embedded in this program, so no browser is started.

/*
#cgo darwin CFLAGS: -x objective-c -fobjc-arc
#cgo darwin LDFLAGS: -framework Cocoa -framework WebKit
#cgo linux pkg-config: gtk+-3.0 webkit2gtk-4.1
#include <stdlib.h>
#include "window.h"
*/
import "C"

import (
	"errors"
	"runtime"
	"unsafe"
)

// Cocoa and GTK only work on the process's main thread. Locking the
// main goroutine to it in init (before main runs) keeps main, and so
// runWindow called from main, on that thread.
func init() { runtime.LockOSThread() }

// windowSupported: a window can be opened (on Linux only with a display;
// without one, gtk_init would fail).
func windowSupported() bool { return haveDisplay(runtime.GOOS) }

// runWindow shows url in the app window and blocks until it is closed.
// It must be called from the main goroutine.
func runWindow(url, title string, w, h int) error {
	cu, ct := C.CString(url), C.CString(title)
	defer C.free(unsafe.Pointer(cu))
	defer C.free(unsafe.Pointer(ct))
	if C.ib_run_window(cu, ct, C.int(w), C.int(h)) != 0 {
		return errors.New("cannot open a window (no display?)")
	}
	return nil
}

// closeWindow makes runWindow return; safe from any goroutine.
func closeWindow() { C.ib_close_window() }

// showAlert shows a modal error box; main goroutine only.
func showAlert(title, msg string) {
	ca, ct, cm := C.CString(appTitle), C.CString(title), C.CString(msg)
	defer C.free(unsafe.Pointer(ca))
	defer C.free(unsafe.Pointer(ct))
	defer C.free(unsafe.Pointer(cm))
	C.ib_alert(ca, ct, cm)
}
