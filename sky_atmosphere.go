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

// AtmosphereUniformSize is the byte size of the [AtmosphereUniform] GPU block (12 vec4<f32> = 192 bytes).
const AtmosphereUniformSize = 192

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
	Zenith        math3d.Vec3
	MidSky        math3d.Vec3
	Horizon       math3d.Vec3
	GlowColor     math3d.Vec3
	SunColor      math3d.Vec3
	HemiSky       math3d.Vec3
	HemiGround    math3d.Vec3
	FogColor      math3d.Vec3
	HemiIntensity float32
	EnvIntensity  float32
	GlowStrength  float32
	SunDir        math3d.Vec3 // unit vector pointing toward the sun (or moon at night)
	SunIntensity  float32
	SunDisc       float32
	NightGlow     float32
	Exposure      float64
}

// DefaultAtmospherePresets returns five curated times of day (Dawn, Day, Sunset, Blue Hour, Night).
func DefaultAtmospherePresets() []AtmospherePreset {
	return []AtmospherePreset{
		{ID: "dawn", Label: "Dawn", Hour: 6.15},
		{ID: "day", Label: "Day", Hour: 13.5},
		{ID: "dusk", Label: "Sunset", Hour: 17.5},
		{ID: "blue", Label: "Blue Hour", Hour: 18.75},
		{ID: "night", Label: "Night", Hour: 22.5},
	}
}

// DefaultAtmosphereKeyframes returns balanced outdoor 24-hour sky/lighting keyframes.
func DefaultAtmosphereKeyframes() []AtmosphereKeyframe {
	return []AtmosphereKeyframe{
		{
			Hour: 0.0, Zenith: "0a1836", MidSky: "152b56", Horizon: "243f70",
			GlowColor: "365894", SunColor: "a8c6f8", HemiSky: "4668a6", HemiGround: "222838",
			HemiIntensity: 0.62, FogColor: "1b2f54", Exposure: 1.15, EnvIntensity: 0.58, GlowStrength: 0.12,
		},
		{
			Hour: 4.75, Zenith: "0e1d44", MidSky: "243568", Horizon: "4e4872",
			GlowColor: "c9686b", SunColor: "ff9668", HemiSky: "485888", HemiGround: "242634",
			HemiIntensity: 0.58, FogColor: "2c3658", Exposure: 1.10, EnvIntensity: 0.54, GlowStrength: 0.30,
		},
		{
			Hour: 6.15, Zenith: "162c72", MidSky: "9c4b7a", Horizon: "ff9254",
			GlowColor: "ffb56b", SunColor: "ff9d52", HemiSky: "e89d8c", HemiGround: "3b2e2c",
			HemiIntensity: 0.52, FogColor: "df9472", Exposure: 0.98, EnvIntensity: 0.58, GlowStrength: 1.0,
		},
		{
			Hour: 8.25, Zenith: "093e9c", MidSky: "1e6fe0", Horizon: "85c6f8",
			GlowColor: "ffe8bd", SunColor: "ffe7bf", HemiSky: "7ab8ff", HemiGround: "33302c",
			HemiIntensity: 0.50, FogColor: "8ec4f2", Exposure: 0.92, EnvIntensity: 0.54, GlowStrength: 0.55,
		},
		{
			Hour: 11.5, Zenith: "06358f", MidSky: "1664d9", Horizon: "72baf7",
			GlowColor: "fff2d6", SunColor: "fff2da", HemiSky: "72b3ff", HemiGround: "2f2c29",
			HemiIntensity: 0.48, FogColor: "86bef0", Exposure: 0.88, EnvIntensity: 0.52, GlowStrength: 0.45,
		},
		{
			Hour: 13.5, Zenith: "06348c", MidSky: "1562d6", Horizon: "74bcf7",
			GlowColor: "fff0d2", SunColor: "fff0d4", HemiSky: "70b2ff", HemiGround: "2e2b28",
			HemiIntensity: 0.48, FogColor: "84bcf0", Exposure: 0.88, EnvIntensity: 0.52, GlowStrength: 0.50,
		},
		{
			Hour: 16.0, Zenith: "0d3c94", MidSky: "2c6ec9", Horizon: "aac9e8",
			GlowColor: "ffd18c", SunColor: "ffd99e", HemiSky: "8bb8f0", HemiGround: "36302b",
			HemiIntensity: 0.50, FogColor: "a8bfd9", Exposure: 0.92, EnvIntensity: 0.55, GlowStrength: 0.72,
		},
		{
			Hour: 17.5, Zenith: "162566", MidSky: "c8443c", Horizon: "ff9636",
			GlowColor: "ffb84d", SunColor: "ff782e", HemiSky: "d97e6a", HemiGround: "332420",
			HemiIntensity: 0.52, FogColor: "d97d54", Exposure: 1.02, EnvIntensity: 0.62, GlowStrength: 1.10,
		},
		{
			Hour: 18.75, Zenith: "071b56", MidSky: "1444a6", Horizon: "3c76cf",
			GlowColor: "4a7cd6", SunColor: "7aa8f5", HemiSky: "588cf0", HemiGround: "252c44",
			HemiIntensity: 0.68, FogColor: "294d8f", Exposure: 1.12, EnvIntensity: 0.72, GlowStrength: 0.08,
		},
		{
			Hour: 20.1, Zenith: "0a1836", MidSky: "152b56", Horizon: "243f70",
			GlowColor: "365894", SunColor: "a8c6f8", HemiSky: "4668a6", HemiGround: "222838",
			HemiIntensity: 0.62, FogColor: "1b2f54", Exposure: 1.15, EnvIntensity: 0.58, GlowStrength: 0.14,
		},
		{
			Hour: 24.0, Zenith: "0a1836", MidSky: "152b56", Horizon: "243f70",
			GlowColor: "365894", SunColor: "a8c6f8", HemiSky: "4668a6", HemiGround: "222838",
			HemiIntensity: 0.62, FogColor: "1b2f54", Exposure: 1.15, EnvIntensity: 0.58, GlowStrength: 0.12,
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
	dayT := (h - 6.0) / 12.0
	elevDeg := math.Sin(dayT*math.Pi) * 56.0
	azimDeg := 85.0 - dayT*205.0

	var sunDir math3d.Vec3
	var sunIntensity float32
	var sunDisc float32

	if elevDeg > -4.0 {
		clampedElev := math.Max(elevDeg, 3.0)
		el := clampedElev * math.Pi / 180.0
		az := azimDeg * math.Pi / 180.0
		sunDir = math3d.Vec3{
			X: float32(math.Cos(el) * math.Sin(az)),
			Y: float32(math.Sin(el)),
			Z: float32(-math.Cos(el) * math.Cos(az)),
		}.Norm()
		dayFade := atmoSmoothstep(-3.5, 4.0, elevDeg)
		highBoost := atmoSmoothstep(4.0, 35.0, elevDeg)
		sunIntensity = float32(0.55 + 1.55*dayFade + 1.05*highBoost)
		sunDisc = float32(atmoSmoothstep(-2.0, 2.0, elevDeg))
	} else {
		// Cool moonlight/twilight directional fill at night without a synthetic sky disc.
		el := 34.0 * math.Pi / 180.0
		az := 32.0 * math.Pi / 180.0
		sunDir = math3d.Vec3{
			X: float32(math.Cos(el) * math.Sin(az)),
			Y: float32(math.Sin(el)),
			Z: float32(-math.Cos(el) * math.Cos(az)),
		}.Norm()
		sunIntensity = 0.48
		sunDisc = 0.0
	}

	var nightGlow float64
	if h < 7.0 {
		nightGlow = 1.0 - atmoSmoothstep(5.4, 6.9, h)
	} else {
		nightGlow = atmoSmoothstep(16.5, 18.5, h)
	}
	// Completely turn off emissive building windows, lanterns, and streetlamps in bright daylight.
	scaledNightGlow := float32(nightGlow * 1.25)

	return AtmosphereState{
		Zenith:        lerpHex(k0.Zenith, k1.Zenith),
		MidSky:        lerpHex(k0.MidSky, k1.MidSky),
		Horizon:       lerpHex(k0.Horizon, k1.Horizon),
		GlowColor:     lerpHex(k0.GlowColor, k1.GlowColor),
		SunColor:      lerpHex(k0.SunColor, k1.SunColor),
		HemiSky:       lerpHex(k0.HemiSky, k1.HemiSky),
		HemiGround:    lerpHex(k0.HemiGround, k1.HemiGround),
		FogColor:      lerpHex(k0.FogColor, k1.FogColor),
		HemiIntensity: k0.HemiIntensity + (k1.HemiIntensity-k0.HemiIntensity)*t,
		EnvIntensity:  k0.EnvIntensity + (k1.EnvIntensity-k0.EnvIntensity)*t,
		GlowStrength:  k0.GlowStrength + (k1.GlowStrength-k0.GlowStrength)*t,
		SunDir:        sunDir,
		SunIntensity:  sunIntensity,
		SunDisc:       sunDisc,
		NightGlow:     scaledNightGlow,
		Exposure:      k0.Exposure + (k1.Exposure-k0.Exposure)*t64,
	}
}

// EncodeAtmosphereUniform packs an [AtmosphereState], fog range, exposure, and camera basis
// into a 192-byte GPU uniform block matching [AtmosphereWGSLAt] and [SkyDomePipeline].
func EncodeAtmosphereUniform(dst []byte, state AtmosphereState, cam scene3d.Camera, aspect, fogNear, fogFar, exposure float32, fogEnabled bool) []byte {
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

	vals := [48]float32{
		state.FogColor.X, state.FogColor.Y, state.FogColor.Z, state.NightGlow,
		fogNear, fogFar, exposure, fogFlag,
		state.Zenith.X, state.Zenith.Y, state.Zenith.Z, state.EnvIntensity,
		state.MidSky.X, state.MidSky.Y, state.MidSky.Z, state.HemiIntensity,
		state.Horizon.X, state.Horizon.Y, state.Horizon.Z, 0,
		state.GlowColor.X, state.GlowColor.Y, state.GlowColor.Z, state.GlowStrength,
		state.HemiSky.X, state.HemiSky.Y, state.HemiSky.Z, 0,
		state.HemiGround.X, state.HemiGround.Y, state.HemiGround.Z, 0,
		state.SunDir.X, state.SunDir.Y, state.SunDir.Z, state.SunDisc,
		camFwd.X, camFwd.Y, camFwd.Z, 0,
		skyRight.X, skyRight.Y, skyRight.Z, 0,
		skyUp.X, skyUp.Y, skyUp.Z, 0,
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
}
`

const atmosphereFunctionsWGSL = `
fn aces_tonemap(x: vec3<f32>) -> vec3<f32> {
	let a = 2.51;
	let b = 0.03;
	let c = 2.43;
	let d = 0.59;
	let e = 0.14;
	return clamp((x * (a * x + b)) / (x * (c * x + d) + e), vec3<f32>(0.0, 0.0, 0.0), vec3<f32>(1.0, 1.0, 1.0));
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
	col = col + atmo.glow_color.rgb * (mie_wide + mie_tight);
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
	let diff_ibl = hemi_col * base_color * kd * atmo.sky_mid.w;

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
	let sun_d = normalize(atmo.sun_dir.xyz);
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

@fragment
fn fs_sky(in: SkyOut) -> @location(0) vec4<f32> {
	let rd = normalize(atmo.cam_fwd.xyz + atmo.cam_right.xyz * in.ndc.x + atmo.cam_up.xyz * in.ndc.y);
	let y = rd.y;
	var col: vec3<f32>;
	if (y >= 0.0) {
		let t_mid = smoothstep(0.0, 0.22, y);
		let t_zen = smoothstep(0.16, 0.78, y);
		col = mix(atmo.sky_horizon.rgb, atmo.sky_mid.rgb, t_mid);
		col = mix(col, atmo.sky_zenith.rgb, t_zen);
	} else {
		let t_gnd = smoothstep(0.0, 0.35, -y);
		col = mix(atmo.sky_horizon.rgb, atmo.fog_color.rgb * 0.75, t_gnd);
	}

	let sun_d = normalize(atmo.sun_dir.xyz);
	let cos_s = max(dot(rd, sun_d), 0.0);
	let horizon_band = exp(-abs(y) * 5.5);
	let wide_glow = pow(cos_s, 3.5) * (0.25 + 0.65 * horizon_band) * atmo.glow_color.w;
	let tight_glow = pow(cos_s, 48.0) * 1.1 * atmo.glow_color.w;
	let disc = smoothstep(0.9991, 0.9997, cos_s) * 4.5 * atmo.sun_dir.w;
	col = col + atmo.glow_color.rgb * (wide_glow + tight_glow) + vec3<f32>(1.0, 0.96, 0.88) * disc;

	let mapped = aces_tonemap(col * max(atmo.params.z * 0.92, 0.55));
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

// SkyDome owns the GPU uniform buffer and fullscreen pipeline for a 3D procedural atmosphere sky dome.
// Its [Buffer] can also be bound into scene shaders via [AtmosphereWGSLAt].
type SkyDome struct {
	buf     *gpu.Buffer
	layout  *gpu.BindGroupLayout
	bg      *gpu.BindGroup
	pipe    *gpu.Pipeline
	scratch [AtmosphereUniformSize]byte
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
	return &SkyDome{buf: buf, layout: layout, bg: bg, pipe: pipe}, nil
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
func (s *SkyDome) Update(dev *gpu.Device, state AtmosphereState, cam scene3d.Camera, aspect, fogNear, fogFar, exposure float32, fogEnabled bool) {
	if s == nil || dev == nil || !s.buf.Valid() {
		return
	}
	data := EncodeAtmosphereUniform(s.scratch[:], state, cam, aspect, fogNear, fogFar, exposure, fogEnabled)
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
