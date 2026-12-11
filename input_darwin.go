//go:build darwin

package main

import (
	"sync"

	"github.com/ebitengine/purego"
	"github.com/nsgo-dev/nsgo/core"
)

const (
	cgEventSourceHIDSystemState int32 = 1

	cgFlagShift   uint64 = 1 << 17
	cgFlagControl uint64 = 1 << 18
	cgFlagAlt     uint64 = 1 << 19
	cgFlagCommand uint64 = 1 << 20

	// macOS virtual keycodes (HIToolbox Events.h).
	vkKeyA      uint16 = 0
	vkKeyS      uint16 = 1
	vkKeyD      uint16 = 2
	vkKeyQ      uint16 = 12
	vkKeyW      uint16 = 13
	vkKeyE      uint16 = 14
	vkKeySpace  uint16 = 49
	vkKeyLShift uint16 = 56
	vkKeyRShift uint16 = 60
	vkKeyLeft   uint16 = 123
	vkKeyRight  uint16 = 124
	vkKeyDown   uint16 = 125
	vkKeyUp     uint16 = 126
)

var (
	cgKeysOnce   sync.Once
	cgKeyState   func(sourceState int32, key uint16) bool
	cgFlagsState func(sourceState int32) uint64
)

func initCGKeyboard() {
	cgKeysOnce.Do(func() {
		lib, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err != nil {
			return
		}
		purego.RegisterLibFunc(&cgKeyState, lib, "CGEventSourceKeyState")
		purego.RegisterLibFunc(&cgFlagsState, lib, "CGEventSourceFlagsState")
	})
}

type flightInputState struct {
	ahead   float64
	side    float64
	space   bool
	shift   bool
	climb   bool
	descend bool
}

// sampleFlightInput reads live hardware keyboard state from CoreGraphics when the
// app is foreground active, eliminating stuck-modifier bugs on macOS (e.g. Cmd+Shift+5
// screen recording or Shift IME toggle dropping AppKit flagsChanged/keyUp events).
func sampleFlightInput(cx *core.Scope) flightInputState {
	if cx.Env().Lifecycle() != core.LifecycleActive {
		return flightInputState{}
	}
	initCGKeyboard()
	if cgKeyState == nil || cgFlagsState == nil {
		return sampleFlightInputCore(cx)
	}
	flags := cgFlagsState(cgEventSourceHIDSystemState)
	if flags&(cgFlagCommand|cgFlagControl|cgFlagAlt) != 0 {
		return flightInputState{}
	}
	var in flightInputState
	if cgKeyState(cgEventSourceHIDSystemState, vkKeyW) || cgKeyState(cgEventSourceHIDSystemState, vkKeyUp) {
		in.ahead += 1
	}
	if cgKeyState(cgEventSourceHIDSystemState, vkKeyS) || cgKeyState(cgEventSourceHIDSystemState, vkKeyDown) {
		in.ahead -= 1
	}
	if cgKeyState(cgEventSourceHIDSystemState, vkKeyD) || cgKeyState(cgEventSourceHIDSystemState, vkKeyRight) {
		in.side += 1
	}
	if cgKeyState(cgEventSourceHIDSystemState, vkKeyA) || cgKeyState(cgEventSourceHIDSystemState, vkKeyLeft) {
		in.side -= 1
	}
	in.space = cgKeyState(cgEventSourceHIDSystemState, vkKeySpace)
	in.shift = (flags&cgFlagShift) != 0 ||
		cgKeyState(cgEventSourceHIDSystemState, vkKeyLShift) ||
		cgKeyState(cgEventSourceHIDSystemState, vkKeyRShift)
	in.climb = cgKeyState(cgEventSourceHIDSystemState, vkKeyE)
	in.descend = cgKeyState(cgEventSourceHIDSystemState, vkKeyQ)
	return in
}

func sampleFlightInputCore(cx *core.Scope) flightInputState {
	if core.KeyHeld(cx, "meta") || core.KeyHeld(cx, "ctrl") || core.KeyHeld(cx, "alt") {
		return flightInputState{}
	}
	var in flightInputState
	if core.KeyHeld(cx, "w") || core.KeyHeld(cx, "up") {
		in.ahead += 1
	}
	if core.KeyHeld(cx, "s") || core.KeyHeld(cx, "down") {
		in.ahead -= 1
	}
	if core.KeyHeld(cx, "d") || core.KeyHeld(cx, "right") {
		in.side += 1
	}
	if core.KeyHeld(cx, "a") || core.KeyHeld(cx, "left") {
		in.side -= 1
	}
	in.space = core.KeyHeld(cx, "space")
	in.shift = core.KeyHeld(cx, "shift")
	in.climb = core.KeyHeld(cx, "e")
	in.descend = core.KeyHeld(cx, "q")
	return in
}
