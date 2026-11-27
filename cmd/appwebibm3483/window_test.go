// Copyright 2026 by moshix. All rights reserved.

package main

import (
	"reflect"
	"testing"
	"time"
)

func TestChooseUI(t *testing.T) {
	cases := []struct {
		noBrowser, browser, windowOK bool
		want                         uiMode
	}{
		{false, false, true, modeWindow},   // default: own window
		{false, false, false, modeBrowser}, // no cgo / no display
		{false, true, true, modeBrowser},   // -browser
		{true, false, true, modeURL},       // -no-browser wins
		{true, true, false, modeURL},
	}
	for _, c := range cases {
		if got := chooseUI(c.noBrowser, c.browser, c.windowOK); got != c.want {
			t.Errorf("chooseUI(%v, %v, %v) = %v, want %v",
				c.noBrowser, c.browser, c.windowOK, got, c.want)
		}
	}
}

func TestShouldDetach(t *testing.T) {
	cases := []struct {
		mode       uiMode
		foreground bool
		idle       time.Duration
		tty        bool
		want       bool
	}{
		{modeWindow, false, 30 * time.Second, true, true},   // from a shell
		{modeWindow, false, 30 * time.Second, false, false}, // from Finder
		{modeWindow, false, 0, true, true},                  // idle unused
		{modeWindow, true, 30 * time.Second, true, false},   // -foreground
		{modeBrowser, false, 30 * time.Second, false, true},
		{modeBrowser, false, 0, true, false}, // nothing would stop it
		{modeURL, true, 30 * time.Second, true, false},
	}
	for i, c := range cases {
		if got := shouldDetach(c.mode, c.foreground, c.idle, c.tty); got != c.want {
			t.Errorf("case %d: shouldDetach = %v, want %v", i, got, c.want)
		}
	}
}

func TestDropPSN(t *testing.T) {
	in := []string{"app", "-psn_0_1234", "-model", "3"}
	want := []string{"app", "-model", "3"}
	if got := dropPSN(in); !reflect.DeepEqual(got, want) {
		t.Errorf("dropPSN = %q, want %q", got, want)
	}
	if got := dropPSN([]string{"app"}); !reflect.DeepEqual(got, []string{"app"}) {
		t.Errorf("dropPSN(no args) = %q", got)
	}
}
