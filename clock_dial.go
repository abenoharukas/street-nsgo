package main

import (
	"math"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/ui"
)

// clockDial is a 24-hour dial drawn with core.Canvas. Zero is at twelve
// o'clock and hours run clockwise, the same direction the sky cycles.
// Hour and OnChange are normally a signal's Get and Set.
type clockDial struct {
	Hour     func() float64
	OnChange func(float64)
	Size     core.Points
}

// clockPhase is a stretch of the day shown on the dial's ring. to may run
// past 24 so the night segment can wrap across midnight.
type clockPhase struct {
	from, to float64
	color    core.Color
}

var clockPhases = []clockPhase{
	{5.0, 7.3, core.RGB(0xff9254)},     // morning glow
	{7.3, 16.5, core.RGB(0x6ab7ff)},    // day
	{16.5, 18.25, core.RGB(0xff9636)},  // evening
	{18.25, 19.65, core.RGB(0x4a7cd6)}, // blue hour
	{19.65, 29.0, core.RGB(0x243f70)},  // night, wraps past midnight
}

func clockAngle(hour float64) float64 {
	return hour/24.0*2*math.Pi - math.Pi/2
}

// clockHourDistance is the shortest signed distance between two hours on
// the dial, so a hand just after midnight is still close to 23:30.
func clockHourDistance(a, b float64) float64 {
	d := math.Mod(a-b+12.0, 24.0)
	if d < 0 {
		d += 24.0
	}
	return d - 12.0
}

func (c clockDial) Render(cx *core.Scope) core.Node {
	size := c.Size
	center := size / 2

	// The signal must be read inside Draw: Canvas re-records whenever a
	// signal read there changes. Reading it in Render would freeze the hand.
	draw := func(d *core.Drawing, s core.Size) {
		hour := c.Hour()
		x, y := float32(s.Width)/2, float32(s.Height)/2
		r := float32(min(s.Width, s.Height))/2 - 3
		ink := core.RGB(0xe9ede2)
		muted := core.RGB(0x9aa79c)
		acid := core.RGB(0xc8f36b)

		d.SetFillColor(core.RGBA(0x0d1110, 0.86)).BeginPath().
			Arc(x, y, r, 0, 2*math.Pi, false).Fill()

		// Day/night ring. Each phase is a plain arc, so the colors match
		// the sky's keyframes instead of a decorative gradient.
		d.SetLineWidth(9).SetLineCap(core.CapButt)
		for _, p := range clockPhases {
			d.SetStrokeColor(p.color).BeginPath().
				Arc(x, y, r-10, float32(clockAngle(p.from)), float32(clockAngle(p.to)), false).Stroke()
		}

		// Ticks: one per hour, longer every three hours.
		for i := 0; i < 24; i++ {
			a := clockAngle(float64(i))
			inner := r - 17
			width := float32(1)
			col := muted
			if i%3 == 0 {
				inner, width, col = r-22, 2, ink
			}
			d.SetStrokeColor(col).SetLineWidth(width).BeginPath().
				MoveTo(x+float32(math.Cos(a))*inner, y+float32(math.Sin(a))*inner).
				LineTo(x+float32(math.Cos(a))*(r-16), y+float32(math.Sin(a))*(r-16)).Stroke()
		}

		// Bookmark nodes, filled when the hand is on that phase.
		for _, p := range timePresets {
			a := clockAngle(p.Hour)
			active := math.Abs(clockHourDistance(hour, p.Hour)) < 0.3
			if active {
				d.SetFillColor(acid)
			} else {
				d.SetFillColor(muted)
			}
			d.BeginPath().
				Arc(x+float32(math.Cos(a))*(r-10), y+float32(math.Sin(a))*(r-10), 4, 0, 2*math.Pi, false).Fill()
		}

		// The hand, then its hub, in the theme's accent green.
		d.Save().Translate(x, y).Rotate(float32(clockAngle(hour)))
		d.SetFillColor(acid).BeginPath().
			MoveTo(-4, -2.5).LineTo(r-24, 0).LineTo(-4, 2.5).ClosePath().Fill().Restore()
		d.SetFillColor(acid).BeginPath().Arc(x, y, 5, 0, 2*math.Pi, false).Fill()

		// Hour labels at the cardinal points, drawn last so the hand never
		// covers them.
		d.SetFillColor(ink).SetTextAlign(core.TextAlignCenter).SetTextBaseline(core.BaselineMiddle)
		labelFont := core.Font{Size: 10, Weight: core.FontWeightSemibold}
		for _, h := range []float64{0, 6, 12, 18} {
			a := clockAngle(h)
			d.FillText(formatHour(h), x+float32(math.Cos(a))*(r-38), y+float32(math.Sin(a))*(r-38), labelFont)
		}
	}

	// Pointer angle -> hour. Clicks near a bookmark snap to it; the center
	// and outside the dial are ignored so the readout stays clickable-safe.
	setFromPoint := func(p core.Point) {
		dx := float64(p.X - center)
		dy := float64(p.Y - center)
		dist := math.Hypot(dx, dy)
		if dist < 18 || dist > float64(center)+8 {
			return
		}
		a := math.Mod(math.Atan2(dy, dx)+math.Pi/2, 2*math.Pi)
		if a < 0 {
			a += 2 * math.Pi
		}
		h := a / (2 * math.Pi) * 24
		for _, preset := range timePresets {
			if math.Abs(clockHourDistance(h, preset.Hour)) < 0.25 {
				h = preset.Hour
				break
			}
		}
		c.OnChange(h)
	}

	return core.View{
		Style: core.Style{
			Width: core.Pt(size), Height: core.Pt(size),
			FlexShrink: core.NoShrink,
			Cursor:     core.CursorGrab,
		},
		OnPress:       func(e core.PressEvent) { setFromPoint(e.Position) },
		PanActivation: core.PanActivation{ActiveOffsetX: 2, ActiveOffsetY: 2},
		OnPan: func(e core.PanEvent) {
			switch e.Phase {
			case core.GestureBegan, core.GestureChanged:
				setFromPoint(e.Position)
			}
		},
		Children: []core.Node{
			core.Canvas{Draw: draw, Style: core.Style{Width: core.Pct(100), Height: core.Pct(100)}},
			core.View{
				PointerEvents: core.PointerEventsNone,
				Style: core.Style{
					Position: core.Absolute, Top: core.Pt(0), Right: core.Pt(0), Bottom: core.Pt(0), Left: core.Pt(0),
					Direction: core.Column, AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter, Gap: 2,
				},
				Children: []core.Node{
					core.Text{
						ContentFunc: func() string { return formatHour(c.Hour()) },
						Style:       core.Style{FontSize: 22, FontFamily: ui.Mono, Color: core.RGB(0xc8f36b)},
					},
					core.Text{
						ContentFunc: func() string { return phaseLabel(c.Hour()) },
						Style:       core.Style{FontSize: 10, Color: core.RGB(0x9aa79c)},
					},
				},
			},
		},
	}
}
