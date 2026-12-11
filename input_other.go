//go:build !darwin

package main

import "github.com/nsgo-dev/nsgo/core"

type flightInputState struct {
	ahead   float64
	side    float64
	space   bool
	shift   bool
	climb   bool
	descend bool
}

func sampleFlightInput(cx *core.Scope) flightInputState {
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
