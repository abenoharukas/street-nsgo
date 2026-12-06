package main

import (
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"math"
	"sort"
	"strings"

	"github.com/nsgo-dev/game/pkg/math3d"
	"github.com/nsgo-dev/game/pkg/render3d"
	"github.com/nsgo-dev/game/pkg/scene3d"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/gpu"
)

const (
	baseColorGroup = render3d.PBRDrawGroup + 1
)

const streetShaderCommonWGSL = render3d.CameraWGSL + render3d.LightWGSL + `
struct PBRDrawUniform {
	model: mat4x4<f32>,
	normal_matrix: mat4x4<f32>,
	base_color: vec4<f32>,
	pbr_params: vec4<f32>,
	emissive: vec4<f32>,
	visibility: vec4<u32>,
}

struct StreetEnvUniform {
	fog_color: vec4<f32>,    // rgb = fog color, w = night_glow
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

@group(2) @binding(0) var<uniform> pbr_draw: PBRDrawUniform;
@group(3) @binding(0) var base_tex: texture_2d<f32>;
@group(3) @binding(1) var base_samp: sampler;
@group(3) @binding(2) var<uniform> env: StreetEnvUniform;
@group(3) @binding(3) var emissive_tex: texture_2d<f32>;

struct VertexIn {
	@location(0) pos: vec3<f32>,
	@location(1) normal: vec3<f32>,
	@location(2) uv: vec2<f32>,
}

struct VertexOut {
	@builtin(position) clip: vec4<f32>,
	@location(0) world_pos: vec3<f32>,
	@location(1) world_normal: vec3<f32>,
	@location(2) uv: vec2<f32>,
}

@vertex
fn vs_main(in: VertexIn) -> VertexOut {
	var out: VertexOut;
	let world = pbr_draw.model * vec4<f32>(in.pos, 1.0);
	out.clip = camera.view_proj * world;
	out.world_pos = world.xyz;
	out.world_normal = (pbr_draw.normal_matrix * vec4<f32>(in.normal, 0.0)).xyz;
	out.uv = in.uv;
	return out;
}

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
		col = mix(env.sky_horizon.rgb, env.sky_mid.rgb, t_mid);
		col = mix(col, env.sky_zenith.rgb, t_zen);
	} else {
		let t_gnd = smoothstep(0.0, 0.45, -y);
		col = mix(env.sky_horizon.rgb * 0.72, env.hemi_ground.rgb * 0.6, t_gnd);
	}
	let sun_d = normalize(env.sun_dir.xyz);
	let cos_s = max(dot(d, sun_d), 0.0);
	let horizon_band = exp(-abs(y) * 5.0);
	let mie_wide = pow(cos_s, 4.0) * (0.28 + 0.55 * horizon_band) * env.glow_color.w;
	let mie_tight = pow(cos_s, 36.0) * 0.65 * env.glow_color.w;
	col = col + env.glow_color.rgb * (mie_wide + mie_tight);
	return col;
}

fn eval_env_ibl(n_in: vec3<f32>, v: vec3<f32>, base_color: vec3<f32>, metallic: f32, roughness: f32) -> vec3<f32> {
	let n = normalize(n_in);
	let m = clamp(metallic, 0.0, 1.0);
	let r = clamp(roughness, 0.06, 1.0);
	let ndotv = max(dot(n, v), 0.001);

	// Hemisphere sky/ground diffuse bounce with subtle upward-facing AO contrast.
	let hemi_t = clamp(n.y * 0.5 + 0.5, 0.0, 1.0);
	let hemi_col = mix(env.hemi_ground.rgb, env.hemi_sky.rgb, hemi_t);
	let kd = (1.0 - m) * (0.72 + 0.28 * hemi_t);
	let diff_ibl = hemi_col * base_color * kd * env.sky_mid.w;

	// Procedural sky-dome specular reflection + sun lobe.
	let refl = reflect(-v, n);
	let f0 = mix(vec3<f32>(0.04, 0.04, 0.04), base_color, m);
	let one_minus_v = clamp(1.0 - ndotv, 0.0, 1.0);
	let fresnel_pow = one_minus_v * one_minus_v * one_minus_v * one_minus_v * one_minus_v;
	let max_f = max(vec3<f32>(1.0 - r, 1.0 - r, 1.0 - r), f0);
	let fresnel = f0 + (max_f - f0) * fresnel_pow;
	let sky_refl = mix(sample_sky_dir(refl), hemi_col, r * r * 0.72);
	let spec_ibl = sky_refl * fresnel * env.sky_zenith.w * (1.0 - r * 0.55);

	return diff_ibl + spec_ibl;
}

fn apply_aerial_fog(lit: vec3<f32>, dist: f32, view_dir: vec3<f32>) -> vec3<f32> {
	if (env.params.w <= 0.5) {
		return lit;
	}
	let fog_t = clamp((dist - env.params.x) / max(env.params.y - env.params.x, 1.0), 0.0, 0.86);
	let ray = -view_dir;
	let sun_d = normalize(env.sun_dir.xyz);
	let scatter = pow(max(dot(ray, sun_d), 0.0), 5.0) * 0.45 * env.glow_color.w;
	let fog_col = env.fog_color.rgb + env.glow_color.rgb * scatter;
	return mix(lit, fog_col, fog_t);
}
`

const streetShaderWGSL = streetShaderCommonWGSL + `
@fragment
fn fs_main(in: VertexOut) -> @location(0) vec4<f32> {
	let texel = textureSample(base_tex, base_samp, in.uv);
	if (texel.a < 0.45) {
		discard;
	}
	let em_texel = textureSample(emissive_tex, base_samp, in.uv);
	let base_color = pbr_draw.base_color.rgb * texel.rgb;
	let to_eye = camera.eye.xyz - in.world_pos * camera.eye.w;
	let dist = length(to_eye);
	let view_dir = select(vec3<f32>(0.0, 0.0, 1.0), to_eye / dist, dist > 0.0001);

	var lit = shade_pbr(
		in.world_pos,
		in.world_normal,
		view_dir,
		base_color,
		pbr_draw.pbr_params.x,
		pbr_draw.pbr_params.y,
	) + eval_env_ibl(
		in.world_normal,
		view_dir,
		base_color,
		pbr_draw.pbr_params.x,
		pbr_draw.pbr_params.y,
	) + pbr_draw.emissive.rgb * em_texel.rgb * env.fog_color.w;

	lit = apply_aerial_fog(lit, dist, view_dir);

	let mapped = aces_tonemap(lit * env.params.z);
	return vec4<f32>(linear_to_srgb(mapped), 1.0);
}
`

// streetAlphaShaderWGSL renders standard alpha-blended PBR surfaces (e.g. curtain wall glass).
const streetAlphaShaderWGSL = streetShaderCommonWGSL + `
@fragment
fn fs_alpha(in: VertexOut) -> @location(0) vec4<f32> {
	let texel = textureSample(base_tex, base_samp, in.uv);
	let alpha = clamp(pbr_draw.base_color.a * texel.a, 0.0, 1.0);
	if (alpha <= 0.005) {
		discard;
	}
	let em_texel = textureSample(emissive_tex, base_samp, in.uv);
	let base_color = pbr_draw.base_color.rgb * texel.rgb;
	let to_eye = camera.eye.xyz - in.world_pos * camera.eye.w;
	let dist = length(to_eye);
	let view_dir = select(vec3<f32>(0.0, 0.0, 1.0), to_eye / dist, dist > 0.0001);

	var lit = shade_pbr(
		in.world_pos,
		in.world_normal,
		view_dir,
		base_color,
		pbr_draw.pbr_params.x,
		pbr_draw.pbr_params.y,
	) + eval_env_ibl(
		in.world_normal,
		view_dir,
		base_color,
		pbr_draw.pbr_params.x,
		pbr_draw.pbr_params.y,
	) + pbr_draw.emissive.rgb * em_texel.rgb * env.fog_color.w;

	lit = apply_aerial_fog(lit, dist, view_dir);

	let mapped = aces_tonemap(lit * env.params.z);
	return vec4<f32>(linear_to_srgb(mapped), alpha);
}
`

// streetBlendShaderWGSL is compiled as a separate ShaderModule because NSGo's shaderir
// binds a single fragment entry point per module.
const streetBlendShaderWGSL = streetShaderCommonWGSL + `
@fragment
fn fs_blend(in: VertexOut) -> @location(0) vec4<f32> {
	let radial_d = length(in.uv - vec2<f32>(0.5, 0.5)) * 2.0;
	if (radial_d >= 1.0) {
		discard;
	}
	let texel = textureSample(base_tex, base_samp, in.uv);
	if (texel.a <= 0.002) {
		discard;
	}
	let em_texel = textureSample(emissive_tex, base_samp, in.uv);
	let glow = pbr_draw.emissive.rgb * em_texel.rgb + pbr_draw.base_color.rgb * texel.rgb * 0.65;
	let mapped = aces_tonemap(glow * env.params.z * 0.65);

	let edge = clamp(1.0 - radial_d, 0.0, 1.0);
	let radial_falloff = edge * edge * (3.0 - 2.0 * edge);
	let night_scale = clamp((env.fog_color.w - 0.14) / 0.86, 0.0, 1.15);
	var falloff = texel.a * texel.a * radial_falloff * 0.55 * night_scale;
	if (falloff <= 0.002) {
		discard;
	}
	if (env.params.w > 0.5) {
		let dist = length(camera.eye.xyz - in.world_pos * camera.eye.w);
		let fog_t = clamp((dist - env.params.x) / max(env.params.y - env.params.x, 1.0), 0.0, 0.85);
		falloff = falloff * (1.0 - fog_t);
	}
	return vec4<f32>(linear_to_srgb(mapped), falloff);
}
`

const skyShaderWGSL = `
struct SkyUniform {
	fog_color: vec4<f32>,
	params: vec4<f32>,
	sky_zenith: vec4<f32>,
	sky_mid: vec4<f32>,
	sky_horizon: vec4<f32>,
	glow_color: vec4<f32>,
	hemi_sky: vec4<f32>,
	hemi_ground: vec4<f32>,
	sun_dir: vec4<f32>,
	cam_fwd: vec4<f32>,
	cam_right: vec4<f32>,
	cam_up: vec4<f32>,
}

@group(0) @binding(0) var<uniform> env: SkyUniform;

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

fn sky_aces(x: vec3<f32>) -> vec3<f32> {
	let a = 2.51;
	let b = 0.03;
	let c = 2.43;
	let d = 0.59;
	let e = 0.14;
	return clamp((x * (a * x + b)) / (x * (c * x + d) + e), vec3<f32>(0.0, 0.0, 0.0), vec3<f32>(1.0, 1.0, 1.0));
}

@fragment
fn fs_sky(in: SkyOut) -> @location(0) vec4<f32> {
	let rd = normalize(env.cam_fwd.xyz + env.cam_right.xyz * in.ndc.x + env.cam_up.xyz * in.ndc.y);
	let y = rd.y;
	var col: vec3<f32>;
	if (y >= 0.0) {
		let t_mid = smoothstep(0.0, 0.22, y);
		let t_zen = smoothstep(0.16, 0.78, y);
		col = mix(env.sky_horizon.rgb, env.sky_mid.rgb, t_mid);
		col = mix(col, env.sky_zenith.rgb, t_zen);
	} else {
		let t_gnd = smoothstep(0.0, 0.35, -y);
		col = mix(env.sky_horizon.rgb, env.fog_color.rgb * 0.75, t_gnd);
	}

	let sun_d = normalize(env.sun_dir.xyz);
	let cos_s = max(dot(rd, sun_d), 0.0);
	let horizon_band = exp(-abs(y) * 5.5);
	let wide_glow = pow(cos_s, 3.5) * (0.25 + 0.65 * horizon_band) * env.glow_color.w;
	let tight_glow = pow(cos_s, 48.0) * 1.1 * env.glow_color.w;
	let disc = smoothstep(0.9991, 0.9997, cos_s) * 4.5 * env.sun_dir.w;
	col = col + env.glow_color.rgb * (wide_glow + tight_glow) + vec3<f32>(1.0, 0.96, 0.88) * disc;

	let mapped = sky_aces(col * max(env.params.z * 0.92, 0.55));
	let srgb = pow(clamp(mapped, vec3<f32>(0.0), vec3<f32>(1.0)), vec3<f32>(1.0 / 2.2));
	return vec4<f32>(srgb, 1.0);
}
`

type uploadedPrimitive struct {
	mesh       *render3d.GPUMesh
	materialID int
	texGroup   *gpu.BindGroup
}

const (
	blendOpaque   uint8 = 0
	blendAlpha    uint8 = 1
	blendAdditive uint8 = 2
)

type gpuDrawable struct {
	mesh      *render3d.GPUMesh
	texGroup  *gpu.BindGroup
	draw      *render3d.PBRDrawBuffer
	worldMin  math3d.Vec3
	worldMax  math3d.Vec3
	blendKind uint8
}

type texPairKey struct {
	base int
	em   int
}

// Renderer manages NSGo render3d resources and progressive upload for the street scene.
type Renderer struct {
	cx  *core.Scope
	dev *gpu.Device

	camBuf     *render3d.CameraBuffer
	lights     *render3d.GPULightBuffer
	drawLayout *gpu.BindGroupLayout
	texLayout  *gpu.BindGroupLayout
	skyLayout  *gpu.BindGroupLayout
	skyBG      *gpu.BindGroup
	envBuf     *gpu.Buffer
	pipe       *gpu.Pipeline
	alphaPipe  *gpu.Pipeline
	blendPipe  *gpu.Pipeline
	skyPipe    *gpu.Pipeline

	sampler  *render3d.GPUSampler
	whiteTex *render3d.GPUTexture
	whiteBG  *gpu.BindGroup

	gpuTexs   []*render3d.GPUTexture
	pairBGs   map[texPairKey]*gpu.BindGroup
	meshes    [][]uploadedPrimitive
	drawables []gpuDrawable

	scene        *streetScene
	nextTex      int
	nextMesh     int
	nextDrawable int
	uploadDone   bool
	allPoints    []render3d.PointLight
	baseRig      render3d.LightRig
	skyColor     core.Color
	skyZenith    math3d.Vec3
	skyHorizon   math3d.Vec3
	fogColor     math3d.Vec3
	fogNear      float32
	fogFar       float32
	lastDrawn    int
	lastTotal    int
}

// SetupCore initializes the shared pipeline, camera, light, and fallback resources.
func (r *Renderer) SetupCore(cx *core.Scope, dev *gpu.Device) error {
	r.cx = cx
	r.dev = dev

	cb, err := render3d.NewCameraBuffer(cx, dev)
	if err != nil {
		return fmt.Errorf("camera buffer: %w", err)
	}
	r.camBuf = cb

	lb, err := render3d.NewLightBuffer(cx, dev, render3d.LightRig{
		Ambient: render3d.AmbientLight{Color: math3d.Vec3{X: 0.25, Y: 0.25, Z: 0.30}, Intensity: 1.0},
	}, render3d.LightBufferOptions{
		Label:    "street.lights",
		Retained: true,
	})
	if err != nil {
		return fmt.Errorf("light buffer: %w", err)
	}
	r.lights = lb

	r.drawLayout, err = dev.CreateBindGroupLayoutDesc(cx, gpu.BindGroupLayoutDesc{
		Label: "street.pbr_draw",
		Entries: []gpu.BindGroupLayoutEntry{{
			Binding:    0,
			Visibility: gpu.StageVertex | gpu.StageFragment,
			Type:       gpu.BindingUniform,
		}},
		Retained: true,
	})
	if err != nil {
		return fmt.Errorf("draw layout: %w", err)
	}

	const envUniformSize = 192
	r.envBuf, err = dev.CreateBuffer(cx, gpu.BufferDesc{
		Label:    "street.env_buf",
		Usage:    gpu.UsageUniform,
		Size:     envUniformSize,
		Retained: true,
	})
	if err != nil {
		return fmt.Errorf("env buffer: %w", err)
	}

	r.skyLayout, err = dev.CreateBindGroupLayoutDesc(cx, gpu.BindGroupLayoutDesc{
		Label: "street.sky_layout",
		Entries: []gpu.BindGroupLayoutEntry{
			{Binding: 0, Visibility: gpu.StageFragment, Type: gpu.BindingUniform},
		},
		Retained: true,
	})
	if err != nil {
		return fmt.Errorf("sky layout: %w", err)
	}
	r.skyBG, err = dev.CreateBindGroupDesc(cx, gpu.BindGroupDesc{
		Label:  "street.sky_bg",
		Layout: r.skyLayout,
		Entries: []gpu.BindGroupEntry{
			{Binding: 0, Buffer: r.envBuf, Size: envUniformSize},
		},
	})
	if err != nil {
		return fmt.Errorf("sky bind group: %w", err)
	}

	r.texLayout, err = dev.CreateBindGroupLayoutDesc(cx, gpu.BindGroupLayoutDesc{
		Label: "street.tex_env",
		Entries: []gpu.BindGroupLayoutEntry{
			{Binding: 0, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
			{Binding: 1, Visibility: gpu.StageFragment, Type: gpu.BindingSampler},
			{Binding: 2, Visibility: gpu.StageFragment, Type: gpu.BindingUniform},
			{Binding: 3, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
		},
		Retained: true,
	})
	if err != nil {
		return fmt.Errorf("texture layout: %w", err)
	}

	sOpts := render3d.SamplerLinearRepeat()
	sOpts.Label = "street.linear_repeat"
	sOpts.Retained = true
	r.sampler, err = render3d.NewGPUSampler(cx, dev, sOpts)
	if err != nil {
		return fmt.Errorf("sampler: %w", err)
	}

	white := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	white.SetNRGBA(0, 0, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	r.whiteTex, err = render3d.UploadTexture(cx, dev, white, render3d.TextureUpload{
		Label:    "street.white",
		SRGB:     true,
		Retained: true,
	})
	if err != nil {
		return fmt.Errorf("white texture: %w", err)
	}
	r.whiteBG, err = dev.CreateBindGroupDesc(cx, gpu.BindGroupDesc{
		Label:  "street.white_bg",
		Layout: r.texLayout,
		Entries: []gpu.BindGroupEntry{
			{Binding: 0, Texture: r.whiteTex.Texture()},
			{Binding: 1, Sampler: r.sampler.Sampler()},
			{Binding: 2, Buffer: r.envBuf, Size: 192},
			{Binding: 3, Texture: r.whiteTex.Texture()},
		},
	})
	if err != nil {
		return fmt.Errorf("white bind group: %w", err)
	}

	skyMod, err := gpu.CompileWGSL(skyShaderWGSL)
	if err != nil {
		return fmt.Errorf("compile sky wgsl: %w", err)
	}
	r.skyPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:    "street.sky",
		Layouts:  []*gpu.BindGroupLayout{r.skyLayout},
		Vertex:   gpu.ShaderStage{Module: skyMod, EntryPoint: "vs_sky"},
		Fragment: gpu.ShaderStage{Module: skyMod, EntryPoint: "fs_sky"},
		Primitive: gpu.PrimitiveState{
			Topology: gpu.TopologyTriangleList,
			CullMode: gpu.CullNone,
		},
		DepthStencil: &gpu.DepthStencilState{
			Format:       gpu.FormatDepth24Plus,
			DepthWrite:   false,
			DepthCompare: gpu.CompareAlways,
		},
		Targets: []gpu.ColorTargetState{{
			Format:    dev.SurfaceFormat(),
			WriteMask: gpu.ColorWriteAll,
		}},
	})
	if err != nil {
		return fmt.Errorf("create sky pipeline: %w", err)
	}

	mod, err := gpu.CompileWGSL(streetShaderWGSL)
	if err != nil {
		return fmt.Errorf("compile wgsl: %w", err)
	}
	alphaMod, err := gpu.CompileWGSL(streetAlphaShaderWGSL)
	if err != nil {
		return fmt.Errorf("compile alpha wgsl: %w", err)
	}
	blendMod, err := gpu.CompileWGSL(streetBlendShaderWGSL)
	if err != nil {
		return fmt.Errorf("compile blend wgsl: %w", err)
	}
	layouts := make([]*gpu.BindGroupLayout, baseColorGroup+1)
	layouts[render3d.CameraGroup] = r.camBuf.Layout()
	layouts[render3d.LightGroup] = r.lights.Layout()
	layouts[render3d.PBRDrawGroup] = r.drawLayout
	layouts[baseColorGroup] = r.texLayout

	r.pipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.lit_pbr",
		Layouts:       layouts,
		Vertex:        gpu.ShaderStage{Module: mod, EntryPoint: "vs_main"},
		Fragment:      gpu.ShaderStage{Module: mod, EntryPoint: "fs_main"},
		VertexBuffers: []gpu.VertexBufferLayout{render3d.MeshVertexLayout()},
		Primitive: gpu.PrimitiveState{
			Topology:  gpu.TopologyTriangleList,
			FrontFace: gpu.FrontCCW,
			CullMode:  gpu.CullNone,
		},
		DepthStencil: &gpu.DepthStencilState{
			Format:       gpu.FormatDepth24Plus,
			DepthWrite:   true,
			DepthCompare: gpu.CompareLess,
		},
		Targets: []gpu.ColorTargetState{{
			Format:    dev.SurfaceFormat(),
			WriteMask: gpu.ColorWriteAll,
		}},
	})
	if err != nil {
		return fmt.Errorf("create pipeline: %w", err)
	}
	r.alphaPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.alpha_pbr",
		Layouts:       layouts,
		Vertex:        gpu.ShaderStage{Module: alphaMod, EntryPoint: "vs_main"},
		Fragment:      gpu.ShaderStage{Module: alphaMod, EntryPoint: "fs_alpha"},
		VertexBuffers: []gpu.VertexBufferLayout{render3d.MeshVertexLayout()},
		Primitive: gpu.PrimitiveState{
			Topology:  gpu.TopologyTriangleList,
			FrontFace: gpu.FrontCCW,
			CullMode:  gpu.CullNone,
		},
		DepthStencil: &gpu.DepthStencilState{
			Format:       gpu.FormatDepth24Plus,
			DepthWrite:   false,
			DepthCompare: gpu.CompareLessEqual,
		},
		Targets: []gpu.ColorTargetState{{
			Format:    dev.SurfaceFormat(),
			Blend:     gpu.BlendAlpha(),
			WriteMask: gpu.ColorWriteAll,
		}},
	})
	if err != nil {
		return fmt.Errorf("create alpha pipeline: %w", err)
	}
	r.blendPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.blend_pbr",
		Layouts:       layouts,
		Vertex:        gpu.ShaderStage{Module: blendMod, EntryPoint: "vs_main"},
		Fragment:      gpu.ShaderStage{Module: blendMod, EntryPoint: "fs_blend"},
		VertexBuffers: []gpu.VertexBufferLayout{render3d.MeshVertexLayout()},
		Primitive: gpu.PrimitiveState{
			Topology:  gpu.TopologyTriangleList,
			FrontFace: gpu.FrontCCW,
			CullMode:  gpu.CullNone,
		},
		DepthStencil: &gpu.DepthStencilState{
			Format:       gpu.FormatDepth24Plus,
			DepthWrite:   false,
			DepthCompare: gpu.CompareLessEqual,
		},
		Targets: []gpu.ColorTargetState{{
			Format:    dev.SurfaceFormat(),
			Blend:     gpu.BlendAdditive(),
			WriteMask: gpu.ColorWriteAll,
		}},
	})
	if err != nil {
		return fmt.Errorf("create blend pipeline: %w", err)
	}
	r.skyColor = core.RGB(0x1e2b42)
	return nil
}

// AttachScene binds a parsed streetScene for progressive GPU upload.
func (r *Renderer) AttachScene(sc *streetScene) {
	r.scene = sc
	r.gpuTexs = make([]*render3d.GPUTexture, len(sc.Images))
	r.pairBGs = make(map[texPairKey]*gpu.BindGroup)
	r.meshes = make([][]uploadedPrimitive, len(sc.Meshes))
	r.drawables = nil
	r.nextTex = 0
	r.nextMesh = 0
	r.nextDrawable = 0
	r.uploadDone = false

	// Configure lights from playground-scene.json.
	cfg := sc.Config
	hemiSky := parseHexRGB(cfg.Hemisphere.Sky, math3d.Vec3{X: 0.4, Y: 0.35, Z: 0.3})
	hemiGnd := parseHexRGB(cfg.Hemisphere.Ground, math3d.Vec3{X: 0.1, Y: 0.08, Z: 0.07})
	ambientCol := hemiSky.Add(hemiGnd).Scale(0.5)

	dirPos := math3d.Vec3{X: cfg.Directional.Pos[0], Y: cfg.Directional.Pos[1], Z: cfg.Directional.Pos[2]}
	dirVec := dirPos.Scale(-1)
	if dirVec.LenSq() < 1e-6 {
		dirVec = math3d.Vec3{X: -0.4, Y: -0.6, Z: -0.5}
	}
	dirVec = dirVec.Norm()

	r.baseRig = render3d.LightRig{
		Ambient: render3d.AmbientLight{Color: ambientCol, Intensity: cfg.Hemisphere.Intensity},
		Directional: []render3d.DirectionalLight{{
			Direction: dirVec,
			Color:     parseHexRGB(cfg.Directional.Color, math3d.Vec3{X: 1, Y: 0.7, Z: 0.5}),
			Intensity: cfg.Directional.Intensity,
		}},
	}

	r.allPoints = make([]render3d.PointLight, 0, len(cfg.Points))
	for _, p := range cfg.Points {
		// Scale Three.js/ThreeRT point intensities for PBR shader range.
		intensity := p.Intensity * 0.12
		if intensity > 45 {
			intensity = 45
		}
		r.allPoints = append(r.allPoints, render3d.PointLight{
			Position:  math3d.Vec3{X: p.Pos[0], Y: p.Pos[1], Z: p.Pos[2]},
			Color:     parseHexRGB(p.Color, math3d.Vec3{X: 1, Y: 0.8, Z: 0.5}),
			Intensity: intensity,
			Range:     p.Distance,
		})
	}

	r.skyZenith = parseHexRGB(cfg.Sky.Zenith, math3d.Vec3{X: 0.08, Y: 0.14, Z: 0.28})
	r.skyHorizon = parseHexRGB(cfg.Sky.Horizon, math3d.Vec3{X: 0.55, Y: 0.28, Z: 0.15})
	skyMix := r.skyZenith.Scale(0.6).Add(r.skyHorizon.Scale(0.4))
	r.skyColor = core.RGB(
		(uint32(clamp01(float32(math.Pow(float64(skyMix.X), 1/2.2)))*255) << 16) |
			(uint32(clamp01(float32(math.Pow(float64(skyMix.Y), 1/2.2)))*255) << 8) |
			uint32(clamp01(float32(math.Pow(float64(skyMix.Z), 1/2.2)))*255),
	)
	r.fogColor = parseHexRGB(cfg.Fog.Color, math3d.Vec3{X: 0.45, Y: 0.25, Z: 0.18})
	r.fogNear = cfg.Fog.Near
	r.fogFar = cfg.Fog.Far
	if r.fogFar <= r.fogNear {
		r.fogNear = 180
		r.fogFar = 1400
	}
}

// StepUpload uploads a bounded batch of textures, meshes, and draw buffers per frame.
func (r *Renderer) StepUpload(budget int) (progress float64, done bool) {
	if r.scene == nil || r.dev == nil {
		return 0, false
	}
	if r.uploadDone {
		return 1, true
	}

	ops := 0
	for r.nextTex < len(r.scene.Images) && ops < budget {
		img := r.scene.Images[r.nextTex]
		if img != nil {
			tex, err := render3d.UploadTexture(r.cx, r.dev, img, render3d.TextureUpload{
				Label:    fmt.Sprintf("street.tex.%d", r.nextTex),
				SRGB:     true,
				Mipmaps:  true,
				Retained: true,
			})
			if err != nil {
				fmt.Printf("UploadTexture %d err: %v\n", r.nextTex, err)
			} else {
				r.gpuTexs[r.nextTex] = tex
			}
		}
		r.nextTex++
		ops++
	}

	for r.nextTex >= len(r.scene.Images) && r.nextMesh < len(r.scene.Meshes) && ops < budget {
		sm := &r.scene.Meshes[r.nextMesh]
		prims := make([]uploadedPrimitive, 0, len(sm.Primitives))
		for pi, p := range sm.Primitives {
			gm, err := render3d.UploadMesh(r.cx, r.dev, p.Mesh, render3d.MeshUpload{
				Label:    fmt.Sprintf("street.mesh.%d.%d", r.nextMesh, pi),
				Retained: true,
			})
			if err != nil {
				fmt.Printf("UploadMesh %d.%d (verts=%d idx=%d) err: %v\n", r.nextMesh, pi, len(p.Mesh.Positions), len(p.Mesh.Indices), err)
				continue
			}
			tg := r.whiteBG
			if p.MaterialID >= 0 && p.MaterialID < len(r.scene.Materials) {
				mat := r.scene.Materials[p.MaterialID]
				key := texPairKey{base: mat.BaseTexIdx, em: mat.EmissiveTexIdx}
				if key.base >= 0 || key.em >= 0 {
					if bg, ok := r.pairBGs[key]; ok {
						tg = bg
					} else {
						ensureTex := func(idx int) *gpu.Texture {
							if idx < 0 || idx >= len(r.gpuTexs) {
								return r.whiteTex.Texture()
							}
							if r.gpuTexs[idx] != nil && r.gpuTexs[idx].Texture().Valid() {
								return r.gpuTexs[idx].Texture()
							}
							if idx < len(r.scene.Images) && r.scene.Images[idx] != nil {
								if tex, err := render3d.UploadTexture(r.cx, r.dev, r.scene.Images[idx], render3d.TextureUpload{
									Label:    fmt.Sprintf("street.tex.%d", idx),
									SRGB:     true,
									Mipmaps:  true,
									Retained: true,
								}); err == nil {
									r.gpuTexs[idx] = tex
									return tex.Texture()
								}
							}
							return r.whiteTex.Texture()
						}
						baseT := ensureTex(key.base)
						emT := ensureTex(key.em)
						if bg, err := r.dev.CreateBindGroupDesc(r.cx, gpu.BindGroupDesc{
							Label:  fmt.Sprintf("street.pair_%d_%d", key.base, key.em),
							Layout: r.texLayout,
							Entries: []gpu.BindGroupEntry{
								{Binding: 0, Texture: baseT},
								{Binding: 1, Sampler: r.sampler.Sampler()},
								{Binding: 2, Buffer: r.envBuf, Size: 192},
								{Binding: 3, Texture: emT},
							},
						}); err != nil {
							fmt.Printf("CreateBindGroupDesc pair_%d_%d err: %v\n", key.base, key.em, err)
						} else {
							r.pairBGs[key] = bg
							tg = bg
						}
					}
				}
			}
			prims = append(prims, uploadedPrimitive{
				mesh:       gm,
				materialID: p.MaterialID,
				texGroup:   tg,
			})
		}
		r.meshes[r.nextMesh] = prims
		r.nextMesh++
		ops++
	}

	for r.nextMesh >= len(r.scene.Meshes) && r.nextDrawable < len(r.scene.Instances) && ops < budget {
		inst := r.scene.Instances[r.nextDrawable]
		prims := r.meshes[inst.MeshID]
		for _, up := range prims {
			mat := render3d.PBRMaterial{
				BaseColor: math3d.Vec3{X: 0.8, Y: 0.8, Z: 0.8},
				Alpha:     1,
				Roughness: 0.7,
			}
			blendKind := blendOpaque
			if up.materialID >= 0 && up.materialID < len(r.scene.Materials) {
				sm := r.scene.Materials[up.materialID]
				mat = sm.PBR
				if sm.AlphaMode == "BLEND" {
					nameLower := strings.ToLower(sm.Name)
					if strings.Contains(nameLower, "halo") || strings.Contains(nameLower, "glow") {
						blendKind = blendAdditive
					} else {
						blendKind = blendAlpha
					}
				}
			}
			db, err := render3d.NewPBRDrawBuffer(r.cx, r.dev, r.drawLayout, render3d.NewPBRDrawUniform(inst.World, mat), true)
			if err != nil {
				fmt.Printf("NewPBRDrawBuffer %d err: %v\n", r.nextDrawable, err)
				continue
			}
			r.drawables = append(r.drawables, gpuDrawable{
				mesh:      up.mesh,
				texGroup:  up.texGroup,
				draw:      db,
				worldMin:  inst.WorldMin,
				worldMax:  inst.WorldMax,
				blendKind: blendKind,
			})
		}
		r.nextDrawable++
		ops++
	}

	total := len(r.scene.Images) + len(r.scene.Meshes) + len(r.scene.Instances)
	cur := r.nextTex + r.nextMesh + r.nextDrawable
	if total == 0 || cur >= total {
		r.uploadDone = true
		fmt.Printf("Upload done: %d drawables, %d texs, %d meshes\n", len(r.drawables), len(r.gpuTexs), len(r.meshes))
		return 1, true
	}
	return float64(cur) / float64(total), false
}

// Draw renders the 3D sky dome and visible street drawables using frustum culling,
// 24-hour atmosphere lighting, and nearest-16 point lights.
func (r *Renderer) Draw(frame *gpu.Frame, cam scene3d.Camera, hour float64, exposure float32, fogEnabled bool) {
	if r.pipe == nil || !r.pipe.Valid() || frame == nil {
		return
	}
	w, h := frame.Size()
	aspect := float32(16.0 / 9.0)
	if w > 0 && h > 0 {
		cam.SetViewport(float32(w), float32(h))
		aspect = float32(w) / float32(h)
	}

	r.camBuf.WriteCamera(&cam)

	atmo := sampleAtmosphere(hour)

	// Build dynamic directional light (sun or moon) and scaled nearest-16 point lights.
	// Ambient is set to 0 because fs_main/fs_alpha compute hemisphere diffuse + sky-IBL specular.
	rig := render3d.LightRig{
		Directional: []render3d.DirectionalLight{{
			Direction: atmo.sunDir.Scale(-1),
			Color:     atmo.sunColor,
			Intensity: atmo.sunIntensity,
		}},
	}
	if len(r.allPoints) > 0 {
		eye := cam.Pos
		type indexedDist struct {
			idx  int
			dist float32
		}
		dists := make([]indexedDist, len(r.allPoints))
		for i, pt := range r.allPoints {
			dists[i] = indexedDist{idx: i, dist: pt.Position.Sub(eye).LenSq()}
		}
		sort.Slice(dists, func(i, j int) bool { return dists[i].dist < dists[j].dist })
		n := min(len(dists), render3d.MaxPointLights)
		rig.Point = make([]render3d.PointLight, n)
		ptScale := clamp01((atmo.nightGlow - 0.14) / 0.86)
		for i := range n {
			pt := r.allPoints[dists[i].idx]
			pt.Intensity *= ptScale * 1.15
			rig.Point[i] = pt
		}
	}
	_ = r.lights.Update(r.dev, rig)

	// Extract camera world basis vectors for the 3D sky dome.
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

	// Update atmosphere/fog/exposure/sky uniform (192 bytes = 48 float32s).
	var envBytes [192]byte
	fogFlag := float32(0)
	if fogEnabled {
		fogFlag = 1
	}
	fogNear := r.fogNear
	fogFar := r.fogFar
	if fogFar <= fogNear {
		fogNear = 180
		fogFar = 1600
	}
	vals := [48]float32{
		atmo.fogColor.X, atmo.fogColor.Y, atmo.fogColor.Z, atmo.nightGlow,
		fogNear, fogFar, exposure, fogFlag,
		atmo.zenith.X, atmo.zenith.Y, atmo.zenith.Z, atmo.envIntensity,
		atmo.midSky.X, atmo.midSky.Y, atmo.midSky.Z, atmo.hemiIntensity,
		atmo.horizon.X, atmo.horizon.Y, atmo.horizon.Z, 0,
		atmo.glowColor.X, atmo.glowColor.Y, atmo.glowColor.Z, atmo.glowStrength,
		atmo.hemiSky.X, atmo.hemiSky.Y, atmo.hemiSky.Z, 0,
		atmo.hemiGround.X, atmo.hemiGround.Y, atmo.hemiGround.Z, 0,
		atmo.sunDir.X, atmo.sunDir.Y, atmo.sunDir.Z, atmo.sunDisc,
		camFwd.X, camFwd.Y, camFwd.Z, 0,
		skyRight.X, skyRight.Y, skyRight.Z, 0,
		skyUp.X, skyUp.Y, skyUp.Z, 0,
	}
	for i, v := range vals {
		binary.LittleEndian.PutUint32(envBytes[i*4:(i+1)*4], math.Float32bits(v))
	}
	r.dev.WriteBuffer(r.envBuf, 0, envBytes[:])

	pass := frame.BeginRenderPass(gpu.RenderPassDesc{
		Label: "street.forward",
	})
	pass.ClearColor(r.skyColor)
	pass.ClearDepth(1)

	if r.skyPipe != nil && r.skyPipe.Valid() {
		pass.SetPipeline(r.skyPipe)
		pass.SetBindGroup(0, r.skyBG)
		pass.Draw(3, 0)
	}

	if r.uploadDone && len(r.drawables) > 0 {
		pass.SetPipeline(r.pipe)
		pass.SetBindGroup(render3d.CameraGroup, r.camBuf.BindGroup())
		r.lights.Bind(pass)

		frustum := cam.Frustum()
		drawn := 0
		var alphaList []int
		var additiveList []int
		for i := range r.drawables {
			d := &r.drawables[i]
			if !aabbInFrustum(frustum, d.worldMin, d.worldMax) {
				continue
			}
			switch d.blendKind {
			case blendAlpha:
				alphaList = append(alphaList, i)
				continue
			case blendAdditive:
				additiveList = append(additiveList, i)
				continue
			}
			pass.SetBindGroup(render3d.PBRDrawGroup, d.draw.BindGroup())
			pass.SetBindGroup(baseColorGroup, d.texGroup)
			d.mesh.Draw(pass)
			drawn++
		}
		if len(alphaList) > 0 && r.alphaPipe != nil && r.alphaPipe.Valid() {
			pass.SetPipeline(r.alphaPipe)
			pass.SetBindGroup(render3d.CameraGroup, r.camBuf.BindGroup())
			r.lights.Bind(pass)
			for _, idx := range alphaList {
				d := &r.drawables[idx]
				pass.SetBindGroup(render3d.PBRDrawGroup, d.draw.BindGroup())
				pass.SetBindGroup(baseColorGroup, d.texGroup)
				d.mesh.Draw(pass)
				drawn++
			}
		}
		if len(additiveList) > 0 && r.blendPipe != nil && r.blendPipe.Valid() {
			pass.SetPipeline(r.blendPipe)
			pass.SetBindGroup(render3d.CameraGroup, r.camBuf.BindGroup())
			r.lights.Bind(pass)
			for _, idx := range additiveList {
				d := &r.drawables[idx]
				pass.SetBindGroup(render3d.PBRDrawGroup, d.draw.BindGroup())
				pass.SetBindGroup(baseColorGroup, d.texGroup)
				d.mesh.Draw(pass)
				drawn++
			}
		}
		r.lastDrawn = drawn
		r.lastTotal = len(r.drawables)
	}

	pass.End()
}

func aabbInFrustum(f math3d.Frustum, bmin, bmax math3d.Vec3) bool {
	for _, p := range f.Planes {
		px := bmin.X
		if p.Normal.X >= 0 {
			px = bmax.X
		}
		py := bmin.Y
		if p.Normal.Y >= 0 {
			py = bmax.Y
		}
		pz := bmin.Z
		if p.Normal.Z >= 0 {
			pz = bmax.Z
		}
		if p.Normal.X*px+p.Normal.Y*py+p.Normal.Z*pz+p.D < 0 {
			return false
		}
	}
	return true
}

func clamp01(v float32) float32 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
