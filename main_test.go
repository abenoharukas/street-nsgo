package main

import (
	"testing"
	"time"
)

func TestFlyCameraDoubleSpaceClimbAndAltitudeBoost(t *testing.T) {
	cam := newFlyCamera()
	startY := cam.pos.Y
	t0 := time.Now()

	// Single Space tap jumps while staying in walk mode.
	cam.onSpacePressed(t0, nil)
	if cam.isFlying() {
		t.Fatalf("expected walk mode after single Space tap")
	}
	for range 6 {
		cam.step(1.0/60.0, 0, 0, false, false, false, false, nil)
	}

	// Second Space tap within 400ms enters creative flight.
	cam.onSpacePressed(t0.Add(150*time.Millisecond), nil)
	if !cam.isFlying() {
		t.Fatalf("expected FLY mode after double-tap Space")
	}

	// Holding Space climbs continuously with altitude-scaled vertical speed (>24 m/s at high altitude).
	const dt = 1.0 / 60.0
	for range 300 { // 5 seconds
		if !cam.step(dt, 0, 0, true, false, false, false, nil) {
			t.Fatalf("expected camera to remain in FLY mode while climbing")
		}
	}
	climbed := cam.pos.Y - startY
	// At fixed 24 m/s for 5s, climb would be ~120 m; with altitude boost it must exceed 160 m.
	if climbed < 160 {
		t.Fatalf("expected altitude-boosted climb >160m in 5s, got %.1fm (vel.Y=%.1f)", climbed, cam.vel.Y)
	}
	if cam.vel.Y <= flyMoveSpeed*1.5 {
		t.Fatalf("expected vertical speed boost above 1.5x base (%.1f), got %.1f", flyMoveSpeed*1.5, cam.vel.Y)
	}

	// Holding Shift/Q descends back to the ground and automatically lands in walk mode.
	for range 600 {
		if !cam.step(dt, 0, 0, false, true, false, false, nil) {
			break
		}
	}
	if cam.isFlying() {
		t.Fatalf("expected camera to land and exit FLY mode after descending, pos.Y=%.1f", cam.pos.Y)
	}
}
