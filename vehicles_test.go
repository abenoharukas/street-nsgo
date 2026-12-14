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
	if got := sampleGroundHeight(sc, 2.0, 0.0, 0.0, 0.95); math.Abs(float64(got)) > 0.05 {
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

func TestWebVehiclesLoaded(t *testing.T) {
	sc := &streetScene{}
	appendWebVehicles(sc)
	if len(sc.Instances) == 0 {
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
	if !hasHeadlamp || !hasTaillamp {
		t.Fatalf("expected CAD road vehicle headlamp/taillamp materials (headlamp=%v taillamp=%v)", hasHeadlamp, hasTaillamp)
	}
}
