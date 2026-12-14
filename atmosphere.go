package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/nsgo-dev/game/pkg/math3d"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/gpu"
)

// Localized Chinese labels for DefaultAtmospherePresets().
var timePresets = []AtmospherePreset{
	{ID: "dawn", Label: "朝霞", Hour: 6.15},
	{ID: "day", Label: "白天", Hour: 12.0},
	{ID: "dusk", Label: "晚霞", Hour: 17.5},
	{ID: "blue", Label: "蓝调", Hour: 18.75},
	{ID: "night", Label: "深夜", Hour: 22.5},
}

func formatHour(hour float64) string {
	h := math.Mod(math.Mod(hour, 24.0)+24.0, 24.0)
	hh := int(math.Floor(h))
	mm := int(math.Floor((h - float64(hh)) * 60.0))
	return fmt.Sprintf("%02d:%02d", hh, mm)
}

func phaseLabel(hour float64) string {
	h := math.Mod(math.Mod(hour, 24.0)+24.0, 24.0)
	switch {
	case h >= 5.0 && h < 7.3:
		return "朝霞"
	case h >= 7.3 && h < 16.5:
		return "白天"
	case h >= 16.5 && h < 18.25:
		return "晚霞"
	case h >= 18.25 && h < 19.65:
		return "蓝调"
	default:
		return "深夜"
	}
}

// 24-hour grouped skyscraper lighting schedules for The Stack's 64 circuits
// (ported 1:1 from blender-works/streets/web/atmosphere.js).
type stackCurvePt struct {
	hour float64
	val  float64
}

var (
	stackOfficeCurve = []stackCurvePt{
		{0.0, 0.16}, {4.5, 0.12}, {6.3, 0.0}, {16.6, 0.0}, {17.5, 0.40},
		{18.75, 0.63}, {20.5, 0.48}, {22.5, 0.36}, {23.5, 0.20}, {24.0, 0.16},
	}
	stackApartmentCurve = []stackCurvePt{
		{0.0, 0.20}, {2.0, 0.12}, {5.25, 0.15}, {6.35, 0.0}, {16.65, 0.0},
		{17.5, 0.30}, {18.0, 0.42}, {18.75, 0.52}, {21.0, 0.56}, {22.5, 0.44}, {23.5, 0.28}, {24.0, 0.20},
	}
	stackMallCurve = []stackCurvePt{
		{0.0, 0.20}, {5.25, 0.15}, {6.35, 0.0}, {16.6, 0.0}, {17.5, 0.62}, {18.0, 0.85},
		{18.75, 1.0}, {22.0, 1.0}, {22.5, 0.85}, {23.5, 0.25}, {24.0, 0.20},
	}
	stackGardenCurve = []stackCurvePt{
		{0.0, 1.0}, {5.4, 1.0}, {6.45, 0.0}, {16.55, 0.0}, {17.5, 0.82}, {18.0, 1.0}, {24.0, 1.0},
	}
	stackVoidCurve = []stackCurvePt{
		{0.0, 0.95}, {5.5, 0.90}, {6.15, 0.42}, {6.65, 0.0}, {16.45, 0.0}, {17.5, 0.88}, {18.1, 1.0}, {24.0, 0.95},
	}
)

func sampleStackCurve(curve []stackCurvePt, hour float64) float64 {
	h := math.Mod(math.Mod(hour, 24.0)+24.0, 24.0)
	for i := 0; i < len(curve)-1; i++ {
		if h >= curve[i].hour && h <= curve[i+1].hour {
			span := curve[i+1].hour - curve[i].hour
			if span < 1e-6 {
				span = 1e-6
			}
			t := (h - curve[i].hour) / span
			return curve[i].val + (curve[i+1].val-curve[i].val)*t
		}
	}
	return curve[0].val
}

// emissiveMatInfo mirrors streets/web/atmosphere.js:classifyEmissiveMaterial:
// Canonical naming: Emissive_<Baked|Realtime>_<Warm|Daylight|Cool>[_<Office|Apt|Mall|Podium|Garden|Arcade>][_G<NN>][_Web|_glTF]
// plus legacy Stack_*, CeilingLight_*, and PodiumCeilingLight_* aliases.
type emissiveMatInfo struct {
	mode     string      // "baked" or "realtime"
	temp     string      // "warm", "daylight", "cool"
	schedule string      // "office", "apartment", "mall", "garden"
	group    int         // >= 0 when grouped (_G<NN>), -1 when ungrouped
	isPodium bool        // role == "mall" || role == "podium"
	isArcade bool        // role == "arcade"
	peak     float64     // peak emissive intensity multiplier
	color    math3d.Vec3 // linear RGB temperature color
}

func emissiveTempLinearColor(temp string) math3d.Vec3 {
	switch temp {
	case "daylight":
		return atmoParseHexLinear("#dbeafe")
	case "cool":
		return atmoParseHexLinear("#eef6ff")
	default:
		return atmoParseHexLinear("#ffb969")
	}
}

func classifyEmissiveMaterial(matName string) (emissiveMatInfo, bool) {
	if matName == "" {
		return emissiveMatInfo{}, false
	}
	parts := strings.Split(matName, "_")
	if len(parts) >= 3 && strings.EqualFold(parts[0], "Emissive") {
		mode := strings.ToLower(parts[1])
		temp := strings.ToLower(parts[2])
		if (mode == "baked" || mode == "realtime") && (temp == "warm" || temp == "daylight" || temp == "cool") {
			var role string
			group := -1
			idx := 3
			if idx < len(parts) {
				cand := strings.ToLower(parts[idx])
				switch cand {
				case "office", "apt", "mall", "podium", "garden", "arcade":
					role = cand
					idx++
				}
			}
			if idx < len(parts) && len(parts[idx]) >= 2 && (parts[idx][0] == 'G' || parts[idx][0] == 'g') {
				if g, ok := parseTrailingGroupDigits(parts[idx][1:]); ok {
					group = g
				}
			}
			isPodium := role == "mall" || role == "podium"
			isArcade := role == "arcade"
			schedule := "garden"
			switch {
			case isPodium:
				schedule = "mall"
			case role == "office":
				schedule = "office"
			case role == "apt":
				schedule = "apartment"
			case group >= 0:
				if temp == "daylight" {
					schedule = "office"
				} else {
					schedule = "apartment"
				}
			case mode == "baked":
				schedule = "mall"
			}
			peak := 2.5
			if mode == "realtime" {
				peak = 3.2
			} else if isPodium {
				peak = 2.2
			} else if temp == "warm" {
				peak = 2.7
			}
			return emissiveMatInfo{
				mode:     mode,
				temp:     temp,
				schedule: schedule,
				group:    group,
				isPodium: isPodium,
				isArcade: isArcade,
				peak:     peak,
				color:    emissiveTempLinearColor(temp),
			}, true
		}
	}

	// Legacy aliases (The Stack & Highrise House) mapped into the unified two-mode schema.
	if strings.HasPrefix(matName, "Stack_Light_Daylight_G") {
		if g, ok := parseTrailingGroupDigits(strings.TrimPrefix(matName, "Stack_Light_Daylight_G")); ok {
			return emissiveMatInfo{mode: "baked", temp: "daylight", schedule: "office", group: g, peak: 2.4, color: emissiveTempLinearColor("daylight")}, true
		}
	}
	if strings.HasPrefix(matName, "Stack_Light_Warm_G") {
		if g, ok := parseTrailingGroupDigits(strings.TrimPrefix(matName, "Stack_Light_Warm_G")); ok {
			return emissiveMatInfo{mode: "baked", temp: "warm", schedule: "apartment", group: g, peak: 2.7, color: emissiveTempLinearColor("warm")}, true
		}
	}
	if strings.HasPrefix(matName, "Stack_Mall_Glow") {
		return emissiveMatInfo{mode: "baked", temp: "daylight", schedule: "mall", group: -1, isPodium: true, peak: 2.0, color: emissiveTempLinearColor("daylight")}, true
	}
	if strings.HasPrefix(matName, "Stack_Light_Warm") {
		return emissiveMatInfo{mode: "realtime", temp: "warm", schedule: "garden", group: -1, peak: 3.2, color: emissiveTempLinearColor("warm")}, true
	}
	if strings.HasPrefix(matName, "CeilingLight_Daylight_G") {
		if g, ok := parseTrailingGroupDigits(strings.TrimPrefix(matName, "CeilingLight_Daylight_G")); ok {
			return emissiveMatInfo{mode: "baked", temp: "daylight", schedule: "apartment", group: g, peak: 2.5, color: emissiveTempLinearColor("daylight")}, true
		}
	}
	if strings.HasPrefix(matName, "CeilingLight_Warm_G") {
		if g, ok := parseTrailingGroupDigits(strings.TrimPrefix(matName, "CeilingLight_Warm_G")); ok {
			return emissiveMatInfo{mode: "baked", temp: "warm", schedule: "apartment", group: g, peak: 2.7, color: emissiveTempLinearColor("warm")}, true
		}
	}
	if strings.HasPrefix(matName, "PodiumCeilingLight_") {
		temp := "warm"
		if strings.Contains(strings.ToLower(matName), "cool") {
			temp = "cool"
		}
		return emissiveMatInfo{mode: "baked", temp: temp, schedule: "mall", group: -1, isPodium: true, peak: 2.2, color: emissiveTempLinearColor(temp)}, true
	}
	return emissiveMatInfo{}, false
}

func isBakedEmissiveMaterial(matName string) bool {
	info, ok := classifyEmissiveMaterial(matName)
	return ok && info.mode == "baked"
}

func isRealtimeEmissiveMaterial(matName string) bool {
	info, ok := classifyEmissiveMaterial(matName)
	return ok && info.mode == "realtime"
}

func isStackGroupedLight(matName string) bool {
	if matName == "Stack_Ceiling_Slab" || strings.HasPrefix(matName, "Stack_Void_Portal") {
		return true
	}
	_, ok := classifyEmissiveMaterial(matName)
	return ok
}

func parseTrailingGroupDigits(s string) (int, bool) {
	if len(s) == 0 {
		return 0, false
	}
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0, false
	}
	g, err := strconv.Atoi(s[:end])
	return g, err == nil
}

// stackLampIntensity evaluates the 24h emissive intensity for any unified Emissive_<Baked|Realtime>_*
// or legacy Stack / Highrise fixture at hour (ported 1:1 from streets/web/atmosphere.js:emissiveLampIntensity).
func stackLampIntensity(matName string, hour, sunUpFactor float64) (float64, bool) {
	if strings.HasPrefix(matName, "Stack_Void_Portal") {
		return sampleStackCurve(stackVoidCurve, hour) * 0.62, true
	}
	if matName == "Stack_Ceiling_Slab" {
		// Passive matte ceiling slab; continuous daylight/twilight sky-bounce is evaluated analytically in WGSL.
		return 0, true
	}
	info, ok := classifyEmissiveMaterial(matName)
	if !ok {
		return 0, false
	}
	if info.group >= 0 {
		g := info.group
		isWarm := info.temp == "warm"
		var rank, bright float64
		if isWarm {
			rank = float64((g*23+11)%32) / 32.0
			bright = 0.70 + 0.60*(float64((g*17+5)%32)/31.0)
		} else {
			rank = float64((g*19+7)%32) / 32.0
			bright = 0.72 + 0.56*(float64((g*13+3)%32)/31.0)
		}
		curve := stackApartmentCurve
		if info.schedule == "office" {
			curve = stackOfficeCurve
		}
		occ := sampleStackCurve(curve, hour)
		if occ <= 0.001 {
			return 0, true
		}
		return atmoSmoothstep(rank-0.015, rank+0.015, occ) * info.peak * bright, true
	}
	if info.schedule == "mall" {
		return sampleStackCurve(stackMallCurve, hour) * info.peak, true
	}
	return sampleStackCurve(stackGardenCurve, hour) * info.peak, true
}

const (
	stackYSliceCount     = 64
	maxStackSliceIndices = 3072 // packed into 768 vec4<u32>
	maxStackPerSlice     = 48   // 64 * 48 = 3072 max index slots (zero slice starvation)
	maxStackGPULights    = 768

	// StackLightUniformSize is the exact 16-byte-aligned size of StackLightUniform in WGSL (63,536 bytes < 64 KB).
	StackLightUniformSize = 48 + stackYSliceCount*16 + stackYSliceCount*16 + (maxStackSliceIndices/4)*16 + maxStackGPULights*64

	stackOffSliceEnv  = 48
	stackOffSliceMeta = stackOffSliceEnv + stackYSliceCount*16
	stackOffLightIdx  = stackOffSliceMeta + stackYSliceCount*16
	stackOffLights    = stackOffLightIdx + (maxStackSliceIndices/4)*16
)

const (
	stackKindOffice    uint8 = 0
	stackKindApartment uint8 = 1
	stackKindMall      uint8 = 2
	stackKindGarden    uint8 = 3
	stackKindVoid      uint8 = 4
)

type stackLightCluster struct {
	matName    string
	kind       uint8
	color      math3d.Vec3
	center     math3d.Vec3
	emitMinX   float32
	emitMaxX   float32
	emitMinZ   float32
	emitMaxZ   float32
	emitY      float32
	yFloor     float32
	yCeil      float32
	ySoft      float32
	roomPadXZ  float32
	areaWeight float32
}

// stackLightSystem manages slab-bounded 3D rectangular area lights extracted from The Stack's
// office, apartment, mall atrium, and sky-garden lighting circuits, plus per-floor envelopes.
type stackLightSystem struct {
	buf         *gpu.Buffer
	built       bool
	boundsMin   math3d.Vec3
	boundsMax   math3d.Vec3
	sliceBaseY  float32
	invSliceH   float32
	sliceEnv    [stackYSliceCount][4]float32
	sliceHasEnv [stackYSliceCount]bool
	clusters    []stackLightCluster
	activeCount int
	scratch     [StackLightUniformSize]byte
}

func NewStackLightSystem(cx *core.Scope, dev *gpu.Device) (*stackLightSystem, error) {
	if dev == nil {
		return nil, gpu.Error{Code: gpu.ErrDeviceLost, Message: "stack_lights: nil device"}
	}
	buf, err := dev.CreateBuffer(cx, gpu.BufferDesc{
		Label:    "street.stack_lights.uniform",
		Usage:    gpu.UsageUniform,
		Size:     StackLightUniformSize,
		Retained: true,
	})
	if err != nil {
		return nil, fmt.Errorf("create stack light uniform buffer: %w", err)
	}
	sys := &stackLightSystem{buf: buf}
	dev.WriteBuffer(buf, 0, sys.scratch[:])
	return sys, nil
}

func (s *stackLightSystem) Buffer() *gpu.Buffer {
	if s == nil {
		return nil
	}
	return s.buf
}

func (s *stackLightSystem) ClusterCount() int {
	if s == nil {
		return 0
	}
	return len(s.clusters)
}

func (s *stackLightSystem) ActiveCount() int {
	if s == nil {
		return 0
	}
	return s.activeCount
}

func stackCircuitColor(matName string, fallback math3d.Vec3) (math3d.Vec3, uint8) {
	if info, ok := classifyEmissiveMaterial(matName); ok {
		var kind uint8 = stackKindMall
		switch info.schedule {
		case "office":
			kind = stackKindOffice
		case "apartment":
			kind = stackKindApartment
		case "garden":
			kind = stackKindGarden
		}
		if info.group >= 0 {
			g := info.group
			if info.temp == "warm" {
				t := float32((g*13+7)%16) / 15.0
				return math3d.Vec3{X: 1.00, Y: 0.78 + 0.09*t, Z: 0.56 + 0.12*t}, kind
			}
			t := float32((g*11+5)%16) / 15.0
			return math3d.Vec3{X: 0.96 - 0.07*t, Y: 0.97 - 0.01*t, Z: 1.00}, kind
		}
		if info.isPodium && info.temp == "daylight" {
			return math3d.Vec3{X: 1.00, Y: 0.84, Z: 0.64}, kind
		}
		maxC := max(info.color.X, max(info.color.Y, info.color.Z))
		if maxC > 1e-4 {
			return info.color.Scale(1.0 / maxC), kind
		}
		return math3d.Vec3{X: 1.00, Y: 0.80, Z: 0.58}, kind
	}
	maxC := max(fallback.X, max(fallback.Y, fallback.Z))
	if maxC > 1e-4 {
		return fallback.Scale(1.0 / maxC), stackKindMall
	}
	return math3d.Vec3{X: 1.00, Y: 0.78, Z: 0.50}, stackKindMall
}

func (s *stackLightSystem) BuildFromScene(sc *streetScene) {
	if s == nil || sc == nil || sc.TowerInstStart >= len(sc.Instances) {
		return
	}
	towerEnd := sc.TowerInstEnd
	if towerEnd == 0 && sc.HighriseInstStart > sc.TowerInstStart {
		towerEnd = sc.HighriseInstStart
	} else if towerEnd == 0 && sc.HighriseInstEnd == 0 {
		towerEnd = len(sc.Instances)
	}
	if towerEnd <= sc.TowerInstStart || towerEnd > len(sc.Instances) {
		return
	}
	towerInsts := sc.Instances[sc.TowerInstStart:towerEnd]
	if len(towerInsts) == 0 {
		return
	}

	elevMin := math3d.Vec3{X: math.MaxFloat32, Y: math.MaxFloat32, Z: math.MaxFloat32}
	elevMax := math3d.Vec3{X: -math.MaxFloat32, Y: -math.MaxFloat32, Z: -math.MaxFloat32}
	hasElev := false
	minGroundY := float32(math.MaxFloat32)

	for _, inst := range towerInsts {
		if inst.WorldMin.Y < minGroundY {
			minGroundY = inst.WorldMin.Y
		}
		if inst.MeshID < 0 || inst.MeshID >= len(sc.Meshes) {
			continue
		}
		sm := sc.Meshes[inst.MeshID]
		for _, p := range sm.Primitives {
			if p.MaterialID >= 0 && p.MaterialID < len(sc.Materials) {
				nl := strings.ToLower(sc.Materials[p.MaterialID].Name)
				if strings.Contains(nl, "halo") || strings.Contains(nl, "ground") || strings.Contains(nl, "plaza") {
					continue
				}
			}
			wmin, wmax := transformAABB(inst.World, p.LocalMin, p.LocalMax)
			if wmax.Y <= 3.0 {
				continue
			}
			hasElev = true
			if wmin.X < elevMin.X {
				elevMin.X = wmin.X
			}
			if wmin.Y < elevMin.Y {
				elevMin.Y = wmin.Y
			}
			if wmin.Z < elevMin.Z {
				elevMin.Z = wmin.Z
			}
			if wmax.X > elevMax.X {
				elevMax.X = wmax.X
			}
			if wmax.Y > elevMax.Y {
				elevMax.Y = wmax.Y
			}
			if wmax.Z > elevMax.Z {
				elevMax.Z = wmax.Z
			}
		}
	}
	if !hasElev {
		return
	}
	if minGroundY == math.MaxFloat32 || minGroundY > elevMin.Y {
		minGroundY = 0.0
	}

	coreMinX := elevMin.X - 6.0
	coreMaxX := elevMax.X + 6.0
	coreMinZ := elevMin.Z - 6.0
	coreMaxZ := elevMax.Z + 6.0

	s.sliceBaseY = minGroundY - 0.5
	totalHeight := (elevMax.Y + 2.0) - s.sliceBaseY
	if totalHeight < 16.0 {
		totalHeight = 16.0
	}
	s.invSliceH = float32(stackYSliceCount) / totalHeight

	for i := range stackYSliceCount {
		s.sliceEnv[i] = [4]float32{math.MaxFloat32, -math.MaxFloat32, math.MaxFloat32, -math.MaxFloat32}
		s.sliceHasEnv[i] = false
	}

	const slabBinH = 0.25
	slabAreaBins := make(map[int]float64, 512)

	type rawEmitTri struct {
		cx, cy, cz float32
		minP, maxP math3d.Vec3
		area       float32
	}
	type emitBucket struct {
		matName string
		baseCol math3d.Vec3
		tris    []rawEmitTri
	}
	emitByMat := make(map[int]*emitBucket, 72)

	for _, inst := range towerInsts {
		if inst.MeshID < 0 || inst.MeshID >= len(sc.Meshes) {
			continue
		}
		sm := sc.Meshes[inst.MeshID]
		for _, p := range sm.Primitives {
			var mat streetMaterial
			if p.MaterialID >= 0 && p.MaterialID < len(sc.Materials) {
				mat = sc.Materials[p.MaterialID]
			}
			matName := mat.Name
			nl := strings.ToLower(matName)

			// Only Baked interior emitters feed The Stack's pre-grouped interior room/mall slab grid;
			// Emissive_Realtime_* fixtures (e.g. sky-garden streetlamps) are routed to real 3D point lights.
			isLightGeom := matName != "Stack_Ceiling_Slab" && !isRealtimeEmissiveMaterial(matName) &&
				(isBakedEmissiveMaterial(matName) ||
					(!strings.Contains(nl, "window") && !strings.Contains(nl, "glass") &&
						(mat.PBR.Emissive.LenSq() > 0.02 || mat.EmissiveTexIdx >= 0)))

			isFoliageOrProp := strings.Contains(nl, "foliage") || strings.Contains(nl, "leaf") ||
				strings.Contains(nl, "tree") || strings.Contains(nl, "shrub") ||
				strings.Contains(nl, "hedge") || strings.Contains(nl, "flower")

			pos := p.Mesh.Positions
			idx := p.Mesh.Indices
			if len(pos) < 3 {
				continue
			}
			triCount := len(idx) / 3
			if len(idx) == 0 {
				triCount = len(pos) / 3
			}

			var eb *emitBucket
			if isLightGeom {
				eb = emitByMat[p.MaterialID]
				if eb == nil {
					eb = &emitBucket{
						matName: matName,
						baseCol: mat.PBR.Emissive,
					}
					if eb.baseCol.LenSq() < 1e-5 {
						eb.baseCol = mat.PBR.BaseColor
					}
					emitByMat[p.MaterialID] = eb
				}
			}

			for t := range triCount {
				var i0, i1, i2 uint32
				if len(idx) > 0 {
					i0, i1, i2 = idx[t*3], idx[t*3+1], idx[t*3+2]
				} else {
					i0, i1, i2 = uint32(t*3), uint32(t*3+1), uint32(t*3+2)
				}
				if int(i0) >= len(pos) || int(i1) >= len(pos) || int(i2) >= len(pos) {
					continue
				}
				wp0 := inst.World.TransformPoint(pos[i0])
				wp1 := inst.World.TransformPoint(pos[i1])
				wp2 := inst.World.TransformPoint(pos[i2])

				tmin := math3d.Vec3{
					X: min(wp0.X, min(wp1.X, wp2.X)),
					Y: min(wp0.Y, min(wp1.Y, wp2.Y)),
					Z: min(wp0.Z, min(wp1.Z, wp2.Z)),
				}
				tmax := math3d.Vec3{
					X: max(wp0.X, max(wp1.X, wp2.X)),
					Y: max(wp0.Y, max(wp1.Y, wp2.Y)),
					Z: max(wp0.Z, max(wp1.Z, wp2.Z)),
				}

				cross := wp1.Sub(wp0).Cross(wp2.Sub(wp0))
				area2 := cross.Len()

				if eb != nil {
					if area2 > 1e-5 {
						eb.tris = append(eb.tris, rawEmitTri{
							cx:   (wp0.X + wp1.X + wp2.X) * (1.0 / 3.0),
							cy:   (wp0.Y + wp1.Y + wp2.Y) * (1.0 / 3.0),
							cz:   (wp0.Z + wp1.Z + wp2.Z) * (1.0 / 3.0),
							minP: tmin,
							maxP: tmax,
							area: area2 * 0.5,
						})
					}
					continue
				}

				if isFoliageOrProp || area2 < 0.25 {
					continue
				}
				if tmax.Y <= 2.6 && (tmin.X < coreMinX || tmax.X > coreMaxX || tmin.Z < coreMinZ || tmax.Z > coreMaxZ) {
					continue
				}
				cxMin := max(tmin.X, coreMinX)
				cxMax := min(tmax.X, coreMaxX)
				czMin := max(tmin.Z, coreMinZ)
				czMax := min(tmax.Z, coreMaxZ)
				if cxMax > cxMin && czMax > czMin {
					s0 := int(math.Floor(float64((tmin.Y - s.sliceBaseY) * s.invSliceH)))
					s1 := int(math.Floor(float64((tmax.Y - s.sliceBaseY) * s.invSliceH)))
					if s0 < 0 {
						s0 = 0
					}
					if s1 >= stackYSliceCount {
						s1 = stackYSliceCount - 1
					}
					for si := s0; si <= s1; si++ {
						env := &s.sliceEnv[si]
						if cxMin < env[0] {
							env[0] = cxMin
						}
						if cxMax > env[1] {
							env[1] = cxMax
						}
						if czMin < env[2] {
							env[2] = czMin
						}
						if czMax > env[3] {
							env[3] = czMax
						}
						s.sliceHasEnv[si] = true
					}
				}

				if tmax.Y > 1.2 && area2 >= 2.0 && math.Abs(float64(cross.Y)) > 0.90*float64(area2) {
					cy := float64(wp0.Y+wp1.Y+wp2.Y) / 3.0
					yb := int(math.Round(cy / slabBinH))
					slabAreaBins[yb] += float64(area2) * 0.5
				}
			}
		}
	}

	type slabCand struct {
		y    float32
		area float64
	}
	var rawSlabs []slabCand
	for yb, area := range slabAreaBins {
		if area >= 24.0 {
			rawSlabs = append(rawSlabs, slabCand{y: float32(float64(yb) * slabBinH), area: area})
		}
	}
	sort.Slice(rawSlabs, func(i, j int) bool { return rawSlabs[i].y < rawSlabs[j].y })
	var slabYs []float32
	for _, scd := range rawSlabs {
		if len(slabYs) == 0 || scd.y-slabYs[len(slabYs)-1] > 0.65 {
			slabYs = append(slabYs, scd.y)
		} else if scd.area > 80.0 {
			slabYs[len(slabYs)-1] = (slabYs[len(slabYs)-1] + scd.y) * 0.5
		}
	}

	if !s.sliceHasEnv[0] && s.sliceHasEnv[1] {
		s.sliceEnv[0] = s.sliceEnv[1]
		s.sliceHasEnv[0] = true
	}

	matIDs := make([]int, 0, len(emitByMat))
	for mid := range emitByMat {
		matIDs = append(matIDs, mid)
	}
	sort.Ints(matIDs)

	buildClusters := func(cellScale float32) []stackLightCluster {
		var out []stackLightCluster
		for _, mid := range matIDs {
			eb := emitByMat[mid]
			if len(eb.tris) == 0 {
				continue
			}
			col, kind := stackCircuitColor(eb.matName, eb.baseCol)

			yGap := float32(1.35)
			baseCellXZ := float32(10.5)
			switch kind {
			case stackKindApartment:
				baseCellXZ = 9.5
			case stackKindMall:
				yGap = 2.2
				baseCellXZ = 13.0
			case stackKindGarden:
				yGap = 2.4
				baseCellXZ = 12.5
			}
			cellXZ := baseCellXZ * cellScale
			invCell := 1.0 / float64(cellXZ)

			tris := make([]rawEmitTri, len(eb.tris))
			copy(tris, eb.tris)
			sort.Slice(tris, func(i, j int) bool { return tris[i].cy < tris[j].cy })

			storyStart := 0
			for storyStart < len(tris) {
				storyEnd := storyStart + 1
				for storyEnd < len(tris) && tris[storyEnd].cy-tris[storyEnd-1].cy <= yGap {
					storyEnd++
				}
				storyTris := tris[storyStart:storyEnd]
				storyStart = storyEnd

				type xzKey struct{ gx, gz int32 }
				type cellAcc struct {
					minP math3d.Vec3
					maxP math3d.Vec3
					area float32
					sumX float64
					sumY float64
					sumZ float64
					wSum float64
				}
				cells := make(map[xzKey]*cellAcc, 8)
				var keys []xzKey
				for _, tr := range storyTris {
					k := xzKey{
						gx: int32(math.Floor(float64(tr.cx) * invCell)),
						gz: int32(math.Floor(float64(tr.cz) * invCell)),
					}
					ca := cells[k]
					if ca == nil {
						ca = &cellAcc{minP: tr.minP, maxP: tr.maxP}
						cells[k] = ca
						keys = append(keys, k)
					} else {
						if tr.minP.X < ca.minP.X {
							ca.minP.X = tr.minP.X
						}
						if tr.minP.Y < ca.minP.Y {
							ca.minP.Y = tr.minP.Y
						}
						if tr.minP.Z < ca.minP.Z {
							ca.minP.Z = tr.minP.Z
						}
						if tr.maxP.X > ca.maxP.X {
							ca.maxP.X = tr.maxP.X
						}
						if tr.maxP.Y > ca.maxP.Y {
							ca.maxP.Y = tr.maxP.Y
						}
						if tr.maxP.Z > ca.maxP.Z {
							ca.maxP.Z = tr.maxP.Z
						}
					}
					w := float64(max(tr.area, 0.01))
					ca.area += tr.area
					ca.sumX += float64(tr.cx) * w
					ca.sumY += float64(tr.cy) * w
					ca.sumZ += float64(tr.cz) * w
					ca.wSum += w
				}

				sort.Slice(keys, func(i, j int) bool {
					if keys[i].gx != keys[j].gx {
						return keys[i].gx < keys[j].gx
					}
					return keys[i].gz < keys[j].gz
				})

				for _, k := range keys {
					ca := cells[k]
					if ca.wSum <= 0 {
						continue
					}
					cx := float32(ca.sumX / ca.wSum)
					cy := float32(ca.sumY / ca.wSum)
					cz := float32(ca.sumZ / ca.wSum)

					var yFloor, yCeil, ySoft, roomPad float32
					switch kind {
					case stackKindOffice, stackKindApartment:
						defDrop := float32(3.95)
						roomPad = 7.6
						if kind == stackKindApartment {
							defDrop = 3.45
							roomPad = 6.4
						}
						yTop := ca.maxP.Y
						yCeil = yTop + 0.18
						yFloor = yTop - defDrop
						bestSlab := float32(-1e9)
						for _, sy := range slabYs {
							if sy >= yTop-5.4 && sy <= yTop-2.2 && sy > bestSlab {
								bestSlab = sy
							}
						}
						if bestSlab > -1e8 {
							yFloor = bestSlab - 0.06
						}
						ySoft = 0.14
					case stackKindMall:
						yFloor = max(minGroundY-0.25, ca.minP.Y-5.4)
						yCeil = ca.maxP.Y + 2.4
						ySoft = 0.55
						roomPad = 11.0
					case stackKindGarden:
						yFloor = ca.minP.Y - 3.4
						yCeil = ca.maxP.Y + 8.6
						ySoft = 1.25
						roomPad = 13.5
					}

					areaWeight := float32(0.78 + 0.24*math.Min(math.Sqrt(float64(max(ca.area, 0.25))), 3.2))

					out = append(out, stackLightCluster{
						matName:    eb.matName,
						kind:       kind,
						color:      col,
						center:     math3d.Vec3{X: cx, Y: cy, Z: cz},
						emitMinX:   ca.minP.X,
						emitMaxX:   ca.maxP.X,
						emitMinZ:   ca.minP.Z,
						emitMaxZ:   ca.maxP.Z,
						emitY:      cy,
						yFloor:     yFloor,
						yCeil:      yCeil,
						ySoft:      ySoft,
						roomPadXZ:  roomPad,
						areaWeight: areaWeight,
					})
				}
			}
		}
		return out
	}

	cellScale := float32(1.0)
	clusters := buildClusters(cellScale)
	const reservedVoidLights = 8
	for len(clusters) > maxStackGPULights-reservedVoidLights && cellScale < 8.0 {
		cellScale *= 1.25
		clusters = buildClusters(cellScale)
	}

	// Dedicated 3D atrium illumination inside The Stack's two 9-storey hollow cutout voids
	// (VOID_LOW: X in [+2.5, +20.0], Y in [175.1, 211.1]; VOID_HIGH: X in [-20.0, -2.5], Y in [235.1, 271.1]).
	// Centered inside each void with reach strictly < 20.0m in Z so zero halo bleeds onto the N/S outer facade,
	// while warmly sculpting the cream ceiling soffit, 9-storey inner void curtain-wall frames, and 3D steel X-braces.
	towerCX := float32(0.5) * (elevMin.X + elevMax.X)
	towerCZ := float32(0.5) * (elevMin.Z + elevMax.Z)
	voidWarmCol := math3d.Vec3{X: 1.00, Y: 0.84, Z: 0.62}
	addVoidPortalLights := func(minX, maxX, y0, y1 float32) {
		midX := 0.5 * (minX + maxX)
		midY := 0.5 * (y0 + y1)
		zMin := towerCZ - 12.6
		zMax := towerCZ + 12.6
		// 1. Warm architectural soffit downlight bathing the void ceiling slab & upper diagonal steel brace.
		clusters = append(clusters, stackLightCluster{
			matName:    "Stack_Void_Portal_Soffit",
			kind:       stackKindVoid,
			color:      voidWarmCol,
			center:     math3d.Vec3{X: midX, Y: y1 - 1.2, Z: towerCZ},
			emitMinX:   minX + 2.2,
			emitMaxX:   maxX - 2.2,
			emitMinZ:   zMin,
			emitMaxZ:   zMax,
			emitY:      y1 - 1.2,
			yFloor:     y0 - 0.5,
			yCeil:      y1 + 0.6,
			ySoft:      1.8,
			roomPadXZ:  7.2,
			areaWeight: 1.05,
		})
		// 2. Central void atrium fill sculpting the 3D steel X-braces and all 9 storeys of inner void mullions/spandrels.
		clusters = append(clusters, stackLightCluster{
			matName:    "Stack_Void_Portal_Atrium",
			kind:       stackKindVoid,
			color:      voidWarmCol,
			center:     math3d.Vec3{X: midX, Y: midY - 2.0, Z: towerCZ},
			emitMinX:   minX + 2.2,
			emitMaxX:   maxX - 2.2,
			emitMinZ:   zMin,
			emitMaxZ:   zMax,
			emitY:      midY - 2.0,
			yFloor:     y0 - 0.8,
			yCeil:      y1 + 0.4,
			ySoft:      1.8,
			roomPadXZ:  7.2,
			areaWeight: 0.95,
		})
	}
	addVoidPortalLights(towerCX+2.5, towerCX+20.0, 175.1, 211.1)
	addVoidPortalLights(towerCX-20.0, towerCX-2.5, 235.1, 271.1)

	s.clusters = clusters

	const spillMargin = 16.0
	s.boundsMin = math3d.Vec3{
		X: coreMinX - spillMargin,
		Y: minGroundY - 3.0,
		Z: coreMinZ - spillMargin,
	}
	s.boundsMax = math3d.Vec3{
		X: coreMaxX + spillMargin,
		Y: elevMax.Y + 10.0,
		Z: coreMaxZ + spillMargin,
	}
	s.built = true
}

func (s *stackLightSystem) Update(dev *gpu.Device, hour float64, atmo AtmosphereState) {
	if s == nil || dev == nil || s.buf == nil || !s.buf.Valid() || !s.built {
		return
	}

	sunUpFactor := max(0.0, min(1.0, float64(atmo.SunDir.Y)*3.0+0.15))
	nightFactor := clamp01(atmo.NightGlow / 1.25)

	type activeCand struct {
		cl       *stackLightCluster
		radiance float32
	}
	active := make([]activeCand, 0, len(s.clusters))

	if atmo.NightGlow > 0.005 {
		for i := range s.clusters {
			cl := &s.clusters[i]
			var rawInt float64
			if val, ok := stackLampIntensity(cl.matName, hour, sunUpFactor); ok {
				rawInt = val
			} else {
				rawInt = float64(atmo.NightGlow) * 1.8
			}
			if rawInt <= 0.004 {
				continue
			}
			zoneGain := float32(0.38)
			switch cl.kind {
			case stackKindApartment:
				zoneGain = 0.42
			case stackKindMall:
				zoneGain = 0.48
			case stackKindGarden:
				zoneGain = 0.42
			case stackKindVoid:
				zoneGain = 0.36
			}
			rad := float32(rawInt) * zoneGain * cl.areaWeight * nightFactor
			active = append(active, activeCand{cl: cl, radiance: rad})
		}
	}

	if len(active) > maxStackGPULights {
		sort.Slice(active, func(i, j int) bool { return active[i].radiance > active[j].radiance })
		active = active[:maxStackGPULights]
	}
	s.activeCount = len(active)

	clear(s.scratch[:])

	putF32 := func(off int, v float32) {
		binary.LittleEndian.PutUint32(s.scratch[off:off+4], math.Float32bits(v))
	}
	putU32 := func(off int, v uint32) {
		binary.LittleEndian.PutUint32(s.scratch[off:off+4], v)
	}

	putF32(0, s.boundsMin.X)
	putF32(4, s.boundsMin.Y)
	putF32(8, s.boundsMin.Z)
	putF32(12, s.sliceBaseY)

	putF32(16, s.boundsMax.X)
	putF32(20, s.boundsMax.Y)
	putF32(24, s.boundsMax.Z)
	putF32(28, s.invSliceH)

	putF32(32, nightFactor)
	putF32(36, float32(len(active)))
	putF32(40, float32(sunUpFactor))
	putF32(44, 1.0)

	for si := range stackYSliceCount {
		off := stackOffSliceEnv + si*16
		env := s.sliceEnv[si]
		putF32(off+0, env[0])
		putF32(off+4, env[1])
		putF32(off+8, env[2])
		putF32(off+12, env[3])
	}

	for li, ac := range active {
		cl := ac.cl
		off := stackOffLights + li*64
		halfSpan := float32(0.5) * float32(math.Hypot(float64(cl.emitMaxX-cl.emitMinX), float64(cl.emitMaxZ-cl.emitMinZ)))
		putF32(off+0, cl.center.X)
		putF32(off+4, cl.emitY)
		putF32(off+8, cl.center.Z)
		putF32(off+12, halfSpan+cl.roomPadXZ)

		col := cl.color.Scale(ac.radiance)
		putF32(off+16, col.X)
		putF32(off+20, col.Y)
		putF32(off+24, col.Z)
		putF32(off+28, float32(cl.kind))

		putF32(off+32, cl.emitMinX)
		putF32(off+36, cl.yFloor)
		putF32(off+40, cl.emitMinZ)
		putF32(off+44, cl.roomPadXZ)

		putF32(off+48, cl.emitMaxX)
		putF32(off+52, cl.yCeil)
		putF32(off+56, cl.emitMaxZ)
		putF32(off+60, cl.ySoft)
	}

	sliceH := float32(1.0) / s.invSliceH
	idxCursor := uint32(0)
	type scoredLight struct {
		idx   uint32
		power float32
	}
	var sliceList []scoredLight

	for si := range stackYSliceCount {
		y0 := s.sliceBaseY + float32(si)*sliceH
		y1 := y0 + sliceH
		sliceList = sliceList[:0]

		for li, ac := range active {
			cl := ac.cl
			if cl.yCeil+cl.ySoft < y0 || cl.yFloor-cl.ySoft > y1 {
				continue
			}
			spanArea := (cl.emitMaxX - cl.emitMinX + 2.0) * (cl.emitMaxZ - cl.emitMinZ + 2.0)
			sliceList = append(sliceList, scoredLight{
				idx:   uint32(li),
				power: ac.radiance * spanArea,
			})
		}
		if len(sliceList) > maxStackPerSlice {
			sort.Slice(sliceList, func(i, j int) bool { return sliceList[i].power > sliceList[j].power })
			sliceList = sliceList[:maxStackPerSlice]
		}
		remain := maxStackSliceIndices - int(idxCursor)
		if len(sliceList) > remain {
			sliceList = sliceList[:max(0, remain)]
		}

		start := idxCursor
		count := uint32(len(sliceList))
		for _, sl := range sliceList {
			putU32(stackOffLightIdx+int(idxCursor)*4, sl.idx)
			idxCursor++
		}

		metaOff := stackOffSliceMeta + si*16
		hasEnv := uint32(0)
		if s.sliceHasEnv[si] {
			hasEnv = 1
		}
		putU32(metaOff+0, start)
		putU32(metaOff+4, count)
		putU32(metaOff+8, hasEnv)
		putU32(metaOff+12, 0)
	}

	dev.WriteBuffer(s.buf, 0, s.scratch[:])
}

const stackLightStructsWGSL = `
struct StackGPUAreaLight {
	pos_rad: vec4<f32>,    // xyz = emitter center, w = max horizontal reach
	color_kind: vec4<f32>, // rgb = linear radiance, w = zone kind (0=office, 1=apt, 2=mall, 3=garden)
	box_min: vec4<f32>,    // x = emitMinX, y = yFloor, z = emitMinZ, w = roomPadXZ
	box_max: vec4<f32>,    // x = emitMaxX, y = yCeil,  z = emitMaxZ, w = ySoft
}

struct StackLightUniform {
	bounds_min: vec4<f32>, // xyz = Stack lighting AABB min, w = sliceBaseY
	bounds_max: vec4<f32>, // xyz = Stack lighting AABB max, w = invSliceH
	params: vec4<f32>,     // x = nightFactor, y = activeCount, z = sunUpFactor, w = enabled
	slice_env: array<vec4<f32>, 64>,
	slice_meta: array<vec4<u32>, 64>,
	light_idx: array<vec4<u32>, 768>,
	lights: array<StackGPUAreaLight, 768>,
}
`

const stackLightFunctionsWGSL = `
fn stack_uvec4_lane(v: vec4<u32>, lane: u32) -> u32 {
	let a = select(v.x, v.y, lane == 1u);
	let b = select(v.z, v.w, lane == 3u);
	return select(a, b, lane >= 2u);
}

fn stack_in_bounds(p: vec3<f32>) -> bool {
	return stack_lights.params.w > 0.5 &&
		p.x >= stack_lights.bounds_min.x && p.x <= stack_lights.bounds_max.x &&
		p.y >= stack_lights.bounds_min.y && p.y <= stack_lights.bounds_max.y &&
		p.z >= stack_lights.bounds_min.z && p.z <= stack_lights.bounds_max.z;
}

fn stack_void_portal_mask(p: vec3<f32>) -> f32 {
	let cx = 0.5 * (stack_lights.bounds_min.x + stack_lights.bounds_max.x);
	let cz = 0.5 * (stack_lights.bounds_min.z + stack_lights.bounds_max.z);
	let lx = p.x - cx;
	let z_in = 1.0 - smoothstep(17.5, 20.1, abs(p.z - cz));
	let low_x = smoothstep(2.1, 2.9, lx) * (1.0 - smoothstep(19.6, 20.4, lx));
	let low_y = smoothstep(174.8, 175.8, p.y) * (1.0 - smoothstep(210.4, 211.4, p.y));
	let high_x = smoothstep(-20.4, -19.6, lx) * (1.0 - smoothstep(-2.9, -2.1, lx));
	let high_y = smoothstep(234.8, 235.8, p.y) * (1.0 - smoothstep(270.4, 271.4, p.y));
	return clamp(max(low_x * low_y, high_x * high_y) * z_in, 0.0, 1.0);
}

fn stack_open_deck_mask(y: f32) -> f32 {
	let g0 = smoothstep(39.2, 41.0, y) * (1.0 - smoothstep(50.0, 52.0, y));
	let g1 = smoothstep(109.2, 111.0, y) * (1.0 - smoothstep(123.8, 125.6, y));
	let g2 = smoothstep(159.2, 161.0, y) * (1.0 - smoothstep(173.8, 175.6, y));
	let g3 = smoothstep(222.2, 224.0, y) * (1.0 - smoothstep(233.8, 235.6, y));
	let roof = smoothstep(290.2, 292.0, y);
	return clamp(max(max(g0, g1), max(max(g2, g3), roof)), 0.0, 1.0);
}

fn eval_stack_interior_occlusion(world_pos: vec3<f32>, world_normal: vec3<f32>) -> f32 {
	if (!stack_in_bounds(world_pos)) {
		return 1.0;
	}
	if (world_pos.y <= stack_lights.bounds_min.w + 1.1) {
		return 1.0;
	}
	let rel_y = clamp((world_pos.y - stack_lights.bounds_min.w) * stack_lights.bounds_max.w, 0.0, 63.0);
	let s = u32(rel_y);
	let meta = stack_lights.slice_meta[s];
	if (meta.z == 0u) {
		return 1.0;
	}
	let env = stack_lights.slice_env[s];
	let dx = min(world_pos.x - env.x, env.y - world_pos.x);
	let dz = min(world_pos.z - env.z, env.w - world_pos.z);
	var depth_in = min(dx, dz);

	let s_up = select(s + 1u, 63u, s >= 63u);
	let meta_up = stack_lights.slice_meta[s_up];
	if (world_normal.y > 0.65) {
		if (meta_up.z == 0u) {
			return 1.0;
		}
		let env_up = stack_lights.slice_env[s_up];
		let dx_u = min(world_pos.x - env_up.x, env_up.y - world_pos.x);
		let dz_u = min(world_pos.z - env_up.z, env_up.w - world_pos.z);
		depth_in = min(depth_in, min(dx_u, dz_u));
	}

	if (depth_in <= 0.42) {
		return 1.0;
	}
	let inside_t = smoothstep(0.42, 4.2, depth_in);
	let night_f = stack_lights.params.x;
	let min_occ = mix(0.46, 0.12, night_f);
	var occ = mix(1.0, min_occ, inside_t);
	let open_portal = max(stack_void_portal_mask(world_pos), stack_open_deck_mask(world_pos.y) * 0.85);
	occ = mix(occ, mix(0.94, 0.74, night_f), open_portal);
	return occ;
}

// Continuous height-seamless curtain-wall sky bounce & open-void skylight portal fill across all 302m of The Stack.
// Replaces per-floor Stack_Ceiling_Slab area-light hacks so no floor or top block ever suffers an eviction seam.
fn eval_stack_sky_bounce(
	world_pos: vec3<f32>,
	world_normal: vec3<f32>,
	base_color: vec3<f32>,
	metallic: f32,
) -> vec3<f32> {
	if (!stack_in_bounds(world_pos) || world_pos.y <= stack_lights.bounds_min.w + 1.1) {
		return vec3<f32>(0.0, 0.0, 0.0);
	}
	let n = normalize(world_normal);
	let kd = base_color * (1.0 - clamp(metallic, 0.0, 1.0));
	let night_f = stack_lights.params.x;
	let sun_up = stack_lights.params.z;

	// Warm-ivory daylight/twilight sky-slab bounce across all 302m of The Stack (matches Dawn's clean ivory facade at Sunset too).
	let raw_sky = atmo.hemi_sky.rgb * 0.65 + atmo.sky_horizon.rgb * 0.35;
	let sky_luma = dot(raw_sky, vec3<f32>(0.2126, 0.7152, 0.0722));
	let ivory_sky = mix(raw_sky, vec3<f32>(0.96, 0.93, 0.89) * max(sky_luma, 0.24), 0.72);
	let day_twilight = clamp(sun_up * 0.72 + (1.0 - night_f) * 0.44, 0.0, 1.0);

	let ceil_f = max(-n.y, 0.0);
	let wall_f = 1.0 - abs(n.y);
	let room_shape = ceil_f * 0.72 + wall_f * 0.44 + max(n.y, 0.0) * 0.22;
	var bounce = kd * ivory_sky * (room_shape * day_twilight * 0.76);

	// Open North/South ventilation portals admit soft twilight skylight onto void soffit, curtain-wall frames & X-braces.
	let void_m = stack_void_portal_mask(world_pos);
	if (void_m > 0.002) {
		let portal_col = mix(ivory_sky, vec3<f32>(0.94, 0.88, 0.82) * max(sky_luma, 0.20), 0.45);
		let void_shape = 0.28 + 0.42 * ceil_f + 0.26 * wall_f;
		let void_env = mix(0.48, 0.14, night_f);
		bounce = bounce + kd * portal_col * (void_m * void_shape * void_env);
	}
	return bounce;
}

fn eval_stack_lights(
	world_pos: vec3<f32>,
	world_normal: vec3<f32>,
	view_dir: vec3<f32>,
	base_color: vec3<f32>,
	metallic: f32,
	roughness: f32,
) -> vec3<f32> {
	if (!stack_in_bounds(world_pos) || stack_lights.params.y < 0.5) {
		return vec3<f32>(0.0, 0.0, 0.0);
	}

	let rel_y = clamp((world_pos.y - stack_lights.bounds_min.w) * stack_lights.bounds_max.w, 0.0, 63.0);
	let s = u32(rel_y);
	let meta = stack_lights.slice_meta[s];
	let idx_start = meta.x;
	let idx_end = meta.x + meta.y;
	if (idx_end <= idx_start) {
		return vec3<f32>(0.0, 0.0, 0.0);
	}

	let n = normalize(world_normal);
	let m = clamp(metallic, 0.0, 1.0);
	let r = clamp(roughness, 0.14, 1.0);
	let alpha = r * r;
	let a2 = max(alpha * alpha, 0.004);
	let kd_color = base_color * (1.0 - m);
	let f0 = mix(vec3<f32>(0.045, 0.045, 0.045), base_color, m);
	let ndotv = max(dot(n, view_dir), 0.001);
	let one_m_v = clamp(1.0 - ndotv, 0.0, 1.0);
	let pow5 = one_m_v * one_m_v * one_m_v * one_m_v * one_m_v;
	let f_schlick = f0 + (vec3<f32>(1.0, 1.0, 1.0) - f0) * (pow5 * (1.0 - r * 0.45));
	let refl_dir = reflect(-view_dir, n);

	var acc = vec3<f32>(0.0, 0.0, 0.0);
	var k: u32 = idx_start;

	for (var step: u32 = 0u; step < 48u; step = step + 1u) {
		if (k >= idx_end) {
			break;
		}
		let word_i = k / 4u;
		let lane_i = k - word_i * 4u;
		let light_i = stack_uvec4_lane(stack_lights.light_idx[word_i], lane_i);
		let Lgt = stack_lights.lights[light_i];

		let y_floor = Lgt.box_min.y;
		let y_ceil = Lgt.box_max.y;
		let y_soft = Lgt.box_max.w;

		if (world_pos.y >= y_floor - y_soft && world_pos.y <= y_ceil + y_soft) {
			let qx = clamp(world_pos.x, Lgt.box_min.x, Lgt.box_max.x);
			let qz = clamp(world_pos.z, Lgt.box_min.z, Lgt.box_max.z);
			let dx = world_pos.x - qx;
			let dz = world_pos.z - qz;
			let horiz_d2 = dx * dx + dz * dz;
			let pad = Lgt.box_min.w;

			if (horiz_d2 < pad * pad) {
				let kind = Lgt.color_kind.w;
				let is_void = kind >= 3.5;
				let mask_bot = smoothstep(y_floor - y_soft, y_floor + y_soft * 0.65, world_pos.y);
				let mask_top = 1.0 - smoothstep(y_ceil - y_soft * 0.45, y_ceil + y_soft, world_pos.y);
				let slab_mask = mask_bot * mask_top;

				let horiz_d = sqrt(horiz_d2);
				let t_rad = clamp(horiz_d / max(pad, 0.25), 0.0, 1.0);
				let one_m = 1.0 - t_rad * t_rad;
				let horiz_win = one_m * one_m;

				let q_emit = vec3<f32>(qx, Lgt.pos_rad.y, qz);
				let to_l = q_emit - world_pos;
				let d3_sq = dot(to_l, to_l);
				let inv_d3 = 1.0 / sqrt(max(d3_sq, 0.36));
				let l_dir = to_l * inv_d3;
				let decay_k = select(0.10, 0.012, is_void);
				let phys_atten = 1.0 / (1.0 + decay_k * d3_sq);
				let atten = slab_mask * horiz_win * phys_atten;
				let vis = eval_voxel_visibility(world_pos, n, Lgt.pos_rad.xyz, length(Lgt.pos_rad.xyz - world_pos));

				let wrap_w = select(select(0.38, 0.54, kind >= 2.5), 0.65, is_void);
				let ndotl_wrap = clamp((dot(n, l_dir) + wrap_w) / (1.0 + wrap_w), 0.0, 1.0);
				let direct_diff = kd_color * (ndotl_wrap * select(0.74, 0.56, is_void));

				let ceil_up = max(-n.y, 0.0);
				let wall_side = 1.0 - abs(n.y);
				let base_cav = select(ceil_up * 0.64 + wall_side * 0.25, ceil_up * 0.44 + wall_side * 0.32, kind >= 1.5);
				let cavity_w = select(base_cav, ceil_up * 0.46 + wall_side * 0.30 + max(n.y, 0.0) * 0.22, is_void);
				let cavity_bounce = kd_color * (cavity_w * horiz_win);

				let t_ray = clamp(dot(Lgt.pos_rad.xyz - world_pos, refl_dir), 0.0, 18.0);
				let hit = world_pos + refl_dir * t_ray;
				let spec_q = vec3<f32>(
					clamp(hit.x, Lgt.box_min.x, Lgt.box_max.x),
					clamp(hit.y, Lgt.pos_rad.y - 0.35, Lgt.pos_rad.y + 0.35),
					clamp(hit.z, Lgt.box_min.z, Lgt.box_max.z),
				);
				let spec_l = normalize(spec_q - world_pos + vec3<f32>(0.0, 0.0001, 0.0));
				let h_vec = normalize(view_dir + spec_l);
				let ndoth = max(dot(n, h_vec), 0.0);
				let ndotsl = clamp((dot(n, spec_l) + 0.30) / 1.30, 0.0, 1.0);
				let denom = ndoth * ndoth * (a2 - 1.0) + 1.0;
				let d_ggx = a2 / max(3.14159265 * denom * denom, 0.025);
				let spec_term = f_schlick * (d_ggx * 0.18 * ndotsl);

				acc = acc + Lgt.color_kind.rgb * ((direct_diff + cavity_bounce + spec_term) * (atten * vis));
			}
		}
		k = k + 1u;
	}
	return acc;
}

fn eval_stack_glass_scatter(world_pos: vec3<f32>, world_normal: vec3<f32>, view_dir: vec3<f32>) -> vec3<f32> {
	if (!stack_in_bounds(world_pos) || stack_lights.params.y < 0.5) {
		return vec3<f32>(0.0, 0.0, 0.0);
	}
	let rel_y = clamp((world_pos.y - stack_lights.bounds_min.w) * stack_lights.bounds_max.w, 0.0, 63.0);
	let s = u32(rel_y);
	let meta = stack_lights.slice_meta[s];
	let idx_start = meta.x;
	let idx_end = meta.x + meta.y;
	if (idx_end <= idx_start) {
		return vec3<f32>(0.0, 0.0, 0.0);
	}
	let n = normalize(world_normal);
	let rim = 0.35 + 0.65 * pow(clamp(1.0 - abs(dot(n, view_dir)), 0.0, 1.0), 2.0);
	var glow = vec3<f32>(0.0, 0.0, 0.0);
	var k: u32 = idx_start;

	for (var step: u32 = 0u; step < 48u; step = step + 1u) {
		if (k >= idx_end) {
			break;
		}
		let word_i = k / 4u;
		let lane_i = k - word_i * 4u;
		let light_i = stack_uvec4_lane(stack_lights.light_idx[word_i], lane_i);
		let Lgt = stack_lights.lights[light_i];
		let y_floor = Lgt.box_min.y;
		let y_ceil = Lgt.box_max.y;
		let y_soft = Lgt.box_max.w;

		if (world_pos.y >= y_floor - y_soft && world_pos.y <= y_ceil + y_soft) {
			let qx = clamp(world_pos.x, Lgt.box_min.x, Lgt.box_max.x);
			let qz = clamp(world_pos.z, Lgt.box_min.z, Lgt.box_max.z);
			let dx = world_pos.x - qx;
			let dz = world_pos.z - qz;
			let horiz_d2 = dx * dx + dz * dz;
			let pad = Lgt.box_min.w;
			if (horiz_d2 < pad * pad) {
				let mask_bot = smoothstep(y_floor - y_soft, y_floor + y_soft * 0.65, world_pos.y);
				let mask_top = 1.0 - smoothstep(y_ceil - y_soft * 0.45, y_ceil + y_soft, world_pos.y);
				let t_rad = clamp(sqrt(horiz_d2) / max(pad, 0.25), 0.0, 1.0);
				let one_m = 1.0 - t_rad * t_rad;
				let falloff_k = select(0.08, 0.015, Lgt.color_kind.w >= 3.5);
				let w = mask_bot * mask_top * one_m * one_m / (1.0 + falloff_k * horiz_d2);
				glow = glow + Lgt.color_kind.rgb * (w * 0.07 * rim);
			}
		}
		k = k + 1u;
	}
	return glow;
}
`

func StackLightWGSLAt(group, binding uint32) string {
	return fmt.Sprintf("%s\n@group(%d) @binding(%d) var<uniform> stack_lights: StackLightUniform;\n%s",
		stackLightStructsWGSL, group, binding, stackLightFunctionsWGSL)
}

const (
	streetZSliceCount  = 128
	maxStreetGPULights = 1024

	// StreetLightUniformSize is the exact 16-byte-aligned size of StreetLightUniform in WGSL (51,248 bytes < 64 KB).
	StreetLightUniformSize = 48 + streetZSliceCount*16 + maxStreetGPULights*48

	streetOffSliceMeta = 48
	streetOffLights    = streetOffSliceMeta + streetZSliceCount*16
)

const (
	streetKindLamp    uint8 = 0 // streetlamps from playground-scene.json
	streetKindLantern uint8 = 1 // chochin / suzuran lantern rows
	streetKindWindow  uint8 = 2 // window_lit* directional spill lights
	streetKindShop    uint8 = 3 // 1F shop3d_lamp_* / cooler interior lights
	streetKindSign    uint8 = 4 // glowing signs, fascia, terrace ground lamps
)

type streetLightNode struct {
	pos       math3d.Vec3
	radius    float32
	color     math3d.Vec3 // linear RGB * base radiance
	kind      uint8
	dir       math3d.Vec3 // outward normal for directional spill lights
	dirWeight float32     // 0 = omnidirectional, >0 = hemisphere directional spill
	priority  float32
}

// streetLightSystem manages up to 1,024 real 3D PBR street lights sorted along Z and indexed by
// 128 contiguous Z-slice intervals (zero per-cell truncation, zero cell-boundary seams).
type streetLightSystem struct {
	buf       *gpu.Buffer
	built     bool
	boundsMin math3d.Vec3
	boundsMax math3d.Vec3
	invSliceZ float32
	allLights []streetLightNode
	lights    []streetLightNode
	counts    [5]int
	active    int
	scratch   [StreetLightUniformSize]byte
}

func NewStreetLightSystem(cx *core.Scope, dev *gpu.Device) (*streetLightSystem, error) {
	if dev == nil {
		return nil, gpu.Error{Code: gpu.ErrDeviceLost, Message: "street_lights: nil device"}
	}
	buf, err := dev.CreateBuffer(cx, gpu.BufferDesc{
		Label:    "street.street_lights.uniform",
		Usage:    gpu.UsageUniform,
		Size:     StreetLightUniformSize,
		Retained: true,
	})
	if err != nil {
		return nil, fmt.Errorf("create street light uniform buffer: %w", err)
	}
	sys := &streetLightSystem{buf: buf}
	dev.WriteBuffer(buf, 0, sys.scratch[:])
	return sys, nil
}

func (s *streetLightSystem) Buffer() *gpu.Buffer {
	if s == nil {
		return nil
	}
	return s.buf
}

func (s *streetLightSystem) TotalCount() int {
	if s == nil {
		return 0
	}
	return len(s.allLights)
}

func (s *streetLightSystem) ActiveCount() int {
	if s == nil {
		return 0
	}
	return s.active
}

func isStorefrontGlassMaterial(mat streetMaterial) bool {
	nl := strings.ToLower(mat.Name)
	if strings.Contains(nl, "car_") || strings.Contains(nl, "kei_") || strings.Contains(nl, "window_lit") || strings.Contains(nl, "halo") || strings.Contains(nl, "stack") || strings.Contains(nl, "tower") {
		return false
	}
	if strings.Contains(nl, "shop_glass") || strings.Contains(nl, "storefront") || strings.Contains(nl, "shop_window") || strings.Contains(nl, "display_glass") || strings.Contains(nl, "cafe_glass") {
		return true
	}
	return mat.AlphaMode == "BLEND" && strings.Contains(nl, "glass")
}

func classifyStreetLightMaterial(mat streetMaterial) (kind uint8, col math3d.Vec3, ok bool) {
	nl := strings.ToLower(mat.Name)
	// Distant low-poly sprawl windows & lamp dots glow emissively without consuming near-camera 3D point-light slots.
	if strings.HasPrefix(nl, "distant_") {
		return 0, math3d.Vec3{}, false
	}
	// Skip additive fake halo decals and unlit dark glass.
	if strings.Contains(nl, "halo") || (mat.AlphaMode == "BLEND" && strings.Contains(nl, "glow")) {
		return 0, math3d.Vec3{}, false
	}
	if strings.Contains(nl, "glass") && mat.PBR.Emissive.LenSq() < 0.01 && mat.EmissiveTexIdx < 0 {
		return 0, math3d.Vec3{}, false
	}

	normCol := func(c, fallback math3d.Vec3) math3d.Vec3 {
		m := max(c.X, max(c.Y, c.Z))
		if m > 0.05 {
			return c.Scale(1.0 / m)
		}
		return fallback
	}

	// 1. Lanterns / chochin rows along both sides of Shotengai.
	if strings.Contains(nl, "lantern") || strings.Contains(nl, "chochin") || strings.Contains(nl, "suzuran_globe") {
		base := normCol(mat.PBR.Emissive, normCol(mat.PBR.BaseColor, math3d.Vec3{X: 1.0, Y: 0.62, Z: 0.24}))
		warm := math3d.Vec3{X: 1.0, Y: 0.70, Z: 0.38}
		return streetKindLantern, base.Scale(0.35).Add(warm.Scale(0.65)), true
	}

	// 2. Lit upper-floor windows (window_lit*).
	if strings.HasPrefix(nl, "window_lit") || (strings.Contains(nl, "window") && (mat.EmissiveTexIdx >= 0 || mat.PBR.Emissive.LenSq() > 0.01)) {
		h := uint32(0)
		for i := 0; i < len(nl); i++ {
			h = h*31 + uint32(nl[i])
		}
		t := float32(h%8) / 7.0
		return streetKindWindow, math3d.Vec3{
			X: 1.00,
			Y: 0.78 + 0.10*t,
			Z: 0.50 + 0.14*t,
		}, true
	}

	// 3. 1F 3D furnished shop interior lamps, pendants & beverage coolers.
	if strings.Contains(nl, "shop3d") || strings.Contains(nl, "shop_lamp") || strings.Contains(nl, "pendant") || strings.Contains(nl, "interior_light") || strings.Contains(nl, "cooler") {
		if strings.Contains(nl, "lamp") || strings.Contains(nl, "light") || strings.Contains(nl, "cooler") || strings.Contains(nl, "glow") || strings.Contains(nl, "pendant") || mat.PBR.Emissive.LenSq() > 0.01 || mat.EmissiveTexIdx >= 0 {
			if strings.Contains(nl, "cooler") {
				return streetKindShop, math3d.Vec3{X: 0.72, Y: 0.92, Z: 1.00}, true
			}
			base := normCol(mat.PBR.Emissive, math3d.Vec3{X: 1.0, Y: 0.84, Z: 0.56})
			warm := math3d.Vec3{X: 1.0, Y: 0.84, Z: 0.56}
			return streetKindShop, base.Scale(0.40).Add(warm.Scale(0.60)), true
		}
	}

	// 4. Terrace ground lamps, neon/fascia signs, and other emissive street fixtures.
	hasEmissive := mat.PBR.Emissive.LenSq() > 0.02 || mat.EmissiveTexIdx >= 0
	if strings.Contains(nl, "terrace_lamp") || strings.Contains(nl, "ground_light") {
		return streetKindSign, math3d.Vec3{X: 1.0, Y: 0.78, Z: 0.48}, true
	}
	if hasEmissive {
		if strings.Contains(nl, "lamp") || strings.Contains(nl, "bulb") || strings.Contains(nl, "globe") || strings.Contains(nl, "interior") {
			return streetKindShop, normCol(mat.PBR.Emissive, math3d.Vec3{X: 1.0, Y: 0.76, Z: 0.40}), true
		}
		col := normCol(mat.PBR.Emissive, normCol(mat.PBR.BaseColor, math3d.Vec3{X: 1.0, Y: 0.84, Z: 0.62}))
		return streetKindSign, col, true
	}
	return 0, math3d.Vec3{}, false
}

// BuildFromScene extracts real 3D lights from Shotengai's streetlamps, lantern rows, lit windows,
// 1F shop interior fixtures, terrace ground lights, and glowing signage.
func (s *streetLightSystem) BuildFromScene(sc *streetScene) {
	if s == nil || sc == nil {
		return
	}
	streetEnd := sc.TowerInstStart
	if streetEnd <= 0 || streetEnd > len(sc.Instances) {
		streetEnd = len(sc.Instances)
	}
	streetInsts := sc.Instances[:streetEnd]

	cellScale := float32(1.0)
	nodes := extractStreetEmissiveNodes(sc, streetInsts, cellScale)
	for len(nodes) > maxStreetGPULights && cellScale < 2.4 {
		cellScale *= 1.15
		nodes = extractStreetEmissiveNodes(sc, streetInsts, cellScale)
	}
	s.allLights = nodes
	s.counts = [5]int{}
	if len(nodes) == 0 {
		s.built = false
		return
	}
	for _, n := range nodes {
		if int(n.kind) < len(s.counts) {
			s.counts[n.kind]++
		}
	}
	s.built = true
}

func (s *streetLightSystem) Update(dev *gpu.Device, atmo AtmosphereState, camPos math3d.Vec3) {
	if s == nil || dev == nil || s.buf == nil || !s.buf.Valid() || !s.built {
		return
	}

	nightScale := clamp01(atmo.NightGlow / 1.25)
	clear(s.scratch[:])

	putF32 := func(off int, v float32) {
		binary.LittleEndian.PutUint32(s.scratch[off:off+4], math.Float32bits(v))
	}
	putU32 := func(off int, v uint32) {
		binary.LittleEndian.PutUint32(s.scratch[off:off+4], v)
	}

	if nightScale <= 0.004 || len(s.allLights) == 0 {
		s.active = 0
		s.lights = s.lights[:0]
		putF32(32, nightScale)
		putF32(36, 0)
		putF32(40, 0)
		putF32(44, 1.0)
		dev.WriteBuffer(s.buf, 0, s.scratch[:])
		return
	}

	if len(s.allLights) > maxStreetGPULights {
		type camCand struct {
			idx   int
			score float32
		}
		cands := make([]camCand, len(s.allLights))
		for i, n := range s.allLights {
			distSq := n.pos.Sub(camPos).LenSq()
			nearBoost := float32(1.0)
			if distSq < 115.0*115.0 {
				nearBoost = 128.0
			}
			cands[i] = camCand{
				idx:   i,
				score: nearBoost * n.priority / (1.0 + 0.003*distSq),
			}
		}
		sort.Slice(cands, func(i, j int) bool { return cands[i].score > cands[j].score })
		s.lights = s.lights[:0]
		for i := range maxStreetGPULights {
			s.lights = append(s.lights, s.allLights[cands[i].idx])
		}
	} else {
		s.lights = append(s.lights[:0], s.allLights...)
	}

	// Sort all active street lights strictly by world Z so every Z-slice maps to a contiguous
	// [start, end) range in the light array — zero index buffer, zero per-cell light eviction!
	sort.Slice(s.lights, func(i, j int) bool {
		if s.lights[i].pos.Z != s.lights[j].pos.Z {
			return s.lights[i].pos.Z < s.lights[j].pos.Z
		}
		if s.lights[i].pos.X != s.lights[j].pos.X {
			return s.lights[i].pos.X < s.lights[j].pos.X
		}
		return s.lights[i].pos.Y < s.lights[j].pos.Y
	})
	selected := s.lights

	bmin := math3d.Vec3{X: math.MaxFloat32, Y: math.MaxFloat32, Z: math.MaxFloat32}
	bmax := math3d.Vec3{X: -math.MaxFloat32, Y: -math.MaxFloat32, Z: -math.MaxFloat32}
	for _, n := range selected {
		if n.pos.X-n.radius < bmin.X {
			bmin.X = n.pos.X - n.radius
		}
		if n.pos.Y-n.radius < bmin.Y {
			bmin.Y = n.pos.Y - n.radius
		}
		if n.pos.Z-n.radius < bmin.Z {
			bmin.Z = n.pos.Z - n.radius
		}
		if n.pos.X+n.radius > bmax.X {
			bmax.X = n.pos.X + n.radius
		}
		if n.pos.Y+n.radius > bmax.Y {
			bmax.Y = n.pos.Y + n.radius
		}
		if n.pos.Z+n.radius > bmax.Z {
			bmax.Z = n.pos.Z + n.radius
		}
	}
	// Pad bounds generously so neither diffuse falloff nor 62m wet-road reflections ever clip at AABB edges.
	bmin.X -= 80.0
	bmin.Y -= 50.0
	bmin.Z -= 64.0
	bmax.X += 80.0
	bmax.Y += 60.0
	bmax.Z += 64.0

	spanZ := max(bmax.Z-bmin.Z, 32.0)
	s.boundsMin = bmin
	s.boundsMax = bmax
	s.invSliceZ = float32(streetZSliceCount) / spanZ

	activeCount := len(selected)
	s.active = activeCount

	putF32(0, s.boundsMin.X)
	putF32(4, s.boundsMin.Y)
	putF32(8, s.boundsMin.Z)
	putF32(12, s.invSliceZ)

	putF32(16, s.boundsMax.X)
	putF32(20, s.boundsMax.Y)
	putF32(24, s.boundsMax.Z)
	putF32(28, float32(streetZSliceCount))

	putF32(32, nightScale)
	putF32(36, float32(activeCount))
	putF32(40, 0.0)
	putF32(44, 1.0)

	for i, n := range selected {
		off := streetOffLights + i*48
		putF32(off+0, n.pos.X)
		putF32(off+4, n.pos.Y)
		putF32(off+8, n.pos.Z)
		putF32(off+12, n.radius)

		c := n.color.Scale(nightScale)
		putF32(off+16, c.X)
		putF32(off+20, c.Y)
		putF32(off+24, c.Z)
		putF32(off+28, float32(n.kind))

		putF32(off+32, n.dir.X)
		putF32(off+36, n.dir.Y)
		putF32(off+40, n.dir.Z)
		putF32(off+44, n.dirWeight)
	}

	sliceD := float32(1.0) / s.invSliceZ
	const wetReachZ = float32(22.0)
	for sz := range streetZSliceCount {
		z0 := s.boundsMin.Z + float32(sz)*sliceD
		z1 := z0 + sliceD

		diffStart := uint32(activeCount)
		diffEnd := uint32(0)
		wetStart := uint32(activeCount)
		wetEnd := uint32(0)

		for i, n := range selected {
			ui := uint32(i)
			if n.pos.Z+n.radius >= z0 && n.pos.Z-n.radius <= z1 {
				if ui < diffStart {
					diffStart = ui
				}
				if ui+1 > diffEnd {
					diffEnd = ui + 1
				}
			}
			reach := max(n.radius, wetReachZ)
			if n.pos.Z+reach >= z0 && n.pos.Z-reach <= z1 {
				if ui < wetStart {
					wetStart = ui
				}
				if ui+1 > wetEnd {
					wetEnd = ui + 1
				}
			}
		}
		if diffStart >= diffEnd {
			diffStart, diffEnd = 0, 0
		}
		if wetStart >= wetEnd {
			wetStart, wetEnd = 0, 0
		}

		metaOff := streetOffSliceMeta + sz*16
		putU32(metaOff+0, diffStart)
		putU32(metaOff+4, diffEnd)
		putU32(metaOff+8, wetStart)
		putU32(metaOff+12, wetEnd)
	}

	dev.WriteBuffer(s.buf, 0, s.scratch[:])
}

const streetLightStructsWGSL = `
struct StreetGPULight {
	pos_rad: vec4<f32>,    // xyz = world position, w = influence radius
	color_kind: vec4<f32>, // rgb = linear radiance, w = kind (0=lamp,1=lantern,2=window,3=shop,4=sign)
	dir_param: vec4<f32>,  // xyz = outward normal (for directional spill), w = directional weight
}

struct StreetLightUniform {
	bounds_min: vec4<f32>, // xyz = padded min, w = invSliceZ
	bounds_max: vec4<f32>, // xyz = padded max, w = zSliceCount (128)
	params: vec4<f32>,     // x = nightScale, y = activeCount, z = 0, w = enabled
	slice_meta: array<vec4<u32>, 128>,
	lights: array<StreetGPULight, 1024>,
}
`

const streetLightFunctionsWGSL = `
fn street_in_bounds(p: vec3<f32>) -> bool {
	return street_lights.params.w > 0.5 &&
		street_lights.params.y > 0.5 &&
		p.x >= street_lights.bounds_min.x && p.x <= street_lights.bounds_max.x &&
		p.y >= street_lights.bounds_min.y && p.y <= street_lights.bounds_max.y &&
		p.z >= street_lights.bounds_min.z && p.z <= street_lights.bounds_max.z;
}

fn shotengai_road_y(z: f32) -> f32 {
	return clamp(2.0 + (z - 88.0) * 0.076, 0.5, 31.0);
}

// Exact procedural noise & drenched wet-layer model ported from blender-works/streets/native/playground-street.ts.
fn pg_wet_hash(p: vec2<f32>) -> f32 {
	let q = fract(p * vec2<f32>(127.1, 311.7));
	let d = dot(q, q + vec2<f32>(34.23, 19.17));
	return fract((q.x + q.y) * d);
}

fn pg_wet_noise(p: vec2<f32>) -> f32 {
	let i0 = floor(p);
	let f = fract(p);
	let u = f * f * (3.0 - 2.0 * f);
	let a = pg_wet_hash(i0);
	let b = pg_wet_hash(i0 + vec2<f32>(1.0, 0.0));
	let c = pg_wet_hash(i0 + vec2<f32>(0.0, 1.0));
	let d = pg_wet_hash(i0 + vec2<f32>(1.0, 1.0));
	return mix(mix(a, b, u.x), mix(c, d, u.x), u.y);
}

fn pg_wet_fbm2(p: vec2<f32>) -> f32 {
	let n0 = pg_wet_noise(p) * 0.6667;
	let n1 = pg_wet_noise(p * 2.03 + vec2<f32>(17.3, 9.7)) * 0.3333;
	return n0 + n1;
}

// Screen-space cotangent frame normal mapping (decodes tangent-space GLB normalTexture without vertex tangents).
fn eval_cotangent_normal(
	geom_n: vec3<f32>,
	dp1: vec3<f32>,
	dp2: vec3<f32>,
	duv1: vec2<f32>,
	duv2: vec2<f32>,
	norm_sample: vec3<f32>,
	strength: f32,
) -> vec3<f32> {
	let map_xy = (norm_sample.xy * 2.0 - vec2<f32>(1.0, 1.0)) * strength;
	if (abs(map_xy.x) + abs(map_xy.y) < 0.012) {
		return geom_n;
	}
	let dp2perp = cross(dp2, geom_n);
	let dp1perp = cross(geom_n, dp1);
	let t_vec = dp2perp * duv1.x + dp1perp * duv2.x;
	let b_vec = dp2perp * duv1.y + dp1perp * duv2.y;
	let invmax = inverseSqrt(max(dot(t_vec, t_vec), dot(b_vec, b_vec)) + 1e-8);
	let map_z = sqrt(max(1.0 - dot(map_xy, map_xy), 0.02));
	return normalize(t_vec * (map_xy.x * invmax) + b_vec * (map_xy.y * invmax) + geom_n * map_z);
}

struct DrenchedWetResult {
	base: vec3<f32>,
	normal: vec3<f32>,
	roughness: f32,
	metallic: f32,
	damp: f32,
	puddle: f32,
}

// Port of DRENCHED_WET_LAYER + Cycles wet-road calibration (playground-street.ts & cycles_realism.py):
// Keep standing puddles mirror-flat (98.5% geom_normal) and wet granite pavers subtly beveled (~12% brick normalMap)
// with delicate distance-faded capillary micro-ripples so reflections shimmer naturally without swimming-pool waves.
fn eval_drenched_wet(
	world_pos: vec3<f32>,
	geom_normal: vec3<f32>,
	mapped_normal: vec3<f32>,
	base_color: vec3<f32>,
	base_rough: f32,
	base_metal: f32,
	dist: f32,
	is_ground: f32,
) -> DrenchedWetResult {
	var o: DrenchedWetResult;
	o.base = base_color;
	o.normal = mapped_normal;
	o.roughness = base_rough;
	o.metallic = base_metal;
	o.damp = 0.0;
	o.puddle = 0.0;

	let rain_amt = atmo.sky_horizon.w;
	let in_tower = stack_in_bounds(world_pos) && world_pos.y > stack_lights.bounds_min.w + 1.2;
	if (rain_amt <= 0.01 || geom_normal.y <= 0.35 || in_tower) {
		return o;
	}

	var street_lvl = 0.0;
	if (is_ground > 0.5) {
		street_lvl = 1.0;
	} else {
		let rel_y = world_pos.y - shotengai_road_y(world_pos.z);
		if (rel_y > 5.2) {
			return o;
		}
		street_lvl = 1.0 - smoothstep(2.4, 5.2, rel_y);
	}
	let wet = rain_amt * mix(0.28, 0.98, street_lvl);
	let up = smoothstep(0.45, 0.85, geom_normal.y);
	let flat = smoothstep(0.88, 0.97, geom_normal.y);

	let scale = 6.2;
	let macro_n = pg_wet_fbm2(world_pos.xz / scale);
	let micro_n = pg_wet_noise(world_pos.xz / (scale * 0.35) + vec2<f32>(5.2, 1.3));
	let sheen = clamp(macro_n * 0.68 + micro_n * 0.32, 0.0, 1.0);
	let level = 0.36 + 0.20 * wet;
	let pud = (1.0 - smoothstep(level - 0.08, level + 0.08, macro_n)) * flat * street_lvl;

	// Wet stone pavers keep glossy micro-roughness (0.075..0.185) so reflections stretch vertically;
	// shallow rain puddles are smoother (0.036) without turning into a dead-sharp glass mirror.
	let film_rough = mix(0.075, 0.185, sheen);
	var rough = mix(base_rough, min(base_rough, film_rough), wet * up);
	rough = mix(rough, 0.036, pud);

	let damp = max(wet * (0.72 + 0.28 * (1.0 - sheen)), pud) * up;
	// Match web/atmosphere.js:993: keep wet granite paver tone readable (~72% damp, ~58% in puddles).
	let wet_darken = mix(0.74, 0.58, pud);
	let col = base_color * mix(1.0, wet_darken, damp * (1.0 - base_metal));
	let metal = mix(base_metal, 0.0, pud);

	// Distance-fade micro-bump so midground/far wet road never aliases into noisy speckles.
	let bump_fade = 1.0 / (1.0 + 0.0025 * dist * dist);
	let brick_keep = 0.24 * (0.50 + 0.50 * sheen) * bump_fade;
	var n = normalize(mix(geom_normal, mapped_normal, mix(1.0, brick_keep, wet * up)));
	n = normalize(mix(n, geom_normal, 0.90 * pud));

	if (up > 0.6 && street_lvl > 0.1 && bump_fade > 0.04) {
		let t = atmo.hemi_sky.w;
		let und_x = pg_wet_noise(world_pos.xz * 0.95 + vec2<f32>(3.1, 7.4)) - 0.5;
		let und_z = pg_wet_noise(world_pos.xz * 0.95 + vec2<f32>(15.7, 2.9)) - 0.5;
		let rip_a = pg_wet_noise(world_pos.xz * 5.6 + vec2<f32>(t * 2.6, -t * 2.1)) - 0.5;
		let rip_b = pg_wet_noise(world_pos.xz * 5.6 + vec2<f32>(-t * 2.3, t * 2.8)) - 0.5;
		let und_amp = rain_amt * (0.0085 + 0.0045 * pud) * street_lvl * bump_fade;
		let rip_amp = rain_amt * (0.0048 + 0.0065 * pud) * street_lvl * bump_fade;
		n = normalize(n + vec3<f32>(und_x * und_amp + rip_a * rip_amp, 0.0, und_z * und_amp + rip_b * rip_amp));
	}

	o.base = col;
	o.normal = n;
	o.roughness = rough;
	o.metallic = metal;
	o.damp = damp;
	o.puddle = pud;
	return o;
}

fn eval_street_corridor_gi(
	world_pos: vec3<f32>,
	world_normal: vec3<f32>,
	view_dir: vec3<f32>,
	base_color: vec3<f32>,
	metallic: f32,
	dist: f32,
) -> vec3<f32> {
	let in_tower = stack_in_bounds(world_pos) && world_pos.y > stack_lights.bounds_min.w + 1.2;
	if (in_tower) {
		return vec3<f32>(0.0, 0.0, 0.0);
	}

	let n = normalize(world_normal);
	let night_t = clamp(atmo.fog_color.w / 1.25, 0.0, 1.0);
	var out_col = vec3<f32>(0.0, 0.0, 0.0);

	// Warm Shotengai global illumination for distant street blocks & mid-ground upper dark facades.
	if (night_t > 0.005) {
		let corridor_x = 1.0 - smoothstep(18.0, 78.0, abs(world_pos.x));
		let corridor_z = smoothstep(58.0, 108.0, world_pos.z) * (1.0 - smoothstep(445.0, 520.0, world_pos.z));
		let corridor_mask = corridor_x * corridor_z * night_t;
		if (corridor_mask > 0.002) {
			let road_y = shotengai_road_y(world_pos.z);
			let rel_h = world_pos.y - road_y;
			let m = clamp(metallic, 0.0, 1.0);
			let gi_albedo = mix(base_color, max(base_color, vec3<f32>(0.15, 0.13, 0.14)), 0.62) * (1.0 - m);
			let inward_dir = select(1.0, -1.0, world_pos.x >= 0.0);
			let inward_x = clamp(inward_dir * n.x, 0.0, 1.0);
			let wall_f = clamp(1.0 - abs(n.y), 0.0, 1.0);
			let shape_w = 0.42 + 0.36 * inward_x + 0.24 * max(n.y, 0.0) + 0.22 * max(-n.y, 0.0);

			let upper_mask = smoothstep(2.2, 7.5, rel_h) * (1.0 - smoothstep(18.0, 44.0, rel_h));
			let mid_uplight = upper_mask * (0.45 + 0.55 * wall_f) * smoothstep(20.0, 48.0, dist) * 0.26;

			let far_ramp = smoothstep(56.0, 108.0, dist);
			let height_atten = (1.0 - smoothstep(8.0, 34.0, max(rel_h, 0.0))) * smoothstep(-8.0, -0.5, rel_h);
			let z_mod = 0.88 + 0.12 * sin(world_pos.z * 0.19);
			let far_bounce = far_ramp * height_atten * shape_w * z_mod * 0.62;

			let h_mix = clamp((rel_h - 4.0) / 18.0, 0.0, 1.0);
			let gi_tint = mix(vec3<f32>(1.00, 0.64, 0.26), vec3<f32>(0.68, 0.72, 0.88), h_mix);
			out_col = out_col + gi_albedo * gi_tint * ((mid_uplight + far_bounce) * corridor_mask);
		}
	}

	return out_col;
}

// Physical GGX point-light specular lobe on wet pavers/puddles (driven purely by real brick normalMap + rain ripples).
fn eval_wet_point_glint(
	to_l: vec3<f32>,
	n: vec3<f32>,
	fwd_xz: vec2<f32>,
	right_xz: vec2<f32>,
	sin_elev_v: f32,
	rough: f32,
	width_scale: f32,
) -> f32 {
	let s_fwd = dot(to_l.xz, fwd_xz);
	if (s_fwd <= 0.25 || s_fwd >= 24.0) {
		return 0.0;
	}
	let r_fac = clamp((rough - 0.015) / 0.13, 0.0, 1.0);
	let sigma_h = (mix(0.055, 0.13, r_fac) + s_fwd * mix(0.005, 0.012, r_fac)) * width_scale;
	let perp_h = abs(dot(to_l.xz, right_xz));
	if (perp_h >= sigma_h * 3.0) {
		return 0.0;
	}
	let h_above = max(dot(to_l, n), 0.08);
	let slant_d = sqrt(s_fwd * s_fwd + h_above * h_above);
	let sin_elev_l = h_above / max(slant_d, 0.25);
	let sigma_e = mix(0.055, 0.135, r_fac);
	let d_elev = (sin_elev_l - sin_elev_v) / sigma_e;
	if (abs(d_elev) >= 3.0) {
		return 0.0;
	}
	let long_env = exp(-0.5 * d_elev * d_elev);
	let lat_env = exp(-0.5 * (perp_h * perp_h) / max(sigma_h * sigma_h, 0.0008));
	let t_z = clamp(s_fwd / 24.0, 0.0, 1.0);
	let one_mz = 1.0 - t_z * t_z;
	return lat_env * long_env * (one_mz * one_mz) / (1.0 + 0.055 * s_fwd + 0.0014 * s_fwd * s_fwd);
}

fn eval_street_lights(
	world_pos: vec3<f32>,
	eff_normal: vec3<f32>,
	view_dir: vec3<f32>,
	eff_base: vec3<f32>,
	metallic: f32,
	eff_rough: f32,
	damp: f32,
	dist: f32,
) -> vec3<f32> {
	if (dist > 114.0 || !street_in_bounds(world_pos)) {
		return vec3<f32>(0.0, 0.0, 0.0);
	}

	let n_raw = normalize(eff_normal);
	let n = select(-n_raw, n_raw, dot(n_raw, view_dir) >= 0.0);
	let near_fade = 1.0 - smoothstep(68.0, 114.0, dist);
	let do_diff = near_fade > 0.002;
	// Real 3D SSR covers 0..340m reflections; limit point-emitter specular glints to near-camera (<56m) to avoid long loops.
	let do_wet = damp > 0.08 && n.y > 0.72 && dist < 56.0;
	if (!do_diff && !do_wet) {
		return vec3<f32>(0.0, 0.0, 0.0);
	}

	let max_s = max(street_lights.bounds_max.w - 1.0, 0.0);
	let sz = u32(clamp((world_pos.z - street_lights.bounds_min.z) * street_lights.bounds_min.w, 0.0, max_s));
	let meta = street_lights.slice_meta[sz];
	let idx_start = select(meta.x, meta.z, do_wet);
	let idx_end = select(meta.y, meta.w, do_wet);
	if (idx_end <= idx_start) {
		return vec3<f32>(0.0, 0.0, 0.0);
	}

	let m = clamp(metallic, 0.0, 1.0);
	let r = clamp(eff_rough, 0.025, 1.0);
	let alpha = r * r;
	let a2 = max(alpha * alpha, 0.0012);
	let kd_color = eff_base * (1.0 - m);
	let f0 = mix(vec3<f32>(0.04), eff_base, m);
	let ndotv = max(dot(n, view_dir), 0.001);
	let one_m_v = clamp(1.0 - ndotv, 0.0, 1.0);
	let pow5 = one_m_v * one_m_v * one_m_v * one_m_v * one_m_v;
	let f_schlick = f0 + (vec3<f32>(1.0, 1.0, 1.0) - f0) * (pow5 * (1.0 - r * 0.45));

	let refl = reflect(-view_dir, n);
	let refl_xz_len = length(refl.xz);
	let inv_refl_xz = 1.0 / max(refl_xz_len, 0.0001);
	let fwd_xz = vec2<f32>(
		select(0.0, refl.x * inv_refl_xz, refl_xz_len > 0.001),
		select(-1.0, refl.z * inv_refl_xz, refl_xz_len > 0.001),
	);
	let right_xz = vec2<f32>(-fwd_xz.y, fwd_xz.x);
	let sin_elev_v = clamp(dot(view_dir, n), 0.03, 0.85);
	let wet_fresnel = mix(0.06, 0.65, one_m_v * one_m_v * one_m_v * one_m_v) * damp;
	let road_corridor = abs(world_pos.x) < 14.5;

	var acc = vec3<f32>(0.0, 0.0, 0.0);
	var wet_glint_acc = vec3<f32>(0.0, 0.0, 0.0);
	var k: u32 = idx_start;

	for (var step: u32 = 0u; step < 512u; step = step + 1u) {
		if (k >= idx_end) {
			break;
		}
		let Lgt = street_lights.lights[k];
		let to_l = Lgt.pos_rad.xyz - world_pos;
		let rad = Lgt.pos_rad.w;
		let kind_w = Lgt.color_kind.w;
		let is_lamp = kind_w < 0.5;
		let is_lantern = kind_w > 0.5 && kind_w < 1.5;
		let is_shop = kind_w > 2.5 && kind_w < 3.5;

		if (do_diff && abs(to_l.z) < rad && abs(to_l.x) < rad) {
			let d2 = dot(to_l, to_l);
			if (d2 < rad * rad) {
				let d = sqrt(max(d2, 0.04));
				let l_dir = to_l / d;
				let ndotl = dot(n, l_dir);

				let base_wrap = select(0.12, 0.26, kind_w >= 0.5 && kind_w <= 2.5);
				let wrap = select(base_wrap, 0.55, is_shop);
				let ndotl_w = clamp((ndotl + wrap) / (1.0 + wrap), 0.0, 1.0);

				let t_rad = clamp(d / max(rad, 0.25), 0.0, 1.0);
				let one_m = 1.0 - t_rad * t_rad;
				let win = one_m * one_m;
				let decay_k = select(select(0.22, 0.14, is_shop), 0.16, is_lantern);
				let phys = 1.0 / (1.0 + decay_k * d2);

				var dir_mask = 1.0;
				if (Lgt.dir_param.w > 0.01) {
					let out_cos = dot(-l_dir, Lgt.dir_param.xyz);
					let hemi = smoothstep(-0.22, 0.38, out_cos);
					dir_mask = mix(1.0, hemi, Lgt.dir_param.w);
				}

				let atten_diff = win * phys * dir_mask;
				if (atten_diff > 0.0004 && ndotl_w > 0.001) {
					let vis = eval_voxel_visibility(world_pos, n, Lgt.pos_rad.xyz, d);
					let h_vec = normalize(view_dir + l_dir);
					let ndoth = max(dot(n, h_vec), 0.0);
					let denom = ndoth * ndoth * (a2 - 1.0) + 1.0;
					let d_ggx = min(a2 / max(3.14159265 * denom * denom, 0.015), 16.0);
					let spec = f_schlick * (d_ggx * 0.16 * max(ndotl, 0.0));
					let diff = kd_color * (ndotl_w * 0.52);
					let front_mask = smoothstep(-0.15, 0.15, ndotl);
					let shop_bounce = select(vec3<f32>(0.0, 0.0, 0.0), (kd_color * 0.28 + vec3<f32>(0.020, 0.015, 0.011)) * (win * front_mask), is_shop);
					acc = acc + Lgt.color_kind.rgb * ((diff + shop_bounce + spec) * (atten_diff * vis));
				}
			}
		}

		// Crisp vertical specular highlights for Shotengai streetlamps, hanging lanterns, signs & warm shopfronts.
		if (do_wet) {
			let ok_corridor = !road_corridor || abs(Lgt.pos_rad.x) < 24.0;
			let h_above = dot(to_l, n);
			if (ok_corridor && h_above > 0.10 && h_above < 25.0) {
				var g = 0.0;
				if (is_lantern) {
					let g0 = eval_wet_point_glint(to_l + vec3<f32>(0.0, -0.04, -0.58), n, fwd_xz, right_xz, sin_elev_v, r, 0.72);
					let g1 = eval_wet_point_glint(to_l + vec3<f32>(0.0, 0.04, 0.58), n, fwd_xz, right_xz, sin_elev_v, r, 0.72);
					g = (g0 + g1) * 0.60;
				} else {
					let w_sc = select(select(0.88, 1.30, is_shop), 1.02, is_lamp);
					g = eval_wet_point_glint(to_l, n, fwd_xz, right_xz, sin_elev_v, r, w_sc);
				}
				if (g > 0.0005) {
					let max_c = max(Lgt.color_kind.x, max(Lgt.color_kind.y, Lgt.color_kind.z));
					let warm_core = mix(Lgt.color_kind.rgb, vec3<f32>(1.0, 0.95, 0.84) * max_c, select(0.28, 0.65, is_lamp || is_lantern));
					let gain = select(select(0.62, 0.16, is_shop), select(1.75, 2.15, is_lamp), is_lamp || is_lantern);
					wet_glint_acc = wet_glint_acc + warm_core * (g * wet_fresnel * gain);
				}
			}
		}

		k = k + 1u;
	}

	let acc_luma = dot(acc, vec3<f32>(0.2126, 0.7152, 0.0722));
	let diff_out = (acc / (1.0 + acc_luma * 0.42)) * near_fade;
	let glint_luma = dot(wet_glint_acc, vec3<f32>(0.2126, 0.7152, 0.0722));
	let glint_out = wet_glint_acc / (1.0 + glint_luma * 0.25);
	return diff_out + glint_out;
}

fn eval_street_glass_glow(world_pos: vec3<f32>, world_normal: vec3<f32>, view_dir: vec3<f32>) -> vec3<f32> {
	if (abs(world_pos.x) > 95.0 || !street_in_bounds(world_pos)) {
		return vec3<f32>(0.0, 0.0, 0.0);
	}
	let max_s = max(street_lights.bounds_max.w - 1.0, 0.0);
	let sz = u32(clamp((world_pos.z - street_lights.bounds_min.z) * street_lights.bounds_min.w, 0.0, max_s));
	let meta = street_lights.slice_meta[sz];
	let idx_start = meta.x;
	let idx_end = meta.y;
	if (idx_end <= idx_start) {
		return vec3<f32>(0.0, 0.0, 0.0);
	}
	let n = normalize(world_normal);
	let rim = 0.45 + 0.55 * pow(clamp(1.0 - abs(dot(n, view_dir)), 0.0, 1.0), 1.6);
	var glow = vec3<f32>(0.0, 0.0, 0.0);
	var k: u32 = idx_start;
	for (var step: u32 = 0u; step < 384u; step = step + 1u) {
		if (k >= idx_end) {
			break;
		}
		let Lgt = street_lights.lights[k];
		if (Lgt.color_kind.w > 2.5 && Lgt.color_kind.w < 3.5) {
			let to_l = Lgt.pos_rad.xyz - world_pos;
			if (abs(to_l.z) < 6.0 && abs(to_l.x) < 6.0) {
				let d2 = dot(to_l, to_l);
				if (d2 < 36.0) {
					let t = clamp(sqrt(d2) / 6.0, 0.0, 1.0);
					let one_m = 1.0 - t * t;
					glow = glow + Lgt.color_kind.rgb * (one_m * one_m * (0.045 + 0.12 * rim));
				}
			}
		}
		k = k + 1u;
	}
	return glow;
}
`

func StreetLightWGSLAt(group, binding uint32) string {
	return fmt.Sprintf("%s\n@group(%d) @binding(%d) var<uniform> street_lights: StreetLightUniform;\n%s",
		streetLightStructsWGSL, group, binding, streetLightFunctionsWGSL)
}

const (
	houseRoomTexW = 64
	houseRoomTexH = 128

	// HighriseLightUniformSize = inv_t1 (64) + inv_t2 (64) + podium_glow (16) + sky_garden_glow (16) + slots (16) = 176 bytes.
	HighriseLightUniformSize = 176
)

type houseRoomCell struct {
	col, row int
	matName  string
	baseCol  math3d.Vec3
}

type highriseLightSystem struct {
	buf               *gpu.Buffer
	tex               *gpu.Texture
	texData           []byte
	raw               [HighriseLightUniformSize]byte
	invT1             math3d.Mat4
	invT2             math3d.Mat4
	interiorSlot      float32
	concreteSlot      float32
	spandrelSlot      float32
	enabled           bool
	hasRealtimeArcade bool
	podiumMats        []string
	skyGardenMats     []string
	rooms             []houseRoomCell
}

func NewHighriseLightSystem(cx *core.Scope, dev *gpu.Device) (*highriseLightSystem, error) {
	if dev == nil {
		return nil, gpu.Error{Code: gpu.ErrDeviceLost, Message: "highrise_lights: nil device"}
	}
	buf, err := dev.CreateBuffer(cx, gpu.BufferDesc{
		Label:    "street.highrise_lights.uniform",
		Size:     HighriseLightUniformSize,
		Usage:    gpu.UsageUniform,
		Retained: true,
	})
	if err != nil {
		return nil, err
	}
	tex, err := dev.CreateTexture(cx, gpu.TextureDesc{
		Label:    "street.highrise_lights.rooms",
		Width:    houseRoomTexW,
		Height:   houseRoomTexH,
		Format:   gpu.FormatRGBA8Unorm,
		Usage:    gpu.TextureSampled | gpu.TextureCopyDst,
		Retained: true,
	})
	if err != nil {
		return nil, err
	}
	sys := &highriseLightSystem{
		buf:     buf,
		tex:     tex,
		texData: make([]byte, houseRoomTexW*houseRoomTexH*4),
	}
	dev.WriteTexture(tex, gpu.TextureCopy{Texture: tex}, sys.texData, gpu.DataLayout{
		BytesPerRow:  houseRoomTexW * 4,
		RowsPerImage: houseRoomTexH,
	})
	dev.WriteBuffer(buf, 0, sys.raw[:])
	return sys, nil
}

func (s *highriseLightSystem) Buffer() *gpu.Buffer   { return s.buf }
func (s *highriseLightSystem) Texture() *gpu.Texture { return s.tex }

func housePointToRoomCell(x, y, z float32, windowsLong int, openHalfW, halfW, endCorrX float32, maxGlazedFloor, rowOffset int) (int, int, bool) {
	ax := float32(math.Abs(float64(x)))
	az := float32(math.Abs(float64(z)))
	if ax >= halfW || az >= 20.0 {
		return 0, 0, false
	}
	f := int(math.Floor(float64((y - 34.0) / 4.0)))
	if f < 2 || f > maxGlazedFloor || f == 19 || f == 20 || f == 38 || f == 39 {
		return 0, 0, false
	}
	var col int
	if ax >= endCorrX && az < 14.0 {
		iz := int(math.Floor(float64((z + 14.0) / 4.0)))
		if iz < 0 {
			iz = 0
		} else if iz > 6 {
			iz = 6
		}
		if x > 0 {
			col = 40 + iz
		} else {
			col = 47 + iz
		}
	} else if az >= 10.0 {
		ix := int(math.Floor(float64((x + openHalfW) / 4.0)))
		if ix < 0 {
			ix = 0
		} else if ix >= windowsLong {
			ix = windowsLong - 1
		}
		if z < 0 {
			col = ix
		} else {
			col = 20 + ix
		}
	} else {
		return 0, 0, false
	}
	return col, rowOffset + f, true
}

func (s *highriseLightSystem) BuildFromScene(sc *streetScene) {
	if s == nil || sc == nil || sc.HighriseInstStart >= sc.HighriseInstEnd || sc.HighriseInstEnd > len(sc.Instances) {
		return
	}
	invT1, ok1 := sc.HighriseWorld.Inverse()
	if !ok1 {
		return
	}
	const (
		spineX           = 76.0/2.0 + 42.0/2.0
		secondRadius     = 84.0/2.0 + 42.0/2.0
		secondOutwardRad = 30.0 * math.Pi / 180.0
		secondRotYRad    = 210.0 * math.Pi / 180.0
	)
	secondCenterX := float32(spineX + secondRadius*math.Cos(secondOutwardRad))
	secondCenterZ := float32(-(secondRadius * math.Sin(secondOutwardRad)))
	tower2Local := math3d.TRS(
		math3d.Vec3{X: secondCenterX, Y: 0, Z: secondCenterZ},
		math3d.QuatFromAxisAngle(math3d.Vec3{X: 0, Y: 1, Z: 0}, float32(secondRotYRad)),
		math3d.Vec3{X: 1, Y: 1, Z: 1},
	)
	invTower2Local, ok2 := tower2Local.Inverse()
	if !ok2 {
		return
	}
	s.invT1 = invT1
	s.invT2 = invTower2Local.Mul(invT1)

	type cellKey struct {
		matID int
		col   int
		row   int
	}
	seen := make(map[cellKey]struct{}, 512)
	seenPodium := make(map[string]struct{}, 4)
	seenSkyGarden := make(map[string]struct{}, 4)
	s.rooms = s.rooms[:0]
	s.podiumMats = s.podiumMats[:0]
	s.skyGardenMats = s.skyGardenMats[:0]
	s.hasRealtimeArcade = false
	s.interiorSlot = -1
	s.concreteSlot = -1
	s.spandrelSlot = -1

	for _, inst := range sc.Instances[sc.HighriseInstStart:sc.HighriseInstEnd] {
		if inst.MeshID < 0 || inst.MeshID >= len(sc.Meshes) {
			continue
		}
		toT1 := s.invT1.Mul(inst.World)
		toT2 := s.invT2.Mul(inst.World)
		sm := sc.Meshes[inst.MeshID]
		for _, p := range sm.Primitives {
			if p.MaterialID < 0 || p.MaterialID >= len(sc.Materials) {
				continue
			}
			mat := sc.Materials[p.MaterialID]
			slot := float32(min(p.MaterialID+1, 1023))
			switch mat.Name {
			case "House_Interior_Wall":
				s.interiorSlot = slot
			case "Concrete":
				s.concreteSlot = slot
			case "Spandrel":
				s.spandrelSlot = slot
			}
			info, ok := classifyEmissiveMaterial(mat.Name)
			if !ok {
				continue
			}
			if info.mode == "realtime" {
				if info.isArcade {
					s.hasRealtimeArcade = true
				}
				// Emissive_Realtime_* fixtures spawn real 3D point lights in streetLightSystem.
				continue
			}
			if info.isPodium {
				if _, exists := seenPodium[mat.Name]; !exists {
					seenPodium[mat.Name] = struct{}{}
					s.podiumMats = append(s.podiumMats, mat.Name)
				}
				continue
			}
			if info.group < 0 {
				if _, exists := seenSkyGarden[mat.Name]; !exists {
					seenSkyGarden[mat.Name] = struct{}{}
					s.skyGardenMats = append(s.skyGardenMats, mat.Name)
				}
				continue
			}
			baseCol := info.color
			if mat.PBR.Emissive.LenSq() > 1e-5 {
				baseCol = mat.PBR.Emissive
			}
			pos := p.Mesh.Positions
			for _, v := range pos {
				v1 := toT1.TransformPoint(v)
				col, row, ok := housePointToRoomCell(v1.X, v1.Y, v1.Z, 18, 36.0, 38.0, 32.0, 37, 0)
				if !ok {
					v2 := toT2.TransformPoint(v)
					col, row, ok = housePointToRoomCell(v2.X, v2.Y, v2.Z, 20, 40.0, 42.0, 36.0, 56, 64)
				}
				if !ok {
					continue
				}
				k := cellKey{matID: p.MaterialID, col: col, row: row}
				if _, exists := seen[k]; !exists {
					seen[k] = struct{}{}
					s.rooms = append(s.rooms, houseRoomCell{
						col:     col,
						row:     row,
						matName: mat.Name,
						baseCol: baseCol,
					})
				}
			}
		}
	}
	s.enabled = len(s.rooms) > 0 && (s.interiorSlot >= 0 || s.concreteSlot >= 0)
}

func (s *highriseLightSystem) Update(dev *gpu.Device, hour float64, atmo AtmosphereState) {
	if s == nil || dev == nil {
		return
	}
	clear(s.texData)
	sunUpFactor := max(0.0, min(1.0, float64(atmo.SunDir.Y)*3.0+0.15))
	warmWhite := math3d.Vec3{X: 1.0, Y: 0.945, Z: 0.863}

	if s.enabled {
		for _, rc := range s.rooms {
			inten, ok := stackLampIntensity(rc.matName, hour, sunUpFactor)
			if !ok || inten <= 0.04 {
				continue
			}
			scale := float32(min(1.35, inten/1.85))
			col := rc.baseCol.Norm()
			// Normalize base emissive hue and blend slightly toward warm white like Web's lerp(0xfff1dc, 0.28).
			maxC := max(rc.baseCol.X, max(rc.baseCol.Y, rc.baseCol.Z))
			if maxC > 1e-4 {
				col = rc.baseCol.Scale(1.0 / maxC)
			} else {
				col = warmWhite
			}
			col = col.Scale(0.88).Add(warmWhite.Scale(0.12)).Scale(scale)
			pIdx := (rc.row*houseRoomTexW + rc.col) * 4
			r := byte(min(255, int(math.Round(float64(col.X)*255.0))))
			g := byte(min(255, int(math.Round(float64(col.Y)*255.0))))
			b := byte(min(255, int(math.Round(float64(col.Z)*255.0))))
			if r > s.texData[pIdx] {
				s.texData[pIdx] = r
			}
			if g > s.texData[pIdx+1] {
				s.texData[pIdx+1] = g
			}
			if b > s.texData[pIdx+2] {
				s.texData[pIdx+2] = b
			}
			s.texData[pIdx+3] = 255
		}
	}
	dev.WriteTexture(s.tex, gpu.TextureCopy{Texture: s.tex}, s.texData, gpu.DataLayout{
		BytesPerRow:  houseRoomTexW * 4,
		RowsPerImage: houseRoomTexH,
	})

	putF32 := func(off int, v float32) {
		binary.LittleEndian.PutUint32(s.raw[off:off+4], math.Float32bits(v))
	}
	for i := range 16 {
		putF32(i*4, s.invT1[i])
		putF32(64+i*4, s.invT2[i])
	}
	var podiumInten float64
	for _, mName := range s.podiumMats {
		if v, ok := stackLampIntensity(mName, hour, sunUpFactor); ok && v > podiumInten {
			podiumInten = v
		}
	}
	if len(s.podiumMats) == 0 {
		podiumInten, _ = stackLampIntensity("Emissive_Baked_Warm_Podium", hour, sunUpFactor)
	}
	var pgR, pgG, pgB float32
	if s.enabled && podiumInten > 0.04 {
		ps := float32(min(1.05, (podiumInten/2.2)*0.88))
		pgR, pgG, pgB = 1.0*ps, 0.91*ps, 0.76*ps
	}
	putF32(128, pgR)
	putF32(132, pgG)
	putF32(136, pgB)
	if s.enabled {
		putF32(140, 1.0)
	} else {
		putF32(140, 0.0)
	}

	var skyGardenInten float64
	for _, mName := range s.skyGardenMats {
		if v, ok := stackLampIntensity(mName, hour, sunUpFactor); ok && v > skyGardenInten {
			skyGardenInten = v
		}
	}
	var sgR, sgG, sgB float32
	if s.enabled && skyGardenInten > 0.04 {
		gs := float32(min(1.05, (skyGardenInten/3.2)*0.92))
		sgR, sgG, sgB = 1.0*gs, 0.88*gs, 0.72*gs
	}
	putF32(144, sgR)
	putF32(148, sgG)
	putF32(152, sgB)
	putF32(156, 0.0)

	arcadeBounceScale := float32(1.0)
	if s.hasRealtimeArcade {
		// Real 3D point lights (Emissive_Realtime_*_Arcade) illuminate the arcade directly;
		// keep only a subtle indirect soffit bounce in the pre-baked term.
		arcadeBounceScale = 0.24
	}
	putF32(160, s.interiorSlot)
	putF32(164, s.concreteSlot)
	putF32(168, s.spandrelSlot)
	putF32(172, arcadeBounceScale)
	dev.WriteBuffer(s.buf, 0, s.raw[:])
}

const highriseLightFunctionsWGSL = `
struct HighriseLightUniform {
	inv_t1: mat4x4<f32>,
	inv_t2: mat4x4<f32>,
	podium_glow: vec4<f32>,
	sky_garden_glow: vec4<f32>,
	slots: vec4<f32>,
}

fn house_sample_tower(
	lp: vec3<f32>,
	fn_local: vec3<f32>,
	windows_long: f32,
	open_half_w: f32,
	half_w: f32,
	end_corr_x: f32,
	max_glazed_floor: f32,
	row_offset: f32,
) -> vec3<f32> {
	let ax = abs(lp.x);
	let az = abs(lp.z);
	let fy = (lp.y - 34.0) / 4.0;
	let f = floor(fy);
	let in_footprint = ax < half_w && az < 20.0;
	let in_floors = f >= 2.0 && f <= max_glazed_floor;
	let is_ew = ax >= end_corr_x && az < 14.0;
	let is_ns = !is_ew && az >= 10.0;
	let in_room = in_footprint && in_floors && (is_ew || is_ns);

	let ux_raw = (lp.x + open_half_w) / 4.0;
	let uz_raw = (lp.z + 14.0) / 4.0;
	let ix = clamp(floor(ux_raw), 0.0, windows_long - 1.0);
	let iz = clamp(floor(uz_raw), 0.0, 6.0);
	let ns_col = select(ix + 20.0, ix, lp.z < 0.0);
	let ew_col = select(iz + 47.0, iz + 40.0, lp.x > 0.0);
	let col = i32(clamp(select(ns_col, ew_col, is_ew), 0.0, 63.0));
	let row = i32(clamp(f + row_offset, 0.0, 127.0));
	let sampled = textureLoad(house_room_tex, vec2<i32>(col, row), 0).rgb;

	// 3D per-room shading from the ceiling fixture so rooms show real depth,
	// wall/floor/ceiling contrast, and corner AO instead of flat stickers.
	let y_frac = clamp(fract(fy), 0.0, 1.0);
	let u_frac = clamp(select(fract(ux_raw), fract(uz_raw), is_ew), 0.0, 1.0);
	let d_ns = clamp((20.0 - az) / 10.0, 0.0, 1.0);
	let d_ew = clamp((half_w - ax) / max(half_w - end_corr_x, 1.0), 0.0, 1.0);
	let d_frac = select(d_ns, d_ew, is_ew);

	// Vector from surface point to ceiling lamp center in normalized room space (4m x 4m x ~8m).
	let to_lamp_room = vec3<f32>((0.5 - u_frac) * 4.0, (0.92 - y_frac) * 4.0, (0.42 - d_frac) * 7.0);
	let lamp_dist2 = dot(to_lamp_room, to_lamp_room);
	let lamp_dir_room = to_lamp_room * inverseSqrt(max(lamp_dist2, 0.05));

	// Map room-local normal (u, y, d) to match (u, y, d) axes of to_lamp_room.
	let fn_u = select(fn_local.x, fn_local.z, is_ew);
	let fn_d = select(
		select(-fn_local.z, fn_local.z, lp.z < 0.0),
		select(-fn_local.x, fn_local.x, lp.x > 0.0),
		is_ew,
	);
	let n_room = normalize(vec3<f32>(fn_u, fn_local.y, fn_d) + vec3<f32>(0.0, 0.0001, 0.0));
	let ndotl = max(dot(n_room, lamp_dir_room), 0.0);

	// Distance falloff + corner AO (darkens room corners & floor/ceiling creases).
	let atten = 1.0 / (1.0 + lamp_dist2 * 0.085);
	let u_edge = min(u_frac, 1.0 - u_frac) * 2.0;
	let y_edge = min(y_frac, 1.0 - y_frac) * 2.0;
	let d_edge = min(d_frac, 1.0 - d_frac) * 2.0;
	let corner_ao = (0.62 + 0.38 * smoothstep(0.0, 0.35, u_edge)) *
		(0.68 + 0.32 * smoothstep(0.0, 0.30, y_edge)) *
		(0.75 + 0.25 * smoothstep(0.0, 0.25, d_edge));

	// Ceiling soffit bounce vs direct wall/floor illumination.
	let is_ceiling = fn_local.y < -0.5;
	let ceiling_bounce = 0.28 + 0.38 * atten;
	let direct_room = (0.14 + 0.92 * ndotl) * (0.45 + 0.95 * atten);
	let shade = select(direct_room, ceiling_bounce, is_ceiling) * corner_ao;

	return select(vec3<f32>(0.0), sampled * shade, in_room);
}

fn eval_highrise_lights(
	world_pos: vec3<f32>,
	world_n: vec3<f32>,
	view_dir: vec3<f32>,
	base_color: vec3<f32>,
	mat_id: f32,
) -> vec3<f32> {
	if (house_lights.podium_glow.w < 0.5) {
		return vec3<f32>(0.0);
	}
	let is_interior = abs(mat_id - house_lights.slots.x) < 0.25 && house_lights.slots.x >= 0.0;
	let is_concrete = abs(mat_id - house_lights.slots.y) < 0.25 && house_lights.slots.y >= 0.0;
	let is_spandrel = abs(mat_id - house_lights.slots.z) < 0.25 && house_lights.slots.z >= 0.0;
	if (!is_interior && !is_concrete && !is_spandrel) {
		return vec3<f32>(0.0);
	}

	let n_w = normalize(world_n);
	let facing_sign = select(-1.0, 1.0, dot(n_w, view_dir) >= 0.0);
	let facing_n = n_w * facing_sign;
	let sample_world = world_pos + facing_n * 0.25;

	let lp_raw1 = (house_lights.inv_t1 * vec4<f32>(world_pos, 1.0)).xyz;
	let lp_raw2 = (house_lights.inv_t2 * vec4<f32>(world_pos, 1.0)).xyz;
	let lp1 = (house_lights.inv_t1 * vec4<f32>(sample_world, 1.0)).xyz;
	let lp2 = (house_lights.inv_t2 * vec4<f32>(sample_world, 1.0)).xyz;
	let fn1 = normalize((house_lights.inv_t1 * vec4<f32>(facing_n, 0.0)).xyz);
	let fn2 = normalize((house_lights.inv_t2 * vec4<f32>(facing_n, 0.0)).xyz);

	let tower_light = house_sample_tower(lp1, fn1, 18.0, 36.0, 38.0, 32.0, 37.0, 0.0) +
		house_sample_tower(lp2, fn2, 20.0, 40.0, 42.0, 36.0, 56.0, 64.0);

	if (is_interior) {
		return base_color * tower_light * 1.15;
	}

	let floor_keep_dark = 1.0 - smoothstep(0.35, 0.75, facing_n.y);
	let mall_surf_mult = mix(0.18, 1.0, smoothstep(0.25, 0.65, abs(facing_n.y)));

	let pilotis_env = smoothstep(0.0, 0.25, lp_raw1.y) * (1.0 - smoothstep(7.72, 7.92, lp_raw1.y));
	let pilotis_factor = pilotis_env * mix(0.30, 0.88, smoothstep(0.4, 7.6, lp_raw1.y));

	let mall_env = smoothstep(7.78, 7.98, lp_raw1.y) * (1.0 - smoothstep(25.20, 25.82, lp_raw1.y));
	let mall_floor_frac = fract(max(lp_raw1.y - 8.0, 0.0) / 6.0);
	let mall_factor = mall_env * mix(0.58, 1.05, mall_floor_frac) * mall_surf_mult;

	// Smooth interior reveal mask: strictly 0.0 on the outer tower/arcade skin (|x|=38/42, |z|=20)
	// so outer Spandrel & Concrete stay continuous dark stone across y=38m with zero horizontal jump,
	// while fading smoothly inward across the 3.6m arch depth.
	let t1_reveal = (1.0 - smoothstep(37.10, 37.96, abs(lp_raw1.x))) * (1.0 - smoothstep(19.10, 19.96, abs(lp_raw1.z)));
	let t2_reveal = (1.0 - smoothstep(41.10, 41.96, abs(lp_raw2.x))) * (1.0 - smoothstep(19.10, 19.96, abs(lp_raw2.z)));
	let arcade_reveal = max(t1_reveal, t2_reveal);
	let arcade_y_env = smoothstep(25.85, 26.25, lp_raw1.y) * (1.0 - smoothstep(37.45, 37.96, lp_raw1.y));
	let arcade_grad = mix(0.28, 0.88, smoothstep(26.2, 36.6, lp_raw1.y));

	if (is_spandrel) {
		if (arcade_reveal > 0.001 && arcade_y_env > 0.001) {
			let soffit_w = smoothstep(0.02, -0.55, facing_n.y);
			let pier_wash = mix(0.14, 0.44, smoothstep(26.0, 35.5, lp_raw1.y));
			let arch_factor = arcade_reveal * arcade_y_env * floor_keep_dark * mix(pier_wash, arcade_grad * 0.88, soffit_w) * house_lights.slots.w;
			return base_color * house_lights.podium_glow.rgb * arch_factor;
		}
		return vec3<f32>(0.0);
	}

	let f_t1 = floor((lp1.y - 34.0) / 4.0);
	let f_t2 = floor((lp2.y - 34.0) / 4.0);
	let in_t1_refuge = abs(lp1.x) < 38.0 && abs(lp1.z) < 20.0 && (f_t1 == 19.0 || f_t1 == 20.0);
	let in_t2_refuge = abs(lp2.x) < 42.0 && abs(lp2.z) < 20.0 && (f_t2 == 19.0 || f_t2 == 20.0 || f_t2 == 38.0 || f_t2 == 39.0);
	let sky_garden_surf = select(0.45, 0.95, abs(facing_n.y) > 0.5);
	let sky_garden_light = select(vec3<f32>(0.0), house_lights.sky_garden_glow.rgb * sky_garden_surf, in_t1_refuge || in_t2_refuge);

	let arcade_concrete_factor = arcade_reveal * arcade_y_env * floor_keep_dark * arcade_grad * house_lights.slots.w;
	let podium_factor = pilotis_factor * house_lights.slots.w + mall_factor + arcade_concrete_factor;
	let podium_light = house_lights.podium_glow.rgb * podium_factor;
	return base_color * (tower_light * 1.65 + podium_light + sky_garden_light);
}
`

func HighriseLightWGSLAt(group, texBinding, bufBinding uint32) string {
	return fmt.Sprintf("@group(%d) @binding(%d) var house_room_tex: texture_2d<f32>;\n@group(%d) @binding(%d) var<uniform> house_lights: HighriseLightUniform;\n%s",
		group, texBinding, group, bufBinding, highriseLightFunctionsWGSL)
}

const (
	voxelMinX = -460.0
	voxelMaxX = 140.0
	voxelMinY = -4.0
	voxelMaxY = 284.0
	voxelMinZ = -120.0
	voxelMaxZ = 480.0

	voxelNX            = 600
	voxelNY            = 288
	voxelNZ            = 600
	voxelWordsY        = voxelNY / 32 // 9 u32s per (x,z) column
	voxelWordN         = voxelNX * voxelNZ * voxelWordsY
	VoxelOccBufferSize = voxelWordN * 4 // 12,960,000 bytes (~12.4 MB)
)

type voxelOccSystem struct {
	buf *gpu.Buffer
}

func NewVoxelOccSystem(cx *core.Scope, dev *gpu.Device) (*voxelOccSystem, error) {
	if dev == nil {
		return nil, gpu.Error{Code: gpu.ErrDeviceLost, Message: "voxel_occ: nil device"}
	}
	buf, err := dev.CreateBuffer(cx, gpu.BufferDesc{
		Label:    "street.voxel_occ.storage",
		Size:     VoxelOccBufferSize,
		Usage:    gpu.UsageStorage,
		Retained: true,
	})
	if err != nil {
		return nil, fmt.Errorf("create voxel occ buffer: %w", err)
	}
	return &voxelOccSystem{buf: buf}, nil
}

func (s *voxelOccSystem) Buffer() *gpu.Buffer {
	if s == nil {
		return nil
	}
	return s.buf
}

func isVoxelOccluderMaterial(mat streetMaterial) bool {
	if mat.AlphaMode == "BLEND" || mat.AlphaMode == "MASK" || mat.PBR.Alpha < 0.95 {
		return false
	}
	nl := strings.ToLower(mat.Name)
	if strings.HasPrefix(nl, "distant_") {
		return false
	}
	if strings.Contains(nl, "foliage") || strings.Contains(nl, "leaf") ||
		strings.Contains(nl, "tree") || strings.Contains(nl, "shrub") ||
		strings.Contains(nl, "hedge") || strings.Contains(nl, "flower") ||
		strings.Contains(nl, "glass") || strings.Contains(nl, "lens") ||
		strings.Contains(nl, "halo") || strings.Contains(nl, "glow") ||
		strings.Contains(nl, "lantern") || strings.Contains(nl, "chochin") ||
		strings.Contains(nl, "lamp") || strings.Contains(nl, "light") ||
		strings.Contains(nl, "window") || strings.Contains(nl, "stack_light") ||
		strings.Contains(nl, "stack_mall_glow") || strings.HasPrefix(nl, "emissive_") ||
		strings.Contains(nl, "louvre") || strings.Contains(nl, "mullion") ||
		strings.Contains(nl, "railing") || strings.Contains(nl, "handrail") ||
		strings.Contains(nl, "pole") || strings.Contains(nl, "trunk") {
		return false
	}
	return true
}

func (s *voxelOccSystem) BuildFromScene(dev *gpu.Device, sc *streetScene) {
	if s == nil || dev == nil || sc == nil || len(sc.Instances) == 0 {
		return
	}
	t0 := time.Now()
	words := make([]uint32, voxelWordN)

	setBit := func(p math3d.Vec3) {
		if p.X < voxelMinX || p.X >= voxelMaxX || p.Y < voxelMinY || p.Y >= voxelMaxY || p.Z < voxelMinZ || p.Z >= voxelMaxZ {
			return
		}
		ix := int(p.X - voxelMinX)
		iy := int(p.Y - voxelMinY)
		iz := int(p.Z - voxelMinZ)
		if ix < 0 || ix >= voxelNX || iy < 0 || iy >= voxelNY || iz < 0 || iz >= voxelNZ {
			return
		}
		idx := (ix*voxelNZ+iz)*voxelWordsY + (iy >> 5)
		bit := uint32(1) << uint32(iy&31)
		if atomic.LoadUint32(&words[idx])&bit == 0 {
			atomic.OrUint32(&words[idx], bit)
		}
	}

	matOcc := make([]bool, len(sc.Materials))
	for i, m := range sc.Materials {
		matOcc[i] = isVoxelOccluderMaterial(m)
	}

	workers := runtime.NumCPU()
	if workers < 1 {
		workers = 1
	}
	var nextInst atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for {
				ii := int(nextInst.Add(1) - 1)
				if ii >= len(sc.Instances) {
					return
				}
				inst := sc.Instances[ii]
				if inst.WorldMax.X < voxelMinX || inst.WorldMin.X >= voxelMaxX ||
					inst.WorldMax.Y < voxelMinY || inst.WorldMin.Y >= voxelMaxY ||
					inst.WorldMax.Z < voxelMinZ || inst.WorldMin.Z >= voxelMaxZ {
					continue
				}
				if inst.MeshID < 0 || inst.MeshID >= len(sc.Meshes) {
					continue
				}
				sm := &sc.Meshes[inst.MeshID]
				for _, p := range sm.Primitives {
					if p.MaterialID >= 0 && p.MaterialID < len(matOcc) && !matOcc[p.MaterialID] {
						continue
					}
					pos := p.Mesh.Positions
					idx := p.Mesh.Indices
					if len(pos) < 3 {
						continue
					}
					triCount := len(idx) / 3
					if len(idx) == 0 {
						triCount = len(pos) / 3
					}
					for t := range triCount {
						var i0, i1, i2 uint32
						if len(idx) > 0 {
							i0, i1, i2 = idx[t*3], idx[t*3+1], idx[t*3+2]
						} else {
							i0, i1, i2 = uint32(t*3), uint32(t*3+1), uint32(t*3+2)
						}
						if int(i0) >= len(pos) || int(i1) >= len(pos) || int(i2) >= len(pos) {
							continue
						}
						wp0 := inst.World.TransformPoint(pos[i0])
						wp1 := inst.World.TransformPoint(pos[i1])
						wp2 := inst.World.TransformPoint(pos[i2])

						tminX := min(wp0.X, min(wp1.X, wp2.X))
						tmaxX := max(wp0.X, max(wp1.X, wp2.X))
						tminY := min(wp0.Y, min(wp1.Y, wp2.Y))
						tmaxY := max(wp0.Y, max(wp1.Y, wp2.Y))
						tminZ := min(wp0.Z, min(wp1.Z, wp2.Z))
						tmaxZ := max(wp0.Z, max(wp1.Z, wp2.Z))
						if tmaxX < voxelMinX || tminX >= voxelMaxX ||
							tmaxY < voxelMinY || tminY >= voxelMaxY ||
							tmaxZ < voxelMinZ || tminZ >= voxelMaxZ {
							continue
						}
						// Thin vertical poles, lamp posts, and railings (<0.32m in both X and Z) must not stamp
						// 1m x 1m solid occlusion pillars underneath streetlamps; real walls/piers span >=0.5m along X or Z.
						if (tmaxX-tminX) < 0.32 && (tmaxZ-tminZ) < 0.32 {
							continue
						}

						span := max(tmaxX-tminX, max(tmaxY-tminY, tmaxZ-tminZ))
						if span <= 1.25 {
							setBit(wp0)
							setBit(wp1)
							setBit(wp2)
							setBit(wp0.Add(wp1).Add(wp2).Scale(1.0 / 3.0))
							continue
						}
						steps := int(math.Ceil(float64(span)))
						if steps > 10 {
							steps = 10
						}
						inv := float32(1.0) / float32(steps)
						for iu := 0; iu <= steps; iu++ {
							u := float32(iu) * inv
							for iv := 0; iv <= steps-iu; iv++ {
								v := float32(iv) * inv
								w := 1.0 - u - v
								pt := math3d.Vec3{
									X: wp0.X*w + wp1.X*u + wp2.X*v,
									Y: wp0.Y*w + wp1.Y*u + wp2.Y*v,
									Z: wp0.Z*w + wp1.Z*u + wp2.Z*v,
								}
								setBit(pt)
							}
						}
					}
				}
			}
		}()
	}
	wg.Wait()

	raw := unsafe.Slice((*byte)(unsafe.Pointer(&words[0])), len(words)*4)
	dev.WriteBuffer(s.buf, 0, raw)
	fmt.Printf("Voxel occlusion grid built (%dx%dx%d, %.1f MB) in %.1fms\n",
		voxelNX, voxelNY, voxelNZ, float64(len(raw))/(1024*1024), time.Since(t0).Seconds()*1000)
}

const voxelOccFunctionsWGSL = `
fn voxel_is_solid(p: vec3<f32>) -> bool {
	if (p.x < -460.0 || p.x >= 140.0 || p.y < -4.0 || p.y >= 284.0 || p.z < -120.0 || p.z >= 480.0) {
		return false;
	}
	let ix = min(u32(p.x + 460.0), 599u);
	let iy = min(u32(p.y + 4.0), 287u);
	let iz = min(u32(p.z + 120.0), 599u);
	let word_idx = (ix * 600u + iz) * 9u + (iy >> 5u);
	let bit = 1u << (iy & 31u);
	return (voxel_occ[word_idx] & bit) != 0u;
}

fn eval_voxel_visibility(world_pos: vec3<f32>, surface_n: vec3<f32>, light_pos: vec3<f32>, dist_to_light: f32) -> f32 {
	let in_front = dot(surface_n, light_pos - world_pos) > 0.0;
	if (in_front && dist_to_light <= 1.8) {
		return 1.0;
	}
	// Offset ray start along the camera-facing surface normal so horizontal floors, planter curbs,
	// and curved arch vaults never graze their own 1m staircase voxels.
	let start_pos = world_pos + surface_n * min(1.08, dist_to_light * 0.32);
	let seg = light_pos - start_pos;
	let seg_len = length(seg);
	if (in_front && seg_len <= 1.6) {
		return 1.0;
	}
	let dir = seg / max(seg_len, 0.001);
	let t0 = 0.90;
	let t1 = seg_len - 1.65;
	if (t1 <= t0) {
		return select(0.35, 1.0, in_front);
	}
	let span = t1 - t0;
	var hits: u32 = 0u;
	let steps: u32 = select(6u, 8u, span > 10.0);
	let inv_steps = 1.0 / f32(steps);
	for (var i: u32 = 0u; i < steps; i = i + 1u) {
		let t = t0 + span * ((f32(i) + 0.5) * inv_steps);
		if (voxel_is_solid(start_pos + dir * t)) {
			hits = hits + 1u;
			if (hits >= 2u) {
				let ray_vis = 0.08;
				if (in_front) {
					return mix(1.0, ray_vis, smoothstep(1.8, 3.0, dist_to_light));
				}
				return ray_vis;
			}
		}
	}
	let ray_vis = select(1.0, 0.35, hits == 1u);
	if (in_front) {
		return mix(1.0, ray_vis, smoothstep(1.8, 3.0, dist_to_light));
	}
	return ray_vis;
}
`

func VoxelOccWGSLAt(group, binding uint32) string {
	return fmt.Sprintf("@group(%d) @binding(%d) var<storage, read> voxel_occ: array<u32>;\n%s",
		group, binding, voxelOccFunctionsWGSL)
}
