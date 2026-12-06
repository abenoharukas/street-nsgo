package main

import (
	"fmt"
	"math"

	"github.com/nsgo-dev/game/pkg/math3d"
)

type timePreset struct {
	ID    string
	Label string
	Hour  float64
}

var timePresets = []timePreset{
	{ID: "dawn", Label: "朝霞", Hour: 6.15},
	{ID: "day", Label: "白天", Hour: 13.5},
	{ID: "dusk", Label: "晚霞", Hour: 17.5},
	{ID: "blue", Label: "蓝调", Hour: 18.75},
	{ID: "night", Label: "深夜", Hour: 22.5},
}

type timeKeyframe struct {
	hour          float64
	zenith        string
	midSky        string
	horizon       string
	glowColor     string
	sunColor      string
	hemiSky       string
	hemiGround    string
	hemiIntensity float32
	fogColor      string
	exposure      float64
	envIntensity  float32
	glowStrength  float32
}

// Curated 24-hour atmospheric keyframes matching Suzuran Street's web/atmosphere.js.
var timeKeyframes = []timeKeyframe{
	{
		hour: 0.0, zenith: "0a1836", midSky: "152b56", horizon: "243f70",
		glowColor: "365894", sunColor: "a8c6f8", hemiSky: "4668a6", hemiGround: "222838",
		hemiIntensity: 0.62, fogColor: "1b2f54", exposure: 1.15, envIntensity: 0.58, glowStrength: 0.12,
	},
	{
		hour: 4.75, zenith: "0e1d44", midSky: "243568", horizon: "4e4872",
		glowColor: "c9686b", sunColor: "ff9668", hemiSky: "485888", hemiGround: "242634",
		hemiIntensity: 0.58, fogColor: "2c3658", exposure: 1.10, envIntensity: 0.54, glowStrength: 0.30,
	},
	{
		hour: 6.15, zenith: "162c72", midSky: "9c4b7a", horizon: "ff9254",
		glowColor: "ffb56b", sunColor: "ff9d52", hemiSky: "e89d8c", hemiGround: "3b2e2c",
		hemiIntensity: 0.52, fogColor: "df9472", exposure: 0.98, envIntensity: 0.58, glowStrength: 1.0,
	},
	{
		hour: 8.25, zenith: "093e9c", midSky: "1e6fe0", horizon: "85c6f8",
		glowColor: "ffe8bd", sunColor: "ffe7bf", hemiSky: "7ab8ff", hemiGround: "33302c",
		hemiIntensity: 0.50, fogColor: "8ec4f2", exposure: 0.92, envIntensity: 0.54, glowStrength: 0.55,
	},
	{
		hour: 11.5, zenith: "06358f", midSky: "1664d9", horizon: "72baf7",
		glowColor: "fff2d6", sunColor: "fff2da", hemiSky: "72b3ff", hemiGround: "2f2c29",
		hemiIntensity: 0.48, fogColor: "86bef0", exposure: 0.88, envIntensity: 0.52, glowStrength: 0.45,
	},
	{
		hour: 13.5, zenith: "06348c", midSky: "1562d6", horizon: "74bcf7",
		glowColor: "fff0d2", sunColor: "fff0d4", hemiSky: "70b2ff", hemiGround: "2e2b28",
		hemiIntensity: 0.48, fogColor: "84bcf0", exposure: 0.88, envIntensity: 0.52, glowStrength: 0.50,
	},
	{
		hour: 16.0, zenith: "0d3c94", midSky: "2c6ec9", horizon: "aac9e8",
		glowColor: "ffd18c", sunColor: "ffd99e", hemiSky: "8bb8f0", hemiGround: "36302b",
		hemiIntensity: 0.50, fogColor: "a8bfd9", exposure: 0.92, envIntensity: 0.55, glowStrength: 0.72,
	},
	{
		hour: 17.5, zenith: "162566", midSky: "c8443c", horizon: "ff9636",
		glowColor: "ffb84d", sunColor: "ff782e", hemiSky: "d97e6a", hemiGround: "332420",
		hemiIntensity: 0.52, fogColor: "d97d54", exposure: 1.02, envIntensity: 0.62, glowStrength: 1.10,
	},
	{
		hour: 18.75, zenith: "071b56", midSky: "1444a6", horizon: "3c76cf",
		glowColor: "f27248", sunColor: "ff8252", hemiSky: "588cf0", hemiGround: "252c44",
		hemiIntensity: 0.68, fogColor: "294d8f", exposure: 1.12, envIntensity: 0.72, glowStrength: 0.45,
	},
	{
		hour: 20.1, zenith: "0a1836", midSky: "152b56", horizon: "243f70",
		glowColor: "365894", sunColor: "a8c6f8", hemiSky: "4668a6", hemiGround: "222838",
		hemiIntensity: 0.62, fogColor: "1b2f54", exposure: 1.15, envIntensity: 0.58, glowStrength: 0.14,
	},
	{
		hour: 24.0, zenith: "0a1836", midSky: "152b56", horizon: "243f70",
		glowColor: "365894", sunColor: "a8c6f8", hemiSky: "4668a6", hemiGround: "222838",
		hemiIntensity: 0.62, fogColor: "1b2f54", exposure: 1.15, envIntensity: 0.58, glowStrength: 0.12,
	},
}

type atmosphereState struct {
	zenith        math3d.Vec3
	midSky        math3d.Vec3
	horizon       math3d.Vec3
	glowColor     math3d.Vec3
	sunColor      math3d.Vec3
	hemiSky       math3d.Vec3
	hemiGround    math3d.Vec3
	fogColor      math3d.Vec3
	hemiIntensity float32
	envIntensity  float32
	glowStrength  float32
	sunDir        math3d.Vec3 // unit vector pointing toward sun (or moon at night)
	sunIntensity  float32
	sunDisc       float32
	nightGlow     float32
	exposure      float64
}

func lerpVec3(a, b math3d.Vec3, t float32) math3d.Vec3 {
	return math3d.Vec3{
		X: a.X + (b.X-a.X)*t,
		Y: a.Y + (b.Y-a.Y)*t,
		Z: a.Z + (b.Z-a.Z)*t,
	}
}

func smoothstep64(edge0, edge1, x float64) float64 {
	t := (x - edge0) / (edge1 - edge0)
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	return t * t * (3 - 2*t)
}

func sampleAtmosphere(hour float64) atmosphereState {
	h := math.Mod(math.Mod(hour, 24.0)+24.0, 24.0)
	k0 := timeKeyframes[0]
	k1 := timeKeyframes[len(timeKeyframes)-1]
	for i := 0; i < len(timeKeyframes)-1; i++ {
		if h >= timeKeyframes[i].hour && h <= timeKeyframes[i+1].hour {
			k0 = timeKeyframes[i]
			k1 = timeKeyframes[i+1]
			break
		}
	}
	span := math.Max(k1.hour-k0.hour, 1e-4)
	t64 := smoothstep64(0, 1, (h-k0.hour)/span)
	t := float32(t64)

	lerpHex := func(a, b string) math3d.Vec3 {
		return lerpVec3(parseHexRGB(a, math3d.Vec3{}), parseHexRGB(b, math3d.Vec3{}), t)
	}

	// Solar arc across the sky: sunrise in the east (+X/-Z), midday high south-west,
	// sunset low in the west-northwest (-X/-Z, behind The Stack down the hill).
	dayT := (h - 6.0) / 12.0 // 0 at 06:00, 0.5 at 12:00, 1.0 at 18:00
	elevDeg := math.Sin(dayT*math.Pi) * 56.0
	azimDeg := 85.0 - dayT*205.0 // +85° (east-north) -> -120° (west-northwest)

	var sunDir math3d.Vec3
	var sunIntensity float32
	var sunDisc float32

	if elevDeg > -4.0 {
		clampedElev := math.Max(elevDeg, 2.5)
		el := clampedElev * math.Pi / 180.0
		az := azimDeg * math.Pi / 180.0
		sunDir = math3d.Vec3{
			X: float32(math.Cos(el) * math.Sin(az)),
			Y: float32(math.Sin(el)),
			Z: float32(-math.Cos(el) * math.Cos(az)),
		}.Norm()
		dayFade := smoothstep64(-3.5, 4.0, elevDeg)
		highBoost := smoothstep64(4.0, 35.0, elevDeg)
		sunIntensity = float32(0.45 + 1.45*dayFade + 0.95*highBoost)
		sunDisc = float32(smoothstep64(-2.0, 2.0, elevDeg))
	} else {
		// Moonlit directional fill from upper sky so buildings keep crisp form at night.
		el := 34.0 * math.Pi / 180.0
		az := 32.0 * math.Pi / 180.0
		sunDir = math3d.Vec3{
			X: float32(math.Cos(el) * math.Sin(az)),
			Y: float32(math.Sin(el)),
			Z: float32(-math.Cos(el) * math.Cos(az)),
		}.Norm()
		sunIntensity = 0.42
		sunDisc = 0.15
	}

	// Night glow drives lanterns, emissive shop signs, windows, streetlamps, and terrace halos.
	var nightGlow float64
	if h < 7.0 {
		nightGlow = 1.0 - smoothstep64(5.4, 6.9, h)
	} else {
		nightGlow = smoothstep64(16.5, 18.5, h)
	}
	// Keep subtle daytime sign readability (0.14) and rich night luminescence (1.30).
	scaledNightGlow := float32(0.14 + nightGlow*1.16)

	return atmosphereState{
		zenith:        lerpHex(k0.zenith, k1.zenith),
		midSky:        lerpHex(k0.midSky, k1.midSky),
		horizon:       lerpHex(k0.horizon, k1.horizon),
		glowColor:     lerpHex(k0.glowColor, k1.glowColor),
		sunColor:      lerpHex(k0.sunColor, k1.sunColor),
		hemiSky:       lerpHex(k0.hemiSky, k1.hemiSky),
		hemiGround:    lerpHex(k0.hemiGround, k1.hemiGround),
		fogColor:      lerpHex(k0.fogColor, k1.fogColor),
		hemiIntensity: k0.hemiIntensity + (k1.hemiIntensity-k0.hemiIntensity)*t,
		envIntensity:  k0.envIntensity + (k1.envIntensity-k0.envIntensity)*t,
		glowStrength:  k0.glowStrength + (k1.glowStrength-k0.glowStrength)*t,
		sunDir:        sunDir,
		sunIntensity:  sunIntensity,
		sunDisc:       sunDisc,
		nightGlow:     scaledNightGlow,
		exposure:      k0.exposure + (k1.exposure-k0.exposure)*t64,
	}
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
