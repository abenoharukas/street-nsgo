package main

import (
	"fmt"
	"strings"

	"github.com/nsgo-dev/game/pkg/render3d"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/gpu"
)

// Anime dual-track material classes backed by [render3d.AnimeMaterialKind] and packed into
// StaticPaletteSlot.CustomTag via [render3d.PackAnimeCustomTag] for non-window pipelines
// (windowParallaxMode keeps CustomTag 0..5 on StaticPipeCustom2).
const (
	animeKindGouacheArch    = render3d.AnimeKindGouacheArch    // Hand-painted poster-color / gouache buildings, concrete, wood, towers
	animeKindGouacheGround  = render3d.AnimeKindGouacheGround  // Gouache roads, sidewalks, granite promenade, plazas
	animeKindGouacheFoliage = render3d.AnimeKindGouacheFoliage // Poster-color clustered foliage, hedges, trees, flowers
	animeKindCelSubject     = render3d.AnimeKindCelSubject     // 80s cel-painted foreground vehicles, vending machines, signs, street props
	animeKindLuminous       = render3d.AnimeKindLuminous       // Glowing lanterns, lamps, neon & light fixtures (suppresses ink lines, emits film halation)
)

// classifyAnimeMaterialKind assigns each scene material to either the static Gouache Background track
// or the foreground 80s Cel-Paint track (or luminous no-ink emitter).
func classifyAnimeMaterialKind(matName string, isTower, isWetGround bool) render3d.AnimeMaterialKind {
	nl := strings.ToLower(matName)

	// Luminous fixtures, lanterns, lamps, neon signage: suppress ink lines across glowing cores.
	if _, isEm := classifyEmissiveMaterial(matName); isEm {
		return animeKindLuminous
	}
	for _, kw := range []string{"lantern", "chochin", "warm_lamp", "street_lamp", "neon", "bulb", "halo", "glow", "light_strip", "headlight", "taillight"} {
		if strings.Contains(nl, kw) {
			return animeKindLuminous
		}
	}

	// Foliage, trees, hedges, flowers, grass: Studio Ghibli / Nizo Yamamoto poster-color leaf clusters.
	for _, kw := range []string{"foliage", "hedge", "flower", "leaf", "leaves", "grass", "lawn", "shrub", "bush", "planter_plant"} {
		if strings.Contains(nl, kw) {
			return animeKindGouacheFoliage
		}
	}

	// Ground, asphalt, granite promenade, sidewalks, curbs, tactile blocks: broad gouache washes.
	if isWetGround {
		return animeKindGouacheGround
	}
	for _, kw := range []string{"paver", "asphalt", "sidewalk", "road", "curb", "tactile", "plaza", "ground", "terrain"} {
		if strings.Contains(nl, kw) {
			return animeKindGouacheGround
		}
	}

	// Foreground street props, vehicles, signs, awnings, noren curtains: 80s Cel-Paint track.
	if !isTower {
		for _, kw := range []string{
			"kei_car", "car_", "vehicle", "truck", "van", "bus", "train",
			"bicycle", "bike", "scooter",
			"vending", "postbox", "mailbox", "bench", "bollard", "cone",
			"sign", "banner", "noren", "awning", "canopy", "umbrella",
			"ac_unit", "trash", "bin", "crate", "hydrant", "meter", "clock",
		} {
			if strings.Contains(nl, kw) {
				return animeKindCelSubject
			}
		}
	}

	return animeKindGouacheArch
}

// animeSurfaceHelpersWGSL wraps [render3d.AnimeSurfaceWGSL] with thin adapters that bind
// street-nsgo's [AtmosphereUniform] (`atmo`) into [render3d.AnimeEnv].
var animeSurfaceHelpersWGSL = render3d.AnimeSurfaceWGSL + `
fn street_anime_env() -> AnimeEnv {
	var env: AnimeEnv;
	env.sun_dir = atmo.sun_dir.xyz;
	env.sun_color = atmo.sun_color.rgb;
	env.hemi_sky = atmo.hemi_sky.rgb;
	env.fog_color = atmo.fog_color.rgb;
	env.rose_color = atmo.rose_color.rgb;
	env.glow_color = atmo.glow_color.rgb;
	env.glow_strength = atmo.glow_color.w;
	env.scatter_sun_dir = atmo.sky_sun_dir.xyz;
	env.afterglow = atmo.sky_sun_dir.w;
	env.night_glow = atmo.fog_color.w;
	env.fog_far = atmo.params.y;
	env.haze_enabled = atmo.params.w;
	env.exposure = atmo.params.z;
	return env;
}

fn anime_apply_aerial_haze(lit: vec3<f32>, dist: f32, view_dir: vec3<f32>) -> vec3<f32> {
	return anime_apply_layered_haze(lit, dist, view_dir, street_anime_env());
}

fn shade_anime_surface(
	world_pos: vec3<f32>,
	geom_n: vec3<f32>,
	view_dir: vec3<f32>,
	dist: f32,
	raw_base: vec3<f32>,
	mat_metal: f32,
	mat_rough: f32,
	raw_tag: f32,
	eff_shadow: f32,
	stack_occ: f32,
	damp: f32,
	puddle: f32,
	local_3d_lights: vec3<f32>,
	em_soft: vec3<f32>,
	fw_hint: f32,
) -> vec4<f32> {
	var s_in: AnimeSurfaceInput;
	s_in.world_pos = world_pos;
	s_in.geom_normal = geom_n;
	s_in.view_dir = view_dir;
	s_in.dist = dist;
	s_in.base_color = raw_base;
	s_in.metallic = mat_metal;
	s_in.roughness = mat_rough;
	s_in.raw_tag = raw_tag;
	s_in.shadow_vis = eff_shadow;
	s_in.ambient_occ = stack_occ;
	s_in.damp = damp;
	s_in.puddle = puddle;
	s_in.local_lights = local_3d_lights;
	s_in.emissive = em_soft;
	return shade_anime_surface_env(s_in, street_anime_env(), fw_hint);
}
`

// animeGBufCommonWGSL renders a lightweight 1x full-resolution Normal + AnimeClass + Depth32Float buffer
// into [render3d.AnimeGBufferTarget] from the already-culled StaticMegaBatch draw lists, reusing
// [render3d.AnimeGBufferHelpersWGSL] (`eval_anime_gbuf_class` + `encode_anime_gbuf`) while preserving
// street-nsgo's alpha-mask cutouts and per-draw emissive texture sampling at group 3.
var animeGBufCommonWGSL = render3d.CameraWGSL + render3d.LightWGSL + render3d.DepthLayerWGSL +
	render3d.StaticPaletteWGSLAt(render3d.PBRDrawGroup, 0) + render3d.AnimeGBufferHelpersWGSL + `
@group(3) @binding(0) var base_tex: texture_2d<f32>;
@group(3) @binding(1) var base_samp: sampler;
@group(3) @binding(3) var emissive_tex: texture_2d<f32>;
` + AtmosphereWGSLAt(baseColorGroup, 2) + `
struct GBufVertexIn {
	@location(0) pos: vec3<f32>,
	@location(1) normal: vec3<f32>,
	@location(2) uv: vec2<f32>,
	@location(3) mat_id: f32,
}

struct GBufVertexOut {
	@builtin(position) clip: vec4<f32>,
	@location(0) world_normal: vec3<f32>,
	@location(1) uv: vec2<f32>,
	@location(2) mat_id: f32,
}

@vertex
fn vs_anime_gbuf(in: GBufVertexIn) -> GBufVertexOut {
	var out: GBufVertexOut;
	let entry = static_palette_entry(in.mat_id);
	out.clip = apply_depth_layer(camera.view_proj * vec4<f32>(in.pos, 1.0), camera.proj, static_palette_depth_layer(entry));
	out.world_normal = in.normal;
	out.uv = in.uv;
	out.mat_id = in.mat_id;
	return out;
}
`

var animeDynGBufWGSL = animeGBufCommonWGSL + `
struct DynGBufInstanceIn {
	@location(4) m0: vec4<f32>,
	@location(5) m1: vec4<f32>,
	@location(6) m2: vec4<f32>,
	@location(7) m3: vec4<f32>,
}

@vertex
fn vs_dyn_gbuf(in: GBufVertexIn, inst: DynGBufInstanceIn) -> GBufVertexOut {
	var out: GBufVertexOut;
	let m = mat4x4<f32>(inst.m0, inst.m1, inst.m2, inst.m3);
	let wp = m * vec4<f32>(in.pos, 1.0);
	let wn = (m * vec4<f32>(in.normal, 0.0)).xyz;
	let entry = static_palette_entry(in.mat_id);
	out.clip = apply_depth_layer(camera.view_proj * wp, camera.proj, static_palette_depth_layer(entry));
	out.world_normal = wn;
	out.uv = in.uv;
	out.mat_id = in.mat_id;
	return out;
}

@fragment
fn fs_anime_gbuf(in: GBufVertexOut, @builtin(front_facing) front_facing: bool) -> @location(0) vec4<f32> {
	let entry = static_palette_entry(in.mat_id);
	var em_s = vec3<f32>(0.0);
	if (atmo.fog_color.w > 0.05) {
		em_s = textureSample(emissive_tex, base_samp, in.uv).rgb;
	}
	let cls = eval_anime_gbuf_class(entry.pbr_params.w, entry.emissive_cutoff.rgb * em_s, atmo.fog_color.w, false);
	return encode_anime_gbuf(in.world_normal, front_facing, cls);
}
`

var animeGBufOpaqueWGSL = animeGBufCommonWGSL + `
@fragment
fn fs_anime_gbuf(in: GBufVertexOut, @builtin(front_facing) front_facing: bool) -> @location(0) vec4<f32> {
	let entry = static_palette_entry(in.mat_id);
	var em_s = vec3<f32>(0.0);
	if (atmo.fog_color.w > 0.05) {
		em_s = textureSample(emissive_tex, base_samp, in.uv).rgb;
	}
	let cls = eval_anime_gbuf_class(entry.pbr_params.w, entry.emissive_cutoff.rgb * em_s, atmo.fog_color.w, false);
	return encode_anime_gbuf(in.world_normal, front_facing, cls);
}
`

var animeGBufMaskWGSL = animeGBufCommonWGSL + `
@fragment
fn fs_anime_gbuf_mask(in: GBufVertexOut, @builtin(front_facing) front_facing: bool) -> @location(0) vec4<f32> {
	let texel = textureSample(base_tex, base_samp, in.uv);
	if (texel.a < 0.45) {
		discard;
	}
	let entry = static_palette_entry(in.mat_id);
	var em_s = vec3<f32>(0.0);
	if (atmo.fog_color.w > 0.05) {
		em_s = textureSample(emissive_tex, base_samp, in.uv).rgb;
	}
	let cls = eval_anime_gbuf_class(entry.pbr_params.w, entry.emissive_cutoff.rgb * em_s, atmo.fog_color.w, false);
	return encode_anime_gbuf(in.world_normal, front_facing, cls);
}
`

var animeGBufWindowWGSL = animeGBufCommonWGSL + `
@fragment
fn fs_anime_gbuf_window(in: GBufVertexOut, @builtin(front_facing) front_facing: bool) -> @location(0) vec4<f32> {
	let entry = static_palette_entry(in.mat_id);
	let cls = eval_anime_gbuf_class(entry.pbr_params.w, vec3<f32>(0.0), atmo.fog_color.w, true);
	return encode_anime_gbuf(in.world_normal, front_facing, cls);
}
`

// animeStylePipeline manages the 1x style G-Buffer pipelines and [render3d.AnimeGBufferTarget]
// feeding [render3d.PostStack3D]'s built-in [render3d.AnimePostPass] stage.
type animeStylePipeline struct {
	gbuf           *render3d.AnimeGBufferTarget
	gbufOpaquePipe *gpu.Pipeline
	gbufDoublePipe *gpu.Pipeline
	gbufMaskPipe   *gpu.Pipeline
	gbufWindowPipe *gpu.Pipeline
	reversedZ      bool
}

func (a *animeStylePipeline) init(
	cx *core.Scope,
	dev *gpu.Device,
	sceneLayouts []*gpu.BindGroupLayout,
	reversedZ bool,
) error {
	a.reversedZ = reversedZ
	gbufOpaqueMod, err := gpu.CompileWGSL(animeGBufOpaqueWGSL)
	if err != nil {
		return fmt.Errorf("compile anime gbuf wgsl: %w", err)
	}
	gbufMaskMod, err := gpu.CompileWGSL(animeGBufMaskWGSL)
	if err != nil {
		return fmt.Errorf("compile anime gbuf mask wgsl: %w", err)
	}
	gbufWinMod, err := gpu.CompileWGSL(animeGBufWindowWGSL)
	if err != nil {
		return fmt.Errorf("compile anime gbuf window wgsl: %w", err)
	}

	staticVLayout := []gpu.VertexBufferLayout{render3d.StaticBatchVertexLayout()}
	mkGBufPipe := func(label string, mod *gpu.ShaderModule, ep string, cull gpu.CullMode) (*gpu.Pipeline, error) {
		return dev.CreatePipeline(cx, gpu.PipelineDesc{
			Label:         label,
			Layouts:       sceneLayouts,
			Vertex:        gpu.ShaderStage{Module: mod, EntryPoint: "vs_anime_gbuf"},
			Fragment:      gpu.ShaderStage{Module: mod, EntryPoint: ep},
			VertexBuffers: staticVLayout,
			SampleCount:   1,
			Primitive: gpu.PrimitiveState{
				Topology:  gpu.TopologyTriangleList,
				FrontFace: gpu.FrontCCW,
				CullMode:  cull,
			},
			DepthStencil: render3d.DepthStencilState(gpu.FormatDepth32Float, true, reversedZ),
			Targets: []gpu.ColorTargetState{{
				Format:    gpu.FormatRGBA8Unorm,
				WriteMask: gpu.ColorWriteAll,
			}},
		})
	}

	if a.gbufOpaquePipe, err = mkGBufPipe("street.anime_gbuf_opaque", gbufOpaqueMod, "fs_anime_gbuf", gpu.CullBack); err != nil {
		return err
	}
	if a.gbufDoublePipe, err = mkGBufPipe("street.anime_gbuf_double", gbufOpaqueMod, "fs_anime_gbuf", gpu.CullNone); err != nil {
		return err
	}
	if a.gbufMaskPipe, err = mkGBufPipe("street.anime_gbuf_mask", gbufMaskMod, "fs_anime_gbuf_mask", gpu.CullNone); err != nil {
		return err
	}
	if a.gbufWindowPipe, err = mkGBufPipe("street.anime_gbuf_window", gbufWinMod, "fs_anime_gbuf_window", gpu.CullBack); err != nil {
		return err
	}
	return nil
}

func (a *animeStylePipeline) ensureTarget(cx *core.Scope, dev *gpu.Device, w, h uint32) bool {
	if w == 0 || h == 0 {
		return false
	}
	if a.gbuf == nil {
		rt, err := render3d.NewAnimeGBufferTarget(cx, dev, render3d.AnimeGBufferTargetOptions{
			Label:       "street.anime_gbuf",
			Width:       w,
			Height:      h,
			DepthFormat: gpu.FormatDepth32Float,
			ReversedZ:   a.reversedZ,
		})
		if err != nil {
			return false
		}
		a.gbuf = rt
		return true
	}
	if a.gbuf.Width() != w || a.gbuf.Height() != h {
		if err := a.gbuf.Resize(dev, w, h); err != nil {
			return false
		}
	}
	return a.gbuf.Valid()
}
