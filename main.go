package main

import (
	"fmt"
	"math"
	"sync"
	"sync/atomic"

	"github.com/nsgo-dev/game/pkg/math3d"
	"github.com/nsgo-dev/game/pkg/scene3d"
	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/gpu"
	"github.com/nsgo-dev/nsgo/ui"
)

func main() {
	nsgo.Run(
		Root,
		nsgo.WindowSize(1280, 820),
		nsgo.Appearance(core.AppearanceDark),
		nsgo.WindowConstraints(core.WindowConstraints{MinWidth: 960, MinHeight: 640}),
	)
}

type flyCamera struct {
	mu    sync.Mutex
	pos   math3d.Vec3
	yaw   float64 // radians, 0 looks toward -Z
	pitch float64 // radians
	fov   float32 // vertical degrees
}

func newFlyCamera() *flyCamera {
	c := &flyCamera{fov: 52}
	c.setLookAt(math3d.Vec3{X: 5.2, Y: 30.3, Z: 422.0}, math3d.Vec3{X: -2.2, Y: 23.2, Z: 352.0}, 52)
	return c
}

func (c *flyCamera) setLookAt(pos, target math3d.Vec3, fovDeg float32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pos = pos
	dir := target.Sub(pos).Norm()
	c.yaw = math.Atan2(-float64(dir.X), -float64(dir.Z))
	c.pitch = math.Asin(float64(clamp01(dir.Y*0.5+0.5)*2 - 1))
	if c.pitch > 1.45 {
		c.pitch = 1.45
	}
	if c.pitch < -1.45 {
		c.pitch = -1.45
	}
	if fovDeg > 10 {
		c.fov = fovDeg
	}
}

func (c *flyCamera) lookBy(dx, dy float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.yaw -= dx * 0.0045
	c.pitch -= dy * 0.0045
	if c.pitch > 1.45 {
		c.pitch = 1.45
	}
	if c.pitch < -1.45 {
		c.pitch = -1.45
	}
}

func (c *flyCamera) move(fwd, right, up, speed float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	sy, cy := math.Sin(c.yaw), math.Cos(c.yaw)
	sp, cp := math.Sin(c.pitch), math.Cos(c.pitch)
	forward := math3d.Vec3{
		X: float32(-sy * cp),
		Y: float32(sp),
		Z: float32(-cy * cp),
	}
	rightVec := math3d.Vec3{
		X: float32(cy),
		Y: 0,
		Z: float32(-sy),
	}
	delta := forward.Scale(float32(fwd * speed)).
		Add(rightVec.Scale(float32(right * speed))).
		Add(math3d.Vec3{X: 0, Y: float32(up * speed), Z: 0})
	c.pos = c.pos.Add(delta)
}

func (c *flyCamera) camera(aspect float32) scene3d.Camera {
	c.mu.Lock()
	pos := c.pos
	yaw, pitch := c.yaw, c.pitch
	fov := c.fov
	c.mu.Unlock()

	sy, cy := math.Sin(yaw), math.Cos(yaw)
	sp, cp := math.Sin(pitch), math.Cos(pitch)
	forward := math3d.Vec3{
		X: float32(-sy * cp),
		Y: float32(sp),
		Z: float32(-cy * cp),
	}
	cam := scene3d.Camera{
		Pos:        pos,
		Projection: scene3d.PerspectiveProjection(fov*math.Pi/180.0, aspect, 1.0, 6000.0),
	}
	cam.LookAt(pos.Add(forward), math3d.Vec3{X: 0, Y: 1, Z: 0})
	return cam
}

// Root mounts the full-window 3D street gpu.View, fly camera controls, and HUD.
func Root(cx *core.Scope) core.Node {
	cam := newFlyCamera()
	hourSig := core.NewSignal(cx, 17.5)
	exposureSig := core.NewSignal(cx, 1.02)
	fogSig := core.NewSignal(cx, true)
	shadowsSig := core.NewSignal(cx, true)
	postFXSig := core.NewSignal(cx, true)
	rainSig := core.NewSignal(cx, false)
	fpsSig := core.NewSignal(cx, 0.0)
	statusSig := core.NewSignal(cx, "Loading street + The Stack GLB...")
	statsSig := core.NewSignal(cx, "—")
	errSig := core.NewSignal(cx, "")

	var loadedScene atomic.Pointer[streetScene]
	var loadErr atomic.Pointer[string]

	// Parse the GLBs off the UI/render goroutine so the window opens immediately.
	go func() {
		sc, err := loadStreetGLB(defaultGLBPath, defaultTowerGLBPath, defaultSceneJSONPath)
		if err != nil {
			msg := err.Error()
			loadErr.Store(&msg)
			errSig.Set(msg)
			return
		}
		loadedScene.Store(sc)
		statusSig.Set("Uploading GPU meshes & textures...")
	}()

	setOverview := func() {
		if sc := loadedScene.Load(); sc != nil {
			c := sc.Config.Camera
			pos := math3d.Vec3{X: c.Pos[0], Y: c.Pos[1], Z: c.Pos[2]}
			tgt := math3d.Vec3{X: c.Target[0], Y: c.Target[1], Z: c.Target[2]}
			cam.setLookAt(pos, tgt, c.FOV)
			return
		}
		cam.setLookAt(math3d.Vec3{X: 14.2, Y: 51.15, Z: 556}, math3d.Vec3{X: 0, Y: 72, Z: 60}, 45)
	}
	setWalk := func() {
		cam.setLookAt(math3d.Vec3{X: 5.2, Y: 30.3, Z: 422.0}, math3d.Vec3{X: -2.2, Y: 23.2, Z: 352.0}, 52)
	}
	applyTimePreset := func(hour float64) {
		hourSig.Set(hour)
		exposureSig.Set(SampleAtmosphere(hour).Exposure)
	}

	cx.OnKey("1", setWalk)
	cx.OnKey("2", setOverview)
	cx.OnKey("3", func() { applyTimePreset(6.15) })
	cx.OnKey("4", func() { applyTimePreset(13.5) })
	cx.OnKey("5", func() { applyTimePreset(17.5) })
	cx.OnKey("6", func() { applyTimePreset(18.75) })
	cx.OnKey("7", func() { applyTimePreset(22.5) })
	cx.OnKey("r", setWalk)

	var renderer Renderer
	var attached bool
	var smoothFPS float64
	var frameTick int
	var lastPan core.Point
	var panActive bool

	orbitLayer := core.View{
		TestID: "street-look-layer",
		Style: core.Style{
			Position: core.Absolute,
			Top:      core.Pt(0),
			Right:    core.Pt(0),
			Bottom:   core.Pt(0),
			Left:     core.Pt(0),
		},
		OnPan: func(e core.PanEvent) {
			switch e.Phase {
			case core.GestureBegan:
				panActive = true
				lastPan = e.Translation
			case core.GestureChanged:
				if !panActive {
					panActive = true
					lastPan = e.Translation
					return
				}
				dx := float64(e.Translation.X - lastPan.X)
				dy := float64(e.Translation.Y - lastPan.Y)
				lastPan = e.Translation
				if math.Abs(dx) > 120 || math.Abs(dy) > 120 {
					return
				}
				cam.lookBy(dx, dy)
			case core.GestureEnded, core.GestureCancelled:
				panActive = false
			}
		},
		OnWheel: func(e core.WheelEvent) {
			cam.move(-float64(e.Delta.Y)*0.08, 0, 0, 1.0)
		},
	}

	panelBg := core.RGBA(0x111722, 0.80)
	panelBorder := core.RGBA(0xffffff, 0.14)
	textPrimary := core.RGB(0xf1f5f9)
	textMuted := core.RGB(0x94a3b8)
	accentCol := core.RGB(0x60a5fa)

	hud := core.View{
		PointerEvents: core.PointerEventsBoxNone,
		Style: core.Style{
			Position: core.Absolute,
			Top:      core.Pt(0),
			Right:    core.Pt(0),
			Bottom:   core.Pt(0),
			Left:     core.Pt(0),
		},
		Children: []core.Node{
			core.View{
				PointerEvents: core.PointerEventsNone,
				Style: core.Style{
					Position:     core.Absolute,
					Top:          core.Pt(16),
					Left:         core.Pt(16),
					Padding:      core.Edges{Top: 10, Right: 14, Bottom: 10, Left: 14},
					Background:   panelBg,
					BorderWidth:  1,
					BorderColor:  panelBorder,
					CornerRadius: 12,
					BorderCurve:  core.BorderCurveContinuous,
					Gap:          4,
				},
				Children: []core.Node{
					core.View{
						Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8},
						Children: []core.Node{
							core.Text{
								Content: "Suzuran Street · NSGo render3d",
								Style:   core.Style{FontSize: 13, FontWeight: core.FontWeightSemibold, Color: textPrimary},
							},
							core.Text{
								ContentFunc: func() string {
									fps := fpsSig.Get()
									if fps <= 0 {
										return "— fps"
									}
									return fmt.Sprintf("%.0f fps", fps)
								},
								Style: core.Style{FontSize: 11, FontFamily: ui.Mono, Color: accentCol},
							},
						},
					},
					core.Text{ContentFunc: statusSig.Get, Style: core.Style{FontSize: 11, FontFamily: ui.Mono, Color: textMuted}},
					core.Text{ContentFunc: statsSig.Get, Style: core.Style{FontSize: 11, FontFamily: ui.Mono, Color: textMuted}},
					core.Dynamic(func(*core.Scope) core.Node {
						msg := errSig.Get()
						if msg == "" {
							return nil
						}
						return core.Text{
							Content: msg,
							Style:   core.Style{FontSize: 11, Color: core.RGB(0xfca5a5), MaxWidth: core.Pt(360)},
						}
					}),
				},
			},
			core.View{
				Style: core.Style{
					Position:     core.Absolute,
					Top:          core.Pt(16),
					Right:        core.Pt(16),
					Width:        core.Pt(244),
					Padding:      core.Edges{Top: 12, Right: 14, Bottom: 12, Left: 14},
					Background:   panelBg,
					BorderWidth:  1,
					BorderColor:  panelBorder,
					CornerRadius: 14,
					BorderCurve:  core.BorderCurveContinuous,
					Gap:          10,
				},
				Children: []core.Node{
					core.Text{
						Content: "CAMERA PRESETS",
						Style:   core.Style{FontSize: 10, FontWeight: core.FontWeightSemibold, LetterSpacing: 0.8, Color: textMuted},
					},
					core.View{
						Style: core.Style{Direction: core.Row, Gap: 6},
						Children: []core.Node{
							ui.Button{Text: "Shotengai", Variant: ui.ButtonPrimary, Size: ui.SizeSmall, Flex: 1, OnPress: setWalk},
							ui.Button{Text: "Overview", Variant: ui.ButtonSecondary, Size: ui.SizeSmall, Flex: 1, OnPress: setOverview},
						},
					},
					core.View{
						Style: core.Style{Gap: 6},
						Children: []core.Node{
							core.View{
								Style: core.Style{Direction: core.Row, JustifyContent: core.JustifySpaceBetween},
								Children: []core.Node{
									core.Text{
										Content: "TIME OF DAY",
										Style:   core.Style{FontSize: 10, FontWeight: core.FontWeightSemibold, LetterSpacing: 0.8, Color: textMuted},
									},
									core.Text{
										ContentFunc: func() string {
											h := hourSig.Get()
											return fmt.Sprintf("%s · %s", formatHour(h), phaseLabel(h))
										},
										Style: core.Style{FontSize: 11, FontFamily: ui.Mono, Color: textPrimary},
									},
								},
							},
							core.Dynamic(func(*core.Scope) core.Node {
								cur := hourSig.Get()
								btn := func(p AtmospherePreset) core.Node {
									variant := ui.ButtonSecondary
									if math.Abs(cur-p.Hour) < 0.45 {
										variant = ui.ButtonPrimary
									}
									h := p.Hour
									return ui.Button{
										Text:    p.Label,
										Variant: variant,
										Size:    ui.SizeSmall,
										Flex:    1,
										OnPress: func() { applyTimePreset(h) },
									}
								}
								return core.View{
									Style: core.Style{Gap: 5},
									Children: []core.Node{
										core.View{
											Style:    core.Style{Direction: core.Row, Gap: 5},
											Children: []core.Node{btn(timePresets[0]), btn(timePresets[1]), btn(timePresets[2])},
										},
										core.View{
											Style:    core.Style{Direction: core.Row, Gap: 5},
											Children: []core.Node{btn(timePresets[3]), btn(timePresets[4])},
										},
									},
								}
							}),
							ui.Slider{
								Label:    "Time",
								Min:      0.0,
								Max:      24.0,
								Step:     0.1,
								Value:    hourSig.Get,
								OnChange: hourSig.Set,
							},
						},
					},
					core.View{
						Style: core.Style{Gap: 4},
						Children: []core.Node{
							core.View{
								Style: core.Style{Direction: core.Row, JustifyContent: core.JustifySpaceBetween},
								Children: []core.Node{
									core.Text{Content: "Exposure", Style: core.Style{FontSize: 11, Color: textMuted}},
									core.Text{
										ContentFunc: func() string { return fmt.Sprintf("%.2f", exposureSig.Get()) },
										Style:       core.Style{FontSize: 11, FontFamily: ui.Mono, Color: textPrimary},
									},
								},
							},
							ui.Slider{
								Label:    "Exposure",
								Min:      0.3,
								Max:      3.0,
								Step:     0.05,
								Value:    exposureSig.Get,
								OnChange: exposureSig.Set,
							},
						},
					},
					core.View{
						Style: core.Style{Direction: core.Row, JustifyContent: core.JustifySpaceBetween, AlignItems: core.AlignCenter},
						Children: []core.Node{
							core.Text{Content: "CSM Shadows", Style: core.Style{FontSize: 12, Color: textPrimary}},
							ui.Switch{Label: "CSM Shadows", Size: ui.SizeSmall, Checked: shadowsSig.Get, OnChange: shadowsSig.Set},
						},
					},
					core.View{
						Style: core.Style{Direction: core.Row, JustifyContent: core.JustifySpaceBetween, AlignItems: core.AlignCenter},
						Children: []core.Node{
							core.Text{Content: "SSAO + Bloom", Style: core.Style{FontSize: 12, Color: textPrimary}},
							ui.Switch{Label: "SSAO + Bloom", Size: ui.SizeSmall, Checked: postFXSig.Get, OnChange: postFXSig.Set},
						},
					},
					core.View{
						Style: core.Style{Direction: core.Row, JustifyContent: core.JustifySpaceBetween, AlignItems: core.AlignCenter},
						Children: []core.Node{
							core.Text{Content: "Distance Fog", Style: core.Style{FontSize: 12, Color: textPrimary}},
							ui.Switch{Label: "Distance Fog", Size: ui.SizeSmall, Checked: fogSig.Get, OnChange: fogSig.Set},
						},
					},
					core.View{
						Style: core.Style{Direction: core.Row, JustifyContent: core.JustifySpaceBetween, AlignItems: core.AlignCenter},
						Children: []core.Node{
							core.Text{Content: "Rain / 下雨天", Style: core.Style{FontSize: 12, Color: textPrimary}},
							ui.Switch{Label: "Rain", Size: ui.SizeSmall, Checked: rainSig.Get, OnChange: rainSig.Set},
						},
					},
				},
			},
			core.View{
				PointerEvents: core.PointerEventsNone,
				Style: core.Style{
					Position:     core.Absolute,
					Bottom:       core.Pt(16),
					Left:         core.Pt(16),
					Padding:      core.Edges{Top: 6, Right: 10, Bottom: 6, Left: 10},
					Background:   panelBg,
					BorderWidth:  1,
					BorderColor:  panelBorder,
					CornerRadius: 10,
					BorderCurve:  core.BorderCurveContinuous,
				},
				Children: []core.Node{
					core.Text{
						Content: "Drag: Look  ·  WASD: Move  ·  Q/E: Down/Up  ·  1/2: Views  ·  3-7: 朝霞/白天/晚霞/蓝调/深夜",
						Style:   core.Style{FontSize: 11, Color: textMuted},
					},
				},
			},
		},
	}

	return gpu.View(cx, gpu.ViewProps{
		DepthFormat:     gpu.FormatDepth24Plus,
		SampleCount:     1,
		FramesInFlight:  2,
		RetainResources: true,
		Style: core.Style{
			FlexGrow:   1,
			Width:      core.Pct(100),
			Height:     core.Pct(100),
			Background: core.RGB(0x141b29),
		},
		OnReady: func(dev *gpu.Device) {
			if err := renderer.SetupCore(cx, dev); err != nil {
				errSig.Set(err.Error())
				return
			}
			if attached {
				if sc := loadedScene.Load(); sc != nil {
					renderer.AttachScene(sc)
					statusSig.Set("Uploading GPU meshes & textures...")
				}
			}
		},
		OnFrame: func(f *gpu.Frame) {
			if ep := loadErr.Load(); ep != nil {
				errSig.Set(*ep)
			}
			if !attached {
				if sc := loadedScene.Load(); sc != nil {
					renderer.AttachScene(sc)
					attached = true
					statusSig.Set("Uploading GPU meshes & textures...")
				}
			}
			if attached {
				prog, done := renderer.StepUpload(256)
				if !done {
					statusSig.Set(fmt.Sprintf("Uploading GPU assets: %.0f%%", prog*100))
				} else {
					statusSig.Set(fmt.Sprintf("Ready · %d drawables · Stack %d + Street %d 3D lights",
						len(renderer.drawables), renderer.stackSys.ActiveCount(), renderer.streetSys.ActiveCount()))
				}
			}

			dt := f.Delta().Seconds()
			if dt <= 0 || dt > 0.25 {
				dt = 1.0 / 60.0
			}
			// Smooth WASD / Q / E flight.
			var fwd, right, up float64
			if core.KeyHeld(cx, "w") || core.KeyHeld(cx, "up") {
				fwd += 1
			}
			if core.KeyHeld(cx, "s") || core.KeyHeld(cx, "down") {
				fwd -= 1
			}
			if core.KeyHeld(cx, "d") || core.KeyHeld(cx, "right") {
				right += 1
			}
			if core.KeyHeld(cx, "a") || core.KeyHeld(cx, "left") {
				right -= 1
			}
			if core.KeyHeld(cx, "e") {
				up += 1
			}
			if core.KeyHeld(cx, "q") {
				up -= 1
			}
			if fwd != 0 || right != 0 || up != 0 {
				speed := 18.0 * dt
				if core.KeyHeld(cx, "shift") {
					speed *= 4.0
				}
				cam.move(fwd, right, up, speed)
			}

			if dt > 0 && dt < 1.0 {
				inst := 1.0 / dt
				if smoothFPS == 0 {
					smoothFPS = inst
				} else {
					smoothFPS = smoothFPS*0.9 + inst*0.1
				}
			}

			w, h := f.Size()
			if h < 1 {
				h = 1
			}
			c := cam.camera(float32(w) / float32(h))
			renderer.Draw(f, c, hourSig.Get(), float32(exposureSig.Get()), fogSig.Get(), shadowsSig.Get(), postFXSig.Get(), rainSig.Get())

			frameTick++
			if frameTick%15 == 0 {
				fpsSig.Set(smoothFPS)
				statsSig.Set(fmt.Sprintf("%dx%d · Main %.1fM (%.1fms) · Occ -%.1fM (%d, %.1fms) · CSM %.1fM (%.1fms) · Post %.1fms",
					renderer.lastFrameW, renderer.lastFrameH,
					float64(renderer.lastMainTris)/1e6, renderer.lastMainMs,
					float64(renderer.lastOccCulledTris)/1e6, renderer.lastOccCulled, renderer.lastOccMs,
					float64(renderer.lastShadowTris)/1e6, renderer.lastCsmMs,
					renderer.lastPostMs))
			}
		},
		OnError: func(err gpu.Error) {
			errSig.Set(err.Error())
		},
		Children: []core.Node{
			orbitLayer,
			hud,
		},
	})
}
