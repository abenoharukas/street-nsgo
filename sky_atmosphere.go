package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/nsgo-dev/game/pkg/math3d"
	"github.com/nsgo-dev/game/pkg/render3d"
	"github.com/nsgo-dev/game/pkg/scene3d"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/gpu"
)

// AtmosphereUniformSize is the byte size of the [AtmosphereUniform] GPU block (20 vec4<f32> = 320 bytes).
const AtmosphereUniformSize = 320

// AtmospherePreset names a curated time-of-day bookmark along a 24-hour cycle.
type AtmospherePreset struct {
	ID    string
	Label string
	Hour  float64
}

// AtmosphereKeyframe defines sky, sun, hemisphere, and fog colors at a given hour in [0, 24].
// Colors are 6-digit sRGB hex strings (with optional leading '#').
type AtmosphereKeyframe struct {
	Hour          float64
	Zenith        string
	MidSky        string
	Horizon       string
	GlowColor     string
	SunColor      string
	HemiSky       string
	HemiGround    string
	HemiIntensity float32
	FogColor      string
	Exposure      float64
	EnvIntensity  float32
	GlowStrength  float32
}

// AtmosphereState is the evaluated linear-RGB lighting and sky state for a specific hour of day.
type AtmosphereState struct {
	Zenith            math3d.Vec3
	MidSky            math3d.Vec3
	Horizon           math3d.Vec3
	GlowColor         math3d.Vec3
	SunColor          math3d.Vec3
	HemiSky           math3d.Vec3
	HemiGround        math3d.Vec3
	FogColor          math3d.Vec3
	HemiIntensity     float32
	EnvIntensity      float32
	GlowStrength      float32
	SunDir            math3d.Vec3 // unit vector pointing toward the sun (or moon at night)
	SunIntensity      float32
	SunDisc           float32
	NightGlow         float32
	Exposure          float64
	SkySunDir         math3d.Vec3 // anchored to western sunset azimuth below -2 deg for afterglow
	MoonDir           math3d.Vec3
	CloudTint         math3d.Vec3
	FireCloudColor    math3d.Vec3
	FireCloudGold     math3d.Vec3
	CloudShadowColor  math3d.Vec3
	RoseColor         math3d.Vec3
	AfterglowStrength float32
	MoonVisibility    float32
	StarIntensity     float32
	FireCloudStrength float32
	Tyndall           float32
	ElevDeg           float32
}

// DefaultAtmospherePresets returns five curated times of day (Dawn, Day, Sunset, Blue Hour, Night).
func DefaultAtmospherePresets() []AtmospherePreset {
	return []AtmospherePreset{
		{ID: "dawn", Label: "Dawn", Hour: 6.15},
		{ID: "day", Label: "Day", Hour: 12.0},
		{ID: "dusk", Label: "Sunset", Hour: 17.5},
		{ID: "blue", Label: "Blue Hour", Hour: 18.75},
		{ID: "night", Label: "Night", Hour: 22.5},
	}
}

// DefaultAtmosphereKeyframes returns balanced outdoor 24-hour sky/lighting keyframes
// matched to streets/web/atmosphere.js TIME_KEYFRAMES.
func DefaultAtmosphereKeyframes() []AtmosphereKeyframe {
	return []AtmosphereKeyframe{
		{
			Hour: 0.0, Zenith: "070e1c", MidSky: "101b30", Horizon: "1e2c45",
			GlowColor: "2c3e5e", SunColor: "a6bad9", HemiSky: "2d3f60", HemiGround: "10131a",
			HemiIntensity: 0.28, FogColor: "131d2e", Exposure: 0.88, EnvIntensity: 0.18, GlowStrength: 0.04,
		},
		{
			Hour: 4.75, Zenith: "0e1933", MidSky: "202e4d", Horizon: "474a66",
			GlowColor: "bf7974", SunColor: "f2a982", HemiSky: "3d4f70", HemiGround: "181a22",
			HemiIntensity: 0.34, FogColor: "273045", Exposure: 0.86, EnvIntensity: 0.24, GlowStrength: 0.18,
		},
		{
			Hour: 6.15, Zenith: "224b88", MidSky: "5280ba", Horizon: "dbe0e6",
			GlowColor: "ff8447", SunColor: "ffba6e", HemiSky: "88b0e0", HemiGround: "4a3628",
			HemiIntensity: 0.44, FogColor: "bec8d6", Exposure: 0.78, EnvIntensity: 0.50, GlowStrength: 0.95,
		},
		{
			Hour: 8.25, Zenith: "2462ad", MidSky: "5d9ed8", Horizon: "cce4f4",
			GlowColor: "ffedd0", SunColor: "ffeec9", HemiSky: "84b8ed", HemiGround: "322f2b",
			HemiIntensity: 0.38, FogColor: "bed8eb", Exposure: 0.74, EnvIntensity: 0.45, GlowStrength: 0.56,
		},
		{
			Hour: 11.5, Zenith: "205ca6", MidSky: "5698d4", Horizon: "cbe3f4",
			GlowColor: "fff4de", SunColor: "fff5e0", HemiSky: "7fb5ec", HemiGround: "2f2d2a",
			HemiIntensity: 0.36, FogColor: "bdd7ea", Exposure: 0.73, EnvIntensity: 0.44, GlowStrength: 0.44,
		},
		{
			Hour: 13.5, Zenith: "215ea8", MidSky: "589ad6", Horizon: "cde5f5",
			GlowColor: "fff2d8", SunColor: "fff4e0", HemiSky: "80b6ed", HemiGround: "2f2d2a",
			HemiIntensity: 0.36, FogColor: "bfd9ec", Exposure: 0.73, EnvIntensity: 0.44, GlowStrength: 0.48,
		},
		{
			Hour: 16.0, Zenith: "24589e", MidSky: "5d93cc", Horizon: "e4d8ca",
			GlowColor: "ffd08f", SunColor: "ffd79a", HemiSky: "86b2e3", HemiGround: "3a3026",
			HemiIntensity: 0.38, FogColor: "c9d4e0", Exposure: 0.75, EnvIntensity: 0.46, GlowStrength: 0.72,
		},
		{
			Hour: 16.85, Zenith: "214e91", MidSky: "5280bd", Horizon: "ecc8a8",
			GlowColor: "ff9645", SunColor: "ffb560", HemiSky: "7ea4db", HemiGround: "634125",
			HemiIntensity: 0.42, FogColor: "cbbeb8", Exposure: 0.80, EnvIntensity: 0.50, GlowStrength: 0.96,
		},
		{
			Hour: 17.5, Zenith: "1e4480", MidSky: "446fa8", Horizon: "ebb99b",
			GlowColor: "ff5d2e", SunColor: "ffa140", HemiSky: "7d9fd1", HemiGround: "874f24",
			HemiIntensity: 0.48, FogColor: "bda9a6", Exposure: 0.85, EnvIntensity: 0.54, GlowStrength: 1.08,
		},
		{
			Hour: 18.75, Zenith: "0d1b38", MidSky: "1e3561", Horizon: "455c82",
			GlowColor: "e8683c", SunColor: "f59a69", HemiSky: "476294", HemiGround: "1a1d28",
			HemiIntensity: 0.42, FogColor: "263657", Exposure: 0.86, EnvIntensity: 0.30, GlowStrength: 0.20,
		},
		{
			Hour: 20.1, Zenith: "070e1c", MidSky: "101b30", Horizon: "1e2c45",
			GlowColor: "2c3e5e", SunColor: "a6bad9", HemiSky: "2d3f60", HemiGround: "10131a",
			HemiIntensity: 0.28, FogColor: "131d2e", Exposure: 0.88, EnvIntensity: 0.18, GlowStrength: 0.05,
		},
		{
			Hour: 24.0, Zenith: "070e1c", MidSky: "101b30", Horizon: "1e2c45",
			GlowColor: "2c3e5e", SunColor: "a6bad9", HemiSky: "2d3f60", HemiGround: "10131a",
			HemiIntensity: 0.28, FogColor: "131d2e", Exposure: 0.88, EnvIntensity: 0.18, GlowStrength: 0.04,
		},
	}
}

var defaultAtmoKeys = DefaultAtmosphereKeyframes()

// SampleAtmosphere evaluates [DefaultAtmosphereKeyframes] at hour (wrapped to [0, 24)).
func SampleAtmosphere(hour float64) AtmosphereState {
	return SampleAtmosphereKeyframes(hour, defaultAtmoKeys)
}

// SampleAtmosphereKeyframes evaluates sorted 24-hour keyframes at hour (wrapped to [0, 24)).
func SampleAtmosphereKeyframes(hour float64, keys []AtmosphereKeyframe) AtmosphereState {
	if len(keys) == 0 {
		keys = defaultAtmoKeys
	}
	h := math.Mod(math.Mod(hour, 24.0)+24.0, 24.0)
	k0 := keys[0]
	k1 := keys[len(keys)-1]
	for i := 0; i < len(keys)-1; i++ {
		if h >= keys[i].Hour && h <= keys[i+1].Hour {
			k0 = keys[i]
			k1 = keys[i+1]
			break
		}
	}
	span := math.Max(k1.Hour-k0.Hour, 1e-4)
	t64 := atmoSmoothstep(0, 1, (h-k0.Hour)/span)
	t := float32(t64)

	lerpHex := func(a, b string) math3d.Vec3 {
		va := atmoParseHexLinear(a)
		vb := atmoParseHexLinear(b)
		return math3d.Vec3{
			X: va.X + (vb.X-va.X)*t,
			Y: va.Y + (vb.Y-va.Y)*t,
			Z: va.Z + (vb.Z-va.Z)*t,
		}
	}

	// Solar arc: sunrise in east (+X/-Z), midday high, sunset low in west-northwest (-X/-Z).
	// Direction and intensity blend into moonlight over twilight, so the
	// change at sunset is continuous rather than a hard switch at -4 degrees.
	dayT := (h - 6.0) / 12.0
	elevDeg := math.Sin(dayT*math.Pi) * 56.0
	azimDeg := 85.0 - dayT*205.0

	clampedElev := math.Max(elevDeg, 3.0)
	el := clampedElev * math.Pi / 180.0
	az := azimDeg * math.Pi / 180.0
	sunDir := math3d.Vec3{
		X: float32(math.Cos(el) * math.Sin(az)),
		Y: float32(math.Sin(el)),
		Z: float32(-math.Cos(el) * math.Cos(az)),
	}.Norm()

	moonEl := 34.0 * math.Pi / 180.0
	moonAz := -128.0 * math.Pi / 180.0
	moonDir := math3d.Vec3{
		X: float32(math.Cos(moonEl) * math.Sin(moonAz)),
		Y: float32(math.Sin(moonEl)),
		Z: float32(-math.Cos(moonEl) * math.Cos(moonAz)),
	}.Norm()
	twilightEl := 25.0 * math.Pi / 180.0
	twilightAz := -112.0 * math.Pi / 180.0
	twilightDir := math3d.Vec3{
		X: float32(math.Cos(twilightEl) * math.Sin(twilightAz)),
		Y: float32(math.Sin(twilightEl)),
		Z: float32(-math.Cos(twilightEl) * math.Cos(twilightAz)),
	}.Norm()

	// Civil-twilight Blue Hour (~18:15–19:35, peaking at 18:45): electric cobalt sky + twilight key light.
	blueHourF := atmoSmoothstep(18.0, 18.55, h) * (1.0 - atmoSmoothstep(19.15, 20.05, h))
	moonMix := 1.0 - atmoSmoothstep(-10.0, -3.0, elevDeg)
	dirMix := float32(moonMix)
	sunDir = math3d.Vec3{
		X: sunDir.X + (moonDir.X-sunDir.X)*dirMix,
		Y: sunDir.Y + (moonDir.Y-sunDir.Y)*dirMix,
		Z: sunDir.Z + (moonDir.Z-sunDir.Z)*dirMix,
	}.Norm()
	if blueHourF > 0.01 {
		bf := float32(blueHourF)
		sunDir = math3d.Vec3{
			X: sunDir.X + (twilightDir.X-sunDir.X)*bf,
			Y: sunDir.Y + (twilightDir.Y-sunDir.Y)*bf,
			Z: sunDir.Z + (twilightDir.Z-sunDir.Z)*bf,
		}.Norm()
	}

	dayFade := atmoSmoothstep(-3.5, 4.0, elevDeg)
	highBoost := atmoSmoothstep(4.0, 35.0, elevDeg)
	nightKey := 0.48 + (0.78-0.48)*blueHourF
	sunIntensity := float32((0.55+1.55*dayFade+1.05*highBoost)*(1-moonMix) + nightKey*moonMix)
	sunDisc := float32(atmoSmoothstep(-1.0, 2.0, elevDeg)) * float32(1-moonMix)

	// Lamps follow solar elevation, not fixed clock windows: they come up
	// through civil twilight and are off in full daylight.
	nightGlow := 1.0 - atmoSmoothstep(-10.0, 12.0, elevDeg)
	scaledNightGlow := float32(nightGlow * 1.25)

	// WebGPU-matched sky parameters: horizon afterglow, stars, moon, 2-layer clouds & Tyndall beams.
	nightF := 1.0 - atmoSmoothstep(-10.0, 12.0, elevDeg)
	deepNightF := 1.0 - atmoSmoothstep(-14.0, -3.5, elevDeg)
	dawnDuskGlow := atmoSmoothstep(-9.0, 2.0, elevDeg) * (1.0 - atmoSmoothstep(2.0, 16.0, elevDeg))
	fireCloudF := dawnDuskGlow * (1.0 - deepNightF*0.70)
	afterglow := math.Min(0.94, math.Max(0.0, dawnDuskGlow*0.92+blueHourF*0.62))
	moonUpF := atmoSmoothstep(-4.0, 8.0, -elevDeg)
	moonVis := float32(moonUpF * (1.0 - blueHourF*0.55))

	skySunDir := sunDir
	if elevDeg <= -2.0 {
		westEl := -2.0 * math.Pi / 180.0
		westAz := -102.0 * math.Pi / 180.0
		skySunDir = math3d.Vec3{
			X: float32(math.Cos(westEl) * math.Sin(westAz)),
			Y: float32(math.Sin(westEl)),
			Z: float32(-math.Cos(westEl) * math.Cos(westAz)),
		}.Norm()
	}

	lerpV3 := func(a, b math3d.Vec3, f float32) math3d.Vec3 {
		return math3d.Vec3{
			X: a.X + (b.X-a.X)*f,
			Y: a.Y + (b.Y-a.Y)*f,
			Z: a.Z + (b.Z-a.Z)*f,
		}
	}
	glowCol := lerpHex(k0.GlowColor, k1.GlowColor)
	warmF := math.Max(0.0, math.Min(1.0, 1.0-math.Abs(elevDeg-8.0)/18.0)) * (1.0 - nightF*0.7)
	cloudTint := lerpV3(atmoParseHexLinear("f8fbff"), glowCol, float32(warmF*0.45))
	cloudTint = lerpV3(cloudTint, atmoParseHexLinear("344870"), float32(math.Min(1.0, deepNightF)*0.72))
	cloudTint = lerpV3(cloudTint, atmoParseHexLinear("5a76ad"), float32(blueHourF*0.78))

	fireCol := lerpV3(atmoParseHexLinear("ff5d30"), atmoParseHexLinear("d45a6e"), float32(blueHourF*0.65))
	fireGold := lerpV3(atmoParseHexLinear("ffd67a"), atmoParseHexLinear("f0925c"), float32(blueHourF*0.72))
	cloudShadow := lerpV3(atmoParseHexLinear("2c354c"), atmoParseHexLinear("182138"), float32(blueHourF*0.75))
	roseCol := atmoParseHexLinear("e38578")

	sunCol := lerpHex(k0.SunColor, k1.SunColor)
	if moonMix > 0.01 {
		nightSunCol := lerpV3(atmoParseHexLinear("8eb4eb"), atmoParseHexLinear("7aaeff"), float32(blueHourF))
		sunCol = lerpV3(sunCol, nightSunCol, float32(moonMix))
	}

	return AtmosphereState{
		Zenith:            lerpHex(k0.Zenith, k1.Zenith),
		MidSky:            lerpHex(k0.MidSky, k1.MidSky),
		Horizon:           lerpHex(k0.Horizon, k1.Horizon),
		GlowColor:         glowCol,
		SunColor:          sunCol,
		HemiSky:           lerpHex(k0.HemiSky, k1.HemiSky),
		HemiGround:        lerpHex(k0.HemiGround, k1.HemiGround),
		FogColor:          lerpHex(k0.FogColor, k1.FogColor),
		HemiIntensity:     k0.HemiIntensity + (k1.HemiIntensity-k0.HemiIntensity)*t,
		EnvIntensity:      k0.EnvIntensity + (k1.EnvIntensity-k0.EnvIntensity)*t,
		GlowStrength:      k0.GlowStrength + (k1.GlowStrength-k0.GlowStrength)*t,
		SunDir:            sunDir,
		SunIntensity:      sunIntensity,
		SunDisc:           sunDisc,
		NightGlow:         scaledNightGlow,
		Exposure:          k0.Exposure + (k1.Exposure-k0.Exposure)*t64,
		SkySunDir:         skySunDir,
		MoonDir:           moonDir,
		CloudTint:         cloudTint,
		FireCloudColor:    fireCol,
		FireCloudGold:     fireGold,
		CloudShadowColor:  cloudShadow,
		RoseColor:         roseCol,
		AfterglowStrength: float32(afterglow),
		MoonVisibility:    moonVis,
		StarIntensity:     float32(math.Min(1.0, deepNightF)),
		FireCloudStrength: float32(fireCloudF),
		Tyndall:           k0.GlowStrength + (k1.GlowStrength-k0.GlowStrength)*t,
		ElevDeg:           float32(elevDeg),
	}
}

// EncodeAtmosphereUniform packs an [AtmosphereState], fog range, exposure, rain state, and camera basis
// into a 192-byte GPU uniform block matching [AtmosphereWGSLAt] and [SkyDomePipeline].
func EncodeAtmosphereUniform(dst []byte, state AtmosphereState, cam scene3d.Camera, aspect, fogNear, fogFar, exposure float32, fogEnabled bool, rainAmount, rainTime float32, animeMode ...bool) []byte {
	if len(dst) < AtmosphereUniformSize {
		dst = make([]byte, AtmosphereUniformSize)
	}
	if aspect <= 0 {
		aspect = 16.0 / 9.0
	}
	view := cam.ViewMatrix()
	camRight := math3d.Vec3{X: view[0], Y: view[4], Z: view[8]}.Norm()
	camUp := math3d.Vec3{X: view[1], Y: view[5], Z: view[9]}.Norm()
	camFwd := math3d.Vec3{X: -view[2], Y: -view[6], Z: -view[10]}.Norm()
	tanHalfFov := float32(math.Tan(float64(cam.Projection.FOVY) * 0.5))
	if tanHalfFov <= 0.01 {
		tanHalfFov = float32(math.Tan(52.0 * math.Pi / 360.0))
	}
	skyRight := camRight.Scale(tanHalfFov * aspect)
	skyUp := camUp.Scale(tanHalfFov)

	fogFlag := float32(0)
	if fogEnabled {
		fogFlag = 1
	}
	if fogFar <= fogNear {
		fogNear = 180
		fogFar = 1600
	}

	cloudCover := float32(0.30) + rainAmount*float32(0.66)
	cloudDarkness := rainAmount * float32(0.72)
	clearWeight := float32(1.0) - rainAmount*float32(0.85)
	fireStrength := state.FireCloudStrength * clearWeight
	tyndall := state.Tyndall * clearWeight * (1.0 - rainAmount*0.74)
	starVis := state.StarIntensity * max(float32(0.0), float32(1.0)-min(float32(1.0), cloudCover*1.1))

	lerpV := func(a, b math3d.Vec3, f float32) math3d.Vec3 {
		return math3d.Vec3{
			X: a.X + (b.X-a.X)*f,
			Y: a.Y + (b.Y-a.Y)*f,
			Z: a.Z + (b.Z-a.Z)*f,
		}
	}
	zenith := state.Zenith
	midSky := state.MidSky
	horizon := state.Horizon
	fogCol := state.FogColor
	if rainAmount > 0.001 {
		zenith = lerpV(zenith, atmoParseHexLinear("1f2836"), 0.55*rainAmount)
		midSky = lerpV(midSky, atmoParseHexLinear("344050"), 0.55*rainAmount)
		horizon = lerpV(horizon, atmoParseHexLinear("4d5968"), 0.50*rainAmount)
		nightF := min(float32(1.0), state.NightGlow/1.25)
		fogCol = lerpV(fogCol, atmoParseHexLinear("4a5562"), 0.45*(1.0-nightF*0.7)*rainAmount)
	}

	animeFlag := float32(0)
	if len(animeMode) > 0 && animeMode[0] {
		animeFlag = 1
	}
	time12 := float32(math.Floor(float64(rainTime)*12.0) / 12.0)

	vals := [80]float32{
		fogCol.X, fogCol.Y, fogCol.Z, state.NightGlow,
		fogNear, fogFar, exposure, fogFlag,
		zenith.X, zenith.Y, zenith.Z, state.EnvIntensity,
		midSky.X, midSky.Y, midSky.Z, state.HemiIntensity,
		horizon.X, horizon.Y, horizon.Z, rainAmount,
		state.GlowColor.X, state.GlowColor.Y, state.GlowColor.Z, state.GlowStrength,
		state.HemiSky.X, state.HemiSky.Y, state.HemiSky.Z, rainTime,
		state.HemiGround.X, state.HemiGround.Y, state.HemiGround.Z, animeFlag,
		state.SunDir.X, state.SunDir.Y, state.SunDir.Z, state.SunDisc,
		camFwd.X, camFwd.Y, camFwd.Z, 0,
		skyRight.X, skyRight.Y, skyRight.Z, 0,
		skyUp.X, skyUp.Y, skyUp.Z, 0,
		state.SkySunDir.X, state.SkySunDir.Y, state.SkySunDir.Z, state.AfterglowStrength,
		state.MoonDir.X, state.MoonDir.Y, state.MoonDir.Z, state.MoonVisibility,
		state.SunColor.X, state.SunColor.Y, state.SunColor.Z, starVis,
		state.CloudTint.X, state.CloudTint.Y, state.CloudTint.Z, cloudCover,
		state.FireCloudColor.X, state.FireCloudColor.Y, state.FireCloudColor.Z, cloudDarkness,
		state.FireCloudGold.X, state.FireCloudGold.Y, state.FireCloudGold.Z, fireStrength,
		state.CloudShadowColor.X, state.CloudShadowColor.Y, state.CloudShadowColor.Z, tyndall,
		state.RoseColor.X, state.RoseColor.Y, state.RoseColor.Z, time12,
	}
	for i, v := range vals {
		binary.LittleEndian.PutUint32(dst[i*4:(i+1)*4], math.Float32bits(v))
	}
	return dst[:AtmosphereUniformSize]
}

const atmosphereStructAndHelpersWGSL = `
struct AtmosphereUniform {
	fog_color: vec4<f32>,    // rgb = fog linear color, w = night_glow
	params: vec4<f32>,       // x = fog_near, y = fog_far, z = exposure, w = fog_enabled
	sky_zenith: vec4<f32>,   // rgb = zenith, w = env_intensity
	sky_mid: vec4<f32>,      // rgb = mid sky, w = hemi_intensity
	sky_horizon: vec4<f32>,  // rgb = horizon, w = 0
	glow_color: vec4<f32>,   // rgb = horizon sun glow, w = glow_strength
	hemi_sky: vec4<f32>,     // rgb = hemisphere sky color
	hemi_ground: vec4<f32>,  // rgb = hemisphere ground color
	sun_dir: vec4<f32>,      // xyz = unit dir toward sun/moon, w = sun_disc
	cam_fwd: vec4<f32>,      // xyz = camera forward
	cam_right: vec4<f32>,    // xyz = camera right * tan(fov/2) * aspect
	cam_up: vec4<f32>,       // xyz = camera up * tan(fov/2)
	sky_sun_dir: vec4<f32>,  // xyz = western sunset dir, w = afterglow_strength
	moon_dir: vec4<f32>,     // xyz = moon dir, w = moon_visibility
	sun_color: vec4<f32>,    // rgb = sun color, w = star_intensity
	cloud_tint: vec4<f32>,   // rgb = cloud tint, w = cloud_cover
	fire_color: vec4<f32>,   // rgb = fire cloud color, w = cloud_darkness
	fire_gold: vec4<f32>,    // rgb = fire cloud gold, w = fire_cloud_strength
	cloud_shadow: vec4<f32>, // rgb = foreground cloud shadow, w = tyndall
	rose_color: vec4<f32>,   // rgb = twilight rose arch color
}
`

const atmosphereFunctionsWGSL = `
// Three.js ACESFilmicToneMapping (Stephen Hill sRGB -> AP1 -> RRT/ODT -> sRGB).
// Naturally desaturates bright highlights and avoids Narkowicz per-channel saturation blowup.
fn aces_tonemap(x: vec3<f32>) -> vec3<f32> {
	let c = max(x, vec3<f32>(0.0, 0.0, 0.0)) / 0.6;
	let v = vec3<f32>(
		0.59719 * c.x + 0.35458 * c.y + 0.04823 * c.z,
		0.07600 * c.x + 0.90834 * c.y + 0.01566 * c.z,
		0.02840 * c.x + 0.13383 * c.y + 0.83777 * c.z,
	);
	let a = v * (v + vec3<f32>(0.0245786, 0.0245786, 0.0245786)) - vec3<f32>(0.000090537, 0.000090537, 0.000090537);
	let b = v * (0.983729 * v + vec3<f32>(0.4329510, 0.4329510, 0.4329510)) + vec3<f32>(0.238081, 0.238081, 0.238081);
	let rrt = a / b;
	let out_rgb = vec3<f32>(
		 1.60475 * rrt.x - 0.53108 * rrt.y - 0.07367 * rrt.z,
		-0.10208 * rrt.x + 1.10813 * rrt.y - 0.00605 * rrt.z,
		-0.00327 * rrt.x - 0.07276 * rrt.y + 1.07602 * rrt.z,
	);
	return clamp(out_rgb, vec3<f32>(0.0, 0.0, 0.0), vec3<f32>(1.0, 1.0, 1.0));
}

fn sample_sky_dir(dir: vec3<f32>) -> vec3<f32> {
	let d = normalize(dir);
	let y = d.y;
	var col: vec3<f32>;
	if (y >= 0.0) {
		let t_mid = smoothstep(0.0, 0.24, y);
		let t_zen = smoothstep(0.18, 0.82, y);
		col = mix(atmo.sky_horizon.rgb, atmo.sky_mid.rgb, t_mid);
		col = mix(col, atmo.sky_zenith.rgb, t_zen);
	} else {
		let t_gnd = smoothstep(0.0, 0.45, -y);
		col = mix(atmo.sky_horizon.rgb * 0.72, atmo.hemi_ground.rgb * 0.6, t_gnd);
	}
	let sun_d = normalize(atmo.sun_dir.xyz);
	let cos_s = max(dot(d, sun_d), 0.0);
	let horizon_band = exp(-abs(y) * 5.0);
	let mie_wide = pow(cos_s, 4.0) * (0.28 + 0.55 * horizon_band) * atmo.glow_color.w;
	let mie_tight = pow(cos_s, 36.0) * 0.65 * atmo.glow_color.w;
	let rain_amt = atmo.sky_horizon.w;
	col = col + atmo.glow_color.rgb * ((mie_wide + mie_tight) * (1.0 - rain_amt * 0.72));
	if (rain_amt > 0.01) {
		let luma = dot(col, vec3<f32>(0.2126, 0.7152, 0.0722));
		let overcast = vec3<f32>(luma * 0.90 + 0.022, luma * 0.96 + 0.026, luma * 1.08 + 0.034);
		col = mix(col, overcast, rain_amt * 0.62);
	}
	return col;
}

fn eval_hemisphere_ibl(n_in: vec3<f32>, v: vec3<f32>, base_color: vec3<f32>, metallic: f32, roughness: f32) -> vec3<f32> {
	let n = normalize(n_in);
	let m = clamp(metallic, 0.0, 1.0);
	let r = clamp(roughness, 0.06, 1.0);
	let ndotv = max(dot(n, v), 0.001);

	let hemi_t = clamp(n.y * 0.5 + 0.5, 0.0, 1.0);
	let hemi_col = mix(atmo.hemi_ground.rgb, atmo.hemi_sky.rgb, hemi_t);
	let kd = (1.0 - m) * (0.68 + 0.32 * hemi_t);
	let env_up = clamp(n.y, 0.0, 1.0);
	let env_sky = mix(vec3<f32>(0.38, 0.52, 0.70), vec3<f32>(0.18, 0.30, 0.50), smoothstep(0.25, 0.92, env_up));
	let env_col = mix(vec3<f32>(0.56, 0.60, 0.66), env_sky, smoothstep(0.0, 0.38, env_up));
	let env_diff = env_col * base_color * (1.0 - m) * atmo.sky_zenith.w * 0.45;
	let diff_ibl = hemi_col * base_color * kd * atmo.sky_mid.w + env_diff;

	let refl = reflect(-v, n);
	let f0 = mix(vec3<f32>(0.04, 0.04, 0.04), base_color, m);
	let one_minus_v = clamp(1.0 - ndotv, 0.0, 1.0);
	let fresnel_pow = one_minus_v * one_minus_v * one_minus_v * one_minus_v * one_minus_v;
	let max_f = max(vec3<f32>(1.0 - r, 1.0 - r, 1.0 - r), f0);
	let fresnel = f0 + (max_f - f0) * fresnel_pow;
	let sky_refl = mix(sample_sky_dir(refl), hemi_col, r * r * 0.72);
	let spec_ibl = sky_refl * fresnel * atmo.sky_zenith.w * (1.0 - r * 0.55);

	return diff_ibl + spec_ibl;
}

fn apply_aerial_fog(lit: vec3<f32>, dist: f32, view_dir: vec3<f32>) -> vec3<f32> {
	if (atmo.params.w <= 0.5) {
		return lit;
	}
	let fog_t = clamp((dist - atmo.params.x) / max(atmo.params.y - atmo.params.x, 1.0), 0.0, 0.86);
	let ray = -view_dir;
	let sun_d = normalize(atmo.sky_sun_dir.xyz);
	let scatter = pow(max(dot(ray, sun_d), 0.0), 5.0) * 0.45 * atmo.glow_color.w;
	let fog_col = atmo.fog_color.rgb + atmo.glow_color.rgb * scatter;
	return mix(lit, fog_col, fog_t);
}
`

// AtmosphereWGSLAt returns WGSL declaring `var<uniform> atmo: AtmosphereUniform` at @group(group) @binding(binding)
// along with `aces_tonemap`, `sample_sky_dir`, `eval_hemisphere_ibl`, and `apply_aerial_fog`.
func AtmosphereWGSLAt(group, binding uint32) string {
	return fmt.Sprintf("%s\n@group(%d) @binding(%d) var<uniform> atmo: AtmosphereUniform;\n%s",
		atmosphereStructAndHelpersWGSL, group, binding, atmosphereFunctionsWGSL)
}

const proceduralSkyDomeWGSL = atmosphereStructAndHelpersWGSL + `
@group(0) @binding(0) var<uniform> atmo: AtmosphereUniform;
` + atmosphereFunctionsWGSL + `
struct SkyOut {
	@builtin(position) clip: vec4<f32>,
	@location(0) ndc: vec2<f32>,
}

@vertex
fn vs_sky(@builtin(vertex_index) vid: u32) -> SkyOut {
	var pos = vec2<f32>(-1.0, -1.0);
	if (vid == 1u) {
		pos = vec2<f32>(3.0, -1.0);
	} else if (vid == 2u) {
		pos = vec2<f32>(-1.0, 3.0);
	}
	var out: SkyOut;
	out.clip = vec4<f32>(pos, 0.0, 1.0);
	out.ndc = pos;
	return out;
}

fn sky_hash2(p: vec2<f32>) -> f32 {
	return fract(sin(dot(p, vec2<f32>(127.1, 311.7))) * 43758.5453);
}

fn sky_hash3(p: vec3<f32>) -> f32 {
	return fract(sin(dot(p, vec3<f32>(127.1, 311.7, 74.7))) * 43758.5453);
}

fn sky_noise(p: vec2<f32>) -> f32 {
	let i = floor(p);
	let f = fract(p);
	let u = f * f * (vec2<f32>(3.0, 3.0) - f * 2.0);
	let a = sky_hash2(i);
	let b = sky_hash2(i + vec2<f32>(1.0, 0.0));
	let c = sky_hash2(i + vec2<f32>(0.0, 1.0));
	let d = sky_hash2(i + vec2<f32>(1.0, 1.0));
	return mix(mix(a, b, u.x), mix(c, d, u.x), u.y);
}

fn sky_fbm(p_in: vec2<f32>) -> f32 {
	var val: f32 = 0.0;
	var p = p_in;
	var amp: f32 = 0.5;
	for (var i: i32 = 0; i < 5; i = i + 1) {
		val = val + sky_noise(p) * amp;
		p = p * 2.03;
		amp = amp * 0.5;
	}
	return val;
}

fn sky_val_hash2(p: vec2<f32>) -> f32 {
	var p3 = fract(vec3<f32>(p.x, p.y, p.x) * vec3<f32>(0.1031, 0.1030, 0.0973));
	p3 = p3 + dot(p3, p3.yzx + 33.33);
	return fract((p3.x + p3.y) * p3.z);
}

fn sky_vnoise2(p: vec2<f32>) -> f32 {
	let i = floor(p);
	let f = fract(p);
	let u = f * f * (vec2<f32>(3.0, 3.0) - f * 2.0);
	let a = sky_val_hash2(i);
	let b = sky_val_hash2(i + vec2<f32>(1.0, 0.0));
	let c = sky_val_hash2(i + vec2<f32>(0.0, 1.0));
	let d = sky_val_hash2(i + vec2<f32>(1.0, 1.0));
	return mix(mix(a, b, u.x), mix(c, d, u.x), u.y);
}

fn sky_val_hash3(p: vec3<f32>) -> f32 {
	var p3 = fract(p * vec3<f32>(0.1031, 0.1030, 0.0973));
	p3 = p3 + dot(p3, p3.yxz + 33.33);
	return fract((p3.x + p3.y) * p3.z);
}

fn sky_hash43(p: vec3<f32>) -> vec4<f32> {
	var p4 = fract(vec4<f32>(p.x, p.y, p.z, p.x + p.y) * vec4<f32>(0.1031, 0.1030, 0.0973, 0.1099));
	p4 = p4 + dot(p4, p4.wzxy + 33.33);
	return fract((p4.xxyz + p4.yzzw) * p4.zywx);
}

fn sky_noise3(p: vec3<f32>) -> f32 {
	let i = floor(p);
	let f = fract(p);
	let u = f * f * (vec3<f32>(3.0, 3.0, 3.0) - f * 2.0);
	let n000 = sky_val_hash3(i);
	let n100 = sky_val_hash3(i + vec3<f32>(1.0, 0.0, 0.0));
	let n010 = sky_val_hash3(i + vec3<f32>(0.0, 1.0, 0.0));
	let n110 = sky_val_hash3(i + vec3<f32>(1.0, 1.0, 0.0));
	let n001 = sky_val_hash3(i + vec3<f32>(0.0, 0.0, 1.0));
	let n101 = sky_val_hash3(i + vec3<f32>(1.0, 0.0, 1.0));
	let n011 = sky_val_hash3(i + vec3<f32>(0.0, 1.0, 0.0 + 1.0));
	let n111 = sky_val_hash3(i + vec3<f32>(1.0, 1.0, 1.0));
	let nx00 = mix(n000, n100, u.x);
	let nx10 = mix(n010, n110, u.x);
	let nx01 = mix(n001, n101, u.x);
	let nx11 = mix(n011, n111, u.x);
	let nxy0 = mix(nx00, nx10, u.y);
	let nxy1 = mix(nx01, nx11, u.y);
	return mix(nxy0, nxy1, u.z);
}

// Exact seamless 4-cell 2D L4-smooth union of plump circular cumulus domes (centers in [0.22, 0.78]^2, r <= 0.72).
// Using L4 norm sqrt(sqrt(sum(dome^4))) preserves exact zero-identity on cell boundaries (100% C-infinity grid-seamless)
// and single-dome outer arcs, while completely eliminating sharp C0 Voronoi creases where 2-3 domes overlap!
fn sky_puffs2(p: vec2<f32>) -> f32 {
	let v = floor(p + vec2<f32>(0.5, 0.5));
	var sum4: f32 = 0.0;
	for (var dy: i32 = -1; dy <= 0; dy = dy + 1) {
		for (var dx: i32 = -1; dx <= 0; dx = dx + 1) {
			let c = v + vec2<f32>(f32(dx), f32(dy));
			let h = sky_hash43(vec3<f32>(c.x, c.y, c.x * 0.37 - c.y * 0.71));
			let center = c + vec2<f32>(0.22, 0.22) + h.xy * 0.56;
			let r = 0.50 + 0.22 * h.z;
			let diff = p - center;
			let d2 = dot(diff, diff);
			let r2 = r * r;
			if (d2 < r2) {
				let q = 1.0 - d2 / r2;
				let amp = 0.70 + 0.30 * h.w;
				let dome = sqrt(q + 0.01) * smoothstep(0.0, 0.22, q) * amp;
				let dm2 = dome * dome;
				sum4 = sum4 + dm2 * dm2;
			}
		}
	}
	return min(sqrt(sqrt(sum4)), 1.04);
}

// Exact seamless 8-cell 3D L4-smooth union of plump isotropic spherical cumulus domes (centers in [0.22, 0.78]^3, r <= 0.72).
// Evaluated directly on 3D sky ray rd * scale, every sphere cuts the sky dome in a true 1:1 round arc (╭───╮)
// with smooth C-infinity interior merging and zero Voronoi crease ridges.
fn sky_puffs3(p: vec3<f32>) -> f32 {
	let v = floor(p + vec3<f32>(0.5, 0.5, 0.5));
	var sum4: f32 = 0.0;
	for (var dz: i32 = -1; dz <= 0; dz = dz + 1) {
		for (var dy: i32 = -1; dy <= 0; dy = dy + 1) {
			for (var dx: i32 = -1; dx <= 0; dx = dx + 1) {
				let c = v + vec3<f32>(f32(dx), f32(dy), f32(dz));
				let h = sky_hash43(c);
				let center = c + vec3<f32>(0.22, 0.22, 0.22) + h.xyz * 0.56;
				let r = 0.50 + 0.22 * h.w;
				let diff = p - center;
				let d2 = dot(diff, diff);
				let r2 = r * r;
				if (d2 < r2) {
					let q = 1.0 - d2 / r2;
					let amp = 0.72 + 0.28 * fract(h.w * 13.7);
					let dome = sqrt(q + 0.01) * smoothstep(0.0, 0.22, q) * amp;
					let dm2 = dome * dome;
					sum4 = sum4 + dm2 * dm2;
				}
			}
		}
	}
	return min(sqrt(sqrt(sum4)), 1.04);
}

fn sky_rot2(p: vec2<f32>) -> vec2<f32> {
	return vec2<f32>(0.80 * p.x - 0.60 * p.y, 0.60 * p.x + 0.80 * p.y);
}

fn sky_rot3(p: vec3<f32>) -> vec3<f32> {
	return vec3<f32>(
		0.80 * p.x - 0.48 * p.y + 0.36 * p.z,
		0.48 * p.x + 0.86 * p.y + 0.17 * p.z,
		-0.36 * p.x + 0.14 * p.y + 0.92 * p.z,
	);
}

// Evaluates a 360-degree horizon/lower-mid cumulus depth ring (for skyline 入道雲 & flat-bottomed fair-weather cumulus):
//   - Flat horizontal condensation base (bot_up ~ base_up) where upper domes land cleanly
//   - Steep negative mound slope outside cloud shoulders (prevents isolated detached pimple dots without crescent rinds)
//   - Calm Studio Ghibli interior planes driven only by macro + L4-smooth primary lobes
// Returns vec4(illum, rim_glow, h_rel, alpha).
fn sky_eval_cumulus_ring(
	rd: vec3<f32>,
	up: f32,
	sun_norm: vec3<f32>,
	sun_xz: vec2<f32>,
	base_up: f32,
	max_height: f32,
	freq: f32,
	cover_thresh: f32,
	wind_ang: f32,
	seed: vec3<f32>,
	anime_mode: bool,
) -> vec4<f32> {
	let h_len = length(rd.xz);
	if (h_len < 0.22 || up < base_up - 0.025 || up > base_up + max_height * 1.45) {
		return vec4<f32>(0.0, 0.0, 0.0, 0.0);
	}
	let cs = cos(wind_ang);
	let sn = sin(wind_ang);
	let rd_w = vec3<f32>(rd.x * cs - rd.z * sn, rd.y, rd.x * sn + rd.z * cs);
	let dir_h = rd_w.xz / h_len;

	// Slight downwind lean with altitude above condensation level
	let sheared_h = normalize(dir_h - vec2<f32>(0.06, 0.03) * max(up - base_up, 0.0));
	let c_pos = sheared_h * (freq * 0.46) + seed.xy;
	let cw = vec2<f32>(
		sky_vnoise2(c_pos * 0.58 + vec2<f32>(2.1, 5.7)),
		sky_vnoise2(c_pos * 0.58 + vec2<f32>(-4.3, 1.9)),
	) - vec2<f32>(0.5, 0.5);

	// Signed mound envelope: steep negative slope outside cloud mound prevents floating confetti dots
	let macro_n = sky_vnoise2(c_pos * 0.52 + cw * 0.55) * 0.58 + sky_puffs2(c_pos * 0.92 + cw * 0.35) * 0.42;
	let raw_mound = (macro_n - cover_thresh) / max(0.90 - cover_thresh, 0.16);
	if (raw_mound < -0.22) {
		return vec4<f32>(0.0, 0.0, 0.0, 0.0);
	}

	let tower_boost = smoothstep(0.48, 0.84, sky_vnoise2(c_pos * 0.66 + vec2<f32>(8.2, -3.4)));
	let env_h = select(raw_mound * 1.18, pow(max(raw_mound, 0.0), 0.76), raw_mound > 0.0) * max_height * (0.48 + 0.64 * tower_boost);
	if (up > base_up + env_h + max_height * 0.22) {
		return vec4<f32>(0.0, 0.0, 0.0, 0.0);
	}

	let p3 = rd_w * freq + seed;
	let b1 = sky_puffs3(p3 * 1.05);
	let p3_r1 = sky_rot3(p3);
	let b2 = sky_puffs3(p3_r1 * 2.30 + vec3<f32>(7.1, -3.4, 5.9));
	let b3 = sky_puffs3(sky_rot3(p3_r1) * 5.10 + vec3<f32>(-4.3, 8.7, 2.6));
	let b4 = abs(sky_noise3(p3 * 11.2 + vec3<f32>(3.1, -6.7, 4.9)) * 2.0 - 1.0);

	let cauli_disp = (b1 - 0.55) * 0.44 + (b2 - 0.55) * 0.25 + (b3 - 0.55) * 0.13 + (b4 - 0.42) * 0.055;
	let top_up = base_up + env_h + cauli_disp * (max_height * 0.46);
	let bot_wav = (sky_noise3(p3 * 1.5 + vec3<f32>(1.9, 0.0, -3.7)) - 0.5) * (max_height * 0.05);
	let bot_up = base_up + bot_wav - (b1 - 0.55) * (max_height * 0.035);

	let thick_here = top_up - bot_up;
	if (thick_here <= 0.001 || up < bot_up - 0.012 || up > top_up + 0.010) {
		return vec4<f32>(0.0, 0.0, 0.0, 0.0);
	}

	let d_from_top = top_up - up;
	let d_from_bot = up - bot_up;
	let top_edge_w = select(0.010, 0.0028, anime_mode);
	let bot_edge_w = select(0.014, 0.0058, anime_mode);
	let alpha = smoothstep(0.0, top_edge_w, d_from_top) * smoothstep(0.0, bot_edge_w, d_from_bot) * smoothstep(0.0, 0.008, thick_here);
	if (alpha <= 0.002) {
		return vec4<f32>(0.0, 0.0, 0.0, 0.0);
	}

	let h_rel = clamp((up - bot_up) / max(thick_here, 0.018), 0.0, 1.0);

	let sun_w = normalize(vec3<f32>(
		sun_norm.x * cs - sun_norm.z * sn,
		max(sun_norm.y, 0.20),
		sun_norm.x * sn + sun_norm.z * cs,
	));
	let p3_sun = p3 + sun_w * 0.32;
	let b1_sun = sky_puffs3(p3_sun * 1.05);
	let b2_sun = sky_puffs3(sky_rot3(p3_sun) * 2.30 + vec3<f32>(7.1, -3.4, 5.9));
	let lobe_here = b1 * 0.76 + b2 * 0.24;
	let lobe_sun = b1_sun * 0.76 + b2_sun * 0.24;
	let dome_lit = clamp(0.54 + (lobe_here - lobe_sun) * 1.65, 0.0, 1.0);

	let sun_h_rot = vec2<f32>(sun_xz.x * cs - sun_xz.y * sn, sun_xz.x * sn + sun_xz.y * cs);
	let c_pos_sun = (sheared_h + sun_h_rot * (0.24 / max(freq * 0.46, 1.0))) * (freq * 0.46) + seed.xy;
	let macro_sun = sky_vnoise2(c_pos_sun * 0.52 + cw * 0.55) * 0.58 + sky_puffs2(c_pos_sun * 0.92 + cw * 0.35) * 0.42;
	let bank_lit = clamp(0.52 + (macro_n - macro_sun) * 1.85, 0.0, 1.0);

	let height_lit = smoothstep(0.05, 0.56, h_rel);
	let illum = height_lit * 0.46 + dome_lit * 0.34 + bank_lit * 0.20;
	let rim_glow = (1.0 - smoothstep(0.001, 0.014, d_from_top)) * smoothstep(0.20, 0.60, h_rel) * (0.35 + 0.65 * dome_lit);

	return vec4<f32>(illum, rim_glow, h_rel, alpha);
}

// Seamless 8-cell 3D L4-smooth cloud-core field (centers in [0.34, 0.66]^3, r <= 0.84).
// Guarantees each cloud bank has a dense, solid core that spreads outward without interior swiss-cheese holes.
fn sky_cloud_cores(p: vec3<f32>) -> f32 {
	let v = floor(p + vec3<f32>(0.5, 0.5, 0.5));
	var sum4: f32 = 0.0;
	for (var dz: i32 = -1; dz <= 0; dz = dz + 1) {
		for (var dy: i32 = -1; dy <= 0; dy = dy + 1) {
			for (var dx: i32 = -1; dx <= 0; dx = dx + 1) {
				let c = v + vec3<f32>(f32(dx), f32(dy), f32(dz));
				let h = sky_hash43(c);
				let presence = fract(h.w * 17.3 + h.x * 7.1);
				let amp = smoothstep(0.38, 0.76, presence) * (0.75 + 0.25 * h.z);
				if (amp > 0.001) {
					let center = c + vec3<f32>(0.34, 0.34, 0.34) + h.xyz * 0.32;
					let r = 0.66 + 0.18 * h.w;
					let diff = p - center;
					let d2 = dot(diff, diff);
					let r2 = r * r;
					if (d2 < r2) {
						let q = 1.0 - d2 / r2;
						let dome = sqrt(q + 0.01) * smoothstep(0.0, 0.26, q) * amp;
						let dm2 = dome * dome;
						sum4 = sum4 + dm2 * dm2;
					}
				}
			}
		}
	}
	return min(sqrt(sqrt(sum4)), 1.04);
}

// Center-dense, curl-warped 3D cloud-core continent envelope.
// Every cloud mass forms a large, solid clump in the center and spreads outward into wispy lobes,
// eliminating both hollow rings and round "marshmallow" silhouettes.
fn sky_dome_macro(q: vec3<f32>) -> f32 {
	let q1 = sky_rot3(q);
	let q2 = sky_rot3(q1);
	let q3 = sky_rot3(q2);
	let w1 = vec3<f32>(
		sky_noise3(q1 * 0.65 + vec3<f32>(1.7, 3.9, -2.3)),
		sky_noise3(q2 * 0.65 + vec3<f32>(-4.1, 1.2, 5.4)),
		sky_noise3(q3 * 0.65 + vec3<f32>(2.8, -5.1, 1.9)),
	) - vec3<f32>(0.5, 0.5, 0.5);
	let w2 = vec3<f32>(
		sky_noise3(q2 * 1.45 + vec3<f32>(5.3, -1.7, 3.1)),
		sky_noise3(q3 * 1.45 + vec3<f32>(-2.9, 4.4, -1.5)),
		sky_noise3(q1 * 1.45 + vec3<f32>(1.1, -3.6, 6.2)),
	) - vec3<f32>(0.5, 0.5, 0.5);
	let qw = q1 + w1 * 0.52 + w2 * 0.22;
	let primary = sky_cloud_cores(qw);
	let secondary = sky_cloud_cores(sky_rot3(qw) * 1.75 + vec3<f32>(4.3, -2.7, 6.1));
	return clamp(max(primary, primary * 0.72 + secondary * 0.38), 0.0, 1.0);
}

// Evaluates unified 3D Isotropic Sky-Dome Cumulus directly on the 3D view ray rd from mid-sky
// straight across 90-degree overhead zenith (up = 1.0):
//   - Zero azimuth/polar singularity, zero constant-rd.y bowl ring, and zero screen-space derivatives (100% uniform-flow safe)
//   - Solid center-dense cores with broken, wispy vaporous edges that softly dissipate into the sky
//   - Per-cloud calmer bases at mid-elevation smoothly transitioning to 360-degree billowy cumulus crowns overhead
//   - Sky-dome tangent sun relief preserving crisp 4-tone Studio Ghibli cel shading even at midday zenith
// Returns vec4(illum, rim_glow, side_crown, alpha).
fn sky_eval_dome_cumulus(
	rd: vec3<f32>,
	up: f32,
	sun_xz: vec2<f32>,
	min_up: f32,
	macro_freq: f32,
	puff_freq: f32,
	cover_thresh: f32,
	wind_ang: f32,
	drift: vec3<f32>,
	seed: vec3<f32>,
	anime_mode: bool,
) -> vec4<f32> {
	let cs = cos(wind_ang);
	let sn = sin(wind_ang);
	let rd_w = vec3<f32>(rd.x * cs - rd.z * sn, rd.y, rd.x * sn + rd.z * cs);

	let q_scale = vec3<f32>(macro_freq * 0.90, macro_freq * 1.25, macro_freq * 1.15);
	let q = rd_w * q_scale + drift + seed;
	let macro_n = sky_dome_macro(q);

	// Smooth threshold erosion shrinks clouds naturally to zero before min_up (zero hard cutoff line)
	let elev_erode = (1.0 - smoothstep(min_up, min_up + 0.16, up)) * 0.42;
	let eff_thresh = cover_thresh + elev_erode;
	let raw_mound = (macro_n - eff_thresh) / max(0.88 - cover_thresh, 0.16);
	if (raw_mound < -0.26) {
		return vec4<f32>(0.0, 0.0, 0.0, 0.0);
	}

	// Per-cloud vertical gradient: calmer underside on mid-sky clouds, full 360-deg crowns near zenith
	let rd_above = normalize(rd_w + vec3<f32>(0.0, 0.08, 0.0));
	let macro_above = sky_dome_macro(rd_above * q_scale + drift + seed);
	let side_crown = clamp(0.50 + (macro_n - macro_above) * 4.2, 0.0, 1.0);
	let crown_factor = mix(0.36 + 0.64 * side_crown, 1.0, smoothstep(0.50, 0.84, up));

	let p3 = rd_w * puff_freq + drift * 2.3 + seed * 1.7;
	let b1 = sky_puffs3(p3 * 1.05);
	let p3_r1 = sky_rot3(p3);
	let b2 = sky_puffs3(p3_r1 * 2.30 + vec3<f32>(7.1, -3.4, 5.9));
	let b3 = sky_puffs3(sky_rot3(p3_r1) * 5.00 + vec3<f32>(-4.3, 8.7, 2.6));
	let b4 = sky_noise3(p3 * 4.4 + vec3<f32>(1.9, -3.2, 5.7));
	let b5 = sky_noise3(p3 * 9.6 + vec3<f32>(3.1, -6.7, 4.9));

	// Protect the dense interior core from negative erosion so no holes can form in the middle,
	// while allowing strong irregular/wispy breakup along the outer perimeter to avoid oval shapes.
	let core_protect = smoothstep(0.16, 0.48, raw_mound);
	let raw_disp = ((b1 - 0.52) * 0.34 + (b2 - 0.52) * 0.20 + (b3 - 0.52) * 0.12 + (b4 - 0.48) * 0.38 + (b5 - 0.48) * 0.20) * 0.58 * crown_factor;
	let edge_boost = mix(1.45, 0.65, core_protect);
	let cauli_disp = select(raw_disp * (1.0 - core_protect * 0.88), raw_disp * edge_boost, raw_disp > 0.0);
	let mound_core = select(raw_mound * 1.15, pow(max(raw_mound, 0.0), 0.78) * 0.72, raw_mound > 0.0);
	let field = mound_core + cauli_disp;

	// Soft vaporous boundary: water vapor thins out and dissolves gradually into the sky
	let edge_w = select(0.19, 0.13, anime_mode);
	let base_alpha = smoothstep(0.0, edge_w, field);
	let skirt = 1.0 - smoothstep(0.03, edge_w * 1.40, field);
	let vapor_noise = b4 * 0.55 + b5 * 0.45;
	let vapor_fade = clamp(base_alpha - skirt * (1.0 - vapor_noise) * 0.36, 0.0, 1.0);
	let alpha = vapor_fade * vapor_fade * (3.0 - 2.0 * vapor_fade);
	if (alpha <= 0.002) {
		return vec4<f32>(0.0, 0.0, 0.0, 0.0);
	}

	// Sky-dome tangent sun vector keeps calm, broad directional cel relief without interior lumpy bumps
	let sun_w_xz = vec2<f32>(sun_xz.x * cs - sun_xz.y * sn, sun_xz.x * sn + sun_xz.y * cs);
	let up_bias = 0.85 * (1.0 - up * 0.82);
	let light_dir = normalize(vec3<f32>(sun_w_xz.x, up_bias, sun_w_xz.y));

	let rd_lit = normalize(rd_w + light_dir * 0.14);
	let macro_sun = sky_dome_macro(rd_lit * q_scale + drift + seed);
	let bank_lit = clamp(0.53 + (macro_n - macro_sun) * 3.80, 0.0, 1.0);

	let p3_sun = p3 + light_dir * 0.36;
	let b1_sun = sky_puffs3(p3_sun * 1.05);
	let dome_lit = clamp(0.52 + (b1 - b1_sun) * 1.10, 0.0, 1.0);

	let crown_lit = mix(side_crown, bank_lit, smoothstep(0.45, 0.82, up));
	let illum = bank_lit * 0.66 + crown_lit * 0.24 + dome_lit * 0.10;
	let rim_glow = (1.0 - smoothstep(0.01, 0.09, field)) * smoothstep(0.42, 0.76, bank_lit) * (0.45 + 0.55 * dome_lit);

	return vec4<f32>(illum, rim_glow, side_crown, alpha);
}

@fragment
fn fs_sky(in: SkyOut) -> @location(0) vec4<f32> {
	let rd = normalize(atmo.cam_fwd.xyz + atmo.cam_right.xyz * in.ndc.x + atmo.cam_up.xyz * in.ndc.y);
	let up = clamp(rd.y, 0.0, 1.0);

	// Base sky gradient matching WebGPU skyColorNode
	let h_curve = pow(up, 0.44);
	let low_mid = mix(atmo.sky_horizon.rgb, atmo.sky_mid.rgb, smoothstep(0.0, 0.35, h_curve));
	var col = mix(low_mid, atmo.sky_zenith.rgb, smoothstep(0.28, 0.94, h_curve));
	if (rd.y < 0.0) {
		let t_gnd = smoothstep(0.0, 0.35, -rd.y);
		col = mix(atmo.sky_horizon.rgb, atmo.fog_color.rgb * 0.75, t_gnd);
	}

	let sun_norm = normalize(atmo.sky_sun_dir.xyz);
	let sun_dot = max(dot(rd, sun_norm), 0.0);
	let dir_len = length(rd.xz);
	let dir_xz = select(vec2<f32>(0.0, -1.0), rd.xz / dir_len, dir_len > 1e-4);
	let sun_len = length(sun_norm.xz);
	let sun_xz = select(vec2<f32>(-0.8, -0.6), sun_norm.xz / sun_len, sun_len > 1e-4);
	let azim_raw = max(dot(dir_xz, sun_xz), 0.0);
	let azim_glow = pow(azim_raw, 1.35);

	let anime_mode = atmo.hemi_ground.w > 0.5;
	let afterglow = atmo.sky_sun_dir.w;
	let cloud_cover = atmo.cloud_tint.w;
	let cloud_darkness = atmo.fire_color.w;
	let fire_strength = atmo.fire_gold.w;
	let night_sky_t = clamp(atmo.fog_color.w / 1.25, 0.0, 1.0);

	// In 80s OVA / Gouache mode, enrich the base sky gradient BEFORE afterglow, stars, moon, and clouds
	// so horizon glow and volumetric cloud aerial perspective blend naturally into the painted sky!
	if (anime_mode && rd.y >= 0.0) {
		let brush_grain = sky_noise3(vec3<f32>(rd.x * 20.0 + up * 6.0, up * 18.0, rd.z * 20.0 - up * 6.0)) - 0.5;
		let day_sky_w = clamp(1.0 - night_sky_t - afterglow * 0.72, 0.0, 1.0);
		let ova_day_zen = vec3<f32>(0.026, 0.155, 0.640);
		let ova_day_mid = vec3<f32>(0.075, 0.360, 0.880);
		let ova_day_hor = vec3<f32>(0.340, 0.680, 0.980);
		var ova_day = mix(ova_day_hor, ova_day_mid, smoothstep(0.0, 0.32, h_curve));
		ova_day = mix(ova_day, ova_day_zen, smoothstep(0.24, 0.90, h_curve));
		col = mix(col, ova_day, day_sky_w * (1.0 - cloud_darkness * 0.75) * 0.82);

		let dusk_violet = mix(vec3<f32>(0.18, 0.10, 0.42), vec3<f32>(0.03, 0.06, 0.20), smoothstep(0.15, 0.85, h_curve));
		col = col + dusk_violet * (afterglow * 0.34 + night_sky_t * 0.22);
		col = col * (1.0 + brush_grain * 0.026);
	}

	// Three-stage western-horizon sunset afterglow (晚霞), never floating around the moon
	let rose_belt = exp(up * -4.2) * (azim_raw * 0.55 + 0.45);
	col = mix(col, atmo.rose_color.rgb, clamp(rose_belt * afterglow * 0.62, 0.0, 0.65));
	let horizon_belt = exp(up * -9.5) * (azim_glow * 0.68 + 0.32);
	col = mix(col, atmo.glow_color.rgb, clamp(horizon_belt * afterglow, 0.0, 0.92));
	let gold_core = exp(up * -15.0) * pow(azim_raw, 2.2);
	col = mix(col, atmo.fire_gold.rgb, clamp(gold_core * afterglow * 0.75, 0.0, 0.72));

	let bg_sky = col;

	// Sun disc & solar corona (only when sun is up / near horizon)
	let sun_elev = clamp(sun_norm.y * 4.5 + 0.38, 0.0, 1.0);
	let sun_clear = 1.0 - smoothstep(0.72, 0.98, cloud_cover);
	let sun_term = (pow(sun_dot, 1600.0) * 14.0 * sun_clear + pow(sun_dot, 14.0) * 0.42 + pow(sun_dot, 3.8) * 0.12) * atmo.sun_dir.w;
	col = col + atmo.sun_color.rgb * (sun_term * sun_elev);

	// Twinkling stars at night (occluded naturally when volumetric clouds pass in front below!)
	let star_intensity = atmo.sun_color.w;
	let u_time = atmo.hemi_sky.w;
	if (star_intensity > 0.01 && up > 0.03) {
		let star_cell = floor(rd * select(340.0, 260.0, anime_mode));
		let star_seed = sky_hash3(star_cell);
		let star_thresh = select(0.9915, 0.9885, anime_mode);
		if (star_seed > star_thresh) {
			let twinkle = 0.60 + sin(u_time * 3.1 + star_seed * 80.0) * 0.40;
			let star_mask = smoothstep(0.03, 0.32, up) * (1.0 - smoothstep(0.25, 0.78, cloud_cover));
			let star_bright = ((star_seed - star_thresh) / (1.0 - star_thresh)) * twinkle * star_mask * star_intensity * select(1.35, 1.85, anime_mode);
			col = col + vec3<f32>(0.90, 0.94, 1.0) * star_bright;
		}
	}

	// Crisp lunar disc + cool subtle halo
	let moon_vis = atmo.moon_dir.w;
	let moon_norm = normalize(atmo.moon_dir.xyz);
	if (moon_vis > 0.01 && up > 0.0) {
		let moon_dist = length(rd - moon_norm);
		let moon_clear = 1.0 - smoothstep(0.55, 0.96, cloud_cover);
		let moon_disc = 1.0 - smoothstep(0.0040, 0.0052, moon_dist);
		let moon_halo = exp(moon_dist * -18.0) * 0.075 + exp(moon_dist * -4.5) * 0.018;
		col = col + vec3<f32>(0.88, 0.92, 0.98) * ((moon_disc * 1.05 + moon_halo) * moon_clear * moon_vis);
	}

	// Unified Horizon-to-Zenith 3D Studio Ghibli / 80s OVA Cumulus & Cirrus Sky:
	//   - Layer 0: Sparse stereographic high-altitude cirrus sweeps (巻雲)
	//   - Layers 1-3: Horizon & lower-mid flat-bottomed cumulus depth rings (入道雲 & fair-weather cumulus above rooftops)
	//   - Layers 4-5: Unified 3D Isotropic Sky-Dome Cumulus spanning seamlessly across upper sky and 90-deg overhead zenith
	//     with identical multi-octave L4-smooth cauliflower silhouettes and 4-tone cel/gouache volume!
	var cloud_coverage: f32 = 0.0;
	if (up > 0.006 && cloud_cover > 0.02) {
		let moon_dot = max(dot(rd, moon_norm), 0.0);
		let lunar_rim = pow(moon_dot, 5.0) * moon_vis;

		let g_rim_day = mix(vec3<f32>(1.14, 1.11, 1.05), atmo.fire_gold.rgb * 1.34 + vec3<f32>(0.22, 0.10, 0.03), fire_strength);
		let g_lit_day = mix(vec3<f32>(0.97, 0.98, 1.01), mix(atmo.fire_color.rgb * 1.10, atmo.fire_gold.rgb * 1.15, 0.58), fire_strength);
		let g_mid_day = mix(vec3<f32>(0.62, 0.77, 0.97), mix(atmo.rose_color.rgb * 0.94, vec3<f32>(0.44, 0.36, 0.66), 0.44), fire_strength);
		let g_shd_day = mix(vec3<f32>(0.38, 0.55, 0.85), vec3<f32>(0.23, 0.23, 0.50), clamp(fire_strength + afterglow * 0.35, 0.0, 1.0));

		let g_rim = mix(g_rim_day, vec3<f32>(0.34, 0.44, 0.72) + vec3<f32>(0.22, 0.26, 0.34) * lunar_rim, night_sky_t * 0.86);
		let g_lit = mix(g_lit_day, vec3<f32>(0.22, 0.30, 0.55), night_sky_t * 0.86);
		let g_mid = mix(g_mid_day, vec3<f32>(0.12, 0.18, 0.38), night_sky_t * 0.88);
		let g_shd = mix(g_shd_day, vec3<f32>(0.06, 0.10, 0.24), night_sky_t * 0.90);

		let stereo = rd.xz / (1.0 + up);

		// 0) High-altitude translucent cirrus brush sweeps (sparse & serene)
		if (up > 0.10 && cloud_darkness < 0.60) {
			let cs_p = stereo * 3.8 + vec2<f32>(u_time * 0.0025, u_time * 0.0012);
			let cw = vec2<f32>(
				sky_vnoise2(cs_p * 0.55 + vec2<f32>(2.1, -3.7)),
				sky_vnoise2(cs_p * 0.55 + vec2<f32>(-4.8, 1.9)),
			) - vec2<f32>(0.5, 0.5);
			let qc = sky_rot2(cs_p + cw * 0.85);
			let cir_patch = smoothstep(0.66, 0.86, sky_vnoise2(qc * 0.45 + vec2<f32>(5.3, 1.7)));
			if (cir_patch > 0.005) {
				let wisp = smoothstep(0.56, 0.84, sky_vnoise2(qc * vec2<f32>(0.95, 2.65))) * cir_patch;
				let cir_fade = smoothstep(0.10, 0.28, up) * (1.0 - cloud_darkness);
				let cir_day = select(atmo.cloud_tint.rgb * 1.02, vec3<f32>(0.96, 0.98, 1.02), anime_mode);
				let cir_dusk = mix(atmo.rose_color.rgb * 1.08, atmo.fire_gold.rgb * 1.18, clamp(azim_raw * 0.65 + 0.35, 0.0, 1.0));
				var cir_col = mix(cir_day, cir_dusk, clamp(fire_strength * 1.15 + afterglow * 0.35, 0.0, 1.0));
				cir_col = mix(cir_col, vec3<f32>(0.18, 0.25, 0.46), night_sky_t * 0.85);
				col = mix(col, cir_col, wisp * cir_fade * select(0.26, 0.32, anime_mode));
			}
		}

		let horizon_vis = smoothstep(0.006, 0.024, up);

		// 1) Far Horizon Cumulus Range (base ~ 1.1 deg, crisp distant cumulus ranges & towers veiled in horizon mist)
		let far_thresh = mix(0.47, 0.19, cloud_cover);
		let far_c = sky_eval_cumulus_ring(rd, up, sun_norm, sun_xz, 0.018, 0.118, 14.2, far_thresh, u_time * 0.0025, vec3<f32>(3.7, 1.2, -5.4), anime_mode);
		if (far_c.w > 0.002) {
			let f_illum = far_c.x + pow(sun_dot, 4.0) * 0.20;
			var f_col: vec3<f32>;
			if (anime_mode) {
				f_col = mix(g_shd, g_mid, smoothstep(0.25, 0.36, f_illum));
				f_col = mix(f_col, g_lit, smoothstep(0.45, 0.56, f_illum));
				f_col = mix(f_col, g_rim, smoothstep(0.72, 0.84, f_illum + far_c.y * 0.36));
				f_col = mix(f_col, vec3<f32>(0.20, 0.25, 0.40), cloud_darkness * 0.74);
			} else {
				let day_f = atmo.cloud_tint.rgb * (0.52 + 0.58 * f_illum) + atmo.glow_color.rgb * (far_c.y * sun_elev * 0.35);
				let dusk_f = mix(atmo.cloud_shadow.rgb, mix(atmo.fire_color.rgb, atmo.fire_gold.rgb, clamp(f_illum * 0.85 + azim_raw * 0.25, 0.0, 1.0)), clamp(f_illum * 1.1, 0.0, 1.0));
				f_col = mix(mix(day_f, dusk_f, fire_strength), vec3<f32>(0.16, 0.20, 0.28), cloud_darkness);
			}
			f_col = mix(f_col, bg_sky, 0.46 * (1.0 - cloud_darkness * 0.5));
			let f_a = far_c.w * horizon_vis * 0.94;
			col = mix(col, f_col, f_a);
			cloud_coverage = max(cloud_coverage, f_a);
		}

		// 2) Mid-Distance Horizon Hero Cumulus & Congestus Towers (base ~ 3.9 deg, proud Ghibli 入道雲 peaks behind rooftops!)
		let mid_thresh = mix(0.49, 0.21, cloud_cover);
		let mid_c = sky_eval_cumulus_ring(rd, up, sun_norm, sun_xz, 0.068, 0.255, 7.8, mid_thresh, u_time * 0.0045 + 0.4, vec3<f32>(-6.3, 4.1, 8.7), anime_mode);
		if (mid_c.w > 0.002) {
			let m_illum = mid_c.x + pow(sun_dot, 4.0) * 0.22;
			var m_col: vec3<f32>;
			if (anime_mode) {
				m_col = mix(g_shd, g_mid, smoothstep(0.25, 0.36, m_illum));
				m_col = mix(m_col, g_lit, smoothstep(0.45, 0.56, m_illum));
				m_col = mix(m_col, g_rim, smoothstep(0.72, 0.84, m_illum + mid_c.y * 0.36));
				let under_bounce = (1.0 - smoothstep(0.0, 0.26, mid_c.z)) * afterglow * 0.38 * (0.35 + 0.65 * azim_raw);
				m_col = m_col + atmo.glow_color.rgb * under_bounce;
				m_col = mix(m_col, vec3<f32>(0.20, 0.25, 0.40), cloud_darkness * 0.74);
			} else {
				let day_m = atmo.cloud_tint.rgb * (0.50 + 0.62 * m_illum) + atmo.glow_color.rgb * (mid_c.y * sun_elev * 0.42);
				let dusk_m = mix(atmo.cloud_shadow.rgb, mix(atmo.fire_color.rgb, atmo.fire_gold.rgb, clamp(m_illum * 0.82 + azim_raw * 0.30, 0.0, 1.0)), clamp(m_illum * 1.12, 0.0, 1.0)) +
					atmo.fire_gold.rgb * (mid_c.y * 0.45);
				m_col = mix(mix(day_m, dusk_m, fire_strength), vec3<f32>(0.16, 0.20, 0.28), cloud_darkness);
			}
			m_col = mix(m_col, bg_sky, 0.12 * (1.0 - cloud_darkness * 0.5));
			let m_a = mid_c.w * horizon_vis * 0.98;
			col = mix(col, m_col, m_a);
			cloud_coverage = max(cloud_coverage, m_a);
		}

		// 3) Lower-Mid Fair-Weather Cumulus Humilis (base ~ 11 deg, flat-bottomed clouds above rooftops)
		let up_thresh = mix(0.55, 0.24, cloud_cover);
		let up_c = sky_eval_cumulus_ring(rd, up, sun_norm, sun_xz, 0.192, 0.205, 6.3, up_thresh, u_time * 0.006 + 1.9, vec3<f32>(9.1, -5.7, 3.2), anime_mode);
		if (up_c.w > 0.002) {
			let u_illum = up_c.x + pow(sun_dot, 4.0) * 0.22;
			var u_col: vec3<f32>;
			if (anime_mode) {
				u_col = mix(g_shd, g_mid, smoothstep(0.25, 0.36, u_illum));
				u_col = mix(u_col, g_lit, smoothstep(0.45, 0.56, u_illum));
				u_col = mix(u_col, g_rim, smoothstep(0.72, 0.84, u_illum + up_c.y * 0.36));
				let under_bounce = (1.0 - smoothstep(0.0, 0.26, up_c.z)) * afterglow * 0.28 * (0.35 + 0.65 * azim_raw);
				u_col = u_col + atmo.glow_color.rgb * under_bounce;
				u_col = mix(u_col, vec3<f32>(0.20, 0.25, 0.40), cloud_darkness * 0.74);
			} else {
				let day_u = atmo.cloud_tint.rgb * (0.50 + 0.62 * u_illum) + atmo.glow_color.rgb * (up_c.y * sun_elev * 0.40);
				let dusk_u = mix(atmo.cloud_shadow.rgb, mix(atmo.fire_color.rgb, atmo.fire_gold.rgb, clamp(u_illum * 0.82 + azim_raw * 0.28, 0.0, 1.0)), clamp(u_illum * 1.12, 0.0, 1.0)) +
					atmo.fire_gold.rgb * (up_c.y * 0.42);
				u_col = mix(mix(day_u, dusk_u, fire_strength), vec3<f32>(0.16, 0.20, 0.28), cloud_darkness);
			}
			let u_a = up_c.w * 0.97;
			col = mix(col, u_col, u_a);
			cloud_coverage = max(cloud_coverage, u_a);
		}

		// 4) Secondary High-Sky 3D Dome Cumulus (larger vaporous cloud banks adding parallax depth across upper sky & zenith)
		if (up > 0.26) {
			let sec_thresh = mix(0.64, 0.34, cloud_cover);
			let sec_c = sky_eval_dome_cumulus(
				rd, up, sun_xz, 0.26,
				2.25, 9.8, sec_thresh, 0.48,
				vec3<f32>(u_time * 0.0035, 0.0, u_time * 0.0018), vec3<f32>(5.7, -3.1, 8.4),
				anime_mode,
			);
			if (sec_c.w > 0.002) {
				let s_illum = sec_c.x + pow(sun_dot, 4.0) * 0.16;
				var s_col: vec3<f32>;
				if (anime_mode) {
					s_col = mix(g_shd, g_mid, smoothstep(0.22, 0.42, s_illum));
					s_col = mix(s_col, g_lit, smoothstep(0.42, 0.62, s_illum));
					s_col = mix(s_col, g_rim, smoothstep(0.68, 0.88, s_illum + sec_c.y * 0.36));
					s_col = mix(s_col, vec3<f32>(0.20, 0.25, 0.40), cloud_darkness * 0.74);
				} else {
					let day_s = atmo.cloud_tint.rgb * (0.52 + 0.60 * s_illum) + atmo.glow_color.rgb * (sec_c.y * sun_elev * 0.36);
					let dusk_s = mix(atmo.cloud_shadow.rgb, mix(atmo.fire_color.rgb, atmo.fire_gold.rgb, clamp(s_illum * 0.84 + azim_raw * 0.24, 0.0, 1.0)), clamp(s_illum * 1.10, 0.0, 1.0));
					s_col = mix(mix(day_s, dusk_s, fire_strength), vec3<f32>(0.16, 0.20, 0.28), cloud_darkness);
				}
				s_col = mix(s_col, bg_sky, 0.05 * (1.0 - cloud_darkness * 0.5));
				let s_a = sec_c.w * 0.96;
				col = mix(col, s_col, s_a);
				cloud_coverage = max(cloud_coverage, s_a);
			}
		}

		// 5) Hero Upper-Sky & Overhead 3D Sculptural Cumulus (broad sweeping cloud banks across 28..90 deg zenith!)
		if (up > 0.28) {
			let dom_thresh = mix(0.60, 0.30, cloud_cover);
			let dom_c = sky_eval_dome_cumulus(
				rd, up, sun_xz, 0.28,
				1.55, 7.6, dom_thresh, -0.32,
				vec3<f32>(u_time * 0.0052, 0.0, u_time * 0.0024), vec3<f32>(-4.2, 6.8, -2.9),
				anime_mode,
			);
			if (dom_c.w > 0.002) {
				let d_illum = dom_c.x + pow(sun_dot, 4.0) * 0.16;
				var d_col: vec3<f32>;
				if (anime_mode) {
					d_col = mix(g_shd, g_mid, smoothstep(0.22, 0.42, d_illum));
					d_col = mix(d_col, g_lit, smoothstep(0.42, 0.62, d_illum));
					d_col = mix(d_col, g_rim, smoothstep(0.68, 0.88, d_illum + dom_c.y * 0.36));
					let ub_scale = 0.22 * (1.0 - smoothstep(0.45, 0.85, up) * 0.65);
					let under_bounce = (1.0 - smoothstep(0.0, 0.26, dom_c.z)) * afterglow * ub_scale * (0.35 + 0.65 * azim_raw);
					d_col = d_col + atmo.glow_color.rgb * under_bounce;
					d_col = mix(d_col, vec3<f32>(0.20, 0.25, 0.40), cloud_darkness * 0.74);
				} else {
					let day_d = atmo.cloud_tint.rgb * (0.50 + 0.62 * d_illum) + atmo.glow_color.rgb * (dom_c.y * sun_elev * 0.40);
					let dusk_d = mix(atmo.cloud_shadow.rgb, mix(atmo.fire_color.rgb, atmo.fire_gold.rgb, clamp(d_illum * 0.82 + azim_raw * 0.28, 0.0, 1.0)), clamp(d_illum * 1.12, 0.0, 1.0)) +
						atmo.fire_gold.rgb * (dom_c.y * 0.42);
					d_col = mix(mix(day_d, dusk_d, fire_strength), vec3<f32>(0.16, 0.20, 0.28), cloud_darkness);
				}
				let d_a = dom_c.w * 0.98;
				col = mix(col, d_col, d_a);
				cloud_coverage = max(cloud_coverage, d_a);
			}
		}
	}

	// Radial Tyndall crepuscular sunbeams (丁达尔光束; gated to low solar angles in 80s anime mode so midday cobalt sky stays clean)
	let low_sun_gate = select(1.0, 1.0 - smoothstep(0.08, 0.30, sun_norm.y), anime_mode);
	let tyndall = atmo.cloud_shadow.w * low_sun_gate;
	if (tyndall > 0.02 && sun_dot > 0.12) {
		let sun_right = vec3<f32>(-sun_xz.y, 0.0, sun_xz.x);
		let sun_up = vec3<f32>(-sun_xz.x * sun_norm.y, sun_len, -sun_xz.y * sun_norm.y);
		let rel = rd - sun_norm * sun_dot;
		let rel2 = vec2<f32>(dot(rel, sun_right), dot(rel, sun_up));
		let ray_unit = rel2 / (length(rel2) + 0.001);
		let ray_n = sky_noise(ray_unit * 4.2 + vec2<f32>(1.3, 2.7)) * 0.60 + sky_noise(ray_unit * 9.5 + vec2<f32>(5.1, -3.2)) * 0.40;
		let shafts = pow(clamp(ray_n, 0.0, 1.0), 2.2) * pow(sun_dot, select(2.6, 3.8, anime_mode)) * (1.0 - cloud_coverage * 0.48) * smoothstep(0.0, 0.16, up + 0.04);
		col = col + atmo.sun_color.rgb * (shafts * tyndall * select(0.58, 0.36, anime_mode));
	}

	if (anime_mode) {
		let x = max(col * atmo.params.z, vec3<f32>(0.0));
		let mapped_a = (x * (1.0 + x * 0.18)) / (1.0 + x * 0.88);
		let srgb_a = pow(clamp(mapped_a, vec3<f32>(0.0), vec3<f32>(1.0)), vec3<f32>(1.0 / 2.2));
		return vec4<f32>(srgb_a, 1.0);
	}
	let mapped = aces_tonemap(col * atmo.params.z);
	let srgb = pow(clamp(mapped, vec3<f32>(0.0), vec3<f32>(1.0)), vec3<f32>(1.0 / 2.2));
	return vec4<f32>(srgb, 1.0);
}
`

// SkyDomeOptions configures [NewSkyDome].
type SkyDomeOptions struct {
	Label       string
	ColorFormat gpu.TextureFormat
	DepthFormat gpu.TextureFormat
	SampleCount int
	ReversedZ   bool
	Retained    bool
}

const proceduralRainOverlayWGSL = atmosphereStructAndHelpersWGSL + `
@group(0) @binding(0) var<uniform> atmo: AtmosphereUniform;

struct RainOut {
	@builtin(position) clip: vec4<f32>,
	@location(0) ndc: vec2<f32>,
}

@vertex
fn vs_rain(@builtin(vertex_index) vid: u32) -> RainOut {
	var pos = vec2<f32>(-1.0, -1.0);
	if (vid == 1u) {
		pos = vec2<f32>(3.0, -1.0);
	} else if (vid == 2u) {
		pos = vec2<f32>(-1.0, 3.0);
	}
	var out: RainOut;
	out.clip = vec4<f32>(pos, 0.0, 1.0);
	out.ndc = pos;
	return out;
}

fn rain_hash12(p: vec2<f32>) -> f32 {
	var p3 = fract(vec3<f32>(p.x, p.y, p.x) * 0.1031);
	p3 = p3 + dot(p3, vec3<f32>(p3.y + 33.33, p3.z + 33.33, p3.x + 33.33));
	return fract((p3.x + p3.y) * p3.z);
}

fn rain_layer(uv: vec2<f32>, t: f32, cols: f32, rows: f32, speed: f32, slant: f32, seed: f32) -> f32 {
	let p = vec2<f32>(uv.x * cols + uv.y * slant * cols, uv.y * rows + t * speed);
	let id = floor(p);
	let f = fract(p);
	let h = rain_hash12(id + vec2<f32>(seed, seed * 1.7));
	let h2 = rain_hash12(id * 1.37 + vec2<f32>(seed * 3.1, 7.3));
	if (h < 0.84) {
		return 0.0;
	}
	let x_center = 0.20 + 0.60 * h2;
	let dx = abs(f.x - x_center);
	let width = smoothstep(0.024, 0.0, dx);
	let len_mask = smoothstep(0.08, 0.38, f.y) * smoothstep(0.96, 0.48, f.y);
	return width * len_mask * (0.40 + 0.60 * fract(h * 19.7));
}

@fragment
fn fs_rain(in: RainOut) -> @location(0) vec4<f32> {
	let rain_amt = atmo.sky_horizon.w;
	if (rain_amt <= 0.01) {
		discard;
	}
	let uv = in.ndc * 0.5 + 0.5;
	let anime_rain = atmo.hemi_ground.w > 0.5;
	let t = select(atmo.hemi_sky.w, atmo.rose_color.w, anime_rain);
	var streak = 0.0;
	streak = streak + rain_layer(uv, t, 128.0, 8.5, 5.4, 0.048, 1.0) * 0.48;
	streak = streak + rain_layer(uv, t, 210.0, 12.5, 6.9, 0.058, 13.0) * 0.36;
	streak = streak + rain_layer(uv, t, 310.0, 18.0, 8.2, 0.064, 29.0) * 0.22;
	let alpha = clamp(streak * rain_amt * 0.19, 0.0, 0.20);
	if (alpha <= 0.002) {
		discard;
	}
	let drop_col = vec3<f32>(0.62, 0.72, 0.88) + atmo.glow_color.rgb * 0.14;
	return vec4<f32>(drop_col, alpha);
}
`

// SkyDome owns the GPU uniform buffer and fullscreen pipeline for a 3D procedural atmosphere sky dome.
// Its [Buffer] can also be bound into scene shaders via [AtmosphereWGSLAt].
type SkyDome struct {
	buf      *gpu.Buffer
	layout   *gpu.BindGroupLayout
	bg       *gpu.BindGroup
	pipe     *gpu.Pipeline
	rainPipe *gpu.Pipeline
	scratch  [AtmosphereUniformSize]byte
}

// NewSkyDome creates a reusable procedural sky dome pipeline and uniform buffer on dev.
func NewSkyDome(cx *core.Scope, dev *gpu.Device, opts SkyDomeOptions) (*SkyDome, error) {
	if dev == nil {
		return nil, gpu.Error{Code: gpu.ErrDeviceLost, Message: "render3d: nil device"}
	}
	label := opts.Label
	if label == "" {
		label = "render3d.sky_dome"
	}
	colorFmt := opts.ColorFormat
	if colorFmt == gpu.FormatUndefined {
		colorFmt = dev.SurfaceFormat()
	}
	depthFmt := opts.DepthFormat
	if depthFmt == gpu.FormatUndefined {
		depthFmt = gpu.FormatDepth24Plus
	}

	buf, err := dev.CreateBuffer(cx, gpu.BufferDesc{
		Label:    label + ".uniform",
		Usage:    gpu.UsageUniform,
		Size:     AtmosphereUniformSize,
		Retained: opts.Retained,
	})
	if err != nil {
		return nil, fmt.Errorf("render3d: sky dome uniform buffer: %w", err)
	}
	layout, err := dev.CreateBindGroupLayoutDesc(cx, gpu.BindGroupLayoutDesc{
		Label: label + ".layout",
		Entries: []gpu.BindGroupLayoutEntry{
			{Binding: 0, Visibility: gpu.StageFragment, Type: gpu.BindingUniform},
		},
		Retained: opts.Retained,
	})
	if err != nil {
		return nil, fmt.Errorf("render3d: sky dome layout: %w", err)
	}
	bg, err := dev.CreateBindGroupDesc(cx, gpu.BindGroupDesc{
		Label:  label + ".bg",
		Layout: layout,
		Entries: []gpu.BindGroupEntry{
			{Binding: 0, Buffer: buf, Size: AtmosphereUniformSize},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("render3d: sky dome bind group: %w", err)
	}
	skyWGSL := proceduralSkyDomeWGSL
	if !opts.ReversedZ {
		skyWGSL = strings.Replace(skyWGSL, "out.clip = vec4<f32>(pos, 0.0, 1.0);", "out.clip = vec4<f32>(pos, 1.0, 1.0);", 1)
	}
	mod, err := gpu.CompileWGSL(skyWGSL)
	if err != nil {
		return nil, fmt.Errorf("render3d: compile sky dome wgsl: %w", err)
	}
	rainMod, err := gpu.CompileWGSL(proceduralRainOverlayWGSL)
	if err != nil {
		return nil, fmt.Errorf("render3d: compile rain wgsl: %w", err)
	}
	samples := opts.SampleCount
	if samples <= 0 {
		samples = 1
	}
	pipe, err := dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:       label + ".pipe",
		Layouts:     []*gpu.BindGroupLayout{layout},
		Vertex:      gpu.ShaderStage{Module: mod, EntryPoint: "vs_sky"},
		Fragment:    gpu.ShaderStage{Module: mod, EntryPoint: "fs_sky"},
		SampleCount: samples,
		Primitive: gpu.PrimitiveState{
			Topology: gpu.TopologyTriangleList,
			CullMode: gpu.CullNone,
		},
		DepthStencil: render3d.DepthStencilEqualState(depthFmt, false, opts.ReversedZ),
		Targets: []gpu.ColorTargetState{{
			Format:    colorFmt,
			WriteMask: gpu.ColorWriteAll,
		}},
	})
	if err != nil {
		return nil, fmt.Errorf("render3d: create sky dome pipeline: %w", err)
	}
	rainPipe, err := dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:       label + ".rain_pipe",
		Layouts:     []*gpu.BindGroupLayout{layout},
		Vertex:      gpu.ShaderStage{Module: rainMod, EntryPoint: "vs_rain"},
		Fragment:    gpu.ShaderStage{Module: rainMod, EntryPoint: "fs_rain"},
		SampleCount: samples,
		Primitive: gpu.PrimitiveState{
			Topology: gpu.TopologyTriangleList,
			CullMode: gpu.CullNone,
		},
		DepthStencil: &gpu.DepthStencilState{
			Format:       depthFmt,
			DepthWrite:   false,
			DepthCompare: gpu.CompareAlways,
		},
		Targets: []gpu.ColorTargetState{{
			Format:    colorFmt,
			Blend:     gpu.BlendAlpha(),
			WriteMask: gpu.ColorWriteAll,
		}},
	})
	if err != nil {
		return nil, fmt.Errorf("render3d: create rain pipeline: %w", err)
	}
	return &SkyDome{buf: buf, layout: layout, bg: bg, pipe: pipe, rainPipe: rainPipe}, nil
}

// Buffer returns the underlying 192-byte [AtmosphereUniform] GPU buffer for sharing with scene shaders.
func (s *SkyDome) Buffer() *gpu.Buffer {
	if s == nil {
		return nil
	}
	return s.buf
}

// Valid reports whether the sky dome's GPU resources are live.
func (s *SkyDome) Valid() bool {
	return s != nil && s.buf != nil && s.buf.Valid() && s.bg != nil && s.bg.Valid() && s.pipe != nil && s.pipe.Valid()
}

// Update writes the evaluated atmosphere and camera basis into the GPU uniform buffer.
func (s *SkyDome) Update(dev *gpu.Device, state AtmosphereState, cam scene3d.Camera, aspect, fogNear, fogFar, exposure float32, fogEnabled bool, rainAmount, rainTime float32, animeMode ...bool) {
	if s == nil || dev == nil || !s.buf.Valid() {
		return
	}
	data := EncodeAtmosphereUniform(s.scratch[:], state, cam, aspect, fogNear, fogFar, exposure, fogEnabled, rainAmount, rainTime, animeMode...)
	dev.WriteBuffer(s.buf, 0, data)
}

// Draw renders the fullscreen procedural sky dome into pass.
func (s *SkyDome) Draw(pass *gpu.RenderPass) {
	if !s.Valid() || pass == nil {
		return
	}
	pass.SetPipeline(s.pipe)
	pass.SetBindGroup(0, s.bg)
	pass.Draw(3, 0)
}

// DrawRain renders the animated falling rain streaks overlay into pass.
func (s *SkyDome) DrawRain(pass *gpu.RenderPass) {
	if !s.Valid() || s.rainPipe == nil || !s.rainPipe.Valid() || pass == nil {
		return
	}
	pass.SetPipeline(s.rainPipe)
	pass.SetBindGroup(0, s.bg)
	pass.Draw(3, 0)
}

func atmoSmoothstep(edge0, edge1, x float64) float64 {
	t := (x - edge0) / (edge1 - edge0)
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	return t * t * (3 - 2*t)
}

func atmoParseHexLinear(s string) math3d.Vec3 {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	if len(s) != 6 {
		return math3d.Vec3{}
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return math3d.Vec3{}
	}
	return math3d.Vec3{
		X: atmoSRGBToLinear(float32((v>>16)&0xFF) / 255.0),
		Y: atmoSRGBToLinear(float32((v>>8)&0xFF) / 255.0),
		Z: atmoSRGBToLinear(float32(v&0xFF) / 255.0),
	}
}

func atmoSRGBToLinear(c float32) float32 {
	if c <= 0.04045 {
		return c / 12.92
	}
	return float32(math.Pow(float64((c+0.055)/1.055), 2.4))
}
