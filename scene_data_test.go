package main

import (
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/game/pkg/math3d"
	"github.com/nsgo-dev/game/pkg/render3d"
	"github.com/nsgo-dev/game/pkg/scene3d"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/gpu"
)

type offscreenTestSurface struct {
	dev      *gpu.Device
	waitIdle func()
	lastErr  func() error
	readImg  func() (*image.RGBA, error)
	closeFn  func()
	hw       bool
}

func newOffscreenTestSurface(w, h int) *offscreenTestSurface {
	if hr, err := gpu.NewHardwareRenderer(w, h, gpu.FormatDepth32Float); err == nil && hr != nil {
		return &offscreenTestSurface{
			dev:      hr.Device(),
			waitIdle: hr.WaitIdle,
			lastErr:  hr.LastError,
			readImg:  hr.Image,
			closeFn:  hr.Close,
			hw:       true,
		}
	}
	sr := gpu.NewSoftwareRenderer(w, h, gpu.FormatDepth24Plus)
	return &offscreenTestSurface{
		dev:      sr.Device(),
		waitIdle: sr.WaitIdle,
		lastErr:  sr.LastError,
		readImg: func() (*image.RGBA, error) {
			return sr.Image(), nil
		},
		closeFn: sr.Close,
		hw:      false,
	}
}

func TestLoadStreetProcedural(t *testing.T) {
	t0 := time.Now()
	sc, err := loadStreetProcedural(defaultStreamScriptPath, defaultTowerGLBPath, defaultSceneJSONPath)
	if err != nil {
		t.Fatalf("loadStreetProcedural failed: %v", err)
	}
	if len(sc.Images) == 0 || len(sc.Materials) == 0 || len(sc.Meshes) == 0 || len(sc.Instances) == 0 {
		t.Fatalf("unexpected empty scene: images=%d mats=%d meshes=%d instances=%d",
			len(sc.Images), len(sc.Materials), len(sc.Meshes), len(sc.Instances))
	}
	if sc.TowerInstStart <= 0 || sc.TowerInstStart >= len(sc.Instances) {
		t.Fatalf("expected both street and tower instances: towerInstStart=%d total=%d",
			sc.TowerInstStart, len(sc.Instances))
	}
	if sc.WalkGrid == nil {
		t.Fatalf("expected WalkGrid to be built")
	}

	bodyTints := make(map[string]struct{})
	roofTints := make(map[string]struct{})
	nonWhiteBody := 0
	var hasRoadAsphalt, hasUrbanGround bool
	var winWarmEmis, winCoolEmis, lampEmis float32
	fascia0Emis := float32(-1)
	for i := 0; i < sc.TowerMatStart; i++ {
		m := sc.Materials[i]
		nl := strings.ToLower(m.Name)
		switch {
		case strings.HasPrefix(nl, "distant_proxy_body#"):
			bodyTints[nl] = struct{}{}
			if m.PBR.BaseColor.X < 0.96 || m.PBR.BaseColor.Y < 0.96 || m.PBR.BaseColor.Z < 0.96 {
				nonWhiteBody++
			}
		case strings.HasPrefix(nl, "distant_proxy_roof#"):
			roofTints[nl] = struct{}{}
		case nl == "distant_road_asphalt":
			hasRoadAsphalt = true
		case nl == "distant_urban_ground":
			hasUrbanGround = true
		case nl == "distant_win_warm":
			winWarmEmis = m.PBR.Emissive.LenSq()
		case nl == "distant_win_cool":
			winCoolEmis = m.PBR.Emissive.LenSq()
		case nl == "distant_street_lamp":
			lampEmis = m.PBR.Emissive.LenSq()
		case nl == "shop_fascia_0":
			fascia0Emis = m.PBR.Emissive.LenSq()
		}
	}
	if len(bodyTints) < 10 || nonWhiteBody < 8 {
		t.Fatalf("expected >=10 tinted distant_proxy_body#* palette materials (got %d, nonWhite=%d)", len(bodyTints), nonWhiteBody)
	}
	if len(roofTints) < 6 {
		t.Fatalf("expected >=6 tinted distant_proxy_roof#* palette materials (got %d)", len(roofTints))
	}
	if !hasRoadAsphalt || !hasUrbanGround {
		t.Fatalf("expected distant_road_asphalt (%v) and distant_urban_ground (%v) materials", hasRoadAsphalt, hasUrbanGround)
	}
	if winWarmEmis <= 0.05 || winCoolEmis <= 0.05 || lampEmis <= 0.05 {
		t.Fatalf("expected calibrated emissive on distant windows/lamps: warm=%.4f cool=%.4f lamp=%.4f",
			winWarmEmis, winCoolEmis, lampEmis)
	}
	if fascia0Emis > 1e-6 {
		t.Fatalf("expected non-backlit shop_fascia_0 emissive == 0, got %.6f", fascia0Emis)
	}

	minX := float32(math.MaxFloat32)
	maxX := float32(-math.MaxFloat32)
	for i := 0; i < sc.TowerInstStart; i++ {
		inst := sc.Instances[i]
		if inst.WorldMin.X < minX {
			minX = inst.WorldMin.X
		}
		if inst.WorldMax.X > maxX {
			maxX = inst.WorldMax.X
		}
	}
	if minX > -11000 || maxX < 11000 {
		t.Fatalf("expected full-map railway viaduct & terrain span [<= -11000, >= 11000], got [%.1f, %.1f]", minX, maxX)
	}

	t.Logf("loaded procedural street + tower in %.2fs: images=%d mats=%d (bodyTints=%d roofTints=%d) meshes=%d instances=%d (towerStart=%d, spanX=[%.0f..%.0f])",
		time.Since(t0).Seconds(), len(sc.Images), len(sc.Materials), len(bodyTints), len(roofTints),
		len(sc.Meshes), len(sc.Instances), sc.TowerInstStart, minX, maxX)
}

func TestRenderHighriseVerification(t *testing.T) {
	outDir := os.Getenv("STREET_OUT_DIR")
	if outDir == "" && os.Getenv("STREET_VERIFY_RENDER") != "1" {
		t.Skip("set STREET_OUT_DIR or STREET_VERIFY_RENDER=1 to run headless software raster verification")
	}
	if _, err := os.Stat(defaultHighriseGLBPath); err != nil {
		t.Skipf("highrise GLB not present: %v", err)
	}
	cfg, err := loadSceneConfig(defaultSceneJSONPath)
	if err != nil {
		t.Fatalf("loadSceneConfig: %v", err)
	}
	cfg.Points = nil
	hPos := math3d.Vec3{X: -264.3, Y: 0.14, Z: -1.5}
	hRot := math3d.QuatFromAxisAngle(math3d.Vec3{X: 0, Y: 1, Z: 0}, float32(math.Pi))
	houseWorld := math3d.TRS(hPos, hRot, math3d.Vec3{X: 1, Y: 1, Z: 1})

	// Dummy sentinel mesh/instance at index 0 so street=[0:1] and stack=[1:1] are empty
	// and only Highrise's own lighting shader is exercised on SoftwareRenderer.
	sc := &streetScene{
		Config:    cfg,
		Meshes:    []streetMesh{{}},
		Instances: []streetInstance{{MeshID: 0, World: math3d.Mat4Identity()}},
	}
	sc.TowerMatStart = 0
	sc.TowerInstStart = 1
	sc.TowerInstEnd = 1
	sc.HighriseMatStart = 0
	sc.HighriseInstStart = 1
	if err := appendGLB(sc, defaultHighriseGLBPath, houseWorld); err != nil {
		t.Fatalf("appendGLB highrise: %v", err)
	}
	sc.HighriseInstEnd = len(sc.Instances)
	sc.HighriseWorld = houseWorld

	const w, h = 480, 300
	surf := newOffscreenTestSurface(w, h)
	defer surf.closeFn()
	dev := surf.dev

	var r Renderer
	if err := r.SetupCore(nil, dev); err != nil {
		t.Fatalf("SetupCore: %v", err)
	}
	r.AttachScene(sc)
	for {
		_, done := r.StepUpload(512)
		if done {
			break
		}
	}

	hour := 18.75
	exp := float32(SampleAtmosphere(hour).Exposure)
	aspect := float32(w) / float32(h)

	shots := []struct {
		name string
		pos  math3d.Vec3
		tgt  math3d.Vec3
		fov  float32
	}{
		{
			name: "highrise_overview.png",
			pos:  math3d.Vec3{X: -225.0, Y: 54.0, Z: 165.0},
			tgt:  math3d.Vec3{X: -308.0, Y: 34.0, Z: 12.0},
			fov:  45,
		},
		{
			name: "highrise_arcade_closeup.png",
			pos:  math3d.Vec3{X: -238.0, Y: 34.5, Z: 40.0},
			tgt:  math3d.Vec3{X: -266.0, Y: 30.8, Z: 15.5},
			fov:  45,
		},
	}

	for _, sh := range shots {
		cam := scene3d.Camera{
			Pos:        sh.pos,
			Projection: scene3d.PerspectiveReversedProjection(sh.fov*math.Pi/180.0, aspect, camNearPlane, camFarPlane),
		}
		cam.LookAt(sh.tgt, math3d.Vec3{X: 0, Y: 1, Z: 0})

		frame := dev.BeginFrame(time.Now())
		r.Draw(frame, cam, hour, exp, true, surf.hw, surf.hw, false)
		frame.Submit()
		dev.EndFrame(frame)
		surf.waitIdle()
		if err := surf.lastErr(); err != nil {
			t.Fatalf("render %s GPU error: %v", sh.name, err)
		}
		img, err := surf.readImg()
		if err != nil {
			t.Fatalf("read %s image: %v", sh.name, err)
		}
		if img == nil {
			t.Fatalf("render %s returned nil image", sh.name)
		}
		if outDir != "" {
			_ = os.MkdirAll(outDir, 0o755)
			p := filepath.Join(outDir, sh.name)
			f, err := os.Create(p)
			if err != nil {
				t.Fatalf("create %s: %v", p, err)
			}
			if err := png.Encode(f, img); err != nil {
				_ = f.Close()
				t.Fatalf("encode %s: %v", p, err)
			}
			_ = f.Close()
			t.Logf("wrote %s (%dx%d, hw=%v)", p, img.Bounds().Dx(), img.Bounds().Dy(), surf.hw)
		}
	}
}

func TestRenderDepthLayerComparison(t *testing.T) {
	outDir := os.Getenv("STREET_PR_COMPARE_DIR")
	if outDir == "" {
		t.Skip("set STREET_PR_COMPARE_DIR to render Before/After DepthLayer Z-fighting comparison screenshots")
	}
	_ = os.MkdirAll(outDir, 0o755)

	writePNG := func(name string, img *image.RGBA) {
		p := filepath.Join(outDir, name)
		f, err := os.Create(p)
		if err != nil {
			t.Fatalf("create %s: %v", p, err)
		}
		if err := png.Encode(f, img); err != nil {
			_ = f.Close()
			t.Fatalf("encode %s: %v", p, err)
		}
		_ = f.Close()
		t.Logf("wrote %s (%dx%d)", p, img.Bounds().Dx(), img.Bounds().Dy())
	}

	// 1. Self-contained LitPBR coplanar road markings + architectural facade cladding scene.
	{
		const w, h = 960, 560
		surf := newOffscreenTestSurface(w, h)
		defer surf.closeFn()
		dev := surf.dev

		roadY := func(x, z float32) float32 {
			return 0.031*z + 0.017*x
		}
		roadN := math3d.Vec3{X: -0.017, Y: 1.0, Z: -0.031}.Norm()

		wallX := func(y, z float32) float32 {
			return -7.5 + 0.019*z + 0.011*y
		}
		wallN := math3d.Vec3{X: 1.0, Y: -0.011, Z: -0.019}.Norm()

		type meshBuilder struct {
			pos []math3d.Vec3
			nrm []math3d.Vec3
			uv  []math3d.Vec2
			idx []uint32
		}
		addRoadGrid := func(b *meshBuilder, x0, x1, z0, z1 float32, nx, nz int, flipDiag bool) {
			for iz := 0; iz < nz; iz++ {
				tz0 := float32(iz) / float32(nz)
				tz1 := float32(iz+1) / float32(nz)
				za := z0 + (z1-z0)*tz0
				zb := z0 + (z1-z0)*tz1
				for ix := 0; ix < nx; ix++ {
					tx0 := float32(ix) / float32(nx)
					tx1 := float32(ix+1) / float32(nx)
					xa := x0 + (x1-x0)*tx0
					xb := x0 + (x1-x0)*tx1
					base := uint32(len(b.pos))
					b.pos = append(b.pos,
						math3d.Vec3{X: xa, Y: roadY(xa, zb), Z: zb},
						math3d.Vec3{X: xb, Y: roadY(xb, zb), Z: zb},
						math3d.Vec3{X: xb, Y: roadY(xb, za), Z: za},
						math3d.Vec3{X: xa, Y: roadY(xa, za), Z: za},
					)
					b.nrm = append(b.nrm, roadN, roadN, roadN, roadN)
					b.uv = append(b.uv, math3d.Vec2{}, math3d.Vec2{X: 1}, math3d.Vec2{X: 1, Y: 1}, math3d.Vec2{Y: 1})
					if flipDiag {
						b.idx = append(b.idx, base, base+1, base+3, base+1, base+2, base+3)
					} else {
						b.idx = append(b.idx, base, base+1, base+2, base, base+2, base+3)
					}
				}
			}
		}
		addWallGrid := func(b *meshBuilder, y0, y1, z0, z1 float32, ny, nz int, flipDiag bool) {
			for iz := 0; iz < nz; iz++ {
				tz0 := float32(iz) / float32(nz)
				tz1 := float32(iz+1) / float32(nz)
				za := z0 + (z1-z0)*tz0
				zb := z0 + (z1-z0)*tz1
				for iy := 0; iy < ny; iy++ {
					ty0 := float32(iy) / float32(ny)
					ty1 := float32(iy+1) / float32(ny)
					ya := y0 + (y1-y0)*ty0
					yb := y0 + (y1-y0)*ty1
					base := uint32(len(b.pos))
					b.pos = append(b.pos,
						math3d.Vec3{X: wallX(ya, zb), Y: ya, Z: zb},
						math3d.Vec3{X: wallX(ya, za), Y: ya, Z: za},
						math3d.Vec3{X: wallX(yb, za), Y: yb, Z: za},
						math3d.Vec3{X: wallX(yb, zb), Y: yb, Z: zb},
					)
					b.nrm = append(b.nrm, wallN, wallN, wallN, wallN)
					b.uv = append(b.uv, math3d.Vec2{}, math3d.Vec2{X: 1}, math3d.Vec2{X: 1, Y: 1}, math3d.Vec2{Y: 1})
					if flipDiag {
						b.idx = append(b.idx, base, base+1, base+3, base+1, base+2, base+3)
					} else {
						b.idx = append(b.idx, base, base+1, base+2, base, base+2, base+3)
					}
				}
			}
		}
		upload := func(b meshBuilder) *render3d.GPUMesh {
			gm, err := render3d.UploadMesh(nil, dev, render3d.Mesh{
				Positions: b.pos, Normals: b.nrm, UVs: b.uv, Indices: b.idx,
			}, render3d.MeshUpload{})
			if err != nil {
				t.Fatalf("UploadMesh: %v", err)
			}
			return gm
		}

		var asphaltB, whiteB, yellowB, concreteWallB, darkStoneB, goldFrameB meshBuilder
		// Base asphalt & sidewalk (DepthLayer 0)
		addRoadGrid(&asphaltB, -7.5, 9.5, -185, 6, 19, 67, false)
		// Coplanar white crosswalk stripes, stop bars, and outer lane lines (DepthLayer +1)
		for i := -5; i <= 5; i++ {
			cx := float32(i)*1.05 + 0.5
			addRoadGrid(&whiteB, cx-0.30, cx+0.30, -14.5, -9.2, 2, 5, true)
		}
		addRoadGrid(&whiteB, -6.2, 7.2, -16.2, -15.5, 7, 1, true)
		addRoadGrid(&whiteB, -6.1, -5.85, -180, -16.2, 1, 29, true)
		addRoadGrid(&whiteB, 6.85, 7.1, -180, 4, 1, 31, true)
		// Coplanar yellow double center lines & intersection box crossing over white stop bar (DepthLayer +2)
		for z := float32(-178); z < -17.5; z += 5.5 {
			addRoadGrid(&yellowB, 0.18, 0.36, z, z+3.6, 1, 3, false)
			addRoadGrid(&yellowB, 0.52, 0.70, z, z+3.6, 1, 3, false)
		}
		addRoadGrid(&yellowB, -1.8, 2.6, -16.05, -15.65, 5, 1, false)

		// Coplanar architectural concrete backing wall (DepthLayer 0) + dark stone cladding (+1) + window frames (+2)
		yBase := roadY(-7.5, -90) - 2.0
		addWallGrid(&concreteWallB, yBase, yBase+24.0, -140, 4, 17, 43, false)
		for bay := 0; bay < 11; bay++ {
			z0 := -4.0 - float32(bay)*11.0
			z1 := z0 - 8.6
			for fl := 0; fl < 4; fl++ {
				fy0 := roadY(-7.5, 0.5*(z0+z1)) + 0.4 + float32(fl)*4.4
				fy1 := fy0 + 3.6
				// Dark stone cladding panel flush on concrete wall
				addWallGrid(&darkStoneB, fy0, fy1, z1, z0, 3, 4, true)
				// Bright metallic window frame bars flush on dark stone cladding & concrete
				addWallGrid(&goldFrameB, fy0+0.35, fy0+0.55, z1+0.5, z0-0.5, 1, 3, false)
				addWallGrid(&goldFrameB, fy1-0.55, fy1-0.35, z1+0.5, z0-0.5, 1, 3, false)
				addWallGrid(&goldFrameB, fy0+0.35, fy1-0.35, z0-0.72, z0-0.50, 3, 1, false)
				addWallGrid(&goldFrameB, fy0+0.35, fy1-0.35, z1+0.50, z1+0.72, 3, 1, false)
				midZ := 0.5 * (z0 + z1)
				addWallGrid(&goldFrameB, fy0+0.35, fy1-0.35, midZ-0.10, midZ+0.10, 3, 1, false)
			}
		}

		mAsphalt := upload(asphaltB)
		defer func() { _ = mAsphalt.Close() }()
		mWhite := upload(whiteB)
		defer func() { _ = mWhite.Close() }()
		mYellow := upload(yellowB)
		defer func() { _ = mYellow.Close() }()
		mConcrete := upload(concreteWallB)
		defer func() { _ = mConcrete.Close() }()
		mStone := upload(darkStoneB)
		defer func() { _ = mStone.Close() }()
		mFrame := upload(goldFrameB)
		defer func() { _ = mFrame.Close() }()

		eye := math3d.Vec3{X: 3.1, Y: 3.35, Z: 2.8}
		tgt := math3d.Vec3{X: -3.2, Y: 1.4, Z: -38.0}
		view := math3d.LookAt(eye, tgt, math3d.Vec3Up())
		proj := math3d.Perspective(math3d.DegToRad(48), float32(w)/float32(h), 0.8, 400.0)
		camBuf, err := render3d.NewCameraBuffer(nil, dev)
		if err != nil {
			t.Fatalf("NewCameraBuffer: %v", err)
		}
		defer func() { _ = camBuf.Close() }()
		camBuf.Write(render3d.CameraUniform{
			View:     view,
			Proj:     proj,
			ViewProj: proj.Mul(view),
			Eye:      math3d.Vec4{X: eye.X, Y: eye.Y, Z: eye.Z, W: 1},
		})

		lights, err := render3d.NewLightBuffer(nil, dev, render3d.LightRig{
			Ambient: render3d.AmbientLight{Color: math3d.Vec3{X: 0.76, Y: 0.82, Z: 0.94}, Intensity: 0.55},
			Directional: []render3d.DirectionalLight{{
				Direction: math3d.Vec3{X: -0.62, Y: -0.68, Z: -0.39}.Norm(),
				Color:     math3d.Vec3{X: 1.0, Y: 0.96, Z: 0.90},
				Intensity: 2.35,
			}},
		}, render3d.LightBufferOptions{})
		if err != nil {
			t.Fatalf("NewLightBuffer: %v", err)
		}
		defer func() { _ = lights.Close() }()

		depthFmt := gpu.FormatDepth24Plus
		if surf.hw {
			depthFmt = gpu.FormatDepth32Float
		}

		renderRoad := func(useLayers bool, outName string) {
			l1, l2 := float32(0), float32(0)
			if useLayers {
				l1, l2 = 1.0, 2.0
			}
			var layout *gpu.BindGroupLayout
			mkMat := func(col math3d.Vec3, rough, metal, layer float32) *render3d.PBRDrawBuffer {
				db, err := render3d.NewPBRDrawBuffer(nil, dev, layout, render3d.NewPBRDrawUniform(math3d.Mat4Identity(), render3d.PBRMaterial{
					BaseColor:  col,
					Roughness:  rough,
					Metallic:   metal,
					DepthLayer: layer,
				}), false)
				if err != nil {
					t.Fatalf("NewPBRDrawBuffer: %v", err)
				}
				if layout == nil {
					layout = db.Layout()
				}
				return db
			}
			dAsphalt := mkMat(math3d.Vec3{X: 0.12, Y: 0.13, Z: 0.15}, 0.86, 0.0, 0)
			defer func() { _ = dAsphalt.Close() }()
			dWhite := mkMat(math3d.Vec3{X: 0.92, Y: 0.93, Z: 0.95}, 0.55, 0.0, l1)
			defer func() { _ = dWhite.Close() }()
			dYellow := mkMat(math3d.Vec3{X: 0.96, Y: 0.72, Z: 0.12}, 0.50, 0.0, l2)
			defer func() { _ = dYellow.Close() }()
			dConcrete := mkMat(math3d.Vec3{X: 0.74, Y: 0.72, Z: 0.68}, 0.82, 0.0, 0)
			defer func() { _ = dConcrete.Close() }()
			dStone := mkMat(math3d.Vec3{X: 0.14, Y: 0.17, Z: 0.22}, 0.60, 0.08, l1)
			defer func() { _ = dStone.Close() }()
			dFrame := mkMat(math3d.Vec3{X: 0.92, Y: 0.76, Z: 0.34}, 0.34, 0.45, l2)
			defer func() { _ = dFrame.Close() }()

			pipe, err := render3d.NewLitPBRPipeline(nil, dev, camBuf.Layout(), lights.Layout(), layout, depthFmt)
			if err != nil {
				t.Fatalf("NewLitPBRPipeline: %v", err)
			}
			defer func() { _ = pipe.Close() }()

			enc := dev.BeginEncoder()
			pass := enc.BeginRenderPass(gpu.RenderPassDesc{
				ColorAttachments: []gpu.ColorAttachment{{
					LoadOp:     gpu.LoadClear,
					StoreOp:    gpu.StoreStore,
					ClearColor: core.RGB(0x6e8cb2),
				}},
				DepthStencil: &gpu.DepthStencilAttachment{
					DepthLoadOp:  gpu.LoadClear,
					DepthStoreOp: gpu.StoreDiscard,
					ClearDepth:   1.0,
				},
			})
			pass.SetPipeline(pipe)
			pass.SetBindGroup(render3d.CameraGroup, camBuf.BindGroup())
			pass.SetBindGroup(render3d.LightGroup, lights.BindGroup())

			draws := []struct {
				db *render3d.PBRDrawBuffer
				m  *render3d.GPUMesh
			}{
				{dAsphalt, mAsphalt},
				{dWhite, mWhite},
				{dYellow, mYellow},
				{dConcrete, mConcrete},
				{dStone, mStone},
				{dFrame, mFrame},
			}
			for _, d := range draws {
				pass.SetBindGroup(render3d.PBRDrawGroup, d.db.BindGroup())
				d.m.Draw(pass)
			}
			pass.End()
			dev.Submit(enc.Finish())
			surf.waitIdle()
			if err := surf.lastErr(); err != nil {
				t.Fatalf("road render %s: %v", outName, err)
			}
			img, err := surf.readImg()
			if err != nil || img == nil {
				t.Fatalf("road readImg %s: %v", outName, err)
			}
			writePNG(outName, img)
		}

		renderRoad(false, "coplanar_road_before.png")
		renderRoad(true, "coplanar_road_after.png")
	}

	// 2. StaticMegaBatch + StaticPaletteSlot.DepthLayer architectural plaza & colonnade (single merged draw call).
	{
		const w, h = 960, 560
		surf := newOffscreenTestSurface(w, h)
		defer surf.closeFn()
		dev := surf.dev

		plazaY := func(x, z float32) float32 {
			return 0.024*z - 0.015*x
		}
		plazaN := math3d.Vec3{X: 0.015, Y: 1.0, Z: -0.024}.Norm()

		facadeZ := func(x, y float32) float32 {
			return -18.0 + 0.022*x + 0.013*y
		}
		facadeN := math3d.Vec3{X: -0.022, Y: -0.013, Z: 1.0}.Norm()

		mkPlazaGrid := func(x0, x1, z0, z1 float32, nx, nz int, flip bool) render3d.Mesh {
			var pos, nrm []math3d.Vec3
			var uv []math3d.Vec2
			var idx []uint32
			for iz := 0; iz < nz; iz++ {
				za := z0 + (z1-z0)*float32(iz)/float32(nz)
				zb := z0 + (z1-z0)*float32(iz+1)/float32(nz)
				for ix := 0; ix < nx; ix++ {
					xa := x0 + (x1-x0)*float32(ix)/float32(nx)
					xb := x0 + (x1-x0)*float32(ix+1)/float32(nx)
					base := uint32(len(pos))
					pos = append(pos,
						math3d.Vec3{X: xa, Y: plazaY(xa, zb), Z: zb},
						math3d.Vec3{X: xb, Y: plazaY(xb, zb), Z: zb},
						math3d.Vec3{X: xb, Y: plazaY(xb, za), Z: za},
						math3d.Vec3{X: xa, Y: plazaY(xa, za), Z: za},
					)
					nrm = append(nrm, plazaN, plazaN, plazaN, plazaN)
					uv = append(uv, math3d.Vec2{}, math3d.Vec2{X: 1}, math3d.Vec2{X: 1, Y: 1}, math3d.Vec2{Y: 1})
					if flip {
						idx = append(idx, base, base+1, base+3, base+1, base+2, base+3)
					} else {
						idx = append(idx, base, base+1, base+2, base, base+2, base+3)
					}
				}
			}
			return render3d.Mesh{Positions: pos, Normals: nrm, UVs: uv, Indices: idx}
		}

		mkFacadeGrid := func(x0, x1, y0, y1 float32, nx, ny int, flip bool) render3d.Mesh {
			var pos, nrm []math3d.Vec3
			var uv []math3d.Vec2
			var idx []uint32
			for iy := 0; iy < ny; iy++ {
				ya := y0 + (y1-y0)*float32(iy)/float32(ny)
				yb := y0 + (y1-y0)*float32(iy+1)/float32(ny)
				for ix := 0; ix < nx; ix++ {
					xa := x0 + (x1-x0)*float32(ix)/float32(nx)
					xb := x0 + (x1-x0)*float32(ix+1)/float32(nx)
					base := uint32(len(pos))
					pos = append(pos,
						math3d.Vec3{X: xa, Y: ya, Z: facadeZ(xa, ya)},
						math3d.Vec3{X: xb, Y: ya, Z: facadeZ(xb, ya)},
						math3d.Vec3{X: xb, Y: yb, Z: facadeZ(xb, yb)},
						math3d.Vec3{X: xa, Y: yb, Z: facadeZ(xa, yb)},
					)
					nrm = append(nrm, facadeN, facadeN, facadeN, facadeN)
					uv = append(uv, math3d.Vec2{}, math3d.Vec2{X: 1}, math3d.Vec2{X: 1, Y: 1}, math3d.Vec2{Y: 1})
					if flip {
						idx = append(idx, base, base+1, base+3, base+1, base+2, base+3)
					} else {
						idx = append(idx, base, base+1, base+2, base, base+2, base+3)
					}
				}
			}
			return render3d.Mesh{Positions: pos, Normals: nrm, UVs: uv, Indices: idx}
		}

		const (
			slotConcrete   = 1
			slotDarkStone  = 2
			slotGlassPanel = 3
			slotGoldTrim   = 4
			slotTileInlay  = 5
		)
		var items []render3d.StaticBatchSource
		id := math3d.Mat4Identity()
		tex := render3d.UnboundStaticTextureKey()
		// Structural concrete facade backing & plaza stone slab (layer 0)
		items = append(items,
			render3d.StaticBatchSource{Mesh: mkPlazaGrid(-16, 16, -18.0, 8.0, 23, 19, false), World: id, MaterialSlot: slotConcrete, Textures: tex},
			render3d.StaticBatchSource{Mesh: mkFacadeGrid(-15, 15, -0.6, 14.5, 29, 17, false), World: id, MaterialSlot: slotConcrete, Textures: tex},
		)
		// Coplanar plaza decorative stone borders & promenade inlays (layer +1 & +3)
		for k := -3; k <= 3; k++ {
			cx := float32(k) * 3.8
			items = append(items,
				render3d.StaticBatchSource{Mesh: mkPlazaGrid(cx-1.35, cx+1.35, -16.8, 5.5, 3, 11, true), World: id, MaterialSlot: slotTileInlay, Textures: tex},
				render3d.StaticBatchSource{Mesh: mkPlazaGrid(cx-1.35, cx-1.18, -16.8, 5.5, 1, 13, false), World: id, MaterialSlot: slotGoldTrim, Textures: tex},
				render3d.StaticBatchSource{Mesh: mkPlazaGrid(cx+1.18, cx+1.35, -16.8, 5.5, 1, 13, false), World: id, MaterialSlot: slotGoldTrim, Textures: tex},
			)
		}
		items = append(items,
			render3d.StaticBatchSource{Mesh: mkPlazaGrid(-14.5, 14.5, -15.4, -14.5, 17, 2, false), World: id, MaterialSlot: slotGoldTrim, Textures: tex},
			render3d.StaticBatchSource{Mesh: mkPlazaGrid(-14.5, 14.5, -6.4, -5.7, 17, 2, false), World: id, MaterialSlot: slotGoldTrim, Textures: tex},
		)
		// Coplanar facade dark stone spandrel cladding (layer +1), inset window panels (+2), and flush bronze mullions (+3)
		for bay := -3; bay <= 3; bay++ {
			bx := float32(bay) * 3.8
			items = append(items,
				render3d.StaticBatchSource{Mesh: mkFacadeGrid(bx-1.55, bx+1.55, 0.2, 13.6, 4, 9, true), World: id, MaterialSlot: slotDarkStone, Textures: tex},
			)
			for fl := 0; fl < 3; fl++ {
				fy0 := 0.8 + float32(fl)*4.2
				fy1 := fy0 + 3.1
				items = append(items,
					render3d.StaticBatchSource{Mesh: mkFacadeGrid(bx-1.22, bx+1.22, fy0, fy1, 3, 3, false), World: id, MaterialSlot: slotGlassPanel, Textures: tex},
					render3d.StaticBatchSource{Mesh: mkFacadeGrid(bx-1.30, bx+1.30, fy0-0.08, fy0+0.10, 3, 1, true), World: id, MaterialSlot: slotGoldTrim, Textures: tex},
					render3d.StaticBatchSource{Mesh: mkFacadeGrid(bx-1.30, bx+1.30, fy1-0.10, fy1+0.08, 3, 1, true), World: id, MaterialSlot: slotGoldTrim, Textures: tex},
					render3d.StaticBatchSource{Mesh: mkFacadeGrid(bx-1.30, bx-1.12, fy0, fy1, 1, 3, true), World: id, MaterialSlot: slotGoldTrim, Textures: tex},
					render3d.StaticBatchSource{Mesh: mkFacadeGrid(bx+1.12, bx+1.30, fy0, fy1, 1, 3, true), World: id, MaterialSlot: slotGoldTrim, Textures: tex},
					render3d.StaticBatchSource{Mesh: mkFacadeGrid(bx-0.08, bx+0.08, fy0, fy1, 1, 3, true), World: id, MaterialSlot: slotGoldTrim, Textures: tex},
					render3d.StaticBatchSource{Mesh: mkFacadeGrid(bx-1.22, bx+1.22, 0.5*(fy0+fy1)-0.07, 0.5*(fy0+fy1)+0.07, 3, 1, true), World: id, MaterialSlot: slotGoldTrim, Textures: tex},
				)
			}
		}

		batch, err := render3d.BuildStaticMegaBatch(nil, dev, items, render3d.StaticMegaBatchOptions{CellX: 128, CellZ: 128})
		if err != nil {
			t.Fatalf("BuildStaticMegaBatch: %v", err)
		}
		defer func() { _ = batch.Close() }()

		wgsl := render3d.CameraWGSL + "\n" + render3d.DepthLayerWGSL + "\n" + render3d.StaticBatchVertexInWGSL() + "\n" + render3d.StaticPaletteWGSLAt(1, 0) + `
struct VSOut {
	@builtin(position) clip_pos: vec4<f32>,
	@location(0) normal: vec3<f32>,
	@location(1) @interpolate(flat) slot: u32,
}
@vertex
fn vs_main(in: StaticBatchVertexIn) -> VSOut {
	let entry = static_palette_entry(in.mat_slot);
	var out: VSOut;
	let clip = camera.view_proj * vec4<f32>(in.world_pos, 1.0);
	out.clip_pos = apply_depth_layer(clip, camera.proj, static_palette_depth_layer(entry));
	out.normal = in.world_normal;
	out.slot = u32(max(round(in.mat_slot), 0.0));
	return out;
}
@fragment
fn fs_main(in: VSOut) -> @location(0) vec4<f32> {
	let entry = static_palette_entry(f32(in.slot));
	let n = normalize(in.normal);
	let l = normalize(vec3<f32>(0.48, 0.72, 0.50));
	let ndl = max(dot(n, l), 0.0);
	let hemi = mix(vec3<f32>(0.20, 0.22, 0.27), vec3<f32>(0.46, 0.52, 0.64), n.y * 0.5 + 0.5);
	let lit = entry.base_color.rgb * (hemi + vec3<f32>(1.0, 0.96, 0.88) * ndl * 0.88) + entry.emissive_cutoff.rgb;
	return vec4<f32>(pow(clamp(lit, vec3<f32>(0.0), vec3<f32>(1.0)), vec3<f32>(1.0 / 2.2)), 1.0);
}
`
		mod, err := gpu.CompileWGSL(wgsl)
		if err != nil {
			t.Fatalf("CompileWGSL: %v", err)
		}

		eye := math3d.Vec3{X: 7.8, Y: 4.8, Z: 5.4}
		tgt := math3d.Vec3{X: -2.6, Y: 4.6, Z: -18.0}
		view := math3d.LookAt(eye, tgt, math3d.Vec3Up())
		proj := math3d.Perspective(math3d.DegToRad(45), float32(w)/float32(h), 0.6, 200.0)
		camBuf, err := render3d.NewCameraBuffer(nil, dev)
		if err != nil {
			t.Fatalf("NewCameraBuffer: %v", err)
		}
		defer func() { _ = camBuf.Close() }()
		camBuf.Write(render3d.CameraUniform{
			View:     view,
			Proj:     proj,
			ViewProj: proj.Mul(view),
			Eye:      math3d.Vec4{X: eye.X, Y: eye.Y, Z: eye.Z, W: 1},
		})

		depthFmt := gpu.FormatDepth24Plus
		if surf.hw {
			depthFmt = gpu.FormatDepth32Float
		}

		renderArch := func(useLayers bool, outName string) {
			l1, l2, l3 := float32(0), float32(0), float32(0)
			if useLayers {
				l1, l2, l3 = 1.0, 2.0, 3.0
			}
			var slots [render3d.MaxStaticPaletteSlots]render3d.StaticPaletteSlot
			slots[slotConcrete] = render3d.StaticPaletteSlot{
				Material:   render3d.PBRMaterial{BaseColor: math3d.Vec3{X: 0.66, Y: 0.64, Z: 0.60}, Roughness: 0.85},
				DepthLayer: 0,
			}
			slots[slotDarkStone] = render3d.StaticPaletteSlot{
				Material:   render3d.PBRMaterial{BaseColor: math3d.Vec3{X: 0.13, Y: 0.15, Z: 0.19}, Roughness: 0.65},
				DepthLayer: l1,
			}
			slots[slotTileInlay] = render3d.StaticPaletteSlot{
				Material:   render3d.PBRMaterial{BaseColor: math3d.Vec3{X: 0.20, Y: 0.24, Z: 0.30}, Roughness: 0.55},
				DepthLayer: l1,
			}
			slots[slotGlassPanel] = render3d.StaticPaletteSlot{
				Material: render3d.PBRMaterial{
					BaseColor: math3d.Vec3{X: 0.16, Y: 0.24, Z: 0.34},
					Emissive:  math3d.Vec3{X: 0.18, Y: 0.14, Z: 0.08},
					Roughness: 0.15,
				},
				DepthLayer: l2,
			}
			slots[slotGoldTrim] = render3d.StaticPaletteSlot{
				Material:   render3d.PBRMaterial{BaseColor: math3d.Vec3{X: 0.88, Y: 0.70, Z: 0.30}, Roughness: 0.30, Metallic: 0.5},
				DepthLayer: l3,
			}
			pal, err := render3d.NewStaticMaterialPalette(nil, dev, slots[:], false)
			if err != nil {
				t.Fatalf("NewStaticMaterialPalette: %v", err)
			}
			defer func() { _ = pal.Close() }()

			pipe, err := dev.CreatePipeline(nil, gpu.PipelineDesc{
				Label:         "pr_arch_pipe",
				Layouts:       []*gpu.BindGroupLayout{camBuf.Layout(), pal.Layout()},
				Vertex:        gpu.ShaderStage{Module: mod, EntryPoint: "vs_main"},
				Fragment:      gpu.ShaderStage{Module: mod, EntryPoint: "fs_main"},
				VertexBuffers: []gpu.VertexBufferLayout{render3d.StaticBatchVertexLayout()},
				Primitive:     gpu.PrimitiveState{Topology: gpu.TopologyTriangleList, FrontFace: gpu.FrontCCW, CullMode: gpu.CullNone},
				DepthStencil:  &gpu.DepthStencilState{Format: depthFmt, DepthWrite: true, DepthCompare: gpu.CompareLess},
				Targets:       []gpu.ColorTargetState{{Format: dev.SurfaceFormat()}},
			})
			if err != nil {
				t.Fatalf("CreatePipeline: %v", err)
			}
			defer func() { _ = pipe.Close() }()

			enc := dev.BeginEncoder()
			pass := enc.BeginRenderPass(gpu.RenderPassDesc{
				ColorAttachments: []gpu.ColorAttachment{{
					LoadOp:     gpu.LoadClear,
					StoreOp:    gpu.StoreStore,
					ClearColor: core.RGB(0x232d42),
				}},
				DepthStencil: &gpu.DepthStencilAttachment{
					DepthLoadOp:  gpu.LoadClear,
					DepthStoreOp: gpu.StoreDiscard,
					ClearDepth:   1.0,
				},
			})
			pass.SetPipeline(pipe)
			pass.SetBindGroup(render3d.CameraGroup, camBuf.BindGroup())
			pal.Bind(pass, 1)
			var lastVB, lastIB *gpu.Buffer
			for _, d := range batch.Draws() {
				d.Draw(pass, &lastVB, &lastIB)
			}
			pass.End()
			dev.Submit(enc.Finish())
			surf.waitIdle()
			if err := surf.lastErr(); err != nil {
				t.Fatalf("arch render %s: %v", outName, err)
			}
			img, err := surf.readImg()
			if err != nil || img == nil {
				t.Fatalf("arch readImg %s: %v", outName, err)
			}
			writePNG(outName, img)
		}

		renderArch(false, "static_batch_arch_before.png")
		renderArch(true, "static_batch_arch_after.png")
	}
}

func TestRenderSceneScreenshots(t *testing.T) {
	outDir := os.Getenv("STREET_SCREENSHOT_DIR")
	if outDir == "" {
		t.Skip("set STREET_SCREENSHOT_DIR to capture full-scene showcase screenshots")
	}
	sc, err := loadStreetProcedural(defaultStreamScriptPath, defaultTowerGLBPath, defaultSceneJSONPath)
	if err != nil {
		t.Fatalf("loadStreetProcedural: %v", err)
	}

	const w, h = 1440, 900
	surf := newOffscreenTestSurface(w, h)
	defer surf.closeFn()
	dev := surf.dev

	var r Renderer
	if err := r.SetupCore(nil, dev); err != nil {
		t.Fatalf("SetupCore: %v", err)
	}
	r.AttachScene(sc)
	for {
		_, done := r.StepUpload(512)
		if done {
			break
		}
	}

	tPos := math3d.Vec3{X: sc.Config.Tower.Pos[0], Y: sc.Config.Tower.Pos[1], Z: sc.Config.Tower.Pos[2]}
	aspect := float32(w) / float32(h)

	shots := []struct {
		name string
		hour float64
		rain bool
		pos  math3d.Vec3
		tgt  math3d.Vec3
		fov  float32
	}{
		{
			name: "01_highrise_blue_hour.png",
			hour: 18.75,
			pos:  math3d.Vec3{X: -184.0, Y: 65.0, Z: 168.6},
			tgt:  math3d.Vec3{X: -268.0, Y: 54.0, Z: -1.5},
			fov:  50,
		},
		{
			name: "02_highrise_arcade_garden_night.png",
			hour: 20.50,
			pos:  math3d.Vec3{X: -236.0, Y: 34.8, Z: 42.0},
			tgt:  math3d.Vec3{X: -266.5, Y: 31.0, Z: 14.5},
			fov:  46,
		},
		{
			name: "03_the_stack_overview_blue_hour.png",
			hour: 18.75,
			pos:  math3d.Vec3{X: 165.0, Y: 118.0, Z: 330.0},
			tgt:  math3d.Vec3{X: 0.0, Y: 42.0, Z: 95.0},
			fov:  46,
		},
		{
			name: "04_the_stack_sky_garden_night.png",
			hour: 21.00,
			pos:  math3d.Vec3{X: tPos.X + 78.0, Y: tPos.Y + 62.0, Z: tPos.Z + 96.0},
			tgt:  math3d.Vec3{X: tPos.X, Y: tPos.Y + 48.0, Z: tPos.Z},
			fov:  46,
		},
		{
			name: "05_shotengai_rain_night.png",
			hour: 21.50,
			rain: true,
			pos:  math3d.Vec3{X: 5.2, Y: 30.3, Z: 422.0},
			tgt:  math3d.Vec3{X: -2.2, Y: 25.5, Z: 352.0},
			fov:  52,
		},
	}

	_ = os.MkdirAll(outDir, 0o755)
	for _, sh := range shots {
		exp := float32(SampleAtmosphere(sh.hour).Exposure)
		cam := scene3d.Camera{
			Pos:        sh.pos,
			Projection: scene3d.PerspectiveReversedProjection(sh.fov*math.Pi/180.0, aspect, camNearPlane, camFarPlane),
		}
		cam.LookAt(sh.tgt, math3d.Vec3{X: 0, Y: 1, Z: 0})

		// Render two frames per shot so temporal/post pipelines settle cleanly.
		for pass := 0; pass < 2; pass++ {
			frame := dev.BeginFrame(time.Now())
			r.Draw(frame, cam, sh.hour, exp, true, surf.hw, surf.hw, sh.rain)
			frame.Submit()
			dev.EndFrame(frame)
			surf.waitIdle()
			if err := surf.lastErr(); err != nil {
				t.Fatalf("render %s GPU error: %v", sh.name, err)
			}
		}
		img, err := surf.readImg()
		if err != nil {
			t.Fatalf("read %s image: %v", sh.name, err)
		}
		if img == nil {
			t.Fatalf("render %s returned nil image", sh.name)
		}
		p := filepath.Join(outDir, sh.name)
		f, err := os.Create(p)
		if err != nil {
			t.Fatalf("create %s: %v", p, err)
		}
		if err := png.Encode(f, img); err != nil {
			_ = f.Close()
			t.Fatalf("encode %s: %v", p, err)
		}
		_ = f.Close()
		t.Logf("wrote %s (%dx%d, hw=%v)", p, img.Bounds().Dx(), img.Bounds().Dy(), surf.hw)
	}
}

func TestRenderAnimeModeShowcase(t *testing.T) {
	outDir := os.Getenv("STREET_ANIME_DIR")
	if outDir == "" {
		t.Skip("set STREET_ANIME_DIR to render 80s Gouache + Cel-Anime showcase screenshots")
	}
	sc, err := loadStreetProcedural(defaultStreamScriptPath, defaultTowerGLBPath, defaultSceneJSONPath)
	if err != nil {
		t.Fatalf("loadStreetProcedural: %v", err)
	}

	const w, h = 1280, 800
	surf := newOffscreenTestSurface(w, h)
	defer surf.closeFn()
	dev := surf.dev

	var r Renderer
	if err := r.SetupCore(nil, dev); err != nil {
		t.Fatalf("SetupCore: %v", err)
	}
	r.AttachScene(sc)
	for {
		_, done := r.StepUpload(512)
		if done {
			break
		}
	}
	r.AnimeMode = true

	aspect := float32(w) / float32(h)
	shots := []struct {
		name string
		hour float64
		rain bool
		pos  math3d.Vec3
		tgt  math3d.Vec3
		fov  float32
	}{
		{
			name: "anime_01_shotengai_day.png",
			hour: 14.50,
			pos:  math3d.Vec3{X: 5.2, Y: 30.3, Z: 422.0},
			tgt:  math3d.Vec3{X: -2.2, Y: 25.5, Z: 352.0},
			fov:  52,
		},
		{
			name: "anime_02_hilltop_sunset.png",
			hour: 17.50,
			pos:  math3d.Vec3{X: 14.2, Y: 51.15, Z: 556.0},
			tgt:  math3d.Vec3{X: 0.0, Y: 72.0, Z: 60.0},
			fov:  45,
		},
		{
			name: "anime_03_highrise_blue_hour.png",
			hour: 18.75,
			pos:  math3d.Vec3{X: -184.0, Y: 65.0, Z: 168.6},
			tgt:  math3d.Vec3{X: -268.0, Y: 54.0, Z: -1.5},
			fov:  50,
		},
		{
			name: "anime_04_shotengai_rain_night.png",
			hour: 21.50,
			rain: true,
			pos:  math3d.Vec3{X: 5.2, Y: 30.3, Z: 422.0},
			tgt:  math3d.Vec3{X: -2.2, Y: 25.5, Z: 352.0},
			fov:  52,
		},
		{
			name: "anime_05_south_sky_sunset.png",
			hour: 17.50,
			pos:  math3d.Vec3{X: -164.7, Y: 52.4, Z: 396.0},
			tgt:  math3d.Vec3{X: -155.0, Y: 74.0, Z: 530.0},
			fov:  52,
		},
		{
			name: "anime_06_summer_sky_day.png",
			hour: 13.50,
			pos:  math3d.Vec3{X: 14.2, Y: 51.15, Z: 556.0},
			tgt:  math3d.Vec3{X: 25.0, Y: 88.0, Z: 260.0},
			fov:  52,
		},
		{
			name: "anime_07_wide_skyline_sunset.png",
			hour: 17.50,
			pos:  math3d.Vec3{X: 5.2, Y: 52.9, Z: 422.0},
			tgt:  math3d.Vec3{X: -220.0, Y: 66.0, Z: 380.0},
			fov:  52,
		},
		{
			name: "anime_08_wide_skyline_day.png",
			hour: 13.50,
			pos:  math3d.Vec3{X: 5.2, Y: 52.9, Z: 422.0},
			tgt:  math3d.Vec3{X: -220.0, Y: 66.0, Z: 380.0},
			fov:  52,
		},
		{
			name: "anime_09_fig1_street_18h.png",
			hour: 18.00,
			pos:  math3d.Vec3{X: 5.2, Y: 30.3, Z: 422.0},
			tgt:  math3d.Vec3{X: -2.2, Y: 44.5, Z: 352.0},
			fov:  52,
		},
		{
			name: "anime_10_fig2_zenith_18h.png",
			hour: 18.00,
			pos:  math3d.Vec3{X: 5.2, Y: 30.3, Z: 422.0},
			tgt:  math3d.Vec3{X: -2.2, Y: 420.0, Z: 352.0},
			fov:  52,
		},
		{
			name: "anime_11_midpitch_18h.png",
			hour: 18.00,
			pos:  math3d.Vec3{X: 5.2, Y: 30.3, Z: 422.0},
			tgt:  math3d.Vec3{X: -2.2, Y: 105.0, Z: 352.0},
			fov:  52,
		},
		{
			name: "anime_12_zenith_day.png",
			hour: 13.50,
			pos:  math3d.Vec3{X: 5.2, Y: 30.3, Z: 422.0},
			tgt:  math3d.Vec3{X: -2.2, Y: 420.0, Z: 352.0},
			fov:  52,
		},
	}

	_ = os.MkdirAll(outDir, 0o755)
	for _, sh := range shots {
		exp := float32(SampleAtmosphere(sh.hour).Exposure)
		cam := scene3d.Camera{
			Pos:        sh.pos,
			Projection: scene3d.PerspectiveReversedProjection(sh.fov*math.Pi/180.0, aspect, camNearPlane, camFarPlane),
		}
		cam.LookAt(sh.tgt, math3d.Vec3{X: 0, Y: 1, Z: 0})

		for pass := 0; pass < 2; pass++ {
			frame := dev.BeginFrame(time.Now())
			r.Draw(frame, cam, sh.hour, exp, true, surf.hw, surf.hw, sh.rain)
			frame.Submit()
			dev.EndFrame(frame)
			surf.waitIdle()
			if err := surf.lastErr(); err != nil {
				t.Fatalf("render %s GPU error: %v", sh.name, err)
			}
		}
		img, err := surf.readImg()
		if err != nil {
			t.Fatalf("read %s image: %v", sh.name, err)
		}
		p := filepath.Join(outDir, sh.name)
		f, err := os.Create(p)
		if err != nil {
			t.Fatalf("create %s: %v", p, err)
		}
		if err := png.Encode(f, img); err != nil {
			_ = f.Close()
			t.Fatalf("encode %s: %v", p, err)
		}
		_ = f.Close()
		t.Logf("wrote %s (%dx%d, hw=%v)", p, img.Bounds().Dx(), img.Bounds().Dy(), surf.hw)
	}
}

func TestRenderVillageAndRailwaySync(t *testing.T) {
	outDir := os.Getenv("STREET_SYNC_VERIFY_DIR")
	if outDir == "" {
		t.Skip("set STREET_SYNC_VERIFY_DIR to render village houses & z=124 4-track railway sync verification shots")
	}
	sc, err := loadStreetProcedural(defaultStreamScriptPath, defaultTowerGLBPath, defaultSceneJSONPath)
	if err != nil {
		t.Fatalf("loadStreetProcedural: %v", err)
	}

	const w, h = 1280, 800
	surf := newOffscreenTestSurface(w, h)
	defer surf.closeFn()
	dev := surf.dev

	var r Renderer
	if err := r.SetupCore(nil, dev); err != nil {
		t.Fatalf("SetupCore: %v", err)
	}
	r.AttachScene(sc)
	for {
		_, done := r.StepUpload(512)
		if done {
			break
		}
	}

	aspect := float32(w) / float32(h)
	shots := []struct {
		name  string
		hour  float64
		anime bool
		pos   math3d.Vec3
		tgt   math3d.Vec3
		fov   float32
	}{
		{
			name:  "sync_01_village_plot_filler_day_pbr.png",
			hour:  13.50,
			anime: false,
			pos:   math3d.Vec3{X: 225.0, Y: 72.0, Z: 112.0},
			tgt:   math3d.Vec3{X: 430.0, Y: 10.0, Z: -45.0},
			fov:   50,
		},
		{
			name:  "sync_02_railway_4track_z124_day_cel.png",
			hour:  14.50,
			anime: true,
			pos:   math3d.Vec3{X: -145.0, Y: 38.0, Z: 196.0},
			tgt:   math3d.Vec3{X: 35.0, Y: 10.5, Z: 124.0},
			fov:   50,
		},
		{
			name:  "sync_03_village_sprawl_blue_hour_cel.png",
			hour:  18.75,
			anime: true,
			pos:   math3d.Vec3{X: 255.0, Y: 62.0, Z: 96.0},
			tgt:   math3d.Vec3{X: 495.0, Y: 8.0, Z: -135.0},
			fov:   48,
		},
		{
			name:  "sync_04_hilltop_panorama_dusk_pbr.png",
			hour:  17.65,
			anime: false,
			pos:   math3d.Vec3{X: 14.2, Y: 51.15, Z: 556.0},
			tgt:   math3d.Vec3{X: 0.0, Y: 44.0, Z: 60.0},
			fov:   52,
		},
	}

	_ = os.MkdirAll(outDir, 0o755)
	for _, sh := range shots {
		r.AnimeMode = sh.anime
		exp := float32(SampleAtmosphere(sh.hour).Exposure)
		cam := scene3d.Camera{
			Pos:        sh.pos,
			Projection: scene3d.PerspectiveReversedProjection(sh.fov*math.Pi/180.0, aspect, camNearPlane, camFarPlane),
		}
		cam.LookAt(sh.tgt, math3d.Vec3{X: 0, Y: 1, Z: 0})

		for pass := 0; pass < 2; pass++ {
			frame := dev.BeginFrame(time.Now())
			r.Draw(frame, cam, sh.hour, exp, true, surf.hw, surf.hw, false)
			frame.Submit()
			dev.EndFrame(frame)
			surf.waitIdle()
			if err := surf.lastErr(); err != nil {
				t.Fatalf("render %s GPU error: %v", sh.name, err)
			}
		}
		img, err := surf.readImg()
		if err != nil {
			t.Fatalf("read %s image: %v", sh.name, err)
		}
		if img == nil {
			t.Fatalf("render %s returned nil image", sh.name)
		}
		p := filepath.Join(outDir, sh.name)
		f, err := os.Create(p)
		if err != nil {
			t.Fatalf("create %s: %v", p, err)
		}
		if err := png.Encode(f, img); err != nil {
			_ = f.Close()
			t.Fatalf("encode %s: %v", p, err)
		}
		_ = f.Close()
		t.Logf("wrote %s (%dx%d, hw=%v)", p, img.Bounds().Dx(), img.Bounds().Dy(), surf.hw)
	}
}
