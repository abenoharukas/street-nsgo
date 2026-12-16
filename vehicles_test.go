package main

import (
	"math"
	"strings"
	"testing"

	"github.com/nsgo-dev/game/pkg/math3d"
	"github.com/nsgo-dev/game/pkg/render3d"
)

func makeQuadMesh(p0, p1, p2, p3 math3d.Vec3, matID int) streetMesh {
	return streetMesh{
		Primitives: []streetPrimitive{
			{
				Mesh: render3d.Mesh{
					Positions: []math3d.Vec3{p0, p1, p2, p3},
					Indices:   []uint32{0, 1, 2, 0, 2, 3},
				},
				MaterialID: matID,
			},
		},
	}
}

func TestOneWayFloorAndPassableWalls(t *testing.T) {
	sc := &streetScene{
		Materials: []streetMaterial{
			{Name: "concrete", PBR: render3d.PBRMaterial{Alpha: 1}, AlphaMode: "OPAQUE"},
			{Name: "wall_concrete", PBR: render3d.PBRMaterial{Alpha: 1}, AlphaMode: "OPAQUE"},
		},
		Meshes: []streetMesh{
			// Ground floor at y = 0
			makeQuadMesh(
				math3d.Vec3{X: -10, Y: 0, Z: 10},
				math3d.Vec3{X: 10, Y: 0, Z: 10},
				math3d.Vec3{X: 10, Y: 0, Z: -10},
				math3d.Vec3{X: -10, Y: 0, Z: -10},
				0,
			),
			// Overhead 2F floor slab at y = 6
			makeQuadMesh(
				math3d.Vec3{X: -10, Y: 6, Z: 10},
				math3d.Vec3{X: 10, Y: 6, Z: 10},
				math3d.Vec3{X: 10, Y: 6, Z: -10},
				math3d.Vec3{X: -10, Y: 6, Z: -10},
				0,
			),
			// Vertical wall at x = 2, y in [0, 10]
			makeQuadMesh(
				math3d.Vec3{X: 2, Y: 0, Z: -10},
				math3d.Vec3{X: 2, Y: 0, Z: 10},
				math3d.Vec3{X: 2, Y: 10, Z: 10},
				math3d.Vec3{X: 2, Y: 10, Z: -10},
				1,
			),
		},
		Instances: []streetInstance{
			{MeshID: 0, World: math3d.Mat4Identity()},
			{MeshID: 1, World: math3d.Mat4Identity()},
			{MeshID: 2, World: math3d.Mat4Identity()},
		},
	}
	sc.WalkGrid = buildWalkableGrid(sc)

	// 1. Vertical wall must not block horizontal walking or create a 10m floor spike.
	if got := sampleGroundHeight(sc, 2.0, 0.0, 0.0, walkStepUp); math.Abs(float64(got)) > 0.05 {
		t.Fatalf("vertical wall polluted walkable height: got %.3f, want ~0", got)
	}

	// 2. Ascending from below y=6 must pass freely UP through the y=6 floor.
	cam := newFlyCamera()
	cam.pos = math3d.Vec3{X: 0, Y: 4.5 + walkEyeHeight, Z: 0}
	cam.flying = true
	cam.snappedToScene = true
	for range 20 {
		cam.step(1.0/60.0, 0, 0, true, false, false, false, sc)
	}
	if cam.pos.Y-walkEyeHeight <= 6.2 {
		t.Fatalf("expected ascending camera to pass up through y=6 floor, got footY=%.3f", cam.pos.Y-walkEyeHeight)
	}

	// 3. Falling from above y=6 must land solidly on y=6 and not fall through.
	cam.flying = false
	cam.grounded = false
	cam.vel = math3d.Vec3{Y: -10}
	cam.pos = math3d.Vec3{X: 0, Y: 8.0 + walkEyeHeight, Z: 0}
	for range 60 {
		cam.step(1.0/60.0, 0, 0, false, false, false, false, sc)
	}
	footY := cam.pos.Y - walkEyeHeight
	if math.Abs(float64(footY-6.0)) > 0.05 {
		t.Fatalf("expected falling camera to land on y=6 floor, got footY=%.3f", footY)
	}
}

func TestHeroTablesWalkThroughWithoutVerticalSnap(t *testing.T) {
	sc := &streetScene{
		Materials: []streetMaterial{
			{Name: "Stack_Slabs", PBR: render3d.PBRMaterial{Alpha: 1}, AlphaMode: "OPAQUE", DoubleSide: true},
			{Name: "Stack_Desk_Wood", PBR: render3d.PBRMaterial{Alpha: 1}, AlphaMode: "OPAQUE", DoubleSide: true},
			{Name: "Stack_Desk_Partition", PBR: render3d.PBRMaterial{Alpha: 1}, AlphaMode: "OPAQUE", DoubleSide: true},
			{Name: "Stack_Ceiling_Slab", PBR: render3d.PBRMaterial{Alpha: 1}, AlphaMode: "OPAQUE", DoubleSide: true},
		},
		Meshes: []streetMesh{
			// Floor slab at y = 10.14
			makeQuadMesh(
				math3d.Vec3{X: -10, Y: 10.14, Z: 10},
				math3d.Vec3{X: 10, Y: 10.14, Z: 10},
				math3d.Vec3{X: 10, Y: 10.14, Z: -10},
				math3d.Vec3{X: -10, Y: 10.14, Z: -10},
				0,
			),
			// Mall display table top at y = 11.07 (+0.93m above floor)
			makeQuadMesh(
				math3d.Vec3{X: -3, Y: 11.07, Z: 1},
				math3d.Vec3{X: 3, Y: 11.07, Z: 1},
				math3d.Vec3{X: 3, Y: 11.07, Z: -1},
				math3d.Vec3{X: -3, Y: 11.07, Z: -1},
				1,
			),
			// Desk partition top at y = 11.53
			makeQuadMesh(
				math3d.Vec3{X: -2, Y: 11.53, Z: 0.5},
				math3d.Vec3{X: 2, Y: 11.53, Z: 0.5},
				math3d.Vec3{X: 2, Y: 11.53, Z: -0.5},
				math3d.Vec3{X: -2, Y: 11.53, Z: -0.5},
				2,
			),
			// Downward-facing ceiling slab underside at y = 10.50 (double-sided -Y)
			makeQuadMesh(
				math3d.Vec3{X: -10, Y: 10.50, Z: -10},
				math3d.Vec3{X: 10, Y: 10.50, Z: -10},
				math3d.Vec3{X: 10, Y: 10.50, Z: 10},
				math3d.Vec3{X: -10, Y: 10.50, Z: 10},
				3,
			),
		},
		Instances: []streetInstance{
			{MeshID: 0, World: math3d.Mat4Identity()},
			{MeshID: 1, World: math3d.Mat4Identity()},
			{MeshID: 2, World: math3d.Mat4Identity()},
			{MeshID: 3, World: math3d.Mat4Identity()},
		},
		TowerInstStart: 0,
		TowerInstEnd:   4,
	}
	sc.WalkGrid = buildWalkableGrid(sc)

	// Walking through the table must stay flat on the floor slab (10.14), never jumping to 11.07.
	if got := sampleGroundHeight(sc, 0, 0, 10.14, walkStepUp); math.Abs(float64(got-10.14)) > 0.02 {
		t.Fatalf("walking through table jumped vertically: got %.3f, want 10.140", got)
	}
	// Landing from above the table must also pass through to the floor slab (10.14).
	if got := sampleGroundHeight(sc, 0, 0, 12.0, 0.25); math.Abs(float64(got-10.14)) > 0.02 {
		t.Fatalf("landing over table stood on tabletop: got %.3f, want 10.140", got)
	}
}

func TestTheStackGLBWalkGridExcludesTables(t *testing.T) {
	glbPath := resolveModelGLBPath(defaultTowerGLBPath, fallbackTowerGLBPath)
	sc := &streetScene{}
	if err := appendGLB(sc, glbPath, math3d.Mat4Identity()); err != nil {
		t.Skipf("the_stack GLB unavailable (%v)", err)
	}
	sc.TowerInstStart = 0
	sc.TowerInstEnd = len(sc.Instances)
	sc.WalkGrid = buildWalkableGrid(sc)

	// Mall F1 tables (top at ~11.07m over floor at ~10.14m): walking & landing must stay on 10.14m.
	for _, pt := range [][2]float32{{22.0, -17.0}, {45.8, -4.5}, {36.5, -15.2}} {
		if y := sampleGroundHeight(sc, pt[0], pt[1], 10.14, walkStepUp); math.Abs(float64(y-10.14)) > 0.05 {
			t.Fatalf("Mall F1 table (%.1f,%.1f) walk jumped to %.3f, want ~10.14", pt[0], pt[1], y)
		}
		if y := sampleGroundHeight(sc, pt[0], pt[1], 11.50, 0.25); math.Abs(float64(y-10.14)) > 0.05 {
			t.Fatalf("Mall F1 table (%.1f,%.1f) drop landed at %.3f, want ~10.14", pt[0], pt[1], y)
		}
	}
	// Office F1 desks & conference tables (top at ~55.94m over floor at ~55.14m).
	for _, pt := range [][2]float32{{16.35, -4.95}, {-54.0, -17.2}, {0.0, -17.2}} {
		if y := sampleGroundHeight(sc, pt[0], pt[1], 55.14, walkStepUp); math.Abs(float64(y-55.14)) > 0.05 {
			t.Fatalf("Office F1 desk (%.1f,%.1f) walk jumped to %.3f, want ~55.14", pt[0], pt[1], y)
		}
		if y := sampleGroundHeight(sc, pt[0], pt[1], 57.00, 0.25); math.Abs(float64(y-55.14)) > 0.05 {
			t.Fatalf("Office F1 desk (%.1f,%.1f) drop landed at %.3f, want ~55.14", pt[0], pt[1], y)
		}
	}
}

func TestWebVehiclesLoaded(t *testing.T) {
	sc := &streetScene{}
	appendWebVehicles(sc)
	if len(sc.Instances) == 0 && len(sc.DynVehicles) == 0 {
		t.Skip("vehicle GLBs not present in defaultVehiclesDir")
	}
	var hasMetro, hasHeadlamp, hasTaillamp bool
	for _, m := range sc.Materials {
		nl := strings.ToLower(m.Name)
		if strings.Contains(nl, "rolling stock") {
			hasMetro = true
		}
		if nl == "headlamp" && m.PBR.Emissive.LenSq() > 0.01 {
			hasHeadlamp = true
		}
		if nl == "taillamp" && m.PBR.Emissive.LenSq() > 0.01 {
			hasTaillamp = true
		}
	}
	if !hasMetro {
		t.Fatalf("expected 5500-series metro materials to be loaded")
	}
	if len(sc.DynVehicles) != 4 {
		t.Fatalf("expected 4 dynamic CAD vehicle prototypes, got %d", len(sc.DynVehicles))
	}
	if !hasHeadlamp || !hasTaillamp {
		t.Fatalf("expected CAD road vehicle headlamp/taillamp materials (headlamp=%v taillamp=%v)", hasHeadlamp, hasTaillamp)
	}
}

func TestTownJSSimClosedLoopAndTour(t *testing.T) {
	sim, err := newTownJSSim(defaultTownSimJSPath)
	if err != nil {
		t.Fatalf("newTownJSSim failed: %v", err)
	}
	metas := sim.CarMetas()
	if len(metas) != 28 {
		t.Fatalf("expected 28 closed-loop cars, got %d", len(metas))
	}
	p0 := sim.StepTraffic(0.05)
	var p1 []simCarPose
	for range 20 {
		p1 = sim.StepTraffic(0.05)
	}
	if len(p0) != len(metas) || len(p1) != len(metas) {
		t.Fatalf("pose count mismatch: %d, %d vs %d", len(p0), len(p1), len(metas))
	}
	moved := 0
	for i := range p0 {
		if math.IsNaN(float64(p1[i].Pos.X)) || math.IsNaN(float64(p1[i].Pos.Y)) || math.IsNaN(float64(p1[i].Pos.Z)) {
			t.Fatalf("car %d has NaN pos: %+v", i, p1[i].Pos)
		}
		d := math.Hypot(float64(p1[i].Pos.X-p0[i].Pos.X), float64(p1[i].Pos.Z-p0[i].Pos.Z))
		if d > 1.0 && d < 25.0 {
			moved++
		}
	}
	if moved < 20 {
		t.Fatalf("expected continuous smooth motion for closed-loop cars, only %d/%d moved smoothly", moved, len(p0))
	}

	pos0, _, _, hour0, done0 := sim.SampleTour(0.0)
	pos1, _, _, hour1, done1 := sim.SampleTour(11.8)
	_, _, _, _, doneEnd := sim.SampleTour(sim.TourDuration() + 0.1)
	if done0 || done1 || !doneEnd {
		t.Fatalf("unexpected tour done flags: t=0:%v t=11.8:%v end:%v", done0, done1, doneEnd)
	}
	if pos0 == pos1 || hour1 <= hour0 {
		t.Fatalf("expected tour to advance pos and hour: pos0=%+v pos1=%+v hour0=%.2f hour1=%.2f", pos0, pos1, hour0, hour1)
	}
}
