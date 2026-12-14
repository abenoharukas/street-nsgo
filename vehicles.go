package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/nsgo-dev/game/pkg/gltf"
	"github.com/nsgo-dev/game/pkg/math3d"
	"github.com/nsgo-dev/game/pkg/render3d"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/gpu"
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

type dynVehicleProto struct {
	Key       string
	MeshBase  int
	BaseInsts []streetInstance
}

// appendRoadTrafficVehicles loads the 4 clean CAD vehicle GLBs into out.DynVehicles
// so renderer.go can draw them dynamically as moving instances driven by town-sim.js.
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

	for _, s := range specs {
		p := filepath.Join(dir, s.file)
		if _, err := os.Stat(p); err != nil {
			continue
		}
		tmp := &streetScene{}
		if err := appendGLB(tmp, p, math3d.Mat4Identity()); err != nil {
			continue
		}
		// Give headlamps and taillamps subtle emissive glow for dusk/night visibility,
		// and render vehicle glass as dark glossy tinted glass so the cabin isn't hollow.
		for mi := range tmp.Materials {
			nl := strings.ToLower(tmp.Materials[mi].Name)
			if nl == "headlamp" && tmp.Materials[mi].PBR.Emissive.LenSq() < 0.01 {
				tmp.Materials[mi].PBR.Emissive = math3d.Vec3{X: 0.95, Y: 0.88, Z: 0.70}
			} else if nl == "taillamp" && tmp.Materials[mi].PBR.Emissive.LenSq() < 0.01 {
				tmp.Materials[mi].PBR.Emissive = math3d.Vec3{X: 0.90, Y: 0.12, Z: 0.08}
			} else if nl == "glass" {
				tmp.Materials[mi].AlphaMode = "OPAQUE"
				tmp.Materials[mi].PBR.Alpha = 1.0
				tmp.Materials[mi].PBR.BaseColor = math3d.Vec3{X: 0.04, Y: 0.06, Z: 0.09}
				tmp.Materials[mi].PBR.Roughness = 0.08
				tmp.Materials[mi].PBR.Metallic = 0.25
			}
		}
		baseInsts := append([]streetInstance(nil), tmp.Instances...)
		tmp.Instances = nil
		meshBase := len(out.Meshes)
		appendSubScene(out, tmp)
		out.DynVehicles = append(out.DynVehicles, dynVehicleProto{
			Key:       s.key,
			MeshBase:  meshBase,
			BaseInsts: baseInsts,
		})
	}
}

const maxDynVehicleInstances = 64

type dynGPUProto struct {
	key        string
	vb         *gpu.Buffer
	ib         *gpu.Buffer
	indexCount uint32
	firstInst  uint32
	instCount  uint32
}

type dynVehicleRenderer struct {
	dev      *gpu.Device
	pipe     *gpu.Pipeline
	gbufPipe *gpu.Pipeline
	buf      *gpu.Buffer
	protos   []dynGPUProto
	keyMap   map[string]int
	matBuf   [maxDynVehicleInstances * 64]byte
}

func (d *dynVehicleRenderer) init(
	cx *core.Scope,
	dev *gpu.Device,
	baseLayouts []*gpu.BindGroupLayout,
	colorFmt gpu.TextureFormat,
	depthFmt gpu.TextureFormat,
	samples int,
	shaderWGSL string,
	gbufWGSL string,
) error {
	d.dev = dev
	var err error
	d.buf, err = dev.CreateBuffer(cx, gpu.BufferDesc{
		Label:    "street.dyn_models_vb",
		Usage:    gpu.UsageVertex | gpu.UsageCopyDst,
		Size:     uint64(maxDynVehicleInstances * 64),
		Retained: true,
	})
	if err != nil {
		return fmt.Errorf("dyn buf: %w", err)
	}
	mod, err := gpu.CompileWGSL(shaderWGSL)
	if err != nil {
		return fmt.Errorf("compile dyn wgsl: %w", err)
	}
	instVLayout := gpu.VertexBufferLayout{
		Stride:   64,
		StepMode: gpu.StepInstance,
		Attributes: []gpu.VertexAttribute{
			{Format: gpu.VertexFloat32x4, Offset: 0, Location: 4},
			{Format: gpu.VertexFloat32x4, Offset: 16, Location: 5},
			{Format: gpu.VertexFloat32x4, Offset: 32, Location: 6},
			{Format: gpu.VertexFloat32x4, Offset: 48, Location: 7},
		},
	}
	d.pipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.dyn_vehicles",
		Layouts:       baseLayouts,
		Vertex:        gpu.ShaderStage{Module: mod, EntryPoint: "vs_dyn"},
		Fragment:      gpu.ShaderStage{Module: mod, EntryPoint: "fs_main"},
		VertexBuffers: []gpu.VertexBufferLayout{render3d.StaticBatchVertexLayout(), instVLayout},
		SampleCount:   samples,
		Primitive: gpu.PrimitiveState{
			Topology:  gpu.TopologyTriangleList,
			FrontFace: gpu.FrontCCW,
			CullMode:  gpu.CullBack,
		},
		DepthStencil: &gpu.DepthStencilState{
			Format:       depthFmt,
			DepthWrite:   true,
			DepthCompare: gpu.CompareLess,
		},
		Targets: []gpu.ColorTargetState{{
			Format:    colorFmt,
			WriteMask: gpu.ColorWriteAll,
		}},
	})
	if err != nil {
		return fmt.Errorf("create dyn pipeline: %w", err)
	}
	gbufMod, err := gpu.CompileWGSL(gbufWGSL)
	if err != nil {
		return fmt.Errorf("compile dyn gbuf wgsl: %w", err)
	}
	d.gbufPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.dyn_vehicles_gbuf",
		Layouts:       baseLayouts,
		Vertex:        gpu.ShaderStage{Module: gbufMod, EntryPoint: "vs_dyn_gbuf"},
		Fragment:      gpu.ShaderStage{Module: gbufMod, EntryPoint: "fs_anime_gbuf"},
		VertexBuffers: []gpu.VertexBufferLayout{render3d.StaticBatchVertexLayout(), instVLayout},
		SampleCount:   1,
		Primitive: gpu.PrimitiveState{
			Topology:  gpu.TopologyTriangleList,
			FrontFace: gpu.FrontCCW,
			CullMode:  gpu.CullBack,
		},
		DepthStencil: &gpu.DepthStencilState{
			Format:       gpu.FormatDepth32Float,
			DepthWrite:   true,
			DepthCompare: gpu.CompareLess,
		},
		Targets: []gpu.ColorTargetState{{
			Format:    gpu.FormatRGBA8Unorm,
			WriteMask: gpu.ColorWriteAll,
		}},
	})
	if err != nil {
		return fmt.Errorf("create dyn gbuf pipeline: %w", err)
	}
	return nil
}

func (d *dynVehicleRenderer) buildProtos(cx *core.Scope, dev *gpu.Device, sc *streetScene) {
	d.protos = nil
	d.keyMap = make(map[string]int, len(sc.DynVehicles))
	if sc == nil || len(sc.DynVehicles) == 0 {
		return
	}
	for _, vp := range sc.DynVehicles {
		var vBytes []byte
		var iBytes []byte
		var vertOffset uint32
		for _, bi := range vp.BaseInsts {
			mid := vp.MeshBase + bi.MeshID
			if mid < 0 || mid >= len(sc.Meshes) {
				continue
			}
			sm := sc.Meshes[mid]
			for _, p := range sm.Primitives {
				if p.MaterialID < 0 || p.MaterialID >= len(sc.Materials) {
					continue
				}
				mat := sc.Materials[p.MaterialID]
				if mat.AlphaMode == "BLEND" {
					continue
				}
				slot := float32(min(p.MaterialID+1, render3d.MaxStaticPaletteSlots-1))
				pos := p.Mesh.Positions
				nrm := p.Mesh.Normals
				uv := p.Mesh.UVs
				idx := p.Mesh.Indices
				if len(pos) == 0 {
					continue
				}
				for vi, lp := range pos {
					wp := bi.World.TransformPoint(lp)
					wn := math3d.Vec3{X: 0, Y: 1, Z: 0}
					if vi < len(nrm) {
						origin := math3d.Vec3{X: bi.World[12], Y: bi.World[13], Z: bi.World[14]}
						v := bi.World.TransformPoint(nrm[vi]).Sub(origin)
						if l := v.Len(); l > 1e-6 {
							wn = v.Scale(1.0 / l)
						}
					}
					var tc math3d.Vec2
					if vi < len(uv) {
						tc = uv[vi]
					}
					var f9 [9]float32
					f9[0], f9[1], f9[2] = wp.X, wp.Y, wp.Z
					f9[3], f9[4], f9[5] = wn.X, wn.Y, wn.Z
					f9[6], f9[7] = tc.X, tc.Y
					f9[8] = slot
					for _, fv := range f9 {
						var b4 [4]byte
						binary.LittleEndian.PutUint32(b4[:], math.Float32bits(fv))
						vBytes = append(vBytes, b4[:]...)
					}
				}
				if len(idx) > 0 {
					for _, ii := range idx {
						var b4 [4]byte
						binary.LittleEndian.PutUint32(b4[:], vertOffset+ii)
						iBytes = append(iBytes, b4[:]...)
					}
				} else {
					for ii := range uint32(len(pos)) {
						var b4 [4]byte
						binary.LittleEndian.PutUint32(b4[:], vertOffset+ii)
						iBytes = append(iBytes, b4[:]...)
					}
				}
				vertOffset += uint32(len(pos))
			}
		}
		if len(vBytes) == 0 || len(iBytes) == 0 {
			continue
		}
		vb, err := dev.CreateBuffer(cx, gpu.BufferDesc{
			Label:    "street.dyn_vb_" + vp.Key,
			Usage:    gpu.UsageVertex,
			Data:     vBytes,
			Retained: true,
		})
		if err != nil {
			continue
		}
		ib, err := dev.CreateBuffer(cx, gpu.BufferDesc{
			Label:    "street.dyn_ib_" + vp.Key,
			Usage:    gpu.UsageIndex,
			Data:     iBytes,
			Retained: true,
		})
		if err != nil {
			continue
		}
		d.keyMap[vp.Key] = len(d.protos)
		d.protos = append(d.protos, dynGPUProto{
			key:        vp.Key,
			vb:         vb,
			ib:         ib,
			indexCount: uint32(len(iBytes) / 4),
		})
	}
}

func (d *dynVehicleRenderer) update(poses []simCarPose, metas []simCarMeta) {
	if d.dev == nil || d.buf == nil || len(d.protos) == 0 || len(poses) == 0 {
		return
	}
	for i := range d.protos {
		d.protos[i].firstInst = 0
		d.protos[i].instCount = 0
	}
	var buckets [8][]math3d.Mat4
	n := min(len(poses), len(metas))
	for i := range n {
		pi, ok := d.keyMap[metas[i].ModelKey]
		if !ok || pi >= len(buckets) {
			continue
		}
		p := poses[i]
		qYaw := math3d.QuatFromAxisAngle(math3d.Vec3{X: 0, Y: 1, Z: 0}, p.Yaw)
		qPitch := math3d.QuatFromAxisAngle(math3d.Vec3{X: 1, Y: 0, Z: 0}, p.Pitch)
		qRoll := math3d.QuatFromAxisAngle(math3d.Vec3{X: 0, Y: 0, Z: 1}, p.Roll)
		rot := qYaw.Mul(qPitch).Mul(qRoll)
		m := math3d.TRS(p.Pos, rot, math3d.Vec3{X: 1, Y: 1, Z: 1})
		buckets[pi] = append(buckets[pi], m)
	}
	cursor := uint32(0)
	for pi := range d.protos {
		list := buckets[pi]
		if len(list) == 0 {
			continue
		}
		avail := uint32(maxDynVehicleInstances) - cursor
		cnt := min(uint32(len(list)), avail)
		d.protos[pi].firstInst = cursor
		d.protos[pi].instCount = cnt
		for j := range cnt {
			m := list[j]
			off := int(cursor+j) * 64
			for k := range 16 {
				binary.LittleEndian.PutUint32(d.matBuf[off+k*4:], math.Float32bits(m[k]))
			}
		}
		cursor += cnt
		if cursor >= maxDynVehicleInstances {
			break
		}
	}
	if cursor > 0 {
		d.dev.WriteBuffer(d.buf, 0, d.matBuf[:int(cursor)*64])
	}
}

func (d *dynVehicleRenderer) drawWith(pass *gpu.RenderPass, pipe *gpu.Pipeline, camBG *gpu.BindGroup, lights *render3d.GPULightBuffer, palette *render3d.StaticMaterialPalette, whiteBG *gpu.BindGroup) {
	if pipe == nil || !pipe.Valid() || d.buf == nil || len(d.protos) == 0 {
		return
	}
	anyActive := false
	for i := range d.protos {
		if d.protos[i].instCount > 0 {
			anyActive = true
			break
		}
	}
	if !anyActive {
		return
	}
	pass.SetPipeline(pipe)
	pass.SetBindGroup(render3d.CameraGroup, camBG)
	lights.Bind(pass)
	palette.Bind(pass, render3d.PBRDrawGroup)
	pass.SetBindGroup(baseColorGroup, whiteBG)
	pass.SetVertexBuffer(1, d.buf, 0)
	for i := range d.protos {
		pr := &d.protos[i]
		if pr.instCount == 0 {
			continue
		}
		pass.SetVertexBuffer(0, pr.vb, 0)
		pass.SetIndexBuffer(pr.ib, gpu.IndexUint32, 0)
		pass.DrawIndexedInstanced(pr.indexCount, pr.instCount, 0, 0, pr.firstInst)
	}
}

func (d *dynVehicleRenderer) draw(pass *gpu.RenderPass, camBG *gpu.BindGroup, lights *render3d.GPULightBuffer, palette *render3d.StaticMaterialPalette, whiteBG *gpu.BindGroup) {
	d.drawWith(pass, d.pipe, camBG, lights, palette, whiteBG)
}

func (d *dynVehicleRenderer) drawGBuf(pass *gpu.RenderPass, camBG *gpu.BindGroup, lights *render3d.GPULightBuffer, palette *render3d.StaticMaterialPalette, whiteBG *gpu.BindGroup) {
	d.drawWith(pass, d.gbufPipe, camBG, lights, palette, whiteBG)
}
