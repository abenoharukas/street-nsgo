package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/nsgo-dev/game/pkg/gltf"
	"github.com/nsgo-dev/game/pkg/math3d"
)

const defaultVehiclesDir = "/Users/raku/repos/blender-works/streets/web/vehicles"

// appendWebVehicles loads the Web version's 5500-series metro consists and the
// 4 procedural CAD road vehicle GLBs (Honda N-BOX, Nissan R32 GT-R, Mazda RX-7 FC3S,
// Toyota Century) and places them on the elevated railway and town roadways.
// Missing GLBs are skipped gracefully.
func appendWebVehicles(out *streetScene) {
	if out == nil {
		return
	}
	appendMetroTrains(out, filepath.Join(defaultVehiclesDir, "metro_5500_asakusa.glb"))
	appendRoadTrafficVehicles(out, defaultVehiclesDir)
}

func appendVehicleInstances(out *streetScene, meshBase int, baseInsts []streetInstance, world math3d.Mat4) {
	for _, bi := range baseInsts {
		mid := meshBase + bi.MeshID
		if mid < 0 || mid >= len(out.Meshes) {
			continue
		}
		sm := out.Meshes[mid]
		if len(sm.Primitives) == 0 {
			continue
		}
		w := world.Mul(bi.World)
		wmin := math3d.Vec3{X: math.MaxFloat32, Y: math.MaxFloat32, Z: math.MaxFloat32}
		wmax := math3d.Vec3{X: -math.MaxFloat32, Y: -math.MaxFloat32, Z: -math.MaxFloat32}
		for _, p := range sm.Primitives {
			pmin, pmax := transformAABB(w, p.LocalMin, p.LocalMax)
			wmin = math3d.Vec3{X: min(wmin.X, pmin.X), Y: min(wmin.Y, pmin.Y), Z: min(wmin.Z, pmin.Z)}
			wmax = math3d.Vec3{X: max(wmax.X, pmax.X), Y: max(wmax.Y, pmax.Y), Z: max(wmax.Z, pmax.Z)}
		}
		out.Instances = append(out.Instances, streetInstance{
			MeshID:     mid,
			DetailTier: bi.DetailTier,
			World:      w,
			WorldMin:   wmin,
			WorldMax:   wmax,
		})
	}
}

// appendMetroTrains places 4 sets of 3-car 5500-series metro consists along the
// elevated 4-track railway at z = 124 (matching streets/web/metro-train.js).
func appendMetroTrains(out *streetScene, glbPath string) {
	if _, err := os.Stat(glbPath); err != nil {
		return
	}
	data, err := os.ReadFile(glbPath)
	if err != nil {
		return
	}
	doc, err := gltf.LoadWithOptions(data, nil, gltf.LoadOptions{MaxDecodedBytes: 1 << 30})
	if err != nil {
		return
	}
	if err := doc.ComputeWorldMatrices(); err != nil {
		return
	}

	tmp := &streetScene{}
	if err := appendGLB(tmp, glbPath, math3d.Mat4Identity()); err != nil {
		return
	}
	// appendGLB populates Images, Materials, Meshes in doc order.
	// Clear Instances and copy only assets into out, then instantiate each car role.
	tmp.Instances = nil
	meshBase := len(out.Meshes)
	appendSubScene(out, tmp)

	// Collect subtree instances relative to lead/coach/rear car nodes.
	type carRole int
	const (
		roleNone carRole = iota
		roleHead
		roleCoach
		roleTail
	)
	classifyNode := func(name string) carRole {
		nl := strings.ToLower(name)
		switch {
		case strings.HasPrefix(nl, "lead_"):
			return roleHead
		case strings.HasPrefix(nl, "coach_"):
			return roleCoach
		case strings.HasPrefix(nl, "rear_"):
			return roleTail
		default:
			return roleNone
		}
	}

	var roleInsts [4][]streetInstance
	var walk func(ni int, role carRole, invCar math3d.Mat4)
	walk = func(ni int, role carRole, invCar math3d.Mat4) {
		if ni < 0 || ni >= len(doc.Nodes) {
			return
		}
		n := doc.Nodes[ni]
		if r := classifyNode(n.Name); r != roleNone {
			if inv, ok := n.WorldMatrix.Inverse(); ok {
				role = r
				invCar = inv
			}
		}
		if role != roleNone && n.Mesh >= 0 && n.Mesh < len(doc.Meshes) {
			localWorld := invCar.Mul(n.WorldMatrix)
			roleInsts[role] = append(roleInsts[role], streetInstance{
				MeshID:     n.Mesh,
				DetailTier: 0,
				World:      localWorld,
			})
		}
		for _, ch := range n.Children {
			walk(ch, role, invCar)
		}
	}
	if len(doc.Scenes) > 0 {
		scIdx := doc.Scene
		if scIdx < 0 || scIdx >= len(doc.Scenes) {
			scIdx = 0
		}
		for _, root := range doc.Scenes[scIdx].Roots {
			walk(root, roleNone, math3d.Mat4Identity())
		}
	}
	if len(roleInsts[roleHead]) == 0 || len(roleInsts[roleCoach]) == 0 || len(roleInsts[roleTail]) == 0 {
		return
	}

	const (
		alongZ     = 124.0
		deckY      = 8.2
		railTopY   = 0.252
		expressAbs = 2.05
		sidingAbs  = 6.10
		standoff   = 96.0
		carPitch   = 18.6
		carCount   = 3
	)
	type metroTrack struct {
		offZ float64
		dir  float64
		atX  float64
	}
	tracks := []metroTrack{
		{offZ: sidingAbs, dir: -1, atX: 0},
		{offZ: -sidingAbs, dir: 1, atX: 0},
		{offZ: expressAbs, dir: 1, atX: standoff},
		{offZ: -expressAbs, dir: -1, atX: -standoff},
	}

	carY := float32(deckY + railTopY)
	for _, tr := range tracks {
		// Centerline runs along +X (tx=1, tz=0), lateral normal (tz, -tx) = (0, -1).
		z := float32(alongZ - tr.offZ)
		baseYaw := math.Pi * 0.5
		if tr.dir > 0 {
			baseYaw += math.Pi
		}
		for i := range carCount {
			step := float64(carCount-1)*0.5 - float64(i)
			x := float32(tr.atX + tr.dir*step*carPitch)
			role := roleCoach
			yaw := baseYaw
			if i == 0 {
				role = roleHead
			} else if i == carCount-1 {
				role = roleTail
				yaw += math.Pi
			}
			rot := math3d.QuatFromAxisAngle(math3d.Vec3{X: 0, Y: 1, Z: 0}, float32(yaw))
			world := math3d.TRS(math3d.Vec3{X: x, Y: carY, Z: z}, rot, math3d.Vec3{X: 1, Y: 1, Z: 1})
			appendVehicleInstances(out, meshBase, roleInsts[role], world)
		}
	}
}

// appendRoadTrafficVehicles loads the 4 clean CAD vehicle GLBs and places them
// along the promenade, NS avenues, and EW cross streets matching road-traffic.js.
func appendRoadTrafficVehicles(out *streetScene, dir string) {
	specs := []struct {
		key  string
		file string
	}{
		{"nbox", "honda_nbox_clean.glb"},
		{"r32", "nissan_r32_gtr_clean.glb"},
		{"fc3s", "mazda_rx7_fc3s_clean.glb"},
		{"century", "toyota_century_clean.glb"},
	}

	type carProto struct {
		meshBase  int
		baseInsts []streetInstance
	}
	protos := make(map[string]carProto, len(specs))
	for _, s := range specs {
		p := filepath.Join(dir, s.file)
		if _, err := os.Stat(p); err != nil {
			continue
		}
		tmp := &streetScene{}
		if err := appendGLB(tmp, p, math3d.Mat4Identity()); err != nil {
			continue
		}
		// Give headlamps and taillamps subtle emissive glow for dusk/night visibility.
		for mi := range tmp.Materials {
			nl := strings.ToLower(tmp.Materials[mi].Name)
			if nl == "headlamp" && tmp.Materials[mi].PBR.Emissive.LenSq() < 0.01 {
				tmp.Materials[mi].PBR.Emissive = math3d.Vec3{X: 0.95, Y: 0.88, Z: 0.70}
			} else if nl == "taillamp" && tmp.Materials[mi].PBR.Emissive.LenSq() < 0.01 {
				tmp.Materials[mi].PBR.Emissive = math3d.Vec3{X: 0.90, Y: 0.12, Z: 0.08}
			}
		}
		baseInsts := append([]streetInstance(nil), tmp.Instances...)
		tmp.Instances = nil
		meshBase := len(out.Meshes)
		appendSubScene(out, tmp)
		protos[s.key] = carProto{meshBase: meshBase, baseInsts: baseInsts}
	}
	if len(protos) == 0 {
		return
	}

	var pool []string
	if _, ok := protos["nbox"]; ok {
		pool = append(pool, "nbox", "nbox", "nbox")
	}
	if _, ok := protos["r32"]; ok {
		pool = append(pool, "r32", "r32")
	}
	if _, ok := protos["fc3s"]; ok {
		pool = append(pool, "fc3s", "fc3s")
	}
	if _, ok := protos["century"]; ok {
		pool = append(pool, "century")
	}
	if len(pool) == 0 {
		return
	}

	type laneSpec struct {
		kind       string
		baseCoord  float64
		dir        float64
		sMin, sMax float64
		laneOffset float64
		yOffset    float64
		count      int
	}
	lanes := []laneSpec{
		{kind: "promenade", baseCoord: 0, dir: 1, sMin: 150, sMax: 582, laneOffset: 2.15, yOffset: 0.105, count: 4},
		{kind: "promenade", baseCoord: 0, dir: -1, sMin: 150, sMax: 582, laneOffset: 2.15, yOffset: 0.105, count: 4},
	}
	for _, ax := range []float64{-182, 182} {
		lanes = append(lanes,
			laneSpec{kind: "ns", baseCoord: ax, dir: 1, sMin: 70, sMax: 530, laneOffset: 1.9, yOffset: 0.10, count: 2},
			laneSpec{kind: "ns", baseCoord: ax, dir: -1, sMin: 70, sMax: 530, laneOffset: 1.9, yOffset: 0.10, count: 2},
		)
	}
	for _, az := range []float64{232, 324, 436} {
		lanes = append(lanes,
			laneSpec{kind: "ew", baseCoord: az, dir: 1, sMin: -200, sMax: 200, laneOffset: 1.9, yOffset: 0.096, count: 2},
			laneSpec{kind: "ew", baseCoord: az, dir: -1, sMin: -200, sMax: 200, laneOffset: 1.9, yOffset: 0.096, count: 2},
		)
	}

	rngState := uint32(1337 + 911)
	nextRnd := func() float64 {
		rngState = rngState*1664525 + 1013904223
		return float64(rngState) / 4294967296.0
	}

	for _, lane := range lanes {
		span := lane.sMax - lane.sMin
		for i := range lane.count {
			modelKey := pool[int(nextRnd()*float64(len(pool)))]
			proto, ok := protos[modelKey]
			if !ok {
				continue
			}
			s := lane.sMin + ((float64(i)+0.18+nextRnd()*0.55)/float64(lane.count))*span
			if s < lane.sMin+1 {
				s = lane.sMin + 1
			} else if s > lane.sMax-1 {
				s = lane.sMax - 1
			}

			var x, z, tx, tz, yaw float64
			switch lane.kind {
			case "promenade":
				z = s
				x = suzuranPromenadeCenterX(z)
				roadYaw := suzuranPromenadeYaw(z)
				tx, tz = math.Sin(roadYaw), math.Cos(roadYaw)
				yaw = roadYaw
				if lane.dir < 0 {
					yaw += math.Pi
				}
			case "ns":
				z = s
				x = suzuranSecondaryAvenueX(lane.baseCoord, z)
				roadYaw := suzuranSecondaryAvenueYaw(lane.baseCoord, z)
				tx, tz = math.Sin(roadYaw), math.Cos(roadYaw)
				yaw = roadYaw
				if lane.dir < 0 {
					yaw += math.Pi
				}
			case "ew":
				x = s
				z = suzuranEwAvenueZ(lane.baseCoord, x)
				roadAngle := suzuranEwAvenueAngle(lane.baseCoord, x)
				tx, tz = math.Cos(roadAngle), math.Sin(roadAngle)
				if lane.dir > 0 {
					yaw = math.Pi*0.5 - roadAngle
				} else {
					yaw = -math.Pi*0.5 - roadAngle
				}
			}

			off := lane.dir * lane.laneOffset
			cx := x + off*tz
			cz := z - off*tx
			cy := suzuranTerrainHeightAt(cx, cz) + lane.yOffset

			fx, fz := math.Sin(yaw), math.Cos(yaw)
			rx, rz := math.Cos(yaw), -math.Sin(yaw)
			const d = 1.1
			dhF := suzuranTerrainHeightAt(cx+fx*d, cz+fz*d) - suzuranTerrainHeightAt(cx-fx*d, cz-fz*d)
			dhR := suzuranTerrainHeightAt(cx+rx*d, cz+rz*d) - suzuranTerrainHeightAt(cx-rx*d, cz-rz*d)
			pitch := -math.Atan2(dhF, 2*d)
			roll := math.Atan2(dhR, 2*d)

			qYaw := math3d.QuatFromAxisAngle(math3d.Vec3{X: 0, Y: 1, Z: 0}, float32(yaw))
			qPitch := math3d.QuatFromAxisAngle(math3d.Vec3{X: 1, Y: 0, Z: 0}, float32(pitch))
			qRoll := math3d.QuatFromAxisAngle(math3d.Vec3{X: 0, Y: 0, Z: 1}, float32(roll))
			rot := qYaw.Mul(qPitch).Mul(qRoll)
			world := math3d.TRS(
				math3d.Vec3{X: float32(cx), Y: float32(cy), Z: float32(cz)},
				rot,
				math3d.Vec3{X: 1, Y: 1, Z: 1},
			)
			appendVehicleInstances(out, proto.meshBase, proto.baseInsts, world)
		}
	}
}

func suzuranPromenadeYaw(z float64) float64 {
	if z <= 136.25 {
		return 0
	}
	const eps = 0.5
	return math.Atan2((suzuranPromenadeCenterX(z+eps)-suzuranPromenadeCenterX(z-eps))/(2*eps), 1)
}

func suzuranSecondaryAvenueX(baseX, z float64) float64 {
	const toeZ = 136.0
	const endZ = 598.0
	absX := math.Abs(baseX)
	sign := 1.0
	if baseX < 0 {
		sign = -1.0
	}
	phase := baseX*0.011 + 0.55
	if baseX >= 0 {
		phase = baseX*0.011 - 0.35
	}
	hillBlend := walkSmoothstep(toeZ-28, toeZ+88, z)
	uLow := walkClamp01((z - (-716)) / (toeZ - (-716)))
	lowS := -math.Sin(uLow*math.Pi*2.0+phase*0.5)*0.78 + math.Sin(uLow*math.Pi*1.0+phase)*0.22
	lowAmp := 22.0
	lowBias := 0.0
	if absX < 250 {
		lowAmp = 7.2
	} else if absX < 520 {
		lowAmp = 6.2
		lowBias = sign * 3.0
	}
	u := walkClamp01((z - toeZ) / (endZ - toeZ))
	env := walkSmoothstep(0.0, 0.12, u) * (1.0 - 0.12*walkSmoothstep(0.88, 1.0, u))
	hillS := -math.Sin(u*math.Pi*1.85+phase*0.45)*(1.0-0.16*u) + 0.24*math.Sin(u*math.Pi*0.95-phase*0.4)
	hillAmp := 26.0
	promCoupling := 0.12
	if absX < 250 {
		hillAmp = 21.0
		promCoupling = 0.35
	} else if absX < 520 {
		hillAmp = 24.0
		promCoupling = 0.22
	}
	lowOff := lowBias + lowAmp*lowS
	hillOff := env*hillAmp*hillS + suzuranPromenadeCenterX(z)*promCoupling
	return baseX + lowOff*(1.0-hillBlend) + hillOff*hillBlend
}

func suzuranSecondaryAvenueYaw(baseX, z float64) float64 {
	const eps = 0.5
	return math.Atan2((suzuranSecondaryAvenueX(baseX, z+eps)-suzuranSecondaryAvenueX(baseX, z-eps))/(2*eps), 1)
}

func suzuranEwAvenueZ(baseZ, x float64) float64 {
	u := walkClamp01((x + 604) / 1208)
	drift := math.Mod(baseZ, 197) * 0.0022
	sCurve := -math.Sin(u*math.Pi*2.05+drift)*0.82 + math.Sin(u*math.Pi*3.6-drift*1.4)*0.18
	if baseZ > 180 {
		amp := 19.5
		if baseZ >= 580 {
			amp = 15.5
		}
		return baseZ + amp*sCurve
	}
	if baseZ >= 136 {
		return baseZ + 4.0 + 5.2*sCurve
	}
	return baseZ + 10.0*sCurve
}

func suzuranEwAvenueAngle(baseZ, x float64) float64 {
	const eps = 0.5
	return math.Atan2((suzuranEwAvenueZ(baseZ, x+eps)-suzuranEwAvenueZ(baseZ, x-eps))/(2*eps), 1)
}

func suzuranTerrainHeightAt(x, z float64) float64 {
	const toeZ = 136.0
	const crestZ = 588.0
	const peakY = 54.0
	if z <= toeZ {
		return 0
	}
	var hz float64
	if z <= crestZ {
		u := walkClamp01((z - toeZ) / (crestZ - toeZ))
		s := u * u * (3 - 2*u)
		profile := 0.66*math.Pow(u, 1.80) + 0.34*s
		toe := walkSmoothstep(0.0, 0.08, u)
		hz = peakY * profile * (0.20 + 0.80*toe)
	} else {
		crestSpan := math.Max(crestZ+172.0, 760.0)
		crest := 2.4 * walkSmoothstep(crestZ, crestSpan, z)
		southFade := 1.0 - walkSmoothstep(math.Max(1020.0, crestSpan+260.0), 2150.0, z)
		hz = (peakY + crest) * southFade
	}
	absX := math.Abs(x)
	envX := 1.0 - walkSmoothstep(575.0, 1380.0, absX)
	if hz <= 1e-5 || envX <= 1e-5 {
		return 0
	}
	dProm := math.Abs(x - suzuranPromenadeCenterX(z))
	bench := walkSmoothstep(20.0, 48.0, dProm)
	flankFade := 1.0 - walkSmoothstep(610.0, 960.0, absX)
	zRamp := walkSmoothstep(toeZ, toeZ+92.0, z)
	undul := bench * flankFade * zRamp * (2.2*math.Cos(x*0.0052) + 1.25*math.Sin(x*0.0125+z*0.0075))
	return math.Max(0, (hz+undul)*envX)
}

var _ = fmt.Sprintf
