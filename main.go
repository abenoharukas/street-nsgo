package main

import (
	"fmt"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"time"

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

const (
	walkEyeHeight        = 1.7
	walkStepUp           = float32(0.60) // max auto step-up for curbs, stairs, and escalator treads (avoids waist-high snaps)
	walkMoveSpeed        = 12.0
	flyMoveSpeed         = 24.0
	flyAltStep           = 50.0 // meters AGL per +0.5x speed boost (50 m -> 1.5x, 100 m -> 2.0x, 300 m -> 4.0x)
	flyAltGain           = 0.5
	flyMaxMult           = 5.0 // cap at 5x (120 m/s) at 400 m+ AGL
	jumpInitSpeed        = 6.8
	walkGravity          = 18.0
	moveHorizAccel       = 14.0
	flyCoastAccel        = 5.0
	pitchLimitRad        = math.Pi/2 - 0.08
	spaceDoubleTapWindow = 450 * time.Millisecond
	camNearPlane         = 0.25
	camFarPlane          = 16000.0
)

// flyCamera implements the Web-parity Minecraft-style first-person controller:
// WASD walks along the terrain/stairs at eye height 1.7 m, single-tap Space jumps,
// double-tap Space toggles creative flight (hold Space/E to climb, hold Shift/Q to
// descend, touch down or double-tap Space again to return to ground walking).
type flyCamera struct {
	mu             sync.Mutex
	pos            math3d.Vec3
	vel            math3d.Vec3
	yaw            float64 // radians, 0 looks toward -Z
	pitch          float64 // radians
	fov            float32 // vertical degrees
	flying         bool
	grounded       bool
	snappedToScene bool
	lastSpaceTap   time.Time
}

func newFlyCamera() *flyCamera {
	c := &flyCamera{fov: 52}
	c.setLookAt(math3d.Vec3{X: 5.2, Y: 30.3, Z: 422.0}, math3d.Vec3{X: -2.2, Y: 23.2, Z: 352.0}, 52, false, nil)
	return c
}

func (c *flyCamera) isFlying() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.flying
}

func (c *flyCamera) setLookAt(pos, target math3d.Vec3, fovDeg float32, preserveFlight bool, sc *streetScene) {
	c.mu.Lock()
	defer c.mu.Unlock()
	dir := target.Sub(pos).Norm()
	c.yaw = math.Atan2(-float64(dir.X), -float64(dir.Z))
	sy := math.Max(-1.0, math.Min(1.0, float64(dir.Y)))
	c.pitch = math.Asin(sy)
	if c.pitch > pitchLimitRad {
		c.pitch = pitchLimitRad
	}
	if c.pitch < -pitchLimitRad {
		c.pitch = -pitchLimitRad
	}
	if fovDeg > 10 {
		c.fov = fovDeg
	}
	c.vel = math3d.Vec3{}
	c.lastSpaceTap = time.Time{}
	groundY := sampleGroundHeight(sc, pos.X, pos.Z, pos.Y-walkEyeHeight, walkStepUp) + walkEyeHeight
	if preserveFlight && pos.Y > groundY+0.6 {
		c.pos = pos
		c.flying = true
		c.grounded = false
	} else {
		c.pos = math3d.Vec3{X: pos.X, Y: groundY, Z: pos.Z}
		c.flying = false
		c.grounded = true
	}
}

func (c *flyCamera) setTourPose(pos math3d.Vec3, yawRad, pitchRad float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pos = pos
	c.yaw = yawRad
	c.pitch = pitchRad
	c.vel = math3d.Vec3{}
	c.flying = true
	c.grounded = false
}

func (c *flyCamera) lookBy(dx, dy float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.yaw -= dx * 0.0040
	c.pitch -= dy * 0.0040
	if c.pitch > pitchLimitRad {
		c.pitch = pitchLimitRad
	}
	if c.pitch < -pitchLimitRad {
		c.pitch = -pitchLimitRad
	}
}

func (c *flyCamera) onSpacePressed(now time.Time, sc *streetScene) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.lastSpaceTap.IsZero() && now.Sub(c.lastSpaceTap) <= spaceDoubleTapWindow {
		c.lastSpaceTap = time.Time{}
		if !c.flying {
			c.flying = true
			c.grounded = false
			c.vel.Y = flyMoveSpeed
		} else {
			c.flying = false
			if c.vel.Y > 0 {
				c.vel.Y = 0
			}
		}
		return
	}
	c.lastSpaceTap = now
	if !c.flying {
		groundY := sampleGroundHeight(sc, c.pos.X, c.pos.Z, c.pos.Y-walkEyeHeight, 0.25) + walkEyeHeight
		if c.grounded || c.pos.Y <= groundY+0.08 {
			c.vel.Y = jumpInitSpeed
			c.grounded = false
		}
	}
}

func (c *flyCamera) step(dt, ahead, side float64, spaceHeld, shiftHeld, climbAlias, descendAlias bool, sc *streetScene) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	if sc != nil && !c.snappedToScene {
		c.snappedToScene = true
		if !c.flying {
			c.pos.Y = sampleGroundHeight(sc, c.pos.X, c.pos.Z, c.pos.Y-walkEyeHeight, walkStepUp) + walkEyeHeight
			c.grounded = true
		}
	}

	prevFootY := c.pos.Y - walkEyeHeight
	sy, cy := math.Sin(c.yaw), math.Cos(c.yaw)
	fwdX, fwdZ := -sy, -cy
	rightX, rightZ := cy, -sy
	mx := fwdX*ahead + rightX*side
	mz := fwdZ*ahead + rightZ*side
	altMult := 1.0
	speed := float64(walkMoveSpeed)
	if c.flying {
		curGroundY := sampleGroundHeight(sc, c.pos.X, c.pos.Z, prevFootY, 0.25) + walkEyeHeight
		agl := math.Max(0, float64(c.pos.Y-curGroundY))
		altMult = math.Min(flyMaxMult, 1.0+(agl/flyAltStep)*flyAltGain)
		speed = float64(flyMoveSpeed) * altMult
	}
	if mLen := math.Hypot(mx, mz); mLen > 1e-6 {
		mx = mx / mLen * speed
		mz = mz / mLen * speed
	} else {
		mx, mz = 0, 0
	}
	blend := math.Min(1.0, moveHorizAccel*dt)
	c.vel.X += float32((mx - float64(c.vel.X)) * blend)
	c.vel.Z += float32((mz - float64(c.vel.Z)) * blend)

	if c.flying {
		climb := 0.0
		if spaceHeld || climbAlias {
			climb += 1.0
		}
		if shiftHeld || descendAlias {
			climb -= 1.0
		}
		flyVertSpeed := float64(flyMoveSpeed) * (1.0 + (altMult-1.0)*0.65)
		vAccel := flyCoastAccel
		if climb != 0 {
			vAccel = moveHorizAccel
		}
		vBlend := math.Min(1.0, vAccel*dt)
		c.vel.Y += float32((climb*flyVertSpeed - float64(c.vel.Y)) * vBlend)
		c.pos = c.pos.Add(c.vel.Scale(float32(dt)))

		// One-way floors: ascending passes freely UP through overhead slabs;
		// descending or hovering lands cleanly on any slab at or below prevFootY.
		stepUp := float32(0.25)
		if c.vel.Y > 0.05 {
			stepUp = 0
		}
		groundY := sampleGroundHeight(sc, c.pos.X, c.pos.Z, prevFootY, stepUp) + walkEyeHeight
		if c.pos.Y <= groundY {
			c.pos.Y = groundY
			if shiftHeld || descendAlias || c.vel.Y < 0 {
				c.vel.Y = 0
				c.flying = false
				c.grounded = true
			}
		}
	} else {
		c.vel.Y -= float32(walkGravity * dt)
		c.pos.X += c.vel.X * float32(dt)
		c.pos.Z += c.vel.Z * float32(dt)
		c.pos.Y += c.vel.Y * float32(dt)

		// Ascending jump passes up through overhead floors; falling catches
		// any slab crossed since prevFootY without snapping up; walking steps up stairs/curbs.
		stepUp := walkStepUp
		if c.vel.Y > 0.05 {
			stepUp = 0
		} else if c.vel.Y < -2.5 {
			stepUp = 0.25
		}
		groundY := sampleGroundHeight(sc, c.pos.X, c.pos.Z, prevFootY, stepUp) + walkEyeHeight
		if c.pos.Y <= groundY || (c.grounded && c.vel.Y <= 0 && c.pos.Y-groundY <= 0.45) {
			c.pos.Y = groundY
			c.vel.Y = 0
			c.grounded = true
		} else {
			c.grounded = false
		}
	}
	return c.flying
}

func (c *flyCamera) wheelStep(delta float64, sc *streetScene) {
	c.mu.Lock()
	defer c.mu.Unlock()
	sy, cy := math.Sin(c.yaw), math.Cos(c.yaw)
	prevFootY := c.pos.Y - walkEyeHeight
	if c.flying {
		sp, cp := math.Sin(c.pitch), math.Cos(c.pitch)
		forward := math3d.Vec3{X: float32(-sy * cp), Y: float32(sp), Z: float32(-cy * cp)}
		c.pos = c.pos.Add(forward.Scale(float32(delta)))
		stepUp := float32(0.25)
		if float64(forward.Y)*delta > 0.05 {
			stepUp = 0
		}
		groundY := sampleGroundHeight(sc, c.pos.X, c.pos.Z, prevFootY, stepUp) + walkEyeHeight
		if c.pos.Y < groundY {
			c.pos.Y = groundY
		}
		return
	}
	c.pos.X += float32(-sy * delta)
	c.pos.Z += float32(-cy * delta)
	groundY := sampleGroundHeight(sc, c.pos.X, c.pos.Z, prevFootY, walkStepUp) + walkEyeHeight
	c.pos.Y = groundY
	c.grounded = true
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
		Projection: scene3d.PerspectiveReversedProjection(fov*math.Pi/180.0, aspect, camNearPlane, camFarPlane),
	}
	cam.LookAt(pos.Add(forward), math3d.Vec3{X: 0, Y: 1, Z: 0})
	return cam
}

// Root mounts the full-window 3D street gpu.View, fly camera controls, and HUD.
func Root(cx *core.Scope) core.Node {
	cam := newFlyCamera()

	// Screenshot-style HUD: lime accent and square controls. Colors only;
	// set at the root so every widget in the tree picks them up.
	theme := core.DefaultTheme().Clone()
	for _, p := range []*core.Palette{&theme.Light, &theme.Dark} {
		p.Accent = core.RGB(0xc8f36b)
		p.AccentHover = core.RGB(0xd9ff8f)
		p.AccentPressed = core.RGB(0xa9d256)
		p.AccentText = core.RGB(0x111510)
		p.Selection = core.RGBA(0xc8f36b, 0.28)
		p.Focus = core.RGBA(0xc8f36b, 0.8)
		p.SetColor("accentFill", core.RGB(0xc8f36b))
	}
	cx.SetTheme(theme)

	hourSig := core.NewSignal(cx, 17.5)
	exposureSig := core.NewSignal(cx, 1.02)
	fogSig := core.NewSignal(cx, true)
	shadowsSig := core.NewSignal(cx, true)
	postFXSig := core.NewSignal(cx, true)
	rainSig := core.NewSignal(cx, false)
	animeSig := core.NewSignal(cx, true)
	flyModeSig := core.NewSignal(cx, false)
	fpsSig := core.NewSignal(cx, 0.0)
	statusSig := core.NewSignal(cx, "Generating procedural street + loading The Stack & Highrise...")
	statsSig := core.NewSignal(cx, "—")
	errSig := core.NewSignal(cx, "")

	var loadedScene atomic.Pointer[streetScene]
	var loadErr atomic.Pointer[string]

	// Generate the procedural street via Node.js and parse The Stack GLB off the UI/render goroutine.
	go func() {
		var sc *streetScene
		var err error
		if os.Getenv("STREET_USE_GLB") == "1" {
			sc, err = loadStreetGLB(defaultGLBPath, defaultTowerGLBPath, defaultSceneJSONPath)
		} else {
			sc, err = loadStreetProcedural(defaultStreamScriptPath, defaultTowerGLBPath, defaultSceneJSONPath)
		}
		if err != nil {
			msg := err.Error()
			loadErr.Store(&msg)
			cx.Post(func() { errSig.Set(msg) })
			return
		}
		loadedScene.Store(sc)
		cx.Post(func() { statusSig.Set("Uploading GPU meshes & textures...") })
	}()

	setOverview := func() {
		sc := loadedScene.Load()
		// High aerial vantage overlooking Suzuran Shotengai and The Stack in flight mode.
		cam.setLookAt(math3d.Vec3{X: 165.0, Y: 118.0, Z: 330.0}, math3d.Vec3{X: 0, Y: 42.0, Z: 95.0}, 46, true, sc)
		flyModeSig.Set(cam.isFlying())
	}
	setHilltop := func() {
		sc := loadedScene.Load()
		if sc != nil {
			c := sc.Config.Camera
			pos := math3d.Vec3{X: c.Pos[0], Y: c.Pos[1], Z: c.Pos[2]}
			tgt := math3d.Vec3{X: c.Target[0], Y: c.Target[1], Z: c.Target[2]}
			cam.setLookAt(pos, tgt, c.FOV, false, sc)
		} else {
			cam.setLookAt(math3d.Vec3{X: 14.2, Y: 51.15, Z: 556}, math3d.Vec3{X: 0, Y: 72, Z: 60}, 45, false, nil)
		}
		flyModeSig.Set(cam.isFlying())
	}
	setWalk := func() {
		sc := loadedScene.Load()
		cam.setLookAt(math3d.Vec3{X: 5.2, Y: 30.3, Z: 422.0}, math3d.Vec3{X: -2.2, Y: 23.2, Z: 352.0}, 52, false, sc)
		flyModeSig.Set(cam.isFlying())
	}
	setHighrise := func() {
		sc := loadedScene.Load()
		// Close-up vantage at Highrise House twin towers & podium arcade.
		cam.setLookAt(math3d.Vec3{X: -184.0, Y: 65.0, Z: 168.6}, math3d.Vec3{X: -255.0, Y: 58.0, Z: -1.5}, 52, true, sc)
		flyModeSig.Set(cam.isFlying())
	}
	applyTimePreset := func(hour float64) {
		hourSig.Set(hour)
		exposureSig.Set(SampleAtmosphere(hour).Exposure)
	}

	cx.OnKey("1", setWalk)
	cx.OnKey("2", setHilltop)
	cx.OnKey("0", setOverview)
	cx.OnKey("8", setHighrise)
	cx.OnKey("3", func() { applyTimePreset(6.15) })
	cx.OnKey("4", func() { applyTimePreset(12.0) })
	cx.OnKey("5", func() { applyTimePreset(17.5) })
	cx.OnKey("6", func() { applyTimePreset(18.75) })
	cx.OnKey("7", func() { applyTimePreset(22.5) })
	toggleAnime := func() { animeSig.Set(!animeSig.Get()) }
	cx.OnKey("9", toggleAnime)
	cx.OnKey("c", toggleAnime)
	cx.OnKey("r", setWalk)

	jsSim, jsErr := newTownJSSim(defaultTownSimJSPath)
	if jsErr != nil {
		fmt.Printf("town-sim.js init warning: %v\n", jsErr)
	}
	tourActiveSig := core.NewSignal(cx, false)
	tourTime := 0.0
	cx.OnKey("t", func() {
		if jsSim == nil {
			return
		}
		next := !tourActiveSig.Get()
		tourActiveSig.Set(next)
		if next {
			tourTime = 0
		}
	})
	var spaceWasHeld bool
	var spaceDownFromEvent bool
	// Handle Space press via event-driven OnKeyWith (KeyAlways, non-repeating) so fast
	// double-taps never drop between frames and focused UI buttons don't swallow Space.
	cx.OnKeyWith("space", core.KeyOptions{When: core.KeyAlways}, func() {
		spaceDownFromEvent = true
		cam.onSpacePressed(time.Now(), loadedScene.Load())
		flyModeSig.Set(cam.isFlying())
	})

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
			cam.wheelStep(-float64(e.Delta.Y)*0.08, loadedScene.Load())
		},
	}

	panelBg := core.RGBA(0x0d1110, 0.80)
	panelBorder := core.RGBA(0xe9ede2, 0.16)
	textPrimary := core.RGB(0xe9ede2)
	textMuted := core.RGB(0x9aa79c)
	accentCol := core.RGB(0xc8f36b)
	// Style.CornerRadius merges with the widget default only when non-zero;
	// core.Zero is the explicit "square" value.
	squareBtn := core.Style{CornerRadius: core.Zero}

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
					CornerRadius: 0,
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
							core.Text{
								ContentFunc: func() string {
									if flyModeSig.Get() {
										return "FLY"
									}
									return "WALK"
								},
								Style: core.Style{FontSize: 10, FontFamily: ui.Mono, FontWeight: core.FontWeightSemibold, Color: accentCol},
							},
							core.Text{
								ContentFunc: func() string {
									if animeSig.Get() {
										return "80s CEL"
									}
									return "PBR"
								},
								Style: core.Style{FontSize: 10, FontFamily: ui.Mono, FontWeight: core.FontWeightSemibold, Color: core.RGB(0xffb86c)},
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
					CornerRadius: 0,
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
							ui.Button{Text: "Shotengai", Variant: ui.ButtonPrimary, Size: ui.SizeSmall, Flex: 1, Style: squareBtn, OnPress: setWalk},
							ui.Button{Text: "Hilltop", Variant: ui.ButtonOutline, Size: ui.SizeSmall, Flex: 1, Style: squareBtn, OnPress: setHilltop},
							ui.Button{Text: "Aerial", Variant: ui.ButtonOutline, Size: ui.SizeSmall, Flex: 1, Style: squareBtn, OnPress: setOverview},
							ui.Button{Text: "Highrise", Variant: ui.ButtonOutline, Size: ui.SizeSmall, Flex: 1, Style: squareBtn, OnPress: setHighrise},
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
							clockDial{Hour: hourSig.Get, OnChange: applyTimePreset, Size: 216},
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
							core.Text{Content: "80s Cel / 赛璐珞手绘", Style: core.Style{FontSize: 12, FontWeight: core.FontWeightSemibold, Color: core.RGB(0xffc98b)}},
							ui.Switch{Label: "80s Cel", Size: ui.SizeSmall, Checked: animeSig.Get, OnChange: animeSig.Set},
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
					CornerRadius: 0,
					BorderCurve:  core.BorderCurveContinuous,
				},
				Children: []core.Node{
					core.Text{
						Content: "Drag: Look  ·  WASD: Walk/Fly  ·  Space: Jump  ·  2×Space: Fly (Hold Space/E: Up · Shift/Q: Down)  ·  C/9: 80s Cel/PBR  ·  1/2/0/8: Views  ·  3-7: Time",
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
			Background: core.RGB(0x0d1110),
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
					statusSig.Set(fmt.Sprintf("Ready · %d batches · Stack %d + Street %d 3D lights",
						renderer.megaBatch.DrawCount(), renderer.stackSys.ActiveCount(), renderer.streetSys.ActiveCount()))
				}
			}

			dt := f.Delta().Seconds()
			if dt <= 0 || dt > 0.25 {
				dt = 1.0 / 60.0
			}
			// Minecraft-style WASD ground walking + single-Space jump + double-Space creative flight.
			// On macOS, sampleFlightInput reads live CoreGraphics HID key state while foreground active,
			// so Cmd+Shift+5 screen recording or IME Shift toggles can never leave WASD/Shift/Space stuck.
			in := sampleFlightInput(cx)
			if tourActiveSig.Get() && jsSim != nil {
				if in.ahead != 0 || in.side != 0 || in.space || in.shift {
					tourActiveSig.Set(false)
				} else {
					tourTime += dt
					pos, yawRad, pitchRad, hour, done := jsSim.SampleTour(tourTime)
					cam.setTourPose(pos, yawRad, pitchRad)
					hourSig.Set(hour)
					exposureSig.Set(SampleAtmosphere(hour).Exposure)
					flyModeSig.Set(true)
					if done {
						tourActiveSig.Set(false)
					}
				}
			} else {
				if !in.space {
					spaceDownFromEvent = false
				} else if !spaceWasHeld && !spaceDownFromEvent {
					cam.onSpacePressed(time.Now(), loadedScene.Load())
				}
				spaceWasHeld = in.space
				nowFlying := cam.step(dt, in.ahead, in.side, in.space, in.shift, in.climb, in.descend, loadedScene.Load())
				if nowFlying != flyModeSig.Get() {
					flyModeSig.Set(nowFlying)
				}
			}

			if jsSim != nil && renderer.megaBatch != nil {
				poses := jsSim.StepTraffic(dt)
				renderer.UpdateDynVehicles(poses, jsSim.CarMetas())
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
			renderer.AnimeMode = animeSig.Get()
			renderer.Draw(f, c, hourSig.Get(), float32(exposureSig.Get()), fogSig.Get(), shadowsSig.Get(), postFXSig.Get(), rainSig.Get())

			frameTick++
			if frameTick%15 == 0 {
				fpsSig.Set(smoothFPS)
				statsSig.Set(fmt.Sprintf("Pos (%.1f, %.1f, %.1f) · %dx%d · Main %.1fM (%.1fms) · Occ -%.1fM (%d, %.1fms) · CSM %.1fM (%.1fms)",
					c.Pos.X, c.Pos.Y, c.Pos.Z,
					renderer.lastFrameW, renderer.lastFrameH,
					float64(renderer.lastMainTris)/1e6, renderer.lastMainMs,
					float64(renderer.lastOccCulledTris)/1e6, renderer.lastOccCulled, renderer.lastOccMs,
					float64(renderer.lastShadowTris)/1e6, renderer.lastCsmMs))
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
