// Copyright 2026 by moshix. All rights reserved.

// C side of the app's own window (window_darwin.m, window_linux.c), called
// from window_cgo.go. All functions except ib_close_window must be called
// on the process's main thread.

#ifndef IBM3483_WINDOW_H
#define IBM3483_WINDOW_H

// ib_run_window opens a window of w x h points titled title that shows
// url, and returns when the window is closed, the app is quit or
// ib_close_window is called. It returns 0, or -1 when no window can be
// opened (no display).
int ib_run_window(const char *url, const char *title, int w, int h);

// ib_close_window makes ib_run_window return; callable from any thread.
void ib_close_window(void);

// ib_alert shows a modal error message (used when started from the
// desktop, where there is no terminal to print to); app names the app.
void ib_alert(const char *app, const char *title, const char *msg);

#endif
