package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/nsgo-dev/game/pkg/math3d"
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
	out.clip = vec4<f32>(pos, 0.9999, 1.0);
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

fn sky_val_hash3(p: vec3<f32>) -> f32 {
	var p3 = fract(p * vec3<f32>(0.1031, 0.1030, 0.0973));
	p3 = p3 + dot(p3, p3.yxz + 33.33);
	return fract((p3.x + p3.y) * p3.z);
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
	let n011 = sky_val_hash3(i + vec3<f32>(0.0, 1.0, 1.0));
	let n111 = sky_val_hash3(i + vec3<f32>(1.0, 1.0, 1.0));
	let nx00 = mix(n000, n100, u.x);
	let nx10 = mix(n010, n110, u.x);
	let nx01 = mix(n001, n101, u.x);
	let nx11 = mix(n011, n111, u.x);
	let nxy0 = mix(nx00, nx10, u.y);
	let nxy1 = mix(nx01, nx11, u.y);
	return mix(nxy0, nxy1, u.z);
}

fn sky_fbm3(p_in: vec3<f32>) -> f32 {
	var val: f32 = 0.0;
	var p = p_in;
	var amp: f32 = 0.5;
	for (var i: i32 = 0; i < 5; i = i + 1) {
		val = val + sky_noise3(p) * amp;
		p = p * 2.03 + vec3<f32>(7.1, 3.7, 5.3);
		amp = amp * 0.5;
	}
	// Match 2D FBM variance around mean 0.484 so 3-tone gouache cloud thresholds retain identical contrast.
	return clamp((val - 0.484) * 1.18 + 0.484, 0.0, 1.0);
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

	// Three-stage western-horizon sunset afterglow (晚霞), never floating around the moon
	let afterglow = atmo.sky_sun_dir.w;
	let rose_belt = exp(up * -4.2) * (azim_raw * 0.55 + 0.45);
	col = mix(col, atmo.rose_color.rgb, clamp(rose_belt * afterglow * 0.62, 0.0, 0.65));
	let horizon_belt = exp(up * -9.5) * (azim_glow * 0.68 + 0.32);
	col = mix(col, atmo.glow_color.rgb, clamp(horizon_belt * afterglow, 0.0, 0.92));
	let gold_core = exp(up * -15.0) * pow(azim_raw, 2.2);
	col = mix(col, atmo.fire_gold.rgb, clamp(gold_core * afterglow * 0.75, 0.0, 0.72));

	// Sun disc & solar corona (only when sun is up / near horizon)
	let cloud_cover = atmo.cloud_tint.w;
	let sun_elev = clamp(sun_norm.y * 4.5 + 0.38, 0.0, 1.0);
	let sun_clear = 1.0 - smoothstep(0.72, 0.98, cloud_cover);
	let sun_term = (pow(sun_dot, 1600.0) * 14.0 * sun_clear + pow(sun_dot, 14.0) * 0.42 + pow(sun_dot, 3.8) * 0.12) * atmo.sun_dir.w;
	col = col + atmo.sun_color.rgb * (sun_term * sun_elev);

	// Twinkling stars at night
	let anime_mode = atmo.hemi_ground.w > 0.5;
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
	if (moon_vis > 0.01 && up > 0.0) {
		let moon_norm = normalize(atmo.moon_dir.xyz);
		let moon_dist = length(rd - moon_norm);
		let moon_clear = 1.0 - smoothstep(0.55, 0.96, cloud_cover);
		let moon_disc = 1.0 - smoothstep(0.0040, 0.0052, moon_dist);
		let moon_halo = exp(moon_dist * -18.0) * 0.075 + exp(moon_dist * -4.5) * 0.018;
		col = col + vec3<f32>(0.88, 0.92, 0.98) * ((moon_disc * 1.05 + moon_halo) * moon_clear * moon_vis);
	}

	// Two-layer procedural FBM clouds (3-tone hand-painted poster-color cumulus & stratus in 80s anime mode)
	var cloud_coverage: f32 = 0.0;
	let fire_strength = atmo.fire_gold.w;
	let cloud_darkness = atmo.fire_color.w;
	if (up > 0.010 && cloud_cover > 0.02) {
		if (anime_mode) {
			// Poster-color 1980s OVA Sky Palette: vibrant cobalt-cerulean summer sky by day,
			// rich ultramarine-violet -> rose-magenta -> apricot-gold at sunset/blue hour, deep indigo at night!
			// Use continuous 3D sky ray coordinates (rd.x, up, rd.z) instead of atan2() so there is zero 360-degree seam!
			let brush_grain = sky_noise3(vec3<f32>(rd.x * 20.0 + up * 6.0, up * 18.0, rd.z * 20.0 - up * 6.0)) - 0.5;
			let night_sky_t = clamp(atmo.fog_color.w / 1.25, 0.0, 1.0);
			let day_sky_w = clamp(1.0 - night_sky_t - afterglow * 0.72, 0.0, 1.0);

			let ova_day_zen = vec3<f32>(0.026, 0.155, 0.640);
			let ova_day_mid = vec3<f32>(0.075, 0.360, 0.880);
			let ova_day_hor = vec3<f32>(0.340, 0.680, 0.980);
			var ova_day = mix(ova_day_hor, ova_day_mid, smoothstep(0.0, 0.32, h_curve));
			ova_day = mix(ova_day, ova_day_zen, smoothstep(0.24, 0.90, h_curve));
			col = mix(col, ova_day, day_sky_w * (1.0 - cloud_darkness * 0.75) * 0.82);

			// Dusk / Blue-Hour / Night cobalt-violet enrichment
			let dusk_violet = mix(vec3<f32>(0.18, 0.10, 0.42), vec3<f32>(0.03, 0.06, 0.20), smoothstep(0.15, 0.85, h_curve));
			col = col + dusk_violet * (afterglow * 0.34 + night_sky_t * 0.22);
			col = col * (1.0 + brush_grain * 0.030);

			// Towering 3-Tone Hand-Painted Gouache Cumulus (積乱雲) + 2-Tone Horizontal Stratus Ribbons
			// Evaluated in 3D ellipsoid dome space (rd.x, up, rd.z): 100% seamless across all 360 degrees & zenith!
			let wind_drift = vec3<f32>(atmo.hemi_sky.w * 0.0028, atmo.hemi_sky.w * 0.0008, atmo.hemi_sky.w * 0.0016);
			let dome_p = vec3<f32>(rd.x * 1.85, up * 3.2, rd.z * 1.85) + wind_drift;
			let dome_macro = sky_fbm3(dome_p * vec3<f32>(1.15, 1.05, 1.15) + vec3<f32>(4.1, 1.7, 2.9));
			let dome_puff = sky_fbm3(dome_p * vec3<f32>(2.85, 2.40, 2.85) + vec3<f32>(9.3, -2.4, 6.1));
			let height_env = smoothstep(0.008, 0.055, up) * (1.0 - smoothstep(0.16, 0.48, up) * 0.72);
			let shape = (dome_macro * 0.68 + dome_puff * 0.32) * (0.62 + 0.56 * height_env);
			let c_thresh = mix(0.455, 0.340, cloud_cover);

			// Crisp gouache brush silhouette instead of blurry Perlin fog
			let sil = smoothstep(c_thresh, c_thresh + 0.024, shape) * smoothstep(0.008, 0.045, up);
			cloud_coverage = sil;

			// 3 discrete gouache paint tones: bright cream-white/gold sunlit top, periwinkle mid, cerulean-violet base
			let light_bias = (dome_puff - 0.45) * 0.22 + up * 0.34 + sun_dot * 0.14;
			let top_light = smoothstep(c_thresh + 0.015, c_thresh + 0.065, shape + light_bias);
			let under_shade = 1.0 - smoothstep(c_thresh + 0.030, c_thresh + 0.105, shape + up * 0.22);

			let c_lit_day = mix(vec3<f32>(1.10, 1.07, 1.02), atmo.fire_gold.rgb * 1.24 + vec3<f32>(0.18, 0.08, 0.02), fire_strength);
			let c_mid_day = mix(vec3<f32>(0.68, 0.80, 0.98), mix(atmo.fire_color.rgb, atmo.rose_color.rgb, 0.48), fire_strength);
			let c_shd_day = mix(vec3<f32>(0.32, 0.49, 0.84), vec3<f32>(0.26, 0.20, 0.54), fire_strength);

			let c_lit = mix(c_lit_day, vec3<f32>(0.22, 0.30, 0.56), night_sky_t * 0.86);
			let c_mid = mix(c_mid_day, vec3<f32>(0.12, 0.18, 0.40), night_sky_t * 0.88);
			let c_shd = mix(c_shd_day, vec3<f32>(0.06, 0.10, 0.26), night_sky_t * 0.90);

			let tone_mid_lit = mix(c_mid, c_lit, smoothstep(0.38, 0.54, top_light));
			let gouache_cloud = mix(tone_mid_lit, c_shd, smoothstep(0.46, 0.62, under_shade));
			let overcast_cloud = mix(gouache_cloud, vec3<f32>(0.20, 0.25, 0.40), cloud_darkness * 0.74);
			col = mix(col, overcast_cloud, sil * 0.96);

			// Low horizontal 2-tone stratus ribbons near the horizon (すじ雲), also seamless in 3D
			let strat_p = vec3<f32>(rd.x * 4.2 + wind_drift.x * 1.4, up * 34.0, rd.z * 4.2 + wind_drift.z * 1.4) + vec3<f32>(1.4, 3.2, 2.7);
			let strat_n = sky_fbm3(strat_p);
			let strat_band = smoothstep(0.55, 0.585, strat_n) * smoothstep(0.012, 0.042, up) * (1.0 - smoothstep(0.12, 0.24, up));
			let strat_col = mix(c_mid, c_lit, smoothstep(0.48, 0.62, strat_n + sun_dot * 0.15));
			col = mix(col, strat_col, strat_band * (1.0 - sil) * 0.82);
		} else {
			let wind_drift = vec2<f32>(u_time * 0.006, u_time * 0.0024);
			let uv = (rd.xz / (up + 0.18)) * 0.46 + vec2<f32>(7.3, 2.1) + wind_drift;
			let streak = sky_fbm(uv * vec2<f32>(0.55, 2.45));
			let wisps = sky_fbm(uv * vec2<f32>(1.4, 3.8) + vec2<f32>(3.1, -1.7));
			let pattern = streak * 0.68 + wisps * 0.32;
			let threshold = mix(0.60, 0.44, cloud_cover);
			let coverage = smoothstep(threshold, threshold + 0.16, pattern) * smoothstep(0.012, 0.10, up);
			cloud_coverage = coverage;
			let density = clamp((pattern - threshold) / 0.22, 0.0, 1.0);
			let rim = pow(sun_dot, 3.5) * (1.0 - density * 0.55) * sun_elev;
			let day_cloud = atmo.cloud_tint.rgb * (density * 0.14 + 0.88) + atmo.glow_color.rgb * (rim * 0.45);
			let fire_t = clamp((1.0 - density * 0.65) * 0.75 + pow(azim_raw, 1.8) * 0.45, 0.0, 1.0);
			let fire_ribbon = mix(atmo.fire_color.rgb, atmo.fire_gold.rgb, fire_t) + atmo.fire_gold.rgb * (rim * 0.85);
			let lit_cloud = mix(day_cloud, fire_ribbon, fire_strength);
			let dark_cloud = mix(atmo.sky_mid.rgb * 0.58, vec3<f32>(0.16, 0.20, 0.28), 0.58);
			let cloud = mix(lit_cloud, dark_cloud, cloud_darkness);
			col = mix(col, cloud, coverage * mix(0.72, 0.90, cloud_cover));

			if (fire_strength > 0.05) {
				let fg_uv = (rd.xz / (up + 0.14)) * 0.34 + vec2<f32>(-4.2, 5.8) + wind_drift * 1.35;
				let fg_noise = sky_fbm(fg_uv * vec2<f32>(0.75, 1.65));
				let fg_mask = smoothstep(0.57, 0.69, fg_noise) * smoothstep(0.015, 0.08, up) * (1.0 - smoothstep(0.32, 0.62, up));
				let fg_rim = smoothstep(0.56, 0.62, fg_noise) * (1.0 - smoothstep(0.62, 0.70, fg_noise));
				let fg_col = mix(atmo.cloud_shadow.rgb, atmo.fire_color.rgb, fg_rim * 0.55);
				col = mix(col, fg_col, fg_mask * fire_strength * 0.82);
			}
		}
	}

	// Radial Tyndall crepuscular sunbeams (丁达尔光束)
	let tyndall = atmo.cloud_shadow.w;
	if (tyndall > 0.02 && sun_dot > 0.12) {
		let sun_right = vec3<f32>(-sun_xz.y, 0.0, sun_xz.x);
		let sun_up = vec3<f32>(-sun_xz.x * sun_norm.y, sun_len, -sun_xz.y * sun_norm.y);
		let rel = rd - sun_norm * sun_dot;
		let rel2 = vec2<f32>(dot(rel, sun_right), dot(rel, sun_up));
		let ray_unit = rel2 / (length(rel2) + 0.001);
		let ray_n = sky_noise(ray_unit * 4.8 + vec2<f32>(1.3, 2.7)) * 0.55 + sky_noise(ray_unit * 11.5 + vec2<f32>(5.1, -3.2)) * 0.45;
		let shafts = pow(clamp(ray_n, 0.0, 1.0), 2.1) * pow(sun_dot, 2.6) * (1.0 - cloud_coverage * 0.42) * smoothstep(0.0, 0.16, up + 0.04);
		col = col + atmo.sun_color.rgb * (shafts * tyndall * 0.58);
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
	mod, err := gpu.CompileWGSL(proceduralSkyDomeWGSL)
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
		DepthStencil: &gpu.DepthStencilState{
			Format:       depthFmt,
			DepthWrite:   false,
			DepthCompare: gpu.CompareAlways,
		},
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
