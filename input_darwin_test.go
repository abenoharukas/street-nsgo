//go:build darwin

package main

import "testing"

func TestCGKeyboardLoads(t *testing.T) {
	initCGKeyboard()
	if cgKeyState == nil || cgFlagsState == nil {
		t.Fatalf("expected CoreGraphics keyboard functions to load")
	}
	_ = cgKeyState(cgEventSourceHIDSystemState, vkKeySpace)
	_ = cgFlagsState(cgEventSourceHIDSystemState)
}
