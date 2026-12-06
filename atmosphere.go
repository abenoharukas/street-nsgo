package main

import (
	"fmt"
	"math"

	"github.com/nsgo-dev/game/pkg/render3d"
)

// Localized Chinese labels for render3d.DefaultAtmospherePresets().
var timePresets = []render3d.AtmospherePreset{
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
