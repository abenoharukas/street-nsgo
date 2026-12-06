package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Localized Chinese labels for DefaultAtmospherePresets().
var timePresets = []AtmospherePreset{
	{ID: "dawn", Label: "朝霞", Hour: 6.15},
	{ID: "day", Label: "白天", Hour: 13.5},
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
		{0.0, 0.16}, {4.5, 0.12}, {6.0, 0.0}, {16.75, 0.0}, {17.75, 0.48},
		{18.75, 0.63}, {20.5, 0.48}, {22.5, 0.36}, {23.5, 0.20}, {24.0, 0.16},
	}
	stackApartmentCurve = []stackCurvePt{
		{0.0, 0.20}, {2.0, 0.12}, {5.25, 0.15}, {6.25, 0.0}, {17.0, 0.0},
		{18.0, 0.35}, {18.75, 0.50}, {21.0, 0.56}, {22.5, 0.44}, {23.5, 0.28}, {24.0, 0.20},
	}
	stackMallCurve = []stackCurvePt{
		{0.0, 0.20}, {5.25, 0.15}, {6.25, 0.0}, {16.75, 0.0}, {18.0, 0.85},
		{18.75, 1.0}, {22.0, 1.0}, {22.5, 0.85}, {23.5, 0.25}, {24.0, 0.20},
	}
	stackGardenCurve = []stackCurvePt{
		{0.0, 1.0}, {5.25, 1.0}, {6.0, 0.0}, {17.0, 0.0}, {18.0, 1.0}, {24.0, 1.0},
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

func isStackGroupedLight(matName string) bool {
	return strings.HasPrefix(matName, "Stack_Light_") ||
		strings.HasPrefix(matName, "Stack_Mall_Glow") ||
		matName == "Stack_Ceiling_Slab"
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

// stackLampIntensity evaluates the emissive intensity for a grouped Stack fixture at hour.
// Returns (intensity, true) for recognized Stack circuits, or (0, false) otherwise.
func stackLampIntensity(matName string, hour, sunUpFactor float64) (float64, bool) {
	if strings.HasPrefix(matName, "Stack_Light_Daylight_G") {
		if g, ok := parseTrailingGroupDigits(strings.TrimPrefix(matName, "Stack_Light_Daylight_G")); ok {
			rank := float64((g*19+7)%32) / 32.0
			bright := 0.72 + 0.56*(float64((g*13+3)%32)/31.0)
			occ := sampleStackCurve(stackOfficeCurve, hour)
			if occ <= 0.001 {
				return 0, true
			}
			return atmoSmoothstep(rank-0.015, rank+0.015, occ) * 2.4 * bright, true
		}
	}
	if strings.HasPrefix(matName, "Stack_Light_Warm_G") {
		if g, ok := parseTrailingGroupDigits(strings.TrimPrefix(matName, "Stack_Light_Warm_G")); ok {
			rank := float64((g*23+11)%32) / 32.0
			bright := 0.70 + 0.60*(float64((g*17+5)%32)/31.0)
			occ := sampleStackCurve(stackApartmentCurve, hour)
			if occ <= 0.001 {
				return 0, true
			}
			return atmoSmoothstep(rank-0.015, rank+0.015, occ) * 2.7 * bright, true
		}
	}
	if strings.HasPrefix(matName, "Stack_Mall_Glow") {
		return sampleStackCurve(stackMallCurve, hour) * 2.0, true
	}
	if strings.HasPrefix(matName, "Stack_Light_Warm") {
		return sampleStackCurve(stackGardenCurve, hour) * 3.2, true
	}
	if matName == "Stack_Ceiling_Slab" {
		// Keep cream ceiling bounce only in daylight; at night unlit floors stay dark so lit suites pop.
		return 0.32 * sunUpFactor, true
	}
	return 0, false
}
