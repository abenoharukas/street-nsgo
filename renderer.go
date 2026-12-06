package main

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/nsgo-dev/game/pkg/math3d"
	"github.com/nsgo-dev/game/pkg/render3d"
	"github.com/nsgo-dev/game/pkg/scene3d"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/gpu"
)

const (
	baseColorGroup = render3d.PBRDrawGroup + 1
)

var streetShaderCommonWGSL = render3d.CameraWGSL + render3d.LightWGSL + `
struct PBRDrawUniform {
	model: mat4x4<f32>,
	normal_matrix: mat4x4<f32>,
	base_color: vec4<f32>,
	pbr_params: vec4<f32>,
	emissive: vec4<f32>,
	visibility: vec4<u32>,
}

@group(2) @binding(0) var<uniform> pbr_draw: PBRDrawUniform;
@group(3) @binding(0) var base_tex: texture_2d<f32>;
@group(3) @binding(1) var base_samp: sampler;
@group(3) @binding(3) var emissive_tex: texture_2d<f32>;
` + AtmosphereWGSLAt(baseColorGroup, 2) + render3d.CSMWGSLAt(baseColorGroup, 4) + `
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
`

var streetShaderWGSL = streetShaderCommonWGSL + `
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
	let shadow_vis = sample_csm_shadow(in.world_pos, in.world_normal);

	var lit = shade_pbr_shadowed(
		in.world_pos,
		in.world_normal,
		view_dir,
		base_color,
		pbr_draw.pbr_params.x,
		pbr_draw.pbr_params.y,
		shadow_vis,
	) + eval_hemisphere_ibl(
		in.world_normal,
		view_dir,
		base_color,
		pbr_draw.pbr_params.x,
		pbr_draw.pbr_params.y,
	) + pbr_draw.emissive.rgb * em_texel.rgb * atmo.fog_color.w;

	lit = apply_aerial_fog(lit, dist, view_dir);

	let exposed = lit * atmo.params.z;
	// Soft luminance-preserving shoulder + hard night brightness ceiling so signs/windows
	// keep crisp lettering and warm color saturation instead of clipping to harsh pure white.
	let night_t = clamp(atmo.fog_color.w / 1.25, 0.0, 1.0);
	let max_lin = mix(1.0, 0.72, night_t);
	let mapped_raw = aces_tonemap(exposed);
	let luma = dot(mapped_raw, vec3<f32>(0.2126, 0.7152, 0.0722));
	let luma_cap = (luma * max_lin) / max(luma + max_lin * 0.45, 0.0001);
	let mapped = mapped_raw * select(1.0, min(luma_cap / max(luma, 0.0001), 1.0), luma > 0.0001);
	let srgb = min(linear_to_srgb(mapped), vec3<f32>(0.90, 0.90, 0.90));
	// Gentle capped HDR energy for soft Bloom halo without ever overexposing sign faces.
	let hdr_boost = min(max(exposed - vec3<f32>(1.15, 1.15, 1.15), vec3<f32>(0.0, 0.0, 0.0)) * 0.14, vec3<f32>(0.22, 0.22, 0.22));
	return vec4<f32>(srgb + hdr_boost, 1.0);
}
`

// streetAlphaShaderWGSL renders standard alpha-blended PBR surfaces (e.g. curtain wall glass).
var streetAlphaShaderWGSL = streetShaderCommonWGSL + `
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
	let shadow_vis = sample_csm_shadow(in.world_pos, in.world_normal);

	var lit = shade_pbr_shadowed(
		in.world_pos,
		in.world_normal,
		view_dir,
		base_color,
		pbr_draw.pbr_params.x,
		pbr_draw.pbr_params.y,
		shadow_vis,
	) + eval_hemisphere_ibl(
		in.world_normal,
		view_dir,
		base_color,
		pbr_draw.pbr_params.x,
		pbr_draw.pbr_params.y,
	) + pbr_draw.emissive.rgb * em_texel.rgb * atmo.fog_color.w;

	lit = apply_aerial_fog(lit, dist, view_dir);

	let mapped = aces_tonemap(lit * atmo.params.z);
	return vec4<f32>(linear_to_srgb(mapped), alpha);
}
`

// streetBlendShaderWGSL is compiled as a separate ShaderModule because NSGo's shaderir
// binds a single fragment entry point per module.
var streetBlendShaderWGSL = streetShaderCommonWGSL + `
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
	let glow = pbr_draw.emissive.rgb * em_texel.rgb + pbr_draw.base_color.rgb * texel.rgb * 0.95;
	let mapped = aces_tonemap(glow * max(atmo.params.z, 0.85));

	// Wide, natural smooth falloff: keep the baked radial lightmap broad and soft
	// across the terrace paving while fading cleanly to 0.0 at the quad edge.
	let edge = clamp(1.0 - radial_d, 0.0, 1.0);
	let wide_pool = pow(edge, 1.55);
	let night_scale = clamp(atmo.fog_color.w / 1.05, 0.0, 1.2);
	var falloff = pow(texel.a, 0.72) * wide_pool * 0.78 * night_scale;
	if (falloff <= 0.002) {
		discard;
	}
	if (atmo.params.w > 0.5) {
		let dist = length(camera.eye.xyz - in.world_pos * camera.eye.w);
		let fog_t = clamp((dist - atmo.params.x) / max(atmo.params.y - atmo.params.x, 1.0), 0.0, 0.85);
		falloff = falloff * (1.0 - fog_t);
	}
	return vec4<f32>(linear_to_srgb(mapped), falloff);
}
`

type uploadedPrimitive struct {
	mesh       *render3d.GPUMesh
	materialID int
	texGroup   *gpu.BindGroup
	triCount   int
	localMin   math3d.Vec3
	localMax   math3d.Vec3
}

const (
	blendOpaque   uint8 = 0
	blendAlpha    uint8 = 1
	blendAdditive uint8 = 2
)

type gpuDrawable struct {
	mesh       *render3d.GPUMesh
	texGroup   *gpu.BindGroup
	draw       *render3d.PBRDrawBuffer
	world      math3d.Mat4
	worldMin   math3d.Vec3
	worldMax   math3d.Vec3
	center     math3d.Vec3
	radius     float32
	diagSize   float32
	triCount   int
	castShadow bool
	isFoliage  bool
	doubleSide bool
	blendKind  uint8
}

type texPairKey struct {
	base int
	em   int
}

type occluderCell struct {
	occ      render3d.Occluder
	center   math3d.Vec3
	worldMin math3d.Vec3
	worldMax math3d.Vec3
	triCount int
}

type stackLightEntry struct {
	draw         *render3d.PBRDrawBuffer
	world        math3d.Mat4
	baseMat      render3d.PBRMaterial
	baseEmissive math3d.Vec3
	matName      string
}

// Renderer manages NSGo render3d resources (CSM shadows, SkyDome, PostStack3D SSAO+Bloom, StaticShadowGrid)
// and progressive GPU upload for the street scene.
type Renderer struct {
	cx  *core.Scope
	dev *gpu.Device

	camBuf     *render3d.CameraBuffer
	lights     *render3d.GPULightBuffer
	skyDome    *SkyDome
	csm        *render3d.CascadedShadowMap
	csmCfg     render3d.CSMConfig
	msaa       *render3d.MSAATarget
	post       *render3d.PostStack3D
	drawLayout *gpu.BindGroupLayout
	texLayout  *gpu.BindGroupLayout
	pipe       *gpu.Pipeline
	pipeDouble *gpu.Pipeline
	alphaPipe  *gpu.Pipeline
	blendPipe  *gpu.Pipeline

	sampler  *render3d.GPUSampler
	whiteTex *render3d.GPUTexture
	whiteBG  *gpu.BindGroup

	gpuTexs    []*render3d.GPUTexture
	pairBGs    map[texPairKey]*gpu.BindGroup
	meshes     [][]uploadedPrimitive
	drawables  []gpuDrawable
	shadowGrid *render3d.StaticShadowGrid
	occ        *render3d.OcclusionBuffer
	occluders  []occluderCell
	visOcc     []render3d.Occluder
	stackLights []stackLightEntry
	stackLightsReady bool
	lastStackLightHour float64

	// Dirty tracking for static-scene CSM reuse when camera & sun are stationary.
	shadowReady       bool
	shadowLogged      bool
	lastShadowPos     math3d.Vec3
	lastShadowFwd     math3d.Vec3
	lastShadowHour    float64
	lastShadowOn      bool
	lastShadowDraws   int
	lastShadowTris    int
	lastMainTris      int
	lastOccCulled     int
	lastOccCulledTris int
	lastOccMs         float64
	lastFrameW        int
	lastFrameH        int
	lastCsmMs         float64
	lastMainMs        float64
	lastPostMs        float64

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

	// Hardware 4x MSAA HDR render target eliminates sub-pixel geometric Moiré on The Stack
	// and fine wooden slats/railings on Apple Silicon tile memory with minimal overhead.
	r.msaa, err = render3d.NewMSAATarget(cx, dev, render3d.MSAATargetDesc{
		Label:       "street.msaa4x",
		Width:       1280,
		Height:      820,
		ColorFormat: gpu.FormatRGBA16Float,
		DepthFormat: gpu.FormatDepth32Float,
		SampleCount: render3d.AAMSAA4x.SampleCount(),
		Retained:    true,
	})
	if err != nil {
		return fmt.Errorf("msaa target: %w", err)
	}

	// Offscreen HDR Bloom post-processing stack fed by the 4x MSAA-resolved HDR texture.
	bloomCfg := render3d.DefaultBloomConfig()
	bloomCfg.Threshold = 0.86
	bloomCfg.SoftKnee = 0.45
	bloomCfg.Intensity = 0.26
	bloomCfg.Radius = 2.8
	bloomCfg.BlurPasses = 4
	bloomCfg.HalfRes = true

	r.post, err = render3d.NewPostStack3D(cx, dev, render3d.PostStack3DOptions{
		Label:        "street.post",
		Width:        1280,
		Height:       820,
		ColorFormat:  gpu.FormatRGBA16Float,
		DepthFormat:  gpu.FormatDepth32Float,
		OutputFormat: dev.SurfaceFormat(),
		Retained:     true,
		EnableSSAO:   false,
		EnableBloom:  true,
		Bloom:        bloomCfg,
	})
	if err != nil {
		return fmt.Errorf("post stack: %w", err)
	}

	// Cascaded shadow maps for real directional sun/moon shadows (3 crisp cascades around visible region).
	r.csmCfg = render3d.DefaultCSMConfig()
	r.csmCfg.Label = "street.csm"
	r.csmCfg.CascadeCount = 3
	r.csmCfg.Resolution = 1024
	r.csmCfg.SplitLambda = 0.78
	r.csmCfg.MaxShadowDistance = 280
	r.csmCfg.DepthBias = 0.0022
	r.csmCfg.NormalBias = 0.10
	r.csmCfg.CasterPadding = 120
	r.csmCfg.MaxCasters = 64
	r.csmCfg.Retained = true
	r.csm, err = render3d.NewCascadedShadowMap(cx, dev, r.csmCfg)
	if err != nil {
		return fmt.Errorf("csm: %w", err)
	}
	r.occ = render3d.NewOcclusionBuffer(256, 144)

	// Reusable procedural 3D sky dome & shared atmosphere uniform buffer.
	r.skyDome, err = NewSkyDome(cx, dev, SkyDomeOptions{
		Label:       "street.sky",
		ColorFormat: r.msaa.ColorFormat(),
		DepthFormat: r.msaa.DepthFormat(),
		SampleCount: r.msaa.SampleCount(),
		Retained:    true,
	})
	if err != nil {
		return fmt.Errorf("sky dome: %w", err)
	}

	r.texLayout, err = dev.CreateBindGroupLayoutDesc(cx, gpu.BindGroupLayoutDesc{
		Label: "street.tex_env_csm",
		Entries: []gpu.BindGroupLayoutEntry{
			{Binding: 0, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
			{Binding: 1, Visibility: gpu.StageFragment, Type: gpu.BindingSampler},
			{Binding: 2, Visibility: gpu.StageFragment, Type: gpu.BindingUniform},
			{Binding: 3, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
			{Binding: 4, Visibility: gpu.StageFragment, Type: gpu.BindingUniform},
			{Binding: 5, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
			{Binding: 6, Visibility: gpu.StageFragment, Type: gpu.BindingComparisonSampler},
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
			{Binding: 2, Buffer: r.skyDome.Buffer(), Size: AtmosphereUniformSize},
			{Binding: 3, Texture: r.whiteTex.Texture()},
			{Binding: 4, Buffer: r.csm.UniformBuffer(), Size: render3d.CSMUniformSize},
			{Binding: 5, Texture: r.csm.DepthTexture()},
			{Binding: 6, Sampler: r.csm.Sampler()},
		},
	})
	if err != nil {
		return fmt.Errorf("white bind group: %w", err)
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

	sceneColorFmt := r.msaa.ColorFormat()
	sceneDepthFmt := r.msaa.DepthFormat()
	sceneSamples := r.msaa.SampleCount()

	r.pipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.lit_pbr",
		Layouts:       layouts,
		Vertex:        gpu.ShaderStage{Module: mod, EntryPoint: "vs_main"},
		Fragment:      gpu.ShaderStage{Module: mod, EntryPoint: "fs_main"},
		VertexBuffers: []gpu.VertexBufferLayout{render3d.MeshVertexLayout()},
		SampleCount:   sceneSamples,
		Primitive: gpu.PrimitiveState{
			Topology:  gpu.TopologyTriangleList,
			FrontFace: gpu.FrontCCW,
			CullMode:  gpu.CullBack,
		},
		DepthStencil: &gpu.DepthStencilState{
			Format:       sceneDepthFmt,
			DepthWrite:   true,
			DepthCompare: gpu.CompareLess,
		},
		Targets: []gpu.ColorTargetState{{
			Format:    sceneColorFmt,
			WriteMask: gpu.ColorWriteAll,
		}},
	})
	if err != nil {
		return fmt.Errorf("create pipeline: %w", err)
	}
	r.pipeDouble, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.lit_pbr_double",
		Layouts:       layouts,
		Vertex:        gpu.ShaderStage{Module: mod, EntryPoint: "vs_main"},
		Fragment:      gpu.ShaderStage{Module: mod, EntryPoint: "fs_main"},
		VertexBuffers: []gpu.VertexBufferLayout{render3d.MeshVertexLayout()},
		SampleCount:   sceneSamples,
		Primitive: gpu.PrimitiveState{
			Topology:  gpu.TopologyTriangleList,
			FrontFace: gpu.FrontCCW,
			CullMode:  gpu.CullNone,
		},
		DepthStencil: &gpu.DepthStencilState{
			Format:       sceneDepthFmt,
			DepthWrite:   true,
			DepthCompare: gpu.CompareLess,
		},
		Targets: []gpu.ColorTargetState{{
			Format:    sceneColorFmt,
			WriteMask: gpu.ColorWriteAll,
		}},
	})
	if err != nil {
		return fmt.Errorf("create double-sided pipeline: %w", err)
	}
	r.alphaPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.alpha_pbr",
		Layouts:       layouts,
		Vertex:        gpu.ShaderStage{Module: alphaMod, EntryPoint: "vs_main"},
		Fragment:      gpu.ShaderStage{Module: alphaMod, EntryPoint: "fs_alpha"},
		VertexBuffers: []gpu.VertexBufferLayout{render3d.MeshVertexLayout()},
		SampleCount:   sceneSamples,
		Primitive: gpu.PrimitiveState{
			Topology:  gpu.TopologyTriangleList,
			FrontFace: gpu.FrontCCW,
			CullMode:  gpu.CullNone,
		},
		DepthStencil: &gpu.DepthStencilState{
			Format:       sceneDepthFmt,
			DepthWrite:   false,
			DepthCompare: gpu.CompareLessEqual,
		},
		Targets: []gpu.ColorTargetState{{
			Format:    sceneColorFmt,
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
		SampleCount:   sceneSamples,
		Primitive: gpu.PrimitiveState{
			Topology:  gpu.TopologyTriangleList,
			FrontFace: gpu.FrontCCW,
			CullMode:  gpu.CullNone,
		},
		DepthStencil: &gpu.DepthStencilState{
			Format:       sceneDepthFmt,
			DepthWrite:   false,
			DepthCompare: gpu.CompareLessEqual,
		},
		Targets: []gpu.ColorTargetState{{
			Format:    sceneColorFmt,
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
	r.shadowGrid = nil
	r.shadowReady = false
	r.shadowLogged = false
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
		// Calibrate Three.js point intensities for PBR Cook-Torrance (1/(pi*d^2)) shading so streetlamps
		// and lantern rows visibly bathe surrounding dark brick walls, stairs, awnings, and road in warm light.
		intensity := p.Intensity * 2.2
		if intensity > 550 {
			intensity = 550
		}
		rng := p.Distance
		if rng < 32 {
			rng = 32
		}
		r.allPoints = append(r.allPoints, render3d.PointLight{
			Position:  math3d.Vec3{X: p.Pos[0], Y: p.Pos[1], Z: p.Pos[2]},
			Color:     parseHexRGB(p.Color, math3d.Vec3{X: 1, Y: 0.76, Z: 0.42}),
			Intensity: intensity,
			Range:     rng,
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
								{Binding: 2, Buffer: r.skyDome.Buffer(), Size: AtmosphereUniformSize},
								{Binding: 3, Texture: emT},
								{Binding: 4, Buffer: r.csm.UniformBuffer(), Size: render3d.CSMUniformSize},
								{Binding: 5, Texture: r.csm.DepthTexture()},
								{Binding: 6, Sampler: r.csm.Sampler()},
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
			triCount := len(p.Mesh.Indices) / 3
			if triCount == 0 {
				triCount = len(p.Mesh.Positions) / 3
			}
			prims = append(prims, uploadedPrimitive{
				mesh:       gm,
				materialID: p.MaterialID,
				texGroup:   tg,
				triCount:   triCount,
				localMin:   p.LocalMin,
				localMax:   p.LocalMax,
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
			castShadow := true
			isFoliage := false
			doubleSide := false
			if up.materialID >= 0 && up.materialID < len(r.scene.Materials) {
				sm := r.scene.Materials[up.materialID]
				mat = sm.PBR
				doubleSide = sm.DoubleSide
				nameLower := strings.ToLower(sm.Name)
				if sm.AlphaMode == "BLEND" {
					if strings.Contains(nameLower, "halo") || strings.Contains(nameLower, "glow") {
						blendKind = blendAdditive
						castShadow = false
					} else {
						blendKind = blendAlpha
					}
				}
				if castShadow && !materialCastsShadow(nameLower) {
					castShadow = false
				}
				isFoliage = strings.Contains(nameLower, "flower") ||
					strings.Contains(nameLower, "foliage") ||
					strings.Contains(nameLower, "hedge")
			}
			db, err := render3d.NewPBRDrawBuffer(r.cx, r.dev, r.drawLayout, render3d.NewPBRDrawUniform(inst.World, mat), true)
			if err != nil {
				fmt.Printf("NewPBRDrawBuffer %d err: %v\n", r.nextDrawable, err)
				continue
			}
			if up.materialID >= 0 && up.materialID < len(r.scene.Materials) {
				matName := r.scene.Materials[up.materialID].Name
				if isStackGroupedLight(matName) {
					em := mat.Emissive
					maxC := max(em.X, max(em.Y, em.Z))
					if maxC > 1e-4 {
						em = em.Scale(1.0 / maxC)
					} else if strings.HasPrefix(matName, "Stack_Light_Daylight") {
						em = math3d.Vec3{X: 0.90, Y: 0.95, Z: 1.0}
					} else if strings.HasPrefix(matName, "Stack_Light_Warm") || strings.HasPrefix(matName, "Stack_Mall_Glow") {
						em = math3d.Vec3{X: 1.0, Y: 0.90, Z: 0.72}
					} else {
						em = mat.BaseColor
					}
					r.stackLights = append(r.stackLights, stackLightEntry{
						draw:         db,
						world:        inst.World,
						baseMat:      mat,
						baseEmissive: em,
						matName:      matName,
					})
				}
			}
			wmin, wmax := transformAABB(inst.World, up.localMin, up.localMax)
			center := wmin.Add(wmax).Scale(0.5)
			diag := wmax.Sub(wmin).Len()
			r.drawables = append(r.drawables, gpuDrawable{
				mesh:       up.mesh,
				texGroup:   up.texGroup,
				draw:       db,
				world:      inst.World,
				worldMin:   wmin,
				worldMax:   wmax,
				center:     center,
				radius:     diag * 0.5,
				diagSize:   diag,
				triCount:   up.triCount,
				castShadow: castShadow,
				isFoliage:  isFoliage,
				doubleSide: doubleSide,
				blendKind:  blendKind,
			})
		}
		r.nextDrawable++
		ops++
	}

	total := len(r.scene.Images) + len(r.scene.Meshes) + len(r.scene.Instances)
	cur := r.nextTex + r.nextMesh + r.nextDrawable
	if total == 0 || cur >= total {
		r.uploadDone = true
		r.buildMergedShadowCells(64.0)
		occTris := r.buildOccluders(64.0)
		fmt.Printf("Upload done: %d drawables, %d merged shadow cells, %d occluder cells (%d tris), %d Stack light circuits, %d texs, %d meshes\n",
			len(r.drawables), r.shadowGrid.CellCount(), len(r.occluders), occTris, len(r.stackLights), len(r.gpuTexs), len(r.meshes))
		return 1, true
	}
	return float64(cur) / float64(total), false
}

// materialCastsShadow filters out dense offline-RT foliage/flowers, flat ground/road planes,
// and tiny vehicle sub-meshes that add >21M triangles to shadow cascades without meaningful shadow contribution.
func materialCastsShadow(nameLower string) bool {
	for _, kw := range []string{
		"flower", "foliage", "hedge", "grass", "leaf",
		"road", "asphalt", "sidewalk", "paver", "ground", "plaza", "lane", "lot_pad", "tactile", "curb",
		"halo", "car_", "kei_car", "tire", "wheel",
	} {
		if strings.Contains(nameLower, kw) {
			return false
		}
	}
	return true
}

// buildMergedShadowCells delegates to render3d.BuildStaticShadowGrid so static shadow geometry
// is baked into 64m×64m world-space cells drawn with identity transforms.
func (r *Renderer) buildMergedShadowCells(cellSize float32) {
	if r.csm == nil || !r.csm.Valid() || r.dev == nil || r.scene == nil {
		return
	}
	sources := make([]render3d.StaticShadowSource, 0, len(r.scene.Instances))
	for _, inst := range r.scene.Instances {
		if inst.MeshID < 0 || inst.MeshID >= len(r.scene.Meshes) {
			continue
		}
		sm := r.scene.Meshes[inst.MeshID]
		for _, p := range sm.Primitives {
			if p.MaterialID >= 0 && p.MaterialID < len(r.scene.Materials) {
				mat := r.scene.Materials[p.MaterialID]
				nl := strings.ToLower(mat.Name)
				if mat.AlphaMode == "BLEND" && (strings.Contains(nl, "halo") || strings.Contains(nl, "glow")) {
					continue
				}
				if !materialCastsShadow(nl) {
					continue
				}
			}
			wmin, wmax := transformAABB(inst.World, p.LocalMin, p.LocalMax)
			if wmax.Sub(wmin).Len() < 1.8 {
				continue
			}
			sources = append(sources, render3d.StaticShadowSource{
				Mesh:  p.Mesh,
				World: inst.World,
			})
		}
	}
	grid, err := render3d.BuildStaticShadowGrid(r.cx, r.dev, sources, cellSize, true)
	if err != nil {
		fmt.Printf("BuildStaticShadowGrid err: %v\n", err)
		return
	}
	r.shadowGrid = grid
	r.shadowReady = false
}

// materialIsOccluder selects solid opaque structural building materials (walls, facades, roofs, concrete)
// while excluding glass, windows, foliage, fences, signs, vehicles, and ground planes so occlusion culling
// never falsely hides visible shop interiors or street details.
func materialIsOccluder(nameLower string) bool {
	for _, kw := range []string{
		"glass", "window", "halo", "glow",
		"flower", "foliage", "hedge", "grass", "leaf",
		"fence", "rail", "grate", "net", "wire", "cable", "rope",
		"lantern", "sign", "banner", "awning", "canopy",
		"car_", "kei_car", "tire", "wheel",
		"lamp", "light", "pole", "post",
		"curb", "tactile", "lane", "road", "asphalt", "sidewalk", "paver", "ground", "plaza", "lot_pad",
	} {
		if strings.Contains(nameLower, kw) {
			return false
		}
	}
	return true
}

// buildOccluders extracts large opaque structural triangles (>= 1.5 m²) into 64m×64m world-space
// render3d.Occluder cells for conservative CPU Hi-Z occlusion culling.
func (r *Renderer) buildOccluders(cellSize float32) int {
	if r.scene == nil || cellSize <= 0 {
		return 0
	}
	type occKey struct {
		gx, gz      int32
		doubleSided bool
	}
	type occAccum struct {
		positions []math3d.Vec3
		indices   []uint32
		wmin      math3d.Vec3
		wmax      math3d.Vec3
	}
	const minAreaSq = 9.0 // (2 * 1.5 m²)^2: skips tiny trim/bevels, keeps solid walls & roofs
	invCell := 1.0 / float64(cellSize)
	accum := make(map[occKey]*occAccum, 128)
	totalTris := 0

	for _, inst := range r.scene.Instances {
		if inst.MeshID < 0 || inst.MeshID >= len(r.scene.Meshes) {
			continue
		}
		sm := r.scene.Meshes[inst.MeshID]
		for _, p := range sm.Primitives {
			doubleSided := false
			if p.MaterialID >= 0 && p.MaterialID < len(r.scene.Materials) {
				mat := r.scene.Materials[p.MaterialID]
				if mat.AlphaMode != "" && mat.AlphaMode != "OPAQUE" {
					continue
				}
				if mat.PBR.Alpha < 0.99 {
					continue
				}
				if !materialIsOccluder(strings.ToLower(mat.Name)) {
					continue
				}
				doubleSided = mat.DoubleSide
			}
			pos := p.Mesh.Positions
			idx := p.Mesh.Indices
			if len(pos) < 3 {
				continue
			}
			triCount := len(idx) / 3
			if len(idx) == 0 {
				triCount = len(pos) / 3
			}
			for t := range triCount {
				var i0, i1, i2 uint32
				if len(idx) > 0 {
					i0, i1, i2 = idx[t*3], idx[t*3+1], idx[t*3+2]
				} else {
					i0, i1, i2 = uint32(t*3), uint32(t*3+1), uint32(t*3+2)
				}
				if int(i0) >= len(pos) || int(i1) >= len(pos) || int(i2) >= len(pos) {
					continue
				}
				wp0 := inst.World.TransformPoint(pos[i0])
				wp1 := inst.World.TransformPoint(pos[i1])
				wp2 := inst.World.TransformPoint(pos[i2])
				cross := wp1.Sub(wp0).Cross(wp2.Sub(wp0))
				if cross.LenSq() < minAreaSq {
					continue
				}
				cxp := float64(wp0.X+wp1.X+wp2.X) * (1.0 / 3.0)
				czp := float64(wp0.Z+wp1.Z+wp2.Z) * (1.0 / 3.0)
				key := occKey{
					gx:          int32(math.Floor(cxp * invCell)),
					gz:          int32(math.Floor(czp * invCell)),
					doubleSided: doubleSided,
				}
				acc := accum[key]
				if acc == nil {
					acc = &occAccum{
						wmin: math3d.Vec3{X: math.MaxFloat32, Y: math.MaxFloat32, Z: math.MaxFloat32},
						wmax: math3d.Vec3{X: -math.MaxFloat32, Y: -math.MaxFloat32, Z: -math.MaxFloat32},
					}
					accum[key] = acc
				}
				base := uint32(len(acc.positions))
				acc.positions = append(acc.positions, wp0, wp1, wp2)
				acc.indices = append(acc.indices, base, base+1, base+2)
				for _, wp := range [3]math3d.Vec3{wp0, wp1, wp2} {
					if wp.X < acc.wmin.X {
						acc.wmin.X = wp.X
					}
					if wp.Y < acc.wmin.Y {
						acc.wmin.Y = wp.Y
					}
					if wp.Z < acc.wmin.Z {
						acc.wmin.Z = wp.Z
					}
					if wp.X > acc.wmax.X {
						acc.wmax.X = wp.X
					}
					if wp.Y > acc.wmax.Y {
						acc.wmax.Y = wp.Y
					}
					if wp.Z > acc.wmax.Z {
						acc.wmax.Z = wp.Z
					}
				}
				totalTris++
			}
		}
	}

	cells := make([]occluderCell, 0, len(accum))
	for key, acc := range accum {
		if len(acc.indices) == 0 {
			continue
		}
		occ := render3d.OccluderFromMesh(acc.positions, acc.indices, math3d.Mat4Identity())
		occ.DoubleSided = key.doubleSided
		cells = append(cells, occluderCell{
			occ:      occ,
			center:   acc.wmin.Add(acc.wmax).Scale(0.5),
			worldMin: acc.wmin,
			worldMax: acc.wmax,
			triCount: len(acc.indices) / 3,
		})
	}
	r.occluders = cells
	return totalTris
}

// Draw renders CSM shadows, the 3D sky dome, visible street drawables, and PostStack3D (SSAO + Bloom).
func (r *Renderer) Draw(frame *gpu.Frame, cam scene3d.Camera, hour float64, exposure float32, fogEnabled, shadowsEnabled, postFXEnabled bool) {
	if r.pipe == nil || !r.pipe.Valid() || frame == nil || r.post == nil || !r.post.Valid() || r.msaa == nil || !r.msaa.Valid() {
		return
	}
	w, h := frame.Size()
	r.lastFrameW, r.lastFrameH = w, h
	aspect := float32(16.0 / 9.0)
	if w > 0 && h > 0 {
		cam.SetViewport(float32(w), float32(h))
		aspect = float32(w) / float32(h)
		if uint32(w) != r.msaa.Width() || uint32(h) != r.msaa.Height() {
			_ = r.msaa.Resize(uint32(w), uint32(h))
		}
		if uint32(w) != r.post.Width() || uint32(h) != r.post.Height() {
			_ = r.post.Resize(r.dev, uint32(w), uint32(h))
		}
	}
	_ = r.post.SetBloom(postFXEnabled, render3d.BloomConfig{})

	r.camBuf.WriteCamera(&cam)

	atmo := SampleAtmosphere(hour)
	lightDir := atmo.SunDir.Scale(-1)

	// Boost sunlit contrast slightly so shadowed vs sunlit facades read with crisp depth.
	dirIntensity := atmo.SunIntensity * 1.25

	// Build dynamic directional light (sun or moon) and scaled nearest-16 point lights.
	// Ambient is set to 0 because fs_main/fs_alpha compute hemisphere diffuse + sky-IBL specular.
	rig := render3d.LightRig{
		Directional: []render3d.DirectionalLight{{
			Direction: lightDir,
			Color:     atmo.SunColor,
			Intensity: dirIntensity,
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
		ptScale := clamp01(atmo.NightGlow / 1.25)
		// Turn streetlamp point lights completely off in bright daytime; ramp on smoothly from dusk to night.
		ptGain := ptScale * 1.35
		for i := range n {
			pt := r.allPoints[dists[i].idx]
			pt.Intensity *= ptGain
			rig.Point[i] = pt
		}
	}
	_ = r.lights.Update(r.dev, rig)

	// Update shared 24h atmosphere & 3D sky dome uniform.
	r.skyDome.Update(r.dev, atmo, cam, aspect, r.fogNear, r.fogFar, exposure, fogEnabled)

	// Update The Stack's 64 grouped office/apartment/mall/garden lighting circuits when hour changes.
	if r.uploadDone && len(r.stackLights) > 0 && (!r.stackLightsReady || math.Abs(r.lastStackLightHour-hour) > 1e-3) {
		sunUpFactor := max(0.0, min(1.0, float64(atmo.SunDir.Y)*3.0+0.15))
		nightGlow := float32(atmo.NightGlow)
		for i := range r.stackLights {
			sl := &r.stackLights[i]
			intensity, ok := stackLampIntensity(sl.matName, hour, sunUpFactor)
			if !ok {
				continue
			}
			mat := sl.baseMat
			if sl.matName == "Stack_Ceiling_Slab" {
				// Keep unlit ceiling slabs dark at night so lit rooms stand out against dark floors.
				scale := float32(0.18 + 0.82*sunUpFactor)
				mat.BaseColor = sl.baseMat.BaseColor.Scale(scale)
				mat.Emissive = math3d.Vec3{}
			} else if intensity <= 0.001 || nightGlow <= 0.005 {
				// Circuit is OFF: dark unlit ceiling fixture.
				mat.BaseColor = sl.baseMat.BaseColor.Scale(0.16)
				mat.Emissive = math3d.Vec3{}
			} else {
				// Compensate for shader's `* atmo.fog_color.w` (NightGlow) so each lit circuit hits exact Web intensity.
				emScale := float32(intensity) / nightGlow
				if emScale > 3.5 {
					emScale = 3.5
				}
				mat.Emissive = sl.baseEmissive.Scale(emScale)
			}
			sl.draw.Write(r.dev, render3d.NewPBRDrawUniform(sl.world, mat))
		}
		r.stackLightsReady = true
		r.lastStackLightHour = hour
	}

	// Render Cascaded Shadow Maps ONLY when camera, sun hour, or shadow toggle changed.
	// Static caster matrices live in r.staticCasterBG (zero per-frame WriteBuffer calls).
	t0 := time.Now()
	if r.csm != nil && r.csm.Valid() {
		view := cam.ViewMatrix()
		camFwd := math3d.Vec3{X: -view[2], Y: -view[6], Z: -view[10]}.Norm()
		moved := !r.shadowReady ||
			r.lastShadowOn != shadowsEnabled ||
			math.Abs(r.lastShadowHour-hour) > 1e-4 ||
			cam.Pos.Sub(r.lastShadowPos).LenSq() > 0.04 ||
			camFwd.Sub(r.lastShadowFwd).LenSq() > 1e-4

		if moved {
			csmFrame := render3d.FitCascadesFromCamera(&cam, lightDir, r.csmCfg)
			if r.csm.Update(r.dev, csmFrame) == nil {
				var perCascade [4]int
				totalShadowDraws := 0
				totalShadowTris := 0
				for ci := range csmFrame.CascadeCount {
					sp := r.csm.BeginCascadePass(frame, ci)
					if sp == nil {
						continue
					}
					if shadowsEnabled && r.uploadDone && r.shadowGrid != nil {
						d, tr := r.shadowGrid.DrawCascade(r.csm, sp, csmFrame.Cascades[ci].LightViewProj)
						perCascade[ci] += d
						totalShadowDraws += d
						totalShadowTris += tr
					}
					sp.End()
				}
				r.lastShadowDraws = totalShadowDraws
				r.lastShadowTris = totalShadowTris
				if r.uploadDone {
					r.shadowReady = true
					r.lastShadowPos = cam.Pos
					r.lastShadowFwd = camFwd
					r.lastShadowHour = hour
					r.lastShadowOn = shadowsEnabled
					if !r.shadowLogged && shadowsEnabled {
						r.shadowLogged = true
						fmt.Printf("CSM shadow pass: %d draws, %.2fM tris (cascades: %d, %d, %d) @ %dx%d\n",
							totalShadowDraws, float64(totalShadowTris)/1e6, perCascade[0], perCascade[1], perCascade[2], w, h)
					}
				}
			}
		}
	}
	t1 := time.Now()

	// Render main 3D scene into hardware 4x MSAA HDR target (auto-resolves to r.msaa.OutputTexture()).
	msaaDesc, err := r.msaa.RenderPassDesc(r.skyColor, 1.0)
	if err != nil {
		return
	}
	pass := frame.BeginRenderPass(msaaDesc)
	if pass == nil {
		return
	}

	r.skyDome.Draw(pass)

	if r.uploadDone && len(r.drawables) > 0 {
		pass.SetPipeline(r.pipe)
		pass.SetBindGroup(render3d.CameraGroup, r.camBuf.BindGroup())
		r.lights.Bind(pass)

		frustum := cam.Frustum()
		viewProj := cam.ViewProj()
		eye := cam.Pos

		// Build conservative Hi-Z occlusion pyramid from visible nearby structural wall cells.
		tOcc0 := time.Now()
		occActive := false
		if r.occ != nil && len(r.occluders) > 0 {
			r.occ.Clear()
			r.visOcc = r.visOcc[:0]
			for i := range r.occluders {
				oc := &r.occluders[i]
				if !aabbInFrustum(frustum, oc.worldMin, oc.worldMax) {
					continue
				}
				if oc.center.Sub(eye).LenSq() > 450.0*450.0 {
					continue
				}
				r.visOcc = append(r.visOcc, oc.occ)
			}
			if len(r.visOcc) > 0 {
				r.occ.Rasterize(viewProj, r.visOcc...)
				r.occ.BuildPyramid()
				occActive = true
			}
		}

		drawn := 0
		mainTris := 0
		occCulled := 0
		occCulledTris := 0
		var doubleList []int
		var alphaList []int
		var additiveList []int
		for i := range r.drawables {
			d := &r.drawables[i]
			if !aabbInFrustum(frustum, d.worldMin, d.worldMax) {
				continue
			}
			// Distance-based LOD culling for dense foliage/flowers and tiny sub-pixel props.
			if d.isFoliage {
				if d.center.Sub(eye).LenSq() > 140.0*140.0 {
					continue
				}
			} else if d.radius < 2.8 && !render3d.VisibleByScreenRatio(d.center, d.radius, eye, 0.008, 75.0) {
				continue
			}
			if occActive && !r.occ.TestAABB(math3d.AABB{Min: d.worldMin, Max: d.worldMax}, viewProj) {
				occCulled++
				occCulledTris += d.triCount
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
			if d.doubleSide {
				doubleList = append(doubleList, i)
				continue
			}
			pass.SetBindGroup(render3d.PBRDrawGroup, d.draw.BindGroup())
			pass.SetBindGroup(baseColorGroup, d.texGroup)
			d.mesh.Draw(pass)
			drawn++
			mainTris += d.triCount
		}
		if len(doubleList) > 0 && r.pipeDouble != nil && r.pipeDouble.Valid() {
			pass.SetPipeline(r.pipeDouble)
			pass.SetBindGroup(render3d.CameraGroup, r.camBuf.BindGroup())
			r.lights.Bind(pass)
			for _, idx := range doubleList {
				d := &r.drawables[idx]
				pass.SetBindGroup(render3d.PBRDrawGroup, d.draw.BindGroup())
				pass.SetBindGroup(baseColorGroup, d.texGroup)
				d.mesh.Draw(pass)
				drawn++
				mainTris += d.triCount
			}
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
				mainTris += d.triCount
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
				mainTris += d.triCount
			}
		}
		r.lastDrawn = drawn
		r.lastTotal = len(r.drawables)
		r.lastMainTris = mainTris
		r.lastOccCulled = occCulled
		r.lastOccCulledTris = occCulledTris
		r.lastOccMs = float64(time.Since(tOcc0).Microseconds()) / 1000.0
	}

	pass.End()
	t2 := time.Now()

	// Run Bloom on the 4x MSAA-resolved HDR color texture and write final image to the swapchain.
	if err := r.post.Apply(r.dev, frame, r.msaa.OutputTexture(), nil, nil); err != nil {
		fmt.Printf("post Apply err: %v\n", err)
	}
	t3 := time.Now()

	r.lastCsmMs = float64(t1.Sub(t0).Microseconds()) / 1000.0
	r.lastMainMs = float64(t2.Sub(t1).Microseconds()) / 1000.0
	r.lastPostMs = float64(t3.Sub(t2).Microseconds()) / 1000.0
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
