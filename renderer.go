package main

import (
	"fmt"
	"image"
	"image/color"
	"math"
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

var streetShaderCommonWGSL = render3d.CameraWGSL + render3d.LightWGSL + render3d.DepthLayerWGSL + render3d.StaticPaletteWGSLAt(render3d.PBRDrawGroup, 0) + `
@group(3) @binding(0) var base_tex: texture_2d<f32>;
@group(3) @binding(1) var base_samp: sampler;
@group(3) @binding(3) var emissive_tex: texture_2d<f32>;
@group(3) @binding(9) var normal_tex: texture_2d<f32>;
@group(3) @binding(10) var mr_tex: texture_2d<f32>;
` + AtmosphereWGSLAt(baseColorGroup, 2) + render3d.CSMWGSLAt(baseColorGroup, 4) + VoxelOccWGSLAt(baseColorGroup, 13) + StackLightWGSLAt(baseColorGroup, 7) + StreetLightWGSLAt(baseColorGroup, 8) + HighriseLightWGSLAt(baseColorGroup, 11, 12) + animeSurfaceHelpersWGSL + `
struct VertexIn {
	@location(0) pos: vec3<f32>,
	@location(1) normal: vec3<f32>,
	@location(2) uv: vec2<f32>,
	@location(3) mat_id: f32,
}

struct VertexOut {
	@builtin(position) clip: vec4<f32>,
	@location(0) world_pos: vec3<f32>,
	@location(1) world_normal: vec3<f32>,
	@location(2) uv: vec2<f32>,
	@location(3) mat_id: f32,
}

@vertex
fn vs_main(in: VertexIn) -> VertexOut {
	var out: VertexOut;
	let entry = static_palette_entry(in.mat_id);
	out.clip = apply_depth_layer(camera.view_proj * vec4<f32>(in.pos, 1.0), camera.proj, static_palette_depth_layer(entry));
	out.world_pos = in.pos;
	out.world_normal = in.normal;
	out.uv = in.uv;
	out.mat_id = in.mat_id;
	return out;
}
`

var streetLitHelperWGSL = `
fn shade_street_surface(in: VertexOut, texel: vec4<f32>, front_facing: bool) -> vec4<f32> {
	let pbr_draw = static_palette_entry(in.mat_id);
	let em_texel = textureSample(emissive_tex, base_samp, in.uv);
	let norm_sample = textureSample(normal_tex, base_samp, in.uv).rgb;
	let mr_sample = textureSample(mr_tex, base_samp, in.uv);
	let dp1 = dpdx(in.world_pos);
	let dp2 = dpdy(in.world_pos);
	let duv1 = dpdx(in.uv);
	let duv2 = dpdy(in.uv);

	let base_color = pbr_draw.base_color.rgb * texel.rgb;
	let mat_metal = clamp(pbr_draw.pbr_params.x * mr_sample.b, 0.0, 1.0);
	let raw_rough = clamp(pbr_draw.pbr_params.y * mr_sample.g, 0.04, 1.0);

	let to_eye = camera.eye.xyz - in.world_pos * camera.eye.w;
	let dist = length(to_eye);
	let view_dir = select(vec3<f32>(0.0, 0.0, 1.0), to_eye / dist, dist > 0.0001);

	let raw_n = normalize(in.world_normal);
	let geom_n = select(-raw_n, raw_n, front_facing);
	// Geometric Specular AA: widen roughness on sub-pixel / thin diagonal geometry (e.g. diamond lattice)
	// using screen-space normal derivatives to eliminate sparkling/shimmering when moving the camera.
	let dndx = dpdx(geom_n);
	let dndy = dpdy(geom_n);
	let n_var = max(dot(dndx, dndx), dot(dndy, dndy));
	let mat_rough = sqrt(clamp(raw_rough * raw_rough + min(n_var * 0.5, 0.25), 0.0016, 1.0));

	var mapped_n = geom_n;
	if (dist < 52.0 && atmo.hemi_ground.w <= 0.5) {
		mapped_n = eval_cotangent_normal(geom_n, dp1, dp2, duv1, duv2, norm_sample, 0.48);
	}
	let ndl_probe = dot(geom_n, normalize(atmo.sun_dir.xyz));
	let fw_hint = abs(dpdx(ndl_probe)) + abs(dpdy(ndl_probe));

	let wet_flag = anime_unpack_wet_flag(pbr_draw.pbr_params.w);
	let dw = eval_drenched_wet(in.world_pos, geom_n, mapped_n, base_color, mat_rough, mat_metal, dist, wet_flag);
	let eff_base = dw.base;
	let eff_normal = dw.normal;
	let eff_rough = dw.roughness;
	let eff_metal = dw.metallic;

	let night_t = clamp(atmo.fog_color.w / 1.25, 0.0, 1.0);
	let v_depth = csm_view_depth(in.world_pos);
	var shadow_vis = 1.0;
	if (v_depth > 0.0 && v_depth < csm.light_dir.w && night_t < 0.88) {
		shadow_vis = sample_csm_shadow(in.world_pos, geom_n);
	}
	let stack_occ = eval_stack_interior_occlusion(in.world_pos, geom_n);
	let eff_shadow = mix(shadow_vis, 1.0, night_t * 0.85);

	let stack_lit = eval_stack_lights(
		in.world_pos,
		mapped_n,
		view_dir,
		eff_base,
		eff_metal,
		eff_rough,
	) + eval_stack_sky_bounce(
		in.world_pos,
		mapped_n,
		eff_base,
		eff_metal,
	);
	let street_lit = eval_street_lights(
		in.world_pos,
		eff_normal,
		view_dir,
		eff_base,
		eff_metal,
		eff_rough,
		dw.damp,
		dist,
	);
	let corridor_gi = eval_street_corridor_gi(
		in.world_pos,
		eff_normal,
		view_dir,
		eff_base,
		eff_metal,
		dist,
	);

	let house_lit = eval_highrise_lights(
		in.world_pos,
		in.world_normal,
		view_dir,
		eff_base,
		in.mat_id,
	);

	let em_raw = pbr_draw.emissive_cutoff.rgb * em_texel.rgb * atmo.fog_color.w;
	let em_luma = dot(em_raw, vec3<f32>(0.2126, 0.7152, 0.0722));
	let em_soft = em_raw / (1.0 + em_luma * 0.42 * night_t);

	if (atmo.hemi_ground.w > 0.5) {
		return shade_anime_surface(
			in.world_pos,
			geom_n,
			view_dir,
			dist,
			base_color,
			mat_metal,
			mat_rough,
			pbr_draw.pbr_params.w,
			eff_shadow,
			stack_occ,
			dw.damp,
			dw.puddle,
			stack_lit + street_lit + corridor_gi + house_lit,
			em_soft,
			fw_hint,
		);
	}

	let ibl_rough = mix(eff_rough, max(eff_rough, 0.28), dw.damp * 0.65);
	let direct_lit = shade_pbr_shadowed(
		in.world_pos,
		eff_normal,
		view_dir,
		eff_base,
		eff_metal,
		eff_rough,
		eff_shadow * stack_occ,
	);
	let ibl_raw = eval_hemisphere_ibl(
		eff_normal,
		view_dir,
		eff_base,
		eff_metal,
		ibl_rough,
	) * mix(stack_occ, 1.0, 0.16);
	let ibl_luma = dot(ibl_raw, vec3<f32>(0.2126, 0.7152, 0.0722));
	let ibl_lit = mix(ibl_raw, vec3<f32>(ibl_luma * 0.96, ibl_luma * 0.98, ibl_luma * 1.04), dw.damp * 0.55);

	var lit = direct_lit + ibl_lit + stack_lit + street_lit + corridor_gi + house_lit + em_soft;
	lit = apply_aerial_fog(lit, dist, view_dir);

	let exposed = lit * atmo.params.z;
	let mapped = aces_tonemap(exposed);
	let srgb = min(linear_to_srgb(mapped), vec3<f32>(0.97, 0.97, 0.97));
	let hdr_boost = min(max(exposed - vec3<f32>(1.25, 1.25, 1.25), vec3<f32>(0.0, 0.0, 0.0)) * 0.10, vec3<f32>(0.20, 0.20, 0.20));
	return vec4<f32>(srgb + hdr_boost, 1.0);
}
`

// streetShaderWGSL has NO discard so Apple Silicon hardware Early-Z & TBDR Hidden-Surface Removal
// run at full speed across all 99% solid opaque meshes.
var streetShaderWGSL = streetShaderCommonWGSL + streetLitHelperWGSL + `
@fragment
fn fs_main(in: VertexOut, @builtin(front_facing) front_facing: bool) -> @location(0) vec4<f32> {
	let texel = textureSample(base_tex, base_samp, in.uv);
	return shade_street_surface(in, texel, front_facing);
}
`

var streetDynShaderWGSL = streetShaderCommonWGSL + `
struct DynInstanceIn {
	@location(4) m0: vec4<f32>,
	@location(5) m1: vec4<f32>,
	@location(6) m2: vec4<f32>,
	@location(7) m3: vec4<f32>,
}

@vertex
fn vs_dyn(in: VertexIn, inst: DynInstanceIn) -> VertexOut {
	var out: VertexOut;
	let m = mat4x4<f32>(inst.m0, inst.m1, inst.m2, inst.m3);
	let wp = m * vec4<f32>(in.pos, 1.0);
	let wn = (m * vec4<f32>(in.normal, 0.0)).xyz;
	let entry = static_palette_entry(in.mat_id);
	out.clip = apply_depth_layer(camera.view_proj * wp, camera.proj, static_palette_depth_layer(entry));
	out.world_pos = wp.xyz;
	out.world_normal = wn;
	out.uv = in.uv;
	out.mat_id = in.mat_id;
	return out;
}
` + streetLitHelperWGSL + `
@fragment
fn fs_main(in: VertexOut, @builtin(front_facing) front_facing: bool) -> @location(0) vec4<f32> {
	let texel = textureSample(base_tex, base_samp, in.uv);
	return shade_street_surface(in, texel, front_facing);
}
`

// streetMaskShaderWGSL handles AlphaMode == "MASK" cutout materials separately so discard never penalizes opaque geometry.
var streetMaskShaderWGSL = streetShaderCommonWGSL + streetLitHelperWGSL + `
@fragment
fn fs_mask(in: VertexOut, @builtin(front_facing) front_facing: bool) -> @location(0) vec4<f32> {
	let texel = textureSample(base_tex, base_samp, in.uv);
	if (texel.a < 0.45) {
		discard;
	}
	return shade_street_surface(in, texel, front_facing);
}
`

// streetAlphaShaderWGSL renders standard alpha-blended PBR surfaces (e.g. curtain wall glass).
var streetAlphaShaderWGSL = streetShaderCommonWGSL + `
@fragment
fn fs_alpha(in: VertexOut) -> @location(0) vec4<f32> {
	let pbr_draw = static_palette_entry(in.mat_id);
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
	let night_t_alpha = clamp(atmo.fog_color.w / 1.25, 0.0, 1.0);
	let v_depth_alpha = csm_view_depth(in.world_pos);
	var shadow_vis = 1.0;
	if (v_depth_alpha > 0.0 && v_depth_alpha < csm.light_dir.w && night_t_alpha < 0.88) {
		shadow_vis = sample_csm_shadow(in.world_pos, in.world_normal);
	}

	// Keep inner void curtain-wall glazing transparent (no diffuse white milk-wash) so all 9 storeys
	// of mullions, transoms, spandrels, warm rooms & ceiling soffits read crisply inside the cutouts.
	let glass_void_keep = 1.0 - stack_void_portal_mask(in.world_pos) * 0.88;
	let glass_scatter = eval_stack_glass_scatter(in.world_pos, in.world_normal, view_dir) * glass_void_keep +
		eval_street_glass_glow(in.world_pos, in.world_normal, view_dir);
	let stack_glass_lit = (eval_stack_lights(
		in.world_pos,
		in.world_normal,
		view_dir,
		base_color,
		pbr_draw.pbr_params.x,
		pbr_draw.pbr_params.y,
	) + eval_stack_sky_bounce(
		in.world_pos,
		in.world_normal,
		base_color,
		pbr_draw.pbr_params.x,
	)) * (0.28 * glass_void_keep);
	let street_glass_lit = eval_street_lights(
		in.world_pos,
		in.world_normal,
		view_dir,
		base_color,
		pbr_draw.pbr_params.x,
		pbr_draw.pbr_params.y,
		0.0,
		dist,
	) * 0.65;

	let night_glass_ibl = mix(1.0, 0.55, clamp(atmo.fog_color.w / 1.25, 0.0, 1.0));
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
	) * night_glass_ibl + stack_glass_lit + street_glass_lit + glass_scatter + pbr_draw.emissive_cutoff.rgb * em_texel.rgb * atmo.fog_color.w;

	let g_coord = (in.world_pos.x + in.world_pos.z + in.world_pos.y * 1.15) * 0.16;
	let g_fw = abs(dpdx(g_coord)) + abs(dpdy(g_coord));
	if (atmo.hemi_ground.w > 0.5) {
		let bands = anime_glass_bands(g_coord, g_fw);
		var a_glass = lit + vec3<f32>(0.75, 0.86, 1.04) * (bands * mix(0.36, 0.14, night_t_alpha));
		a_glass = anime_apply_aerial_haze(a_glass, dist, view_dir);
		return vec4<f32>(anime_tonemap_srgb(a_glass * atmo.params.z), alpha);
	}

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
	let pbr_draw = static_palette_entry(in.mat_id);
	let radial_d = length(in.uv - vec2<f32>(0.5, 0.5)) * 2.0;
	if (radial_d >= 1.0) {
		discard;
	}
	let texel = textureSample(base_tex, base_samp, in.uv);
	if (texel.a <= 0.002) {
		discard;
	}
	let em_texel = textureSample(emissive_tex, base_samp, in.uv);
	let glow = pbr_draw.emissive_cutoff.rgb * em_texel.rgb + pbr_draw.base_color.rgb * texel.rgb * 0.95;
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

// streetLanternShaderWGSL renders translucent paper chochin lanterns with an internal center
// point-bulb hot core, warm amber-orange falloff toward the rims and caps, and crisp ink lettering.
var streetLanternShaderWGSL = streetShaderCommonWGSL + `
@fragment
fn fs_lantern(in: VertexOut) -> @location(0) vec4<f32> {
	let pbr_draw = static_palette_entry(in.mat_id);
	let texel = textureSample(base_tex, base_samp, in.uv);
	if (texel.a < 0.45) {
		discard;
	}
	let base_color = pbr_draw.base_color.rgb * texel.rgb;
	let to_eye = camera.eye.xyz - in.world_pos * camera.eye.w;
	let dist = length(to_eye);
	let view_dir = select(vec3<f32>(0.0, 0.0, 1.0), to_eye / dist, dist > 0.0001);
	let night_t = clamp(atmo.fog_color.w / 1.25, 0.0, 1.0);
	var shadow_vis = 1.0;
	if (dist < 160.0 && night_t < 0.88) {
		shadow_vis = sample_csm_shadow(in.world_pos, in.world_normal);
	}

	// Keep outer surface lighting subtle at night so the lantern is lit from inside by its center bulb,
	// not washed out into a flat white electronic shell by its own external street light.
	let direct_lit = shade_pbr_shadowed(
		in.world_pos,
		in.world_normal,
		view_dir,
		base_color,
		pbr_draw.pbr_params.x,
		pbr_draw.pbr_params.y,
		shadow_vis,
	);
	let ibl_lit = eval_hemisphere_ibl(
		in.world_normal,
		view_dir,
		base_color,
		pbr_draw.pbr_params.x,
		pbr_draw.pbr_params.y,
	) * mix(1.0, 0.45, night_t);

	// Single pinpoint bulb suspended at the exact center inside the curved washi lantern:
	// r2 measures angular/vertical distance away from the center bulb line-of-sight.
	let n = normalize(in.world_normal);
	let facing = clamp(abs(dot(n, view_dir)), 0.0, 1.0);
	let uv_dy = abs(fract(in.uv.y) * 2.0 - 1.0);
	let vert_off = max(abs(n.y), uv_dy * 0.65);
	let r2 = (1.0 - facing) * 2.2 + vert_off * vert_off * 2.0;

	// Tight pinpoint bulb core at the very center + smooth natural falloff across the washi paper.
	let bulb = exp(-r2 * 10.5);
	let scatter = 1.0 / (1.0 + r2 * 3.4);

	// Warm translucent paper gradient: bright center bulb, rich warm-cream mid body, darker amber rims.
	let paper_glow = base_color * vec3<f32>(1.0, 0.80, 0.52) * (0.18 + 0.78 * scatter);
	let bulb_hot = base_color * vec3<f32>(1.0, 0.96, 0.85) * (bulb * 2.90);
	let lantern_em = (paper_glow + bulb_hot) * atmo.fog_color.w;

	if (atmo.hemi_ground.w > 0.5) {
		// Cel-banded chochin paper lantern: crisp hot center core + warm coral-amber paper step + halation boost
		let cel_bulb = smoothstep(0.28, 0.46, bulb);
		let cel_body = smoothstep(0.18, 0.34, scatter);
		let cel_em = (base_color * vec3<f32>(1.04, 0.66, 0.36) * (0.26 + 0.74 * cel_body) +
			base_color * vec3<f32>(1.06, 0.96, 0.80) * (cel_bulb * 2.65)) * atmo.fog_color.w;
		var a_lit = direct_lit * 0.65 + ibl_lit * 0.75 + cel_em;
		a_lit = anime_apply_aerial_haze(a_lit, dist, view_dir);
		let a_exp = a_lit * atmo.params.z;
		let a_srgb = anime_tonemap_srgb(a_exp);
		let a_hdr = base_color * vec3<f32>(1.0, 0.85, 0.60) * ((0.30 + cel_bulb * 0.65) * night_t);
		return vec4<f32>(a_srgb + a_hdr, 1.0);
	}

	var lit = direct_lit + ibl_lit + lantern_em;
	lit = apply_aerial_fog(lit, dist, view_dir);

	let exposed = lit * atmo.params.z;
	let mapped = aces_tonemap(exposed);
	let srgb = linear_to_srgb(mapped);
	// Soft bloom concentrated at the center bulb spot, zero harsh wash on the outer paper rims.
	let hdr_boost = base_color * vec3<f32>(1.0, 0.92, 0.74) * (bulb * night_t * 0.38);
	return vec4<f32>(srgb + hdr_boost, 1.0);
}
`

// streetLampShaderWGSL adds an HDR halo to the globe streetlamps. The core
// still reads white, but the extra energy crosses the bloom threshold so the
// post stack blooms these lamps and nothing else.
var streetLampShaderWGSL = streetShaderCommonWGSL + streetLitHelperWGSL + `
@fragment
fn fs_lamp(in: VertexOut, @builtin(front_facing) front_facing: bool) -> @location(0) vec4<f32> {
	let texel = textureSample(base_tex, base_samp, in.uv);
	let lit = shade_street_surface(in, texel, front_facing);
	let night_t = clamp(atmo.fog_color.w / 1.25, 0.0, 1.0);
	let to_cam = camera.eye.xyz - in.world_pos * camera.eye.w;
	let dist = length(to_cam);
	let view_dir = to_cam / max(dist, 0.001);
	let facing = clamp(abs(dot(normalize(in.world_normal), view_dir)), 0.0, 1.0);
	let fog_t = select(
		0.0,
		clamp((dist - atmo.params.x) / max(atmo.params.y - atmo.params.x, 1.0), 0.0, 0.86),
		atmo.params.w > 0.5,
	);
	let rim_amber = vec3<f32>(1.0, 0.50, 0.12);
	let core_gold = vec3<f32>(1.0, 0.82, 0.44);
	let glow = mix(rim_amber, core_gold, facing * facing) * (night_t * 2.9 * (1.0 - fog_t));
	return vec4<f32>(lit.rgb + glow, 1.0);
}
`

// streetSSRDepthWGSL renders half-resolution world-space position-only scene depth buffers for wet-road SSR:
//   - vs_ssr_depth: merged raymarch depth (excludes road ribbons so grazing rays never self-intersect)
//   - vs_ssr_occ_depth: exact batched-mesh foreground occlusion depth with +0.00025*w bias so every visible
//     road/sidewalk triangle passes 100% cleanly against itself while poles/curbs/lanterns/walls occlude cleanly!
var streetSSRDepthWGSL = render3d.CameraWGSL + `
struct DepthVertexIn {
	@location(0) pos: vec3<f32>,
	@location(1) normal: vec3<f32>,
	@location(2) uv: vec2<f32>,
}

@vertex
fn vs_ssr_depth(in: DepthVertexIn) -> @builtin(position) vec4<f32> {
	return camera.view_proj * vec4<f32>(in.pos, 1.0);
}
`

var streetSSROccDepthWGSL = render3d.CameraWGSL + `
struct OccDepthVertexIn {
	@location(0) pos: vec3<f32>,
	@location(1) normal: vec3<f32>,
	@location(2) uv: vec2<f32>,
	@location(3) mat_id: f32,
}

@vertex
fn vs_ssr_occ_depth(in: OccDepthVertexIn) -> @builtin(position) vec4<f32> {
	let to_p = in.pos - camera.eye.xyz;
	let d = length(to_p);
	let dir = select(vec3<f32>(0.0, 0.0, -1.0), to_p / d, d > 0.001);
	let pushed = in.pos + dir * 0.16;
	return camera.view_proj * vec4<f32>(pushed, 1.0);
}
`

// streetWetSSRShaderWGSL renders real 3D Screen-Space Reflections over wet roads/sidewalks/plazas,
// combining GLB herringbone granite paver normalMaps + playground-street.ts DRENCHED_WET_LAYER puddles & ripples.
var streetWetSSRShaderWGSL = render3d.CameraWGSL + render3d.StaticPaletteWGSLAt(render3d.PBRDrawGroup, 0) + `
@group(1) @binding(0) var ssr_scene_tex: texture_2d<f32>;
@group(1) @binding(1) var ssr_depth_tex: texture_depth_2d;
@group(1) @binding(2) var ssr_linear_samp: sampler;
@group(1) @binding(3) var ssr_point_samp: sampler;

@group(3) @binding(0) var base_tex: texture_2d<f32>;
@group(3) @binding(1) var base_samp: sampler;
@group(3) @binding(3) var emissive_tex: texture_2d<f32>;
@group(3) @binding(9) var normal_tex: texture_2d<f32>;
@group(3) @binding(10) var mr_tex: texture_2d<f32>;
` + AtmosphereWGSLAt(baseColorGroup, 2) + render3d.CSMWGSLAt(baseColorGroup, 4) + VoxelOccWGSLAt(baseColorGroup, 13) + StackLightWGSLAt(baseColorGroup, 7) + StreetLightWGSLAt(baseColorGroup, 8) + `
struct WetVertexIn {
	@location(0) pos: vec3<f32>,
	@location(1) normal: vec3<f32>,
	@location(2) uv: vec2<f32>,
	@location(3) mat_id: f32,
}

struct WetVertexOut {
	@builtin(position) clip: vec4<f32>,
	@location(0) world_pos: vec3<f32>,
	@location(1) world_normal: vec3<f32>,
	@location(2) uv: vec2<f32>,
	@location(3) mat_id: f32,
}

@vertex
fn vs_wet_coat(in: WetVertexIn) -> WetVertexOut {
	var out: WetVertexOut;
	out.clip = camera.view_proj * vec4<f32>(in.pos, 1.0);
	out.world_pos = in.pos;
	out.world_normal = in.normal;
	out.uv = in.uv;
	out.mat_id = in.mat_id;
	return out;
}

fn wet_srgb_encode(x: vec3<f32>) -> vec3<f32> {
	let c = clamp(x, vec3<f32>(0.0, 0.0, 0.0), vec3<f32>(1.0, 1.0, 1.0));
	let lo = c * 12.92;
	let hi = 1.055 * pow(c, vec3<f32>(1.0 / 2.4)) - vec3<f32>(0.055);
	return select(hi, lo, c <= vec3<f32>(0.0031308));
}

fn ssr_linear_z(d: f32) -> f32 {
	// PerspectiveProjection(near=0.5, far=6000.0) in [0, 1] NDC depth.
	return 3000.0 / max(6000.0 - d * 5999.5, 0.001);
}

// 6-tap smooth anisotropic GGX kernel at half-res (combined with bilinear upsampling = 24x effective filter).
fn sample_ssr_aniso(uv: vec2<f32>, rough: f32, hit_t: f32, jitter: f32) -> vec3<f32> {
	let dist_f = clamp(0.35 + hit_t * 0.025, 0.35, 1.65);
	let rx = min(rough * dist_f * 0.065, 0.014);
	let ry = min(rough * dist_f * 0.24, 0.050);
	let lo = vec2<f32>(0.002, 0.002);
	let hi = vec2<f32>(0.998, 0.998);
	let base_ang = jitter * 1.0471975;

	var acc = vec3<f32>(0.0, 0.0, 0.0);
	var wsum: f32 = 0.0;
	for (var i: i32 = 0; i < 6; i = i + 1) {
		let fi = f32(i);
		let r = sqrt((fi + 0.4) / 6.0);
		let theta = fi * 2.3999632 + base_ang;
		let offset = vec2<f32>(cos(theta) * r * rx, sin(theta) * r * ry);
		let suv = clamp(uv + offset, lo, hi);
		let w = 1.20 - 0.55 * r;
		let c = textureSampleLevel(ssr_scene_tex, ssr_linear_samp, suv, 0.0).rgb;
		let luma = dot(c, vec3<f32>(0.2126, 0.7152, 0.0722));
		let hdr_c = c * (1.0 + smoothstep(0.60, 1.12, luma) * 1.25);
		acc = acc + hdr_c * w;
		wsum = wsum + w;
	}
	return acc / max(wsum, 0.001);
}

// Analytic 3D world-space continuation for reflection rays that exit the camera's screen frustum
// (e.g. foreground road/sidewalk rays pointing up at overhead lanterns, 2F windows, signs, facades & wet sky).
fn eval_offscreen_wet_refl(world_pos: vec3<f32>, refl: vec3<f32>, rough: f32, sky_srgb: vec3<f32>) -> vec3<f32> {
	let night_t = clamp(atmo.fog_color.w / 1.25, 0.0, 1.0);
	// Wet overcast sky sheen so horizontal puddles glisten against darker damp stone joints even under open sky.
	var bg_srgb = sky_srgb * 1.12 + vec3<f32>(0.026, 0.034, 0.052) * clamp(atmo.params.z, 0.5, 1.4);

	// Smoothly attenuated Shotengai left/right building corridor wall proxy (zero hard distance or angle cutoffs!).
	let corr_x = 1.0 - smoothstep(11.0, 16.5, abs(world_pos.x));
	let corr_z = smoothstep(70.0, 105.0, world_pos.z) * (1.0 - smoothstep(485.0, 525.0, world_pos.z));
	let rx_fade = smoothstep(0.04, 0.20, abs(refl.x));
	let corr_w = corr_x * corr_z * rx_fade;
	if (corr_w > 0.005) {
		let wall_x = select(-11.5, 11.5, refl.x > 0.0);
		let t_wall = (wall_x - world_pos.x) / select(-max(abs(refl.x), 0.001), max(abs(refl.x), 0.001), refl.x > 0.0);
		if (t_wall > 0.4 && t_wall < 44.0) {
			let t_fade = smoothstep(0.4, 3.2, t_wall) * (1.0 - smoothstep(18.0, 44.0, t_wall));
			let wpos = world_pos + refl * t_wall;
			let wh = wpos.y - shotengai_road_y(wpos.z);
			let h_fade = smoothstep(-2.0, 0.8, wh) * (1.0 - smoothstep(11.0, 16.5, wh));
			let wall_hit = corr_w * t_fade * h_fade;
			if (wall_hit > 0.005) {
				let wall_night = wet_srgb_encode(aces_tonemap(vec3<f32>(0.15, 0.12, 0.10) * atmo.params.z));
				let wall_day = sky_srgb * 0.64;
				let wall_srgb = mix(wall_day, wall_night, night_t);
				bg_srgb = mix(bg_srgb, wall_srgb, wall_hit * 0.72);
			}
		}
	}

	if (night_t <= 0.01 || !street_in_bounds(world_pos)) {
		return bg_srgb;
	}

	// Query nearby 3D world-space street lights (lamps, lanterns, lit 2F/3F windows, 1F shopfronts, glowing signs)
	// along the exact 3D reflection ray cone so off-screen overhead lights keep reflecting seamlessly!
	let probe_z = world_pos.z + refl.z * 9.0;
	let max_s = max(street_lights.bounds_max.w - 1.0, 0.0);
	let sz = u32(clamp((probe_z - street_lights.bounds_min.z) * street_lights.bounds_min.w, 0.0, max_s));
	let meta = street_lights.slice_meta[sz];
	let idx_start = meta.z;
	let idx_end = meta.w;
	if (idx_end <= idx_start) {
		return bg_srgb;
	}

	var light_lin = vec3<f32>(0.0, 0.0, 0.0);
	var k: u32 = idx_start;
	for (var step: u32 = 0u; step < 192u; step = step + 1u) {
		if (k >= idx_end) {
			break;
		}
		let Lgt = street_lights.lights[k];
		let to_l = Lgt.pos_rad.xyz - world_pos;
		let t_proj = dot(to_l, refl);
		if (t_proj > 0.4 && t_proj < 42.0) {
			let t_env = smoothstep(0.4, 1.6, t_proj) * (1.0 - smoothstep(28.0, 42.0, t_proj));
			let delta = to_l - refl * t_proj;
			let kind_w = Lgt.color_kind.w;
			let is_lamp_or_lantern = kind_w < 1.5;
			let is_shop = kind_w > 2.5 && kind_w < 3.5;
			let em_r = select(select(0.95, 1.55, is_shop), 0.42, is_lamp_or_lantern);
			let sigma_lat = 0.24 + t_proj * (0.042 + rough * 0.20);
			let sigma_vert = 0.48 + t_proj * (0.13 + rough * 0.52);
			let u_lat = max(length(delta.xz) - em_r * 0.45, 0.0) / sigma_lat;
			let u_vert = max(abs(delta.y) - em_r * 0.65, 0.0) / sigma_vert;
			if (u_lat < 2.8 && u_vert < 2.8) {
				let w = t_env * exp(-0.5 * (u_lat * u_lat + u_vert * u_vert)) / (1.0 + 0.04 * t_proj);
				let gain = select(select(0.52, 0.42, is_shop), 0.85, is_lamp_or_lantern);
				light_lin = light_lin + Lgt.color_kind.rgb * (w * gain);
			}
		}
		k = k + 1u;
	}

	let light_luma = dot(light_lin, vec3<f32>(0.2126, 0.7152, 0.0722));
	let soft_lin = light_lin / (1.0 + light_luma * 0.28);
	let light_srgb = wet_srgb_encode(aces_tonemap(soft_lin * atmo.params.z * 0.95));
	return min(bg_srgb + light_srgb, vec3<f32>(1.38, 1.38, 1.38));
}

@fragment
fn fs_wet_ssr_coat(in: WetVertexOut) -> @location(0) vec4<f32> {
	let pbr_draw = static_palette_entry(in.mat_id);
	let geom_n = normalize(in.world_normal);
	if (geom_n.y < 0.90) {
		discard;
	}
	let slope_w = smoothstep(0.90, 0.95, geom_n.y);
	let to_eye = camera.eye.xyz - in.world_pos * camera.eye.w;
	let dist = length(to_eye);
	if (dist > 340.0) {
		discard;
	}
	let norm_sample = textureSample(normal_tex, base_samp, in.uv).rgb;
	let mr_sample = textureSample(mr_tex, base_samp, in.uv);
	let dp1 = dpdx(in.world_pos);
	let dp2 = dpdy(in.world_pos);
	let duv1 = dpdx(in.uv);
	let duv2 = dpdy(in.uv);

	let mapped_n = eval_cotangent_normal(geom_n, dp1, dp2, duv1, duv2, norm_sample, 0.48);
	let mat_rough = clamp(pbr_draw.pbr_params.y * mr_sample.g, 0.04, 1.0);
	let mat_metal = clamp(pbr_draw.pbr_params.x * mr_sample.b, 0.0, 1.0);

	let dw = eval_drenched_wet(in.world_pos, geom_n, mapped_n, vec3<f32>(0.5), mat_rough, mat_metal, dist, 1.0);
	if (dw.damp <= 0.02) {
		discard;
	}
	let view_dir = select(vec3<f32>(0.0, 0.0, 1.0), to_eye / dist, dist > 0.0001);

	let wet_n = dw.normal;
	var refl = reflect(-view_dir, wet_n);
	let n_dot_r = dot(refl, geom_n);
	if (n_dot_r < 0.025) {
		refl = normalize(refl + geom_n * (0.025 - n_dot_r));
	}

	// Interleaved gradient noise per pixel eliminates raymarch banding across 4x MSAA samples.
	let ign = fract(52.9829189 * fract(dot(in.clip.xy, vec2<f32>(0.06711056, 0.00583715))));

	let ray_orig = in.world_pos + geom_n * (0.08 + dist * 0.002);
	var step_len: f32 = 0.38;
	var prev_t: f32 = 0.05;
	var t: f32 = step_len * (0.55 + 0.45 * ign);

	var hit = false;
	var hit_uv = vec2<f32>(0.5, 0.5);
	var hit_t: f32 = 40.0;
	var last_in_uv = vec2<f32>(0.5, 0.2);
	var had_in_uv = false;
	var exited_screen = false;

	for (var i: i32 = 0; i < 24; i = i + 1) {
		if (t > 440.0) {
			break;
		}
		let spos = ray_orig + refl * t;
		let clip = camera.view_proj * vec4<f32>(spos, 1.0);
		if (clip.w <= 1.02) {
			exited_screen = true;
			break;
		}
		let ndc = clip.xyz / clip.w;
		let suv = vec2<f32>(ndc.x * 0.5 + 0.5, 0.5 - ndc.y * 0.5);
		if (suv.x < 0.0 || suv.x > 1.0 || suv.y < 0.0 || suv.y > 1.0) {
			exited_screen = true;
			break;
		}
		last_in_uv = suv;
		had_in_uv = true;

		let sd = textureSampleLevel(ssr_depth_tex, ssr_point_samp, suv, 0);
		if (t >= 1.45 && (t >= 3.2 || refl.y * t >= 0.42) && sd < 0.9999 && ndc.z >= sd) {
			let scene_z = ssr_linear_z(sd);
			let diff = clip.w - scene_z;
			let tol = clamp(step_len * 2.15, 0.45, 5.8);
			if (diff >= 0.04 && diff <= tol) {
				var lo = prev_t;
				var hi = t;
				var best_uv = suv;
				var best_t = t;
				for (var b: i32 = 0; b < 4; b = b + 1) {
					let mid = 0.5 * (lo + hi);
					let mpos = ray_orig + refl * mid;
					let mclip = camera.view_proj * vec4<f32>(mpos, 1.0);
					if (mclip.w <= 1.02) {
						lo = mid;
						continue;
					}
					let mndc = mclip.xyz / mclip.w;
					let muv = vec2<f32>(mndc.x * 0.5 + 0.5, 0.5 - mndc.y * 0.5);
					if (muv.x < 0.0 || muv.x > 1.0 || muv.y < 0.0 || muv.y > 1.0) {
						hi = mid;
						continue;
					}
					let msd = textureSampleLevel(ssr_depth_tex, ssr_point_samp, muv, 0);
					if (msd < 0.9999 && mndc.z >= msd) {
						hi = mid;
						best_uv = muv;
						best_t = mid;
					} else {
						lo = mid;
					}
				}
				hit = true;
				hit_uv = best_uv;
				hit_t = best_t;
				break;
			}
		}
		prev_t = t;
		t = t + step_len;
		step_len = step_len * 1.205;
	}

	// Analytic twilight sky fallback matching SkyDome's exact tone curve for off-screen rays.
	let sky_dir = normalize(vec3<f32>(refl.x, max(refl.y + 0.08, 0.03), refl.z));
	let raw_sky = sample_sky_dir(sky_dir);
	let sky_luma = dot(raw_sky, vec3<f32>(0.2126, 0.7152, 0.0722));
	let muted_sky = mix(raw_sky, vec3<f32>(sky_luma * 0.98, sky_luma * 1.00, sky_luma * 1.04), 0.55);
	let sky_srgb = wet_srgb_encode(aces_tonemap(muted_sky * atmo.params.z * 0.72));

	var refl_col = sky_srgb;
	if (hit) {
		let ssr_col = sample_ssr_aniso(hit_uv, dw.roughness, hit_t, ign);
		let ex = smoothstep(0.0, 0.05, hit_uv.x) * (1.0 - smoothstep(0.95, 1.0, hit_uv.x));
		let ey = smoothstep(0.0, 0.10, hit_uv.y) * (1.0 - smoothstep(0.94, 1.0, hit_uv.y));
		let edge_w = ex * ey;
		if (edge_w >= 0.99) {
			refl_col = ssr_col;
		} else {
			let off_col = eval_offscreen_wet_refl(in.world_pos, refl, dw.roughness, sky_srgb);
			refl_col = mix(off_col, ssr_col, edge_w);
		}
	} else {
		var off_col = eval_offscreen_wet_refl(in.world_pos, refl, dw.roughness, sky_srgb);
		if (had_in_uv && !exited_screen) {
			let far_t = smoothstep(75.0, 195.0, t);
			let ex = smoothstep(0.0, 0.08, last_in_uv.x) * (1.0 - smoothstep(0.92, 1.0, last_in_uv.x));
			let ey = smoothstep(0.0, 0.14, last_in_uv.y) * (1.0 - smoothstep(0.90, 1.0, last_in_uv.y));
			let far_col = sample_ssr_aniso(last_in_uv, max(dw.roughness, 0.11), 95.0, ign);
			off_col = mix(off_col, far_col, far_t * ex * ey * 0.72);
		}
		refl_col = off_col;
	}

	let dist_atten = (1.0 - smoothstep(220.0, 340.0, dist)) * slope_w;
	let ndotv = clamp(dot(wet_n, view_dir), 0.001, 1.0);
	let omv = 1.0 - ndotv;
	let omv3 = omv * omv * omv;
	let omv4 = omv3 * omv;
	// Thin dielectric water-film Fresnel: keeps granite stone paver texture visible in foreground
	// while standing puddles & wet paver tops keep continuous water sheen all the way to the camera's feet.
	if (atmo.hemi_ground.w > 0.5) {
		// 80s Anime Water-Wave Ribbon Reflections: world-anchored wet puddles with distance band-limiting
		// so rotating the camera never slides waves across asphalt and distant roads never shimmer.
		let t_wave = atmo.hemi_sky.w * 0.45;
		let wp = in.world_pos.xz;
		let wave_fade = 1.0 - smoothstep(28.0, 115.0, dist);
		let warp = pg_wet_noise(vec2<f32>(wp.x * 0.30, wp.y * 0.30 + t_wave * 0.8)) - 0.5;
		let wave_field = pg_wet_fbm2(vec2<f32>(wp.x * 0.28 + warp * 1.1, wp.y * 0.55 - t_wave * 1.1));
		let ribbon = mix(0.45, smoothstep(0.44, 0.50, wave_field), wave_fade);
		let crest = smoothstep(0.64, 0.70, wave_field) * wave_fade;

		let night_w = clamp(atmo.fog_color.w / 1.25, 0.0, 1.0);
		// Separate colorful neon/lantern/sunset reflection highlights from neutral overcast sky sheen
		// so dark wet asphalt stays rich midnight-indigo while eating colored neon & amber lights into wave ribbons!
		let sky_base_lum = dot(sky_srgb, vec3<f32>(0.2126, 0.7152, 0.0722));
		let refl_lum = dot(refl_col, vec3<f32>(0.2126, 0.7152, 0.0722));
		let refl_peak = max(refl_col.r, max(refl_col.g, refl_col.b));
		let refl_min = min(refl_col.r, min(refl_col.g, refl_col.b));
		let chroma = refl_peak - refl_min;
		let light_excess = max(refl_col - sky_srgb * mix(0.80, 1.15, night_w), vec3<f32>(0.0));
		let raw_energy = light_excess * 1.15 + refl_col * (smoothstep(0.12, 0.42, chroma) * 0.85 * night_w);
		// Softly compress white blowouts while keeping saturated amber lantern & neon sign colors rich in water ribbons!
		let color_energy = (raw_energy / (vec3<f32>(1.0) + raw_energy * 0.75)) * mix(vec3<f32>(1.0), vec3<f32>(1.08, 0.94, 0.82), night_w * 0.45);

		let day_water = mix(sky_srgb * 0.62, sky_srgb * 1.02, ribbon);
		let night_water_base = vec3<f32>(0.022, 0.044, 0.130) + sky_srgb * 0.12;
		let night_ribbons = night_water_base + color_energy * (0.18 + 0.88 * ribbon + 0.45 * crest);
		let cel_refl = mix(day_water + light_excess * 0.65 * ribbon, night_ribbons, night_w);

		let fres_paver = mix(0.05, 0.34, omv4);
		let fres_puddle = mix(0.18, 0.54, omv3);
		let light_boost = smoothstep(0.20, 0.88, max(refl_lum - sky_base_lum, chroma)) * 0.22 * ribbon;
		let anime_fres = clamp((mix(fres_paver, fres_puddle, dw.puddle) + light_boost) * dw.damp * dist_atten, 0.0, 0.64);
		let clamped_a = min(cel_refl, vec3<f32>(1.20, 1.20, 1.20));
		return vec4<f32>(clamped_a * anime_fres, anime_fres);
	}

	let refl_luma = dot(refl_col, vec3<f32>(0.2126, 0.7152, 0.0722));
	let bright_lift = smoothstep(0.32, 1.12, refl_luma) * 0.30;
	let paver_fres = mix(0.095, 0.58, omv4) * 0.62;
	let puddle_fres = mix(0.20, 0.64, omv3) * 0.96;
	let base_fres = mix(paver_fres, puddle_fres, dw.puddle);
	let coat_fres = clamp((base_fres + bright_lift * mix(0.60, 1.0, dw.puddle)) * dw.damp * dist_atten, 0.0, 0.76);
	let clamped_refl = min(refl_col, vec3<f32>(1.40, 1.40, 1.40));
	// Premultiplied output for bilinear half-res -> full-res upsampling.
	return vec4<f32>(clamped_refl * coat_fres, coat_fres);
}
`

var streetWetCompWGSL = `
struct CompOut {
	@builtin(position) clip: vec4<f32>,
	@location(0) uv: vec2<f32>,
}

@group(0) @binding(0) var comp_scene_tex: texture_2d<f32>;
@group(0) @binding(1) var comp_coat_tex: texture_2d<f32>;
@group(0) @binding(2) var comp_samp: sampler;

@vertex
fn vs_wet_comp(@builtin(vertex_index) vid: u32) -> CompOut {
	let x = f32(i32(vid & 1u) * 4 - 1);
	let y = f32(i32(vid >> 1u) * 4 - 1);
	var out: CompOut;
	out.clip = vec4<f32>(x, y, 0.0, 1.0);
	out.uv = vec2<f32>(x * 0.5 + 0.5, 0.5 - y * 0.5);
	return out;
}

@fragment
fn fs_wet_comp(in: CompOut) -> @location(0) vec4<f32> {
	let scene = textureSampleLevel(comp_scene_tex, comp_samp, in.uv, 0.0);
	let coat = textureSampleLevel(comp_coat_tex, comp_samp, in.uv, 0.0);
	let a = clamp(coat.a, 0.0, 0.85);
	return vec4<f32>(scene.rgb * (1.0 - a) + coat.rgb, scene.a);
}
`

type texPairKey struct {
	base int
	em   int
	norm int
	mr   int
}

type occluderCell struct {
	occ      render3d.Occluder
	center   math3d.Vec3
	worldMin math3d.Vec3
	worldMax math3d.Vec3
	triCount int
}

type stackLightEntry struct {
	paletteSlot  int
	baseMat      render3d.PBRMaterial
	baseEmissive math3d.Vec3
	matName      string
}

// Renderer manages NSGo render3d resources (CSM shadows, SkyDome, PostStack3D SSAO+Bloom, StaticShadowGrid)
// and progressive GPU upload for the street scene.
type Renderer struct {
	cx        *core.Scope
	dev       *gpu.Device
	AnimeMode bool
	anime     animeStylePipeline

	camBuf              *render3d.CameraBuffer
	lights              *render3d.GPULightBuffer
	skyDome             *SkyDome
	csm                 *render3d.CascadedShadowMap
	csmCfg              render3d.CSMConfig
	msaa                *render3d.MSAATarget
	post                *render3d.PostStack3D
	palette             *render3d.StaticMaterialPalette
	paletteSlots        []render3d.StaticPaletteSlot
	texLayout           *gpu.BindGroupLayout
	pipe                *gpu.Pipeline
	pipeDouble          *gpu.Pipeline
	maskPipe            *gpu.Pipeline
	lanternPipe         *gpu.Pipeline
	lampPipe            *gpu.Pipeline
	windowPipe          *gpu.Pipeline
	alphaPipe           *gpu.Pipeline
	blendPipe           *gpu.Pipeline
	ssrDepthPipe        *gpu.Pipeline
	ssrOccDepthPipe     *gpu.Pipeline
	ssrOccDepthBackPipe *gpu.Pipeline
	wetCoatPipe         *gpu.Pipeline
	wetCompPipe         *gpu.Pipeline

	sampler        *render3d.GPUSampler
	whiteTex       *render3d.GPUTexture
	whiteLinearTex *render3d.GPUTexture
	flatNormTex    *render3d.GPUTexture
	whiteBG        *gpu.BindGroup

	ssrLayout     *gpu.BindGroupLayout
	compLayout    *gpu.BindGroupLayout
	ssrLinearSamp *gpu.Sampler
	ssrPointSamp  *gpu.Sampler
	ssrDepthRT    *gpu.RenderTarget
	ssrOccDepthRT *gpu.RenderTarget
	wetSSRRT      *gpu.RenderTarget
	ssrCompRT     *gpu.RenderTarget
	ssrBG         *gpu.BindGroup
	compBG        *gpu.BindGroup
	ssrSceneTex   *gpu.Texture
	ssrW          uint32
	ssrH          uint32
	ssrDepthReady bool
	lastSSRVP     math3d.Mat4

	// Cached frustum + DetailTier + Hi-Z occlusion draw lists via render3d.StaticMegaBatch.
	visCacheReady  bool
	animeVisReady  bool
	lastVisPos     math3d.Vec3
	lastVisFwd     math3d.Vec3
	lastVisW       uint32
	lastVisH       uint32
	visSet         render3d.StaticVisibleSet
	animeVisSet    render3d.StaticVisibleSet
	activeOccCache *render3d.OcclusionBuffer
	cachedWetGnd   []int

	gpuTexs             []*render3d.GPUTexture
	pairBGs             map[texPairKey]*gpu.BindGroup
	megaBatch           *render3d.StaticMegaBatch
	dyn                 dynVehicleRenderer
	drawTexGroups       []*gpu.BindGroup
	shadowGrid          *render3d.StaticShadowGrid
	ssrRayGrid          *render3d.StaticDepthGrid
	occ                 *render3d.OcclusionBuffer
	occluders           []occluderCell
	visOcc              []render3d.Occluder
	stackSys            *stackLightSystem
	streetSys           *streetLightSystem
	highriseSys         *highriseLightSystem
	voxelSys            *voxelOccSystem
	stackLights         []stackLightEntry
	stackLightsReady    bool
	lastStackLightHour  float64
	streetLightsReady   bool
	lastStreetLightHour float64
	lastStreetLightCam  math3d.Vec3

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

	scene      *streetScene
	nextTex    int
	uploadDone bool
	allPoints  []render3d.PointLight
	baseRig    render3d.LightRig
	skyColor   core.Color
	skyZenith  math3d.Vec3
	skyHorizon math3d.Vec3
	fogColor   math3d.Vec3
	fogNear    float32
	fogFar     float32
	lastDrawn  int
	lastTotal  int
	startTime  time.Time
}

// SetupCore initializes the shared pipeline, camera, light, and fallback resources.
func (r *Renderer) SetupCore(cx *core.Scope, dev *gpu.Device) error {
	r.cx = cx
	r.dev = dev
	r.startTime = time.Now()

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

	r.palette, err = render3d.NewStaticMaterialPalette(cx, dev, nil, true)
	if err != nil {
		return fmt.Errorf("static material palette: %w", err)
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
		KeepDepth:   false,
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
	r.csmCfg.MaxShadowDistance = 320
	r.csmCfg.CascadeBlendRange = 0.14
	r.csmCfg.DepthBias = 0.0022
	r.csmCfg.NormalBias = 0.12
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

	r.stackSys, err = NewStackLightSystem(cx, dev)
	if err != nil {
		return fmt.Errorf("stack light system: %w", err)
	}
	r.streetSys, err = NewStreetLightSystem(cx, dev)
	if err != nil {
		return fmt.Errorf("street light system: %w", err)
	}
	r.highriseSys, err = NewHighriseLightSystem(cx, dev)
	if err != nil {
		return fmt.Errorf("highrise light system: %w", err)
	}
	r.voxelSys, err = NewVoxelOccSystem(cx, dev)
	if err != nil {
		return fmt.Errorf("voxel occ system: %w", err)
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
			{Binding: 7, Visibility: gpu.StageFragment, Type: gpu.BindingUniform},
			{Binding: 8, Visibility: gpu.StageFragment, Type: gpu.BindingUniform},
			{Binding: 9, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
			{Binding: 10, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
			{Binding: 11, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
			{Binding: 12, Visibility: gpu.StageFragment, Type: gpu.BindingUniform},
			{Binding: 13, Visibility: gpu.StageFragment, Type: gpu.BindingStorageRead},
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
	r.whiteLinearTex, err = render3d.UploadTexture(cx, dev, white, render3d.TextureUpload{
		Label:    "street.white_linear",
		SRGB:     false,
		Retained: true,
	})
	if err != nil {
		return fmt.Errorf("white linear texture: %w", err)
	}
	flatNorm := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	flatNorm.SetNRGBA(0, 0, color.NRGBA{R: 128, G: 128, B: 255, A: 255})
	r.flatNormTex, err = render3d.UploadTexture(cx, dev, flatNorm, render3d.TextureUpload{
		Label:    "street.flat_normal",
		SRGB:     false,
		Retained: true,
	})
	if err != nil {
		return fmt.Errorf("flat normal texture: %w", err)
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
			{Binding: 7, Buffer: r.stackSys.Buffer(), Size: StackLightUniformSize},
			{Binding: 8, Buffer: r.streetSys.Buffer(), Size: StreetLightUniformSize},
			{Binding: 9, Texture: r.flatNormTex.Texture()},
			{Binding: 10, Texture: r.whiteLinearTex.Texture()},
			{Binding: 11, Texture: r.highriseSys.Texture()},
			{Binding: 12, Buffer: r.highriseSys.Buffer(), Size: HighriseLightUniformSize},
			{Binding: 13, Buffer: r.voxelSys.Buffer(), Size: VoxelOccBufferSize},
		},
	})
	if err != nil {
		return fmt.Errorf("white bind group: %w", err)
	}

	r.ssrLayout, err = dev.CreateBindGroupLayoutDesc(cx, gpu.BindGroupLayoutDesc{
		Label: "street.ssr_layout",
		Entries: []gpu.BindGroupLayoutEntry{
			{Binding: 0, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
			{Binding: 1, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
			{Binding: 2, Visibility: gpu.StageFragment, Type: gpu.BindingSampler},
			{Binding: 3, Visibility: gpu.StageFragment, Type: gpu.BindingSampler},
		},
		Retained: true,
	})
	if err != nil {
		return fmt.Errorf("ssr layout: %w", err)
	}
	r.ssrLinearSamp, err = dev.CreateSampler(cx, gpu.SamplerDesc{
		Label:     "street.ssr_linear",
		MinFilter: gpu.FilterLinear,
		MagFilter: gpu.FilterLinear,
		AddressU:  gpu.AddressClampToEdge,
		AddressV:  gpu.AddressClampToEdge,
		Retained:  true,
	})
	if err != nil {
		return fmt.Errorf("ssr linear sampler: %w", err)
	}
	r.ssrPointSamp, err = dev.CreateSampler(cx, gpu.SamplerDesc{
		Label:     "street.ssr_point",
		MinFilter: gpu.FilterNearest,
		MagFilter: gpu.FilterNearest,
		AddressU:  gpu.AddressClampToEdge,
		AddressV:  gpu.AddressClampToEdge,
		Retained:  true,
	})
	if err != nil {
		return fmt.Errorf("ssr point sampler: %w", err)
	}

	mod, err := gpu.CompileWGSL(streetShaderWGSL)
	if err != nil {
		return fmt.Errorf("compile wgsl: %w", err)
	}
	maskMod, err := gpu.CompileWGSL(streetMaskShaderWGSL)
	if err != nil {
		return fmt.Errorf("compile mask wgsl: %w", err)
	}
	alphaMod, err := gpu.CompileWGSL(streetAlphaShaderWGSL)
	if err != nil {
		return fmt.Errorf("compile alpha wgsl: %w", err)
	}
	blendMod, err := gpu.CompileWGSL(streetBlendShaderWGSL)
	if err != nil {
		return fmt.Errorf("compile blend wgsl: %w", err)
	}
	lanternMod, err := gpu.CompileWGSL(streetLanternShaderWGSL)
	if err != nil {
		return fmt.Errorf("compile lantern wgsl: %w", err)
	}
	lampMod, err := gpu.CompileWGSL(streetLampShaderWGSL)
	if err != nil {
		return fmt.Errorf("compile lamp wgsl: %w", err)
	}
	windowMod, err := gpu.CompileWGSL(streetWindowShaderWGSL)
	if err != nil {
		return fmt.Errorf("compile window parallax wgsl: %w", err)
	}
	layouts := make([]*gpu.BindGroupLayout, baseColorGroup+1)
	layouts[render3d.CameraGroup] = r.camBuf.Layout()
	layouts[render3d.LightGroup] = r.lights.Layout()
	layouts[render3d.PBRDrawGroup] = r.palette.Layout()
	layouts[baseColorGroup] = r.texLayout

	sceneColorFmt := r.msaa.ColorFormat()
	sceneDepthFmt := r.msaa.DepthFormat()
	sceneSamples := r.msaa.SampleCount()
	staticVLayout := []gpu.VertexBufferLayout{render3d.StaticBatchVertexLayout()}
	if err := r.anime.init(cx, dev, layouts); err != nil {
		return fmt.Errorf("init anime pipeline: %w", err)
	}

	r.pipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.lit_pbr",
		Layouts:       layouts,
		Vertex:        gpu.ShaderStage{Module: mod, EntryPoint: "vs_main"},
		Fragment:      gpu.ShaderStage{Module: mod, EntryPoint: "fs_main"},
		VertexBuffers: staticVLayout,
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
	if err := r.dyn.init(cx, dev, layouts, sceneColorFmt, sceneDepthFmt, sceneSamples, streetDynShaderWGSL, animeDynGBufWGSL); err != nil {
		return fmt.Errorf("init dyn vehicles: %w", err)
	}
	r.pipeDouble, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.lit_pbr_double",
		Layouts:       layouts,
		Vertex:        gpu.ShaderStage{Module: mod, EntryPoint: "vs_main"},
		Fragment:      gpu.ShaderStage{Module: mod, EntryPoint: "fs_main"},
		VertexBuffers: staticVLayout,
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
	r.maskPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.mask_pbr",
		Layouts:       layouts,
		Vertex:        gpu.ShaderStage{Module: maskMod, EntryPoint: "vs_main"},
		Fragment:      gpu.ShaderStage{Module: maskMod, EntryPoint: "fs_mask"},
		VertexBuffers: staticVLayout,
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
		return fmt.Errorf("create mask pipeline: %w", err)
	}
	r.lanternPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.lantern_pbr",
		Layouts:       layouts,
		Vertex:        gpu.ShaderStage{Module: lanternMod, EntryPoint: "vs_main"},
		Fragment:      gpu.ShaderStage{Module: lanternMod, EntryPoint: "fs_lantern"},
		VertexBuffers: staticVLayout,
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
		return fmt.Errorf("create lantern pipeline: %w", err)
	}
	r.lampPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.lamp_pbr",
		Layouts:       layouts,
		Vertex:        gpu.ShaderStage{Module: lampMod, EntryPoint: "vs_main"},
		Fragment:      gpu.ShaderStage{Module: lampMod, EntryPoint: "fs_lamp"},
		VertexBuffers: staticVLayout,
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
		return fmt.Errorf("create lamp pipeline: %w", err)
	}
	r.windowPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.window_parallax_pbr",
		Layouts:       layouts,
		Vertex:        gpu.ShaderStage{Module: windowMod, EntryPoint: "vs_main"},
		Fragment:      gpu.ShaderStage{Module: windowMod, EntryPoint: "fs_window"},
		VertexBuffers: staticVLayout,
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
		return fmt.Errorf("create window parallax pipeline: %w", err)
	}
	r.alphaPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.alpha_pbr",
		Layouts:       layouts,
		Vertex:        gpu.ShaderStage{Module: alphaMod, EntryPoint: "vs_main"},
		Fragment:      gpu.ShaderStage{Module: alphaMod, EntryPoint: "fs_alpha"},
		VertexBuffers: staticVLayout,
		SampleCount:   sceneSamples,
		Primitive: gpu.PrimitiveState{
			Topology:  gpu.TopologyTriangleList,
			FrontFace: gpu.FrontCCW,
			CullMode:  gpu.CullNone,
		},
		DepthStencil: &gpu.DepthStencilState{
			Format:       sceneDepthFmt,
			DepthWrite:   false,
			DepthCompare: gpu.CompareLess,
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
		VertexBuffers: staticVLayout,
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

	ssrDepthMod, err := gpu.CompileWGSL(streetSSRDepthWGSL)
	if err != nil {
		return fmt.Errorf("compile ssr depth wgsl: %w", err)
	}
	r.ssrDepthPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.ssr_depth",
		Layouts:       []*gpu.BindGroupLayout{r.camBuf.Layout()},
		Vertex:        gpu.ShaderStage{Module: ssrDepthMod, EntryPoint: "vs_ssr_depth"},
		VertexBuffers: []gpu.VertexBufferLayout{render3d.MeshVertexLayout()},
		Primitive: gpu.PrimitiveState{
			Topology:  gpu.TopologyTriangleList,
			FrontFace: gpu.FrontCCW,
			CullMode:  gpu.CullNone,
		},
		DepthStencil: &gpu.DepthStencilState{
			Format:       gpu.FormatDepth32Float,
			DepthWrite:   true,
			DepthCompare: gpu.CompareLess,
		},
	})
	if err != nil {
		return fmt.Errorf("create ssr depth pipeline: %w", err)
	}
	ssrOccDepthMod, err := gpu.CompileWGSL(streetSSROccDepthWGSL)
	if err != nil {
		return fmt.Errorf("compile ssr occ depth wgsl: %w", err)
	}
	r.ssrOccDepthPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.ssr_occ_depth_pipe",
		Layouts:       []*gpu.BindGroupLayout{r.camBuf.Layout()},
		Vertex:        gpu.ShaderStage{Module: ssrOccDepthMod, EntryPoint: "vs_ssr_occ_depth"},
		VertexBuffers: staticVLayout,
		Primitive: gpu.PrimitiveState{
			Topology:  gpu.TopologyTriangleList,
			FrontFace: gpu.FrontCCW,
			CullMode:  gpu.CullNone,
		},
		DepthStencil: &gpu.DepthStencilState{
			Format:       gpu.FormatDepth32Float,
			DepthWrite:   true,
			DepthCompare: gpu.CompareLess,
		},
	})
	if err != nil {
		return fmt.Errorf("create ssr occ depth pipeline: %w", err)
	}
	r.ssrOccDepthBackPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.ssr_occ_depth_back_pipe",
		Layouts:       []*gpu.BindGroupLayout{r.camBuf.Layout()},
		Vertex:        gpu.ShaderStage{Module: ssrOccDepthMod, EntryPoint: "vs_ssr_occ_depth"},
		VertexBuffers: staticVLayout,
		Primitive: gpu.PrimitiveState{
			Topology:  gpu.TopologyTriangleList,
			FrontFace: gpu.FrontCCW,
			CullMode:  gpu.CullBack,
		},
		DepthStencil: &gpu.DepthStencilState{
			Format:       gpu.FormatDepth32Float,
			DepthWrite:   true,
			DepthCompare: gpu.CompareLess,
		},
	})
	if err != nil {
		return fmt.Errorf("create ssr occ depth back pipeline: %w", err)
	}

	wetCoatMod, err := gpu.CompileWGSL(streetWetSSRShaderWGSL)
	if err != nil {
		return fmt.Errorf("compile wet coat wgsl: %w", err)
	}
	r.wetCoatPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.wet_ssr_coat_half",
		Layouts:       []*gpu.BindGroupLayout{r.camBuf.Layout(), r.ssrLayout, r.palette.Layout(), r.texLayout},
		Vertex:        gpu.ShaderStage{Module: wetCoatMod, EntryPoint: "vs_wet_coat"},
		Fragment:      gpu.ShaderStage{Module: wetCoatMod, EntryPoint: "fs_wet_ssr_coat"},
		VertexBuffers: staticVLayout,
		SampleCount:   1,
		Primitive: gpu.PrimitiveState{
			Topology:  gpu.TopologyTriangleList,
			FrontFace: gpu.FrontCCW,
			CullMode:  gpu.CullNone,
		},
		DepthStencil: &gpu.DepthStencilState{
			Format:       gpu.FormatDepth32Float,
			DepthWrite:   false,
			DepthCompare: gpu.CompareLessEqual,
		},
		Targets: []gpu.ColorTargetState{{
			Format:    sceneColorFmt,
			WriteMask: gpu.ColorWriteAll,
		}},
	})
	if err != nil {
		return fmt.Errorf("create wet coat pipeline: %w", err)
	}

	r.compLayout, err = dev.CreateBindGroupLayoutDesc(cx, gpu.BindGroupLayoutDesc{
		Label: "street.wet_comp_layout",
		Entries: []gpu.BindGroupLayoutEntry{
			{Binding: 0, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
			{Binding: 1, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
			{Binding: 2, Visibility: gpu.StageFragment, Type: gpu.BindingSampler},
		},
		Retained: true,
	})
	if err != nil {
		return fmt.Errorf("create wet comp layout: %w", err)
	}
	wetCompMod, err := gpu.CompileWGSL(streetWetCompWGSL)
	if err != nil {
		return fmt.Errorf("compile wet comp wgsl: %w", err)
	}
	r.wetCompPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:    "street.wet_comp_pipe",
		Layouts:  []*gpu.BindGroupLayout{r.compLayout},
		Vertex:   gpu.ShaderStage{Module: wetCompMod, EntryPoint: "vs_wet_comp"},
		Fragment: gpu.ShaderStage{Module: wetCompMod, EntryPoint: "fs_wet_comp"},
		Primitive: gpu.PrimitiveState{
			Topology: gpu.TopologyTriangleList,
			CullMode: gpu.CullNone,
		},
		Targets: []gpu.ColorTargetState{{
			Format:    sceneColorFmt,
			WriteMask: gpu.ColorWriteAll,
		}},
	})
	if err != nil {
		return fmt.Errorf("create wet comp pipeline: %w", err)
	}
	r.skyColor = core.RGB(0x1e2b42)
	return nil
}

// AttachScene binds a parsed streetScene for progressive GPU upload.
func (r *Renderer) AttachScene(sc *streetScene) {
	r.scene = sc
	r.gpuTexs = make([]*render3d.GPUTexture, len(sc.Images))
	r.pairBGs = make(map[texPairKey]*gpu.BindGroup)
	if r.megaBatch != nil {
		_ = r.megaBatch.Close()
		r.megaBatch = nil
	}
	r.drawTexGroups = nil
	r.stackLights = nil
	r.stackLightsReady = false
	r.streetLightsReady = false
	r.shadowGrid = nil
	r.shadowReady = false
	r.shadowLogged = false
	r.visCacheReady = false
	r.animeVisReady = false
	r.activeOccCache = nil
	r.nextTex = 0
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
			isLinear := r.nextTex < len(r.scene.ImageIsLinear) && r.scene.ImageIsLinear[r.nextTex]
			tex, err := render3d.UploadTexture(r.cx, r.dev, img, render3d.TextureUpload{
				Label:    fmt.Sprintf("street.tex.%d", r.nextTex),
				SRGB:     !isLinear,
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

	if r.nextTex < len(r.scene.Images) {
		total := max(len(r.scene.Images)+1, 1)
		return float64(r.nextTex) / float64(total), false
	}

	r.buildMaterialPaletteAndBatches()
	r.uploadDone = true
	if r.stackSys != nil {
		r.stackSys.BuildFromScene(r.scene)
	}
	if r.highriseSys != nil {
		r.highriseSys.BuildFromScene(r.scene)
	}
	if r.voxelSys != nil {
		r.voxelSys.BuildFromScene(r.dev, r.scene)
	}
	if r.streetSys != nil {
		r.streetSys.BuildFromScene(r.scene)
	}
	r.buildMergedShadowCells(64.0)
	r.buildSSRDepthCells(48.0)
	occTris := r.buildOccluders(64.0)
	fmt.Printf("Upload done: %d merged batches (%d materials), %d merged shadow cells, %d occluder cells (%d tris), Stack %d 3D lights, Street %d 3D lights (lamps:%d lanterns:%d windows:%d shops:%d signs:%d)\n",
		r.megaBatch.DrawCount(), len(r.scene.Materials), r.shadowGrid.CellCount(), len(r.occluders), occTris, r.stackSys.ClusterCount(), r.streetSys.TotalCount(),
		r.streetSys.counts[streetKindLamp], r.streetSys.counts[streetKindLantern], r.streetSys.counts[streetKindWindow], r.streetSys.counts[streetKindShop], r.streetSys.counts[streetKindSign])
	return 1, true
}

func isWetGroundMaterial(nameLower string) bool {
	if strings.Contains(nameLower, "grass") || strings.Contains(nameLower, "lawn") {
		return false
	}
	for _, kw := range []string{"promenade_paver", "road", "lane", "asphalt", "sidewalk", "plaza", "lot_pad", "curb", "tactile", "ground", "terrain", "drain_grate"} {
		if strings.Contains(nameLower, kw) {
			return true
		}
	}
	return false
}

func isWetCoatSurface(nameLower string) bool {
	if strings.HasPrefix(nameLower, "distant_") || strings.Contains(nameLower, "grass") || strings.Contains(nameLower, "lawn") || strings.Contains(nameLower, "road_paint") {
		return false
	}
	for _, kw := range []string{"promenade_paver", "road", "lane", "asphalt", "sidewalk", "plaza", "lot_pad"} {
		if strings.Contains(nameLower, kw) {
			return true
		}
	}
	return false
}

func (r *Renderer) ensurePairBG(key texPairKey) *gpu.BindGroup {
	if key.base < 0 && key.em < 0 && key.norm < 0 && key.mr < 0 {
		return r.whiteBG
	}
	if bg, ok := r.pairBGs[key]; ok {
		return bg
	}
	ensureTex := func(idx int, fallback *gpu.Texture) *gpu.Texture {
		if idx < 0 || idx >= len(r.gpuTexs) {
			return fallback
		}
		if r.gpuTexs[idx] != nil && r.gpuTexs[idx].Texture().Valid() {
			return r.gpuTexs[idx].Texture()
		}
		if idx < len(r.scene.Images) && r.scene.Images[idx] != nil {
			isLin := idx < len(r.scene.ImageIsLinear) && r.scene.ImageIsLinear[idx]
			if tex, err := render3d.UploadTexture(r.cx, r.dev, r.scene.Images[idx], render3d.TextureUpload{
				Label:    fmt.Sprintf("street.tex.%d", idx),
				SRGB:     !isLin,
				Mipmaps:  true,
				Retained: true,
			}); err == nil {
				r.gpuTexs[idx] = tex
				return tex.Texture()
			}
		}
		return fallback
	}
	baseT := ensureTex(key.base, r.whiteTex.Texture())
	emT := ensureTex(key.em, r.whiteTex.Texture())
	normT := ensureTex(key.norm, r.flatNormTex.Texture())
	mrT := ensureTex(key.mr, r.whiteLinearTex.Texture())
	bg, err := r.dev.CreateBindGroupDesc(r.cx, gpu.BindGroupDesc{
		Label:  fmt.Sprintf("street.pair_%d_%d_%d_%d", key.base, key.em, key.norm, key.mr),
		Layout: r.texLayout,
		Entries: []gpu.BindGroupEntry{
			{Binding: 0, Texture: baseT},
			{Binding: 1, Sampler: r.sampler.Sampler()},
			{Binding: 2, Buffer: r.skyDome.Buffer(), Size: AtmosphereUniformSize},
			{Binding: 3, Texture: emT},
			{Binding: 4, Buffer: r.csm.UniformBuffer(), Size: render3d.CSMUniformSize},
			{Binding: 5, Texture: r.csm.DepthTexture()},
			{Binding: 6, Sampler: r.csm.Sampler()},
			{Binding: 7, Buffer: r.stackSys.Buffer(), Size: StackLightUniformSize},
			{Binding: 8, Buffer: r.streetSys.Buffer(), Size: StreetLightUniformSize},
			{Binding: 9, Texture: normT},
			{Binding: 10, Texture: mrT},
			{Binding: 11, Texture: r.highriseSys.Texture()},
			{Binding: 12, Buffer: r.highriseSys.Buffer(), Size: HighriseLightUniformSize},
			{Binding: 13, Buffer: r.voxelSys.Buffer(), Size: VoxelOccBufferSize},
		},
	})
	if err != nil {
		fmt.Printf("CreateBindGroupDesc pair err: %v\n", err)
		return r.whiteBG
	}
	r.pairBGs[key] = bg
	return bg
}

const (
	streetCatStructural uint16 = iota
	streetCatWetGround
	streetCatFoliage
	streetCatFlower
	streetCatVehicle
	streetCatHeroTower
	streetCatDistantSprawl
	streetCatTerrain
	streetCatFlatOverlay
)

var streetCategoryMaxDist = []float32{
	0,   // streetCatStructural
	0,   // streetCatWetGround
	145, // streetCatFoliage
	75,  // streetCatFlower
	150, // streetCatVehicle
	0,   // streetCatHeroTower
	0,   // streetCatDistantSprawl
	0,   // streetCatTerrain
	0,   // streetCatFlatOverlay
}

// animeGBufCategoryMaxDist limits the 1x outline G-Buffer pass to the <=360m ink horizon
// and skips flat coplanar ground decals (which produce zero 3D silhouette or normal-crease ink)
// while keeping terrain ("ground") so hillsides depth-occlude buildings behind them.
var animeGBufCategoryMaxDist = []float32{
	410,  // streetCatStructural (36x64m cells; >365m cells also culled by gbufCam far plane)
	440,  // streetCatWetGround (72x128m cells)
	145,  // streetCatFoliage
	75,   // streetCatFlower
	150,  // streetCatVehicle
	620,  // streetCatHeroTower (256x256m cells; exact 365m AABB cull via gbufCam far plane)
	520,  // streetCatDistantSprawl (180..240m cells; exact 365m AABB cull via gbufCam far plane)
	0,    // streetCatTerrain ("ground" + map-wide 3D viaducts, frustum-tested against 365m gbufCam)
	0.01, // streetCatFlatOverlay (flat coplanar road/lot decals: skipped in anime_gbuf)
}

// buildMaterialPaletteAndBatches delegates material palette packing and 64 MiB spatial mega-batching
// directly to render3d.StaticMaterialPalette and render3d.BuildStaticMegaBatch.
func (r *Renderer) buildMaterialPaletteAndBatches() {
	slotCount := min(len(r.scene.Materials)+1, render3d.MaxStaticPaletteSlots)
	r.paletteSlots = make([]render3d.StaticPaletteSlot, slotCount)
	r.paletteSlots[0] = render3d.StaticPaletteSlot{
		Material: render3d.PBRMaterial{
			BaseColor: math3d.Vec3{X: 0.8, Y: 0.8, Z: 0.8},
			Alpha:     1,
			Roughness: 0.7,
		},
		AlphaCutoff: 0.5,
		NormalScale: 1.0,
	}
	r.stackLights = r.stackLights[:0]
	for mid, sm := range r.scene.Materials {
		slot := min(mid+1, render3d.MaxStaticPaletteSlots-1)
		customTag := float32(0)
		depthLayer := float32(0)
		isTowerMat := mid >= r.scene.TowerMatStart
		isWetMat := false
		if !isTowerMat && sm.AlphaMode != "BLEND" && isWetGroundMaterial(strings.ToLower(sm.Name)) {
			customTag = 1.0
			isWetMat = true
		}
		if wMode, ok := windowParallaxMode(sm.Name); ok && !isWetMat {
			customTag = float32(wMode)
		} else {
			animeKind := classifyAnimeMaterialKind(sm.Name, isTowerMat, isWetMat)
			customTag = render3d.PackAnimeCustomTag(animeKind, customTag)
		}
		if !isTowerMat {
			nl := strings.ToLower(sm.Name)
			switch {
			case nl == "road_tomare":
				depthLayer = 2.0
			case nl == "distant_road_asphalt" ||
				strings.HasPrefix(nl, "distant_win_") ||
				nl == "road_paint" || nl == "tactile_yellow" ||
				nl == "ditch_slab" || nl == "drain_grate" || nl == "manhole_cover":
				depthLayer = 1.0
			case nl == "distant_urban_ground" || nl == "lot_pad" || nl == "asphalt_apron":
				depthLayer = 0.5
			case nl == "plaza_lawn" || nl == "plaza" || nl == "plaza_border" || nl == "park_grass":
				depthLayer = 0.25
			}
		} else if r.scene.HighriseInstEnd > r.scene.HighriseInstStart && mid >= r.scene.HighriseMatStart {
			// Deterministic depth-layer priority for coplanar Highrise architectural shells via engine StaticPaletteSlot.DepthLayer:
			// LouvreMetal & recessed Emissive_* lamp fixtures (+2) > Spandrel cladding & planter foliage (+1) > Concrete structure (0).
			_, isEmissiveFixture := classifyEmissiveMaterial(sm.Name)
			switch {
			case sm.Name == "LouvreMetal" || isEmissiveFixture:
				depthLayer = 2.0
			case sm.Name == "Spandrel" || strings.HasPrefix(sm.Name, "Foliage"):
				depthLayer = 1.0
			}
		}
		r.paletteSlots[slot] = render3d.StaticPaletteSlot{
			Material:    sm.PBR,
			AlphaCutoff: sm.AlphaCutoff,
			NormalScale: sm.NormalScale,
			CustomTag:   customTag,
			DepthLayer:  depthLayer,
		}
		if isStackGroupedLight(sm.Name) {
			em, _ := stackCircuitColor(sm.Name, sm.PBR.Emissive)
			if sm.Name == "Stack_Ceiling_Slab" {
				em = sm.PBR.BaseColor
			}
			r.stackLights = append(r.stackLights, stackLightEntry{
				paletteSlot:  slot,
				baseMat:      sm.PBR,
				baseEmissive: em,
				matName:      sm.Name,
			})
		}
	}
	if r.palette != nil {
		if err := r.palette.Update(r.dev, r.paletteSlots); err != nil {
			fmt.Printf("palette Update err: %v\n", err)
		}
	}

	sources := make([]render3d.StaticBatchSource, 0, len(r.scene.Instances)*2)
	for instIdx, inst := range r.scene.Instances {
		if inst.MeshID < 0 || inst.MeshID >= len(r.scene.Meshes) {
			continue
		}
		isTower := instIdx >= r.scene.TowerInstStart
		sm := &r.scene.Meshes[inst.MeshID]
		for _, p := range sm.Primitives {
			if len(p.Mesh.Positions) < 3 {
				continue
			}
			slot := uint16(0)
			texKey := render3d.UnboundStaticTextureKey()
			pipeKind := render3d.StaticPipeOpaque
			cat := streetCatStructural
			var flags render3d.StaticBatchFlags
			var cellX, cellZ float32
			if isTower {
				cat = streetCatHeroTower
				flags |= render3d.StaticFlagSkipOcclusion
				cellX, cellZ = 256.0, 256.0
			}

			nl := ""
			if p.MaterialID >= 0 && p.MaterialID < len(r.scene.Materials) {
				slot = uint16(min(p.MaterialID+1, render3d.MaxStaticPaletteSlots-1))
				mat := r.scene.Materials[p.MaterialID]
				texKey = render3d.StaticTextureKey{
					T0: int32(mat.BaseTexIdx),
					T1: int32(mat.EmissiveTexIdx),
					T2: int32(mat.NormalTexIdx),
					T3: int32(mat.MRTexIdx),
				}
				nl = strings.ToLower(mat.Name)
				if mat.AlphaMode == "BLEND" {
					if strings.Contains(nl, "halo") || strings.Contains(nl, "glow") {
						pipeKind = render3d.StaticPipeAdditive
					} else {
						pipeKind = render3d.StaticPipeAlphaBlend
					}
				} else if mat.AlphaMode == "MASK" {
					pipeKind = render3d.StaticPipeAlphaMask
				} else if strings.Contains(nl, "lantern") || strings.Contains(nl, "chochin") {
					pipeKind = render3d.StaticPipeCustom0
				} else if strings.Contains(nl, "warm_lamp") || strings.HasPrefix(nl, "emissive_realtime_warm_garden") {
					pipeKind = render3d.StaticPipeCustom1
				} else if _, ok := windowParallaxMode(mat.Name); ok {
					pipeKind = render3d.StaticPipeCustom2
				} else if mat.DoubleSide {
					pipeKind = render3d.StaticPipeDoubleSided
				}
				if !isTower {
					isWet := (pipeKind == render3d.StaticPipeOpaque || pipeKind == render3d.StaticPipeDoubleSided) && isWetCoatSurface(nl)
					isFlatOverlay := !isWet && (nl == "distant_road_asphalt" || nl == "distant_urban_ground" ||
						nl == "road_paint" || nl == "road_tomare" || nl == "lot_pad" || nl == "asphalt_apron")
					if nl == "ground" {
						cat = streetCatTerrain
					} else if isWet {
						cat = streetCatWetGround
						flags |= render3d.StaticFlagSkipOcclusion | render3d.StaticFlagUser0
					} else if isFlatOverlay {
						cat = streetCatFlatOverlay
					} else if strings.Contains(nl, "flower") {
						cat = streetCatFlower
					} else if strings.Contains(nl, "foliage") || strings.Contains(nl, "hedge") || strings.Contains(nl, "tree_trunk") {
						cat = streetCatFoliage
					} else if strings.Contains(nl, "kei_car") || strings.Contains(nl, "car_") {
						cat = streetCatVehicle
					} else if strings.HasPrefix(nl, "distant_") {
						cat = streetCatDistantSprawl
					}
				}
			}

			if !isTower {
				wmin, wmax := transformAABB(inst.World, p.LocalMin, p.LocalMax)
				spanX := wmax.X - wmin.X
				spanZ := wmax.Z - wmin.Z
				if nl == "ground" {
					cellX, cellZ = 24000.0, 24000.0
					flags |= render3d.StaticFlagPinned
				} else if spanX > 800.0 || spanZ > 800.0 {
					cellX, cellZ = 24000.0, 24000.0
					flags |= render3d.StaticFlagSkipOcclusion
					if cat != streetCatFlatOverlay {
						cat = streetCatTerrain
					}
				} else if wmin.X < -2400.0 || wmax.X > 2400.0 || wmin.Z < -2400.0 || wmax.Z > 2400.0 {
					cellX, cellZ = 1200.0, 1200.0
					flags |= render3d.StaticFlagSkipOcclusion
					if cat == streetCatStructural {
						cat = streetCatTerrain
					}
				} else if wmin.X < -620.0 || wmax.X > 620.0 || wmin.Z < -740.0 || wmax.Z > 720.0 {
					cellX, cellZ = 240.0, 240.0
					flags |= render3d.StaticFlagSkipOcclusion
					if cat == streetCatStructural {
						cat = streetCatDistantSprawl
					}
				} else if strings.HasPrefix(nl, "distant_") {
					cellX, cellZ = 180.0, 180.0
					flags |= render3d.StaticFlagSkipOcclusion
				} else {
					switch cat {
					case streetCatFlower:
						cellX, cellZ = 36.0, 48.0
					case streetCatWetGround:
						cellX, cellZ = 72.0, 128.0
					}
				}
			}

			sources = append(sources, render3d.StaticBatchSource{
				Mesh:         p.Mesh,
				LocalBounds:  math3d.AABB{Min: p.LocalMin, Max: p.LocalMax},
				World:        inst.World,
				MaterialSlot: slot,
				Pipeline:     pipeKind,
				Category:     cat,
				Flags:        flags,
				Textures:     texKey,
				CellX:        cellX,
				CellZ:        cellZ,
			})
		}
	}

	if r.megaBatch != nil {
		_ = r.megaBatch.Close()
		r.megaBatch = nil
	}
	mega, err := render3d.BuildStaticMegaBatch(r.cx, r.dev, sources, render3d.StaticMegaBatchOptions{
		Label:       "street.mega",
		PageBytes:   render3d.DefaultStaticMegaPageBytes,
		CellX:       36.0,
		CellZ:       64.0,
		CellOffsetX: 18.0,
		Retained:    true,
	})
	if err != nil {
		fmt.Printf("BuildStaticMegaBatch err: %v\n", err)
		return
	}
	r.megaBatch = mega
	r.dyn.buildProtos(r.cx, r.dev, r.scene)
	draws := mega.Draws()
	r.drawTexGroups = make([]*gpu.BindGroup, len(draws))
	for i := range draws {
		tk := draws[i].Textures
		r.drawTexGroups[i] = r.ensurePairBG(texPairKey{
			base: int(tk.T0),
			em:   int(tk.T1),
			norm: int(tk.T2),
			mr:   int(tk.T3),
		})
	}
	r.visCacheReady = false
	r.animeVisReady = false
	r.activeOccCache = nil
}

func extractStreetEmissiveNodes(sc *streetScene, streetInsts []streetInstance, cellScale float32) []streetLightNode {
	const (
		catEmissiveLantern        uint16 = uint16(streetKindLantern)
		catEmissiveWindow         uint16 = uint16(streetKindWindow)
		catEmissiveShop           uint16 = uint16(streetKindShop)
		catEmissiveSign           uint16 = uint16(streetKindSign)
		catEmissiveTerrace        uint16 = 10
		catStorefrontGlass        uint16 = 11
		catRealtimeBuildingGarden uint16 = 12
		catRealtimeBuildingArcade uint16 = 13
	)

	var (
		lanternSrcs        []render3d.EmissiveMeshSource
		windowSrcs         []render3d.EmissiveMeshSource
		shopSrcs           []render3d.EmissiveMeshSource
		terraceSrcs        []render3d.EmissiveMeshSource
		signSrcs           []render3d.EmissiveMeshSource
		glassSrcs          []render3d.EmissiveMeshSource
		realtimeGardenSrcs []render3d.EmissiveMeshSource
		realtimeArcadeSrcs []render3d.EmissiveMeshSource
	)
	for _, inst := range streetInsts {
		if inst.MeshID < 0 || inst.MeshID >= len(sc.Meshes) {
			continue
		}
		sm := sc.Meshes[inst.MeshID]
		for _, p := range sm.Primitives {
			if len(p.Mesh.Positions) < 3 || p.MaterialID < 0 || p.MaterialID >= len(sc.Materials) {
				continue
			}
			mat := sc.Materials[p.MaterialID]
			isShopGlass := isStorefrontGlassMaterial(mat)
			kind, col, ok := classifyStreetLightMaterial(mat)
			if !ok && !isShopGlass {
				continue
			}
			if isShopGlass && !ok {
				glassSrcs = append(glassSrcs, render3d.EmissiveMeshSource{
					Mesh:     p.Mesh,
					World:    inst.World,
					Radiance: math3d.Vec3{X: 1, Y: 1, Z: 1},
					Category: catStorefrontGlass,
				})
				continue
			}
			nl := strings.ToLower(mat.Name)
			isTerrace := strings.Contains(nl, "terrace_lamp") || strings.Contains(nl, "ground_light")
			switch kind {
			case streetKindLantern:
				lanternSrcs = append(lanternSrcs, render3d.EmissiveMeshSource{
					Mesh: p.Mesh, World: inst.World, Radiance: col, Category: catEmissiveLantern,
				})
			case streetKindWindow:
				windowSrcs = append(windowSrcs, render3d.EmissiveMeshSource{
					Mesh: p.Mesh, World: inst.World, Radiance: col, Category: catEmissiveWindow,
				})
			case streetKindShop:
				shopSrcs = append(shopSrcs, render3d.EmissiveMeshSource{
					Mesh: p.Mesh, World: inst.World, Radiance: col, Category: catEmissiveShop,
				})
			default:
				if isTerrace {
					terraceSrcs = append(terraceSrcs, render3d.EmissiveMeshSource{
						Mesh: p.Mesh, World: inst.World, Radiance: col, Category: catEmissiveTerrace,
					})
				} else {
					signSrcs = append(signSrcs, render3d.EmissiveMeshSource{
						Mesh: p.Mesh, World: inst.World, Radiance: col, Category: catEmissiveSign,
					})
				}
			}
		}
	}

	// Also scan placed hero buildings (The Stack & Highrise House) for Emissive_Realtime_* fixtures
	// (sky-garden / roof-garden streetlamps, planter rings, and triumphal-arch arcade lamps) so every
	// non-baked fixture illuminates surrounding geometry with real 3D point lights + voxel occlusion.
	if sc.TowerInstStart >= 0 && sc.TowerInstStart < len(sc.Instances) {
		for _, inst := range sc.Instances[sc.TowerInstStart:] {
			if inst.MeshID < 0 || inst.MeshID >= len(sc.Meshes) {
				continue
			}
			sm := sc.Meshes[inst.MeshID]
			for _, p := range sm.Primitives {
				if len(p.Mesh.Positions) < 3 || p.MaterialID < 0 || p.MaterialID >= len(sc.Materials) {
					continue
				}
				mat := sc.Materials[p.MaterialID]
				info, ok := classifyEmissiveMaterial(mat.Name)
				if !ok || info.mode != "realtime" {
					continue
				}
				if info.isArcade {
					realtimeArcadeSrcs = append(realtimeArcadeSrcs, render3d.EmissiveMeshSource{
						Mesh: p.Mesh, World: inst.World, Radiance: info.color, Category: catRealtimeBuildingArcade,
					})
				} else {
					realtimeGardenSrcs = append(realtimeGardenSrcs, render3d.EmissiveMeshSource{
						Mesh: p.Mesh, World: inst.World, Radiance: info.color, Category: catRealtimeBuildingGarden,
					})
				}
			}
		}
	}

	extractGroup := func(srcs []render3d.EmissiveMeshSource, cellXZ, cellY float32) []render3d.EmissiveLightCluster {
		if len(srcs) == 0 {
			return nil
		}
		cls, err := render3d.ExtractEmissiveClusterLights(srcs, render3d.EmissiveClusterOptions{
			CellSize:     cellXZ,
			CellSizeY:    cellY,
			MinLuminance: 0.01,
		})
		if err != nil {
			return nil
		}
		return cls
	}

	var extracted []render3d.EmissiveLightCluster
	extracted = append(extracted, extractGroup(lanternSrcs, 3.0*cellScale, 3.2)...)
	extracted = append(extracted, extractGroup(windowSrcs, 4.6*cellScale, 3.4)...)
	extracted = append(extracted, extractGroup(shopSrcs, 3.8*cellScale, 3.4)...)
	extracted = append(extracted, extractGroup(terraceSrcs, 3.8*cellScale, 2.5)...)
	extracted = append(extracted, extractGroup(signSrcs, 5.4*cellScale, 4.0)...)
	glassClusters := extractGroup(glassSrcs, 4.8*cellScale, 3.8)
	realtimeGardenClusters := extractGroup(realtimeGardenSrcs, 4.0, 3.8)
	realtimeArcadeClusters := extractGroup(realtimeArcadeSrcs, 4.2, 4.0)

	nodes := make([]streetLightNode, 0, len(sc.Config.Points)+len(extracted)+len(glassClusters)+len(realtimeGardenClusters)+len(realtimeArcadeClusters))
	for _, c := range realtimeGardenClusters {
		pos := c.Light.Position
		pos.Y += 0.55
		rad := float32(1.65)
		rng := float32(18.0)
		nodes = append(nodes, streetLightNode{
			pos:      pos,
			radius:   rng,
			color:    c.Light.Color.Scale(rad),
			kind:     streetKindLamp,
			priority: rad * rng * 4.5,
		})
	}
	for _, c := range realtimeArcadeClusters {
		pos := c.Light.Position
		// Step recessed arcade ceiling globes 0.65m downward into the arch vault air so 1m voxel occlusion never self-shadows.
		pos.Y -= 0.65
		rad := float32(2.05)
		rng := float32(22.0)
		nodes = append(nodes, streetLightNode{
			pos:      pos,
			radius:   rng,
			color:    c.Light.Color.Scale(rad),
			kind:     streetKindLamp,
			priority: rad * rng * 5.0,
		})
	}
	for _, p := range sc.Config.Points {
		if p.Distance > 150.0 || (p.Pos[2] < 85.0 && p.Pos[1] > 40.0) {
			continue
		}
		col := parseHexRGB(p.Color, math3d.Vec3{X: 1.0, Y: 0.74, Z: 0.40})
		rng := min(max(p.Distance, 22.0), 26.0)
		rad := float32(1.32 + math.Min(float64(p.Intensity)/105.0, 1.15))
		nodes = append(nodes, streetLightNode{
			pos:       math3d.Vec3{X: p.Pos[0], Y: p.Pos[1], Z: p.Pos[2]},
			radius:    rng,
			color:     col.Scale(rad),
			kind:      streetKindLamp,
			dirWeight: 0,
			priority:  rad * rng,
		})
	}

	var shopLightPositions []math3d.Vec3
	for _, c := range extracted {
		isTerrace := c.Category == catEmissiveTerrace
		kind := uint8(c.Category)
		if isTerrace {
			kind = streetKindSign
		}
		if c.Area < 0.04 && kind != streetKindLantern && kind != streetKindShop {
			continue
		}
		pos := c.Light.Position
		col := c.Light.Color
		outNrm := c.Normal
		hasNrm := outNrm.LenSq() > 1e-4
		areaBoost := float32(0.80 + 0.25*math.Min(math.Sqrt(float64(max(c.Area, 0.1))), 2.6))

		var radius, rad, dirWeight, prioMul float32
		prioMul = 1.0
		switch kind {
		case streetKindLantern:
			pos.Y -= 0.28
			radius = 11.8
			rad = 1.02 * areaBoost
			prioMul = 2.5
		case streetKindWindow:
			radius = 9.2
			rad = 1.20 * areaBoost
			if hasNrm && math.Abs(float64(outNrm.Y)) < 0.85 {
				pos = pos.Add(outNrm.Scale(0.45))
				dirWeight = 0.82
			}
		case streetKindShop:
			radius = 8.8
			rad = 2.35 * areaBoost
			prioMul = 2.4
			shopLightPositions = append(shopLightPositions, pos)
		default:
			if isTerrace {
				pos.Y += 0.25
				radius = 7.2
				rad = 1.15 * areaBoost
			} else {
				radius = 8.5
				rad = 1.00 * areaBoost
				if hasNrm && math.Abs(float64(outNrm.Y)) < 0.85 {
					pos = pos.Add(outNrm.Scale(0.40))
					dirWeight = 0.72
				}
			}
		}

		nodes = append(nodes, streetLightNode{
			pos:       pos,
			radius:    radius,
			color:     col.Scale(rad),
			kind:      kind,
			dir:       outNrm,
			dirWeight: dirWeight,
			priority:  rad * radius * prioMul,
		})
	}

	for idx, c := range glassClusters {
		if c.Area < 0.6 {
			continue
		}
		glassPos := c.Light.Position
		outNrm := math3d.Vec3{X: c.Normal.X, Y: 0, Z: c.Normal.Z}
		if outNrm.LenSq() < 1e-4 {
			if glassPos.X >= 0 {
				outNrm = math3d.Vec3{X: -1, Y: 0, Z: 0}
			} else {
				outNrm = math3d.Vec3{X: 1, Y: 0, Z: 0}
			}
		} else {
			outNrm = outNrm.Norm()
			toStreet := math3d.Vec3{X: -glassPos.X, Y: 0, Z: 0}
			if outNrm.Dot(toStreet) < 0 {
				outNrm = outNrm.Scale(-1)
			}
		}
		shopPos := glassPos.Sub(outNrm.Scale(1.85))
		shopPos.Y = glassPos.Y + 0.85
		covered := false
		for _, sp := range shopLightPositions {
			if sp.Sub(shopPos).LenSq() < 2.4*2.4 || sp.Sub(glassPos).LenSq() < 2.2*2.2 {
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		t := float32((idx*7+3)%9) / 8.0
		shopCol := math3d.Vec3{X: 1.00, Y: 0.72 + 0.16*t, Z: 0.36 + 0.24*t}
		radius := float32(8.8)
		rad := float32(2.25)
		nodes = append(nodes, streetLightNode{
			pos:       shopPos,
			radius:    radius,
			color:     shopCol.Scale(rad),
			kind:      streetKindShop,
			dir:       outNrm,
			dirWeight: 0,
			priority:  rad * radius * 2.4,
		})
		shopLightPositions = append(shopLightPositions, shopPos)
	}
	return nodes
}

// materialCastsShadow filters out dense offline-RT foliage/flowers, flat ground/road planes,
// and tiny vehicle sub-meshes that add >21M triangles to shadow cascades without meaningful shadow contribution.
func materialCastsShadow(nameLower string) bool {
	if strings.HasPrefix(nameLower, "distant_") {
		return false
	}
	for _, kw := range []string{
		"flower", "foliage", "hedge", "grass", "leaf", "tree_trunk",
		"road", "asphalt", "sidewalk", "paver", "ground", "plaza", "lane", "lot_pad", "tactile", "curb",
		"halo", "car_", "kei_car", "tire", "wheel",
		"chochin", "lantern", "warm_lamp", "arch_gold_trim",
		"stack_desk", "stack_chair", "shop3d_",
	} {
		if strings.Contains(nameLower, kw) {
			return false
		}
	}
	return true
}

// buildMergedShadowCells delegates to render3d.BuildStaticShadowGrid so static shadow geometry
// is baked into 64m×64m world-space cells drawn with identity transforms, filtering sub-texel bevel/bolt triangles.
func (r *Renderer) buildMergedShadowCells(cellSize float32) {
	if r.csm == nil || !r.csm.Valid() || r.dev == nil || r.scene == nil {
		return
	}
	const minShadowCrossSq = 0.04 // >= 0.10 m² (~32cm×64cm): keeps structural walls/roofs/awnings, skips fine trim
	sources := make([]render3d.StaticShadowSource, 0, len(r.scene.Instances))
	for instIdx, inst := range r.scene.Instances {
		if inst.MeshID < 0 || inst.MeshID >= len(r.scene.Meshes) {
			continue
		}
		if instIdx < r.scene.TowerInstStart && inst.DetailTier >= 2 {
			continue
		}
		sm := r.scene.Meshes[inst.MeshID]
		for _, p := range sm.Primitives {
			if p.MaterialID >= 0 && p.MaterialID < len(r.scene.Materials) {
				mat := r.scene.Materials[p.MaterialID]
				nl := strings.ToLower(mat.Name)
				if mat.AlphaMode == "BLEND" {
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
			pos := p.Mesh.Positions
			idx := p.Mesh.Indices
			if len(pos) < 3 {
				continue
			}
			triCount := len(idx) / 3
			if len(idx) == 0 {
				triCount = len(pos) / 3
			}
			kept := make([]uint32, 0, triCount*3)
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
				if wp0.X < -480.0 || wp0.X > 480.0 || wp0.Z < -220.0 || wp0.Z > 720.0 {
					continue
				}
				wp1 := inst.World.TransformPoint(pos[i1])
				wp2 := inst.World.TransformPoint(pos[i2])
				if wp1.Sub(wp0).Cross(wp2.Sub(wp0)).LenSq() >= minShadowCrossSq {
					kept = append(kept, i0, i1, i2)
				}
			}
			if len(kept) == 0 {
				continue
			}
			sources = append(sources, render3d.StaticShadowSource{
				Mesh: render3d.Mesh{
					Positions: pos,
					Indices:   kept,
				},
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

// buildSSRDepthCells delegates to render3d.BuildStaticDepthGrid so moving-camera SSR depth
// updates submit ~40 frustum-culled 48m×48m cells instead of ~4,300 unmerged draws.
func (r *Renderer) buildSSRDepthCells(cellSize float32) {
	if r.dev == nil || r.scene == nil || cellSize <= 0 {
		return
	}
	const minRayCrossSq = 0.0016 // >= 0.02 m² (~14cm×28cm) for SSR raymarch hits
	sources := make([]render3d.StaticDepthSource, 0, len(r.scene.Instances))

	for instIdx, inst := range r.scene.Instances {
		if inst.MeshID < 0 || inst.MeshID >= len(r.scene.Meshes) {
			continue
		}
		isTower := instIdx >= r.scene.TowerInstStart
		sm := r.scene.Meshes[inst.MeshID]
		for _, p := range sm.Primitives {
			if p.MaterialID >= 0 && p.MaterialID < len(r.scene.Materials) {
				mat := r.scene.Materials[p.MaterialID]
				if mat.AlphaMode == "BLEND" {
					continue
				}
				nl := strings.ToLower(mat.Name)
				if !isTower && (strings.HasPrefix(nl, "distant_") || isWetCoatSurface(nl) || strings.Contains(nl, "road_paint") || strings.Contains(nl, "tactile") || strings.Contains(nl, "ground") || strings.Contains(nl, "terrain") || strings.Contains(nl, "drain_grate")) {
					continue
				}
				if strings.Contains(nl, "flower") || strings.Contains(nl, "foliage") || strings.Contains(nl, "hedge") || strings.Contains(nl, "kei_car") || strings.Contains(nl, "car_") {
					continue
				}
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
			kept := make([]uint32, 0, triCount*3)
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
				crossVec := wp1.Sub(wp0).Cross(wp2.Sub(wp0))
				crossSq := crossVec.LenSq()
				if crossSq < minRayCrossSq {
					continue
				}
				// Skip horizontal buried roadbed slabs right under the Shotengai street so grazing SSR rays never self-hit subgrades.
				isFlatRoadbed := !isTower &&
					math.Abs(float64(wp0.X)) < 11.5 &&
					float64(crossVec.Y*crossVec.Y) > 0.82*float64(crossSq) &&
					math.Abs(float64(wp0.Y-(2.0+(wp0.Z-88.0)*0.076))) < 1.6
				if !isFlatRoadbed {
					kept = append(kept, i0, i1, i2)
				}
			}
			if len(kept) == 0 {
				continue
			}
			sources = append(sources, render3d.StaticDepthSource{
				Mesh: render3d.Mesh{
					Positions: pos,
					Indices:   kept,
				},
				World: inst.World,
			})
		}
	}

	if r.ssrRayGrid != nil {
		_ = r.ssrRayGrid.Close()
		r.ssrRayGrid = nil
	}
	grid, err := render3d.BuildStaticDepthGrid(r.cx, r.dev, sources, render3d.StaticDepthGridOptions{
		Label:    "street.ssr_ray",
		CellSize: cellSize,
		WorldBounds: math3d.AABB{
			Min: math3d.Vec3{X: -480.0, Y: -1000.0, Z: -220.0},
			Max: math3d.Vec3{X: 480.0, Y: 1000.0, Z: 720.0},
		},
		Retained: true,
	})
	if err != nil {
		fmt.Printf("BuildStaticDepthGrid err: %v\n", err)
		return
	}
	r.ssrRayGrid = grid
	r.ssrDepthReady = false
}

// materialIsOccluder selects solid opaque structural building materials (walls, facades, roofs, concrete)
// while excluding glass, windows, foliage, fences, signs, vehicles, and ground planes so occlusion culling
// never falsely hides visible shop interiors or street details.
func materialIsOccluder(nameLower string) bool {
	if strings.HasPrefix(nameLower, "distant_") {
		return false
	}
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

	for instIdx, inst := range r.scene.Instances {
		if inst.MeshID < 0 || inst.MeshID >= len(r.scene.Meshes) {
			continue
		}
		if instIdx < r.scene.TowerInstStart && inst.DetailTier >= 2 {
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
func (r *Renderer) UpdateDynVehicles(poses []simCarPose, metas []simCarMeta) {
	r.dyn.update(poses, metas)
}

func (r *Renderer) Draw(frame *gpu.Frame, cam scene3d.Camera, hour float64, exposure float32, fogEnabled, shadowsEnabled, postFXEnabled, rainEnabled bool) {
	if r.pipe == nil || !r.pipe.Valid() || frame == nil || r.post == nil || !r.post.Valid() || r.msaa == nil || !r.msaa.Valid() {
		return
	}
	w, h := frame.Size()
	r.lastFrameW, r.lastFrameH = w, h
	aspect := float32(16.0 / 9.0)
	rw, rh := uint32(1280), uint32(820)
	if w > 0 && h > 0 {
		aspect = float32(w) / float32(h)
		// Cap 4x MSAA internal 3D target long edge at 1440px (1440x922 × 4x MSAA = 5.31M hardware samples)
		// so Retina 2560x1640 stays crisp while keeping fragment fill + MSAA tile resolve fast; HUD stays native 2560x1640.
		const maxLongEdge = 1440
		rw, rh = uint32(w), uint32(h)
		if w > maxLongEdge || h > maxLongEdge {
			scale := float64(maxLongEdge) / float64(max(w, h))
			rw = max(uint32(math.Round(float64(w)*scale))&^1, 2)
			rh = max(uint32(math.Round(float64(h)*scale))&^1, 2)
		}
		cam.SetViewport(float32(rw), float32(rh))
		if rw != r.msaa.Width() || rh != r.msaa.Height() {
			_ = r.msaa.Resize(rw, rh)
		}
		if rw != r.post.Width() || rh != r.post.Height() {
			_ = r.post.Resize(r.dev, rw, rh)
		}
	}
	_ = r.post.SetBloom(postFXEnabled && !r.AnimeMode, render3d.BloomConfig{})

	r.camBuf.WriteCamera(&cam)

	atmo := SampleAtmosphere(hour)
	lightDir := atmo.SunDir.Scale(-1)

	// Boost sunlit contrast slightly so shadowed vs sunlit facades read with crisp depth.
	dirIntensity := atmo.SunIntensity * 1.25

	// Build dynamic directional light (sun or moon). All Shotengai streetlamps, lanterns,
	// lit windows, 1F shop lights & signs are evaluated via the 6x24 XZ grid in streetSys.
	rig := render3d.LightRig{
		Directional: []render3d.DirectionalLight{{
			Direction: lightDir,
			Color:     atmo.SunColor,
			Intensity: dirIntensity,
		}},
	}
	_ = r.lights.Update(r.dev, rig)

	rainAmount := float32(0)
	if rainEnabled {
		rainAmount = 1.0
	}
	rainTime := float32(math.Mod(time.Since(r.startTime).Seconds(), 3600.0))

	// Update shared 24h atmosphere & 3D sky dome uniform.
	r.skyDome.Update(r.dev, atmo, cam, aspect, r.fogNear, r.fogFar, exposure, fogEnabled, rainAmount, rainTime, r.AnimeMode)

	// Update The Stack's 64 circuits + 3D slab lights when hour changes (always stays 100% lit).
	if r.uploadDone && (len(r.stackLights) > 0 || r.stackSys != nil) && (!r.stackLightsReady || math.Abs(r.lastStackLightHour-hour) > 1e-3) {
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
				// Preserve realistic matte ceiling reflectance so active 3D room lights illuminate lit ceilings
				// while interior sky-light occlusion keeps unlit floors naturally dark.
				scale := float32(0.80 + 0.20*sunUpFactor)
				mat.BaseColor = sl.baseMat.BaseColor.Scale(scale)
				mat.Emissive = math3d.Vec3{}
			} else if intensity <= 0.001 || nightGlow <= 0.005 {
				mat.BaseColor = sl.baseMat.BaseColor.Scale(0.16)
				mat.Emissive = math3d.Vec3{}
			} else if info, ok := classifyEmissiveMaterial(sl.matName); ok && info.mode == "realtime" {
				// Realtime garden lamp heads & recessed arcade globes: bright glowing core for HDR Bloom.
				emScale := float32(intensity) * 1.75
				mat.Emissive = sl.baseEmissive.Scale(emScale)
			} else if strings.HasPrefix(sl.matName, "Emissive_Baked_") && (strings.Contains(sl.matName, "_Apt_") || strings.Contains(sl.matName, "_Podium")) ||
				strings.HasPrefix(sl.matName, "CeilingLight_") || strings.HasPrefix(sl.matName, "PodiumCeilingLight_") {
				emScale := float32(intensity) * 2.2
				mat.Emissive = sl.baseEmissive.Scale(emScale)
			} else {
				emScale := float32(intensity) * 0.55 / 1.25
				mat.Emissive = sl.baseEmissive.Scale(emScale)
			}
			if sl.paletteSlot >= 0 && sl.paletteSlot < len(r.paletteSlots) {
				r.paletteSlots[sl.paletteSlot].Material = mat
			}
		}
		if r.palette != nil {
			_ = r.palette.Update(r.dev, r.paletteSlots)
		}
		if r.stackSys != nil {
			r.stackSys.Update(r.dev, hour, atmo)
		}
		if r.highriseSys != nil {
			r.highriseSys.Update(r.dev, hour, atmo)
		}
		r.stackLightsReady = true
		r.lastStackLightHour = hour
	}

	// Refresh Shotengai's sorted 3D lights when hour changes (or on camera move only if total lights exceed 1,024).
	needCamRefresh := r.streetSys != nil && r.streetSys.TotalCount() > maxStreetGPULights && cam.Pos.Sub(r.lastStreetLightCam).LenSq() > 64.0
	if r.uploadDone && r.streetSys != nil && (!r.streetLightsReady || math.Abs(r.lastStreetLightHour-hour) > 1e-3 || needCamRefresh) {
		r.streetSys.Update(r.dev, atmo, cam.Pos)
		r.streetLightsReady = true
		r.lastStreetLightHour = hour
		r.lastStreetLightCam = cam.Pos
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

	view := cam.ViewMatrix()
	camFwd := math3d.Vec3{X: -view[2], Y: -view[6], Z: -view[10]}.Norm()

	// Reuse frustum + Hi-Z occlusion draw lists when camera & viewport are stationary (0.00ms CPU),
	// and cap software Hi-Z occluder rasterization to nearby structural blocks (<=185m) during flight.
	draws := r.megaBatch.Draws()
	if r.uploadDone && len(draws) > 0 {
		visMoved := !r.visCacheReady ||
			r.lastVisW != rw || r.lastVisH != rh ||
			cam.Pos.Sub(r.lastVisPos).LenSq() > 1e-6 ||
			camFwd.Sub(r.lastVisFwd).LenSq() > 1e-7
		if visMoved {
			tOcc0 := time.Now()
			frustum := cam.Frustum()
			viewProj := cam.ViewProj()
			eye := cam.Pos

			var activeOcc *render3d.OcclusionBuffer
			if r.occ != nil && len(r.occluders) > 0 {
				r.occ.Clear()
				r.visOcc = r.visOcc[:0]
				for i := range r.occluders {
					oc := &r.occluders[i]
					if oc.center.Sub(eye).LenSq() > 185.0*185.0 {
						continue
					}
					if !frustum.IntersectsAABB(math3d.AABB{Min: oc.worldMin, Max: oc.worldMax}) {
						continue
					}
					r.visOcc = append(r.visOcc, oc.occ)
				}
				if len(r.visOcc) > 0 {
					r.occ.Rasterize(viewProj, r.visOcc...)
					r.occ.BuildPyramid()
					activeOcc = r.occ
				}
			}

			r.megaBatch.FilterVisible(render3d.StaticCullParams{
				ViewProj:        viewProj,
				Eye:             eye,
				CategoryMaxDist: streetCategoryMaxDist,
				MinScreenRatio:  0.0085,
				MinScreenDist:   70.0,
				Occluder:        activeOcc,
			}, &r.visSet)

			r.cachedWetGnd = r.cachedWetGnd[:0]
			for _, list := range [][]int{
				r.visSet.DrawsFor(render3d.StaticPipeOpaque),
				r.visSet.DrawsFor(render3d.StaticPipeDoubleSided),
			} {
				for _, idx := range list {
					if (draws[idx].Flags & render3d.StaticFlagUser0) != 0 {
						r.cachedWetGnd = append(r.cachedWetGnd, idx)
					}
				}
			}

			r.activeOccCache = activeOcc
			r.animeVisReady = false
			r.lastOccCulled = r.visSet.Stats.OcclusionCulled
			r.lastOccCulledTris = r.visSet.Stats.OcclusionCulledTris
			r.lastOccMs = float64(time.Since(tOcc0).Microseconds()) / 1000.0
			r.visCacheReady = true
			r.lastVisPos = cam.Pos
			r.lastVisFwd = camFwd
			r.lastVisW = rw
			r.lastVisH = rh
		} else {
			r.lastOccMs = 0
		}

		if r.AnimeMode && !r.animeVisReady {
			fovy := cam.Projection.FOVY
			if fovy <= 0.01 {
				fovy = 52.0 * math.Pi / 180.0
			}
			gbufNear := max(cam.Projection.Near, 0.1)
			gbufCam := cam
			gbufCam.Projection = scene3d.PerspectiveProjection(fovy, aspect, gbufNear, 365.0)
			r.megaBatch.FilterVisible(render3d.StaticCullParams{
				ViewProj:        gbufCam.ViewProj(),
				Eye:             cam.Pos,
				CategoryMaxDist: animeGBufCategoryMaxDist,
				MinScreenRatio:  0.011,
				MinScreenDist:   55.0,
				Occluder:        r.activeOccCache,
			}, &r.animeVisSet)
			r.animeVisReady = true
		}
	}

	opaqueList := r.visSet.DrawsFor(render3d.StaticPipeOpaque)
	maskList := r.visSet.DrawsFor(render3d.StaticPipeAlphaMask)
	doubleList := r.visSet.DrawsFor(render3d.StaticPipeDoubleSided)
	lanternList := r.visSet.DrawsFor(render3d.StaticPipeCustom0)
	lampList := r.visSet.DrawsFor(render3d.StaticPipeCustom1)
	windowList := r.visSet.DrawsFor(render3d.StaticPipeCustom2)
	alphaList := r.visSet.DrawsFor(render3d.StaticPipeAlphaBlend)
	additiveList := r.visSet.DrawsFor(render3d.StaticPipeAdditive)
	wetGroundList := r.cachedWetGnd

	ssrActive := false
	if rainEnabled && r.uploadDone && len(wetGroundList) > 0 && rw > 0 && rh > 0 {
		if r.ensureSSRTargets(rw, rh) {
			ssrActive = true
			curVP := cam.ViewProj()
			camMoved := !r.ssrDepthReady || curVP != r.lastSSRVP
			if camMoved && r.ssrDepthPipe != nil && r.ssrDepthPipe.Valid() {
				// 1. Half-res raymarch depth from merged 48m world-space cells (excludes road ribbons).
				dp := frame.BeginRenderPass(gpu.RenderPassDesc{
					Label: "street.ssr_ray_depth",
					DepthStencil: &gpu.DepthStencilAttachment{
						Texture:      r.ssrDepthRT.Depth,
						DepthLoadOp:  gpu.LoadClear,
						DepthStoreOp: gpu.StoreStore,
						ClearDepth:   1.0,
					},
				})
				if dp != nil {
					dp.SetPipeline(r.ssrDepthPipe)
					dp.SetBindGroup(render3d.CameraGroup, r.camBuf.BindGroup())
					r.ssrRayGrid.ForEachVisible(curVP, false, func(c render3d.StaticDepthCell) bool {
						c.Mesh.Draw(dp)
						return true
					})
					dp.End()
				}
				// 2. Half-res foreground occlusion depth using the exact mega-buffered scene geometry (+0.00025*w bias).
				op := frame.BeginRenderPass(gpu.RenderPassDesc{
					Label: "street.ssr_occ_depth",
					DepthStencil: &gpu.DepthStencilAttachment{
						Texture:      r.ssrOccDepthRT.Depth,
						DepthLoadOp:  gpu.LoadClear,
						DepthStoreOp: gpu.StoreStore,
						ClearDepth:   1.0,
					},
				})
				if op != nil && r.ssrOccDepthPipe != nil && r.ssrOccDepthPipe.Valid() && r.ssrOccDepthBackPipe != nil && r.ssrOccDepthBackPipe.Valid() {
					var lastOccVB, lastOccIB *gpu.Buffer
					if len(opaqueList) > 0 {
						op.SetPipeline(r.ssrOccDepthBackPipe)
						op.SetBindGroup(render3d.CameraGroup, r.camBuf.BindGroup())
						for _, idx := range opaqueList {
							draws[idx].Draw(op, &lastOccVB, &lastOccIB)
						}
					}
					op.SetPipeline(r.ssrOccDepthPipe)
					op.SetBindGroup(render3d.CameraGroup, r.camBuf.BindGroup())
					lastOccVB, lastOccIB = nil, nil
					for _, list := range [][]int{doubleList, lanternList} {
						for _, idx := range list {
							draws[idx].Draw(op, &lastOccVB, &lastOccIB)
						}
					}
					op.End()
				}
				r.ssrDepthReady = true
				r.lastSSRVP = curVP
			}
		}
	}

	// Pass 1: Hardware 4x MSAA scene pass with pure StoreDiscard in Apple Silicon tile SRAM (0 MB DRAM flush!).
	msaaDesc, err := r.msaa.RenderPassDesc(r.skyColor, 1.0)
	if err != nil {
		return
	}
	pass := frame.BeginRenderPass(msaaDesc)
	if pass == nil {
		return
	}

	if r.uploadDone && len(draws) > 0 && r.palette.Valid() {
		drawn := 0
		mainTris := 0
		drawBucket := func(pipe *gpu.Pipeline, list []int) {
			if len(list) == 0 || pipe == nil || !pipe.Valid() {
				return
			}
			pass.SetPipeline(pipe)
			pass.SetBindGroup(render3d.CameraGroup, r.camBuf.BindGroup())
			r.lights.Bind(pass)
			r.palette.Bind(pass, render3d.PBRDrawGroup)
			var lastTG *gpu.BindGroup
			var lastVB, lastIB *gpu.Buffer
			for _, idx := range list {
				d := &draws[idx]
				tg := r.drawTexGroups[idx]
				if tg != lastTG {
					pass.SetBindGroup(baseColorGroup, tg)
					lastTG = tg
				}
				d.Draw(pass, &lastVB, &lastIB)
				drawn++
				mainTris += d.TriCount
			}
		}
		drawBucket(r.pipe, opaqueList)
		r.dyn.draw(pass, r.camBuf.BindGroup(), r.lights, r.palette, r.whiteBG)
		drawBucket(r.pipeDouble, doubleList)
		drawBucket(r.maskPipe, maskList)
		drawBucket(r.lanternPipe, lanternList)
		drawBucket(r.lampPipe, lampList)
		drawBucket(r.windowPipe, windowList)
		// Defer SkyDome after all depth-writing opaque/cutout buckets (and before alpha/additive glazing)
		// so hardware Early-Z / Apple Silicon TBDR skips volumetric cloud raymarching on occluded pixels.
		r.skyDome.Draw(pass)
		drawBucket(r.alphaPipe, alphaList)
		drawBucket(r.blendPipe, additiveList)
		r.lastDrawn = drawn
		r.lastTotal = len(draws)
		r.lastMainTris = mainTris
	} else {
		r.skyDome.Draw(pass)
	}

	if rainEnabled {
		r.skyDome.DrawRain(pass)
	}

	pass.End()

	postSrc := r.msaa.OutputTexture()
	// Pass 2 & 3 (Rain only): render 1x half-res Wet SSR coat (~0.3ms) + bilinear fullscreen composite (~0.15ms).
	if ssrActive && r.wetCoatPipe != nil && r.wetCoatPipe.Valid() && r.wetCompPipe != nil && r.wetCompPipe.Valid() && r.ssrBG != nil && r.compBG != nil {
		coatPass := frame.BeginRenderPass(gpu.RenderPassDesc{
			Label: "street.wet_ssr_half",
			ColorAttachments: []gpu.ColorAttachment{{
				Texture:    r.wetSSRRT.Color,
				LoadOp:     gpu.LoadClear,
				StoreOp:    gpu.StoreStore,
				ClearColor: core.RGBA(0x000000, 0),
			}},
			DepthStencil: &gpu.DepthStencilAttachment{
				Texture:      r.ssrOccDepthRT.Depth,
				DepthLoadOp:  gpu.LoadLoad,
				DepthStoreOp: gpu.StoreStore,
			},
		})
		if coatPass != nil {
			coatPass.SetPipeline(r.wetCoatPipe)
			coatPass.SetBindGroup(render3d.CameraGroup, r.camBuf.BindGroup())
			coatPass.SetBindGroup(render3d.LightGroup, r.ssrBG)
			r.palette.Bind(coatPass, render3d.PBRDrawGroup)
			var lastCoatTG *gpu.BindGroup
			var lastCoatVB, lastCoatIB *gpu.Buffer
			for _, idx := range wetGroundList {
				d := &draws[idx]
				tg := r.drawTexGroups[idx]
				if tg != lastCoatTG {
					coatPass.SetBindGroup(baseColorGroup, tg)
					lastCoatTG = tg
				}
				d.Draw(coatPass, &lastCoatVB, &lastCoatIB)
			}
			coatPass.End()

			compPass := frame.BeginRenderPass(gpu.RenderPassDesc{
				Label: "street.wet_ssr_comp",
				ColorAttachments: []gpu.ColorAttachment{{
					Texture: r.ssrCompRT.Color,
					LoadOp:  gpu.LoadClear,
					StoreOp: gpu.StoreStore,
				}},
			})
			if compPass != nil {
				compPass.SetPipeline(r.wetCompPipe)
				compPass.SetBindGroup(0, r.compBG)
				compPass.Draw(3, 0)
				compPass.End()
				postSrc = r.ssrCompRT.Color
			}
		}
	}
	// 1980s Gouache + Cel-Anime dual-track post pipeline: render 1x style G-Buffer and configure PostStack3D's built-in AnimePostPass.
	if r.AnimeMode && r.uploadDone && rw > 0 && rh > 0 &&
		r.anime.ensureTarget(r.cx, r.dev, rw, rh) {
		gp := r.anime.gbuf.BeginPass(frame)
		if gp != nil {
			if len(draws) > 0 && r.palette.Valid() {
				drawGBuf := func(pipe *gpu.Pipeline, list []int) {
					if len(list) == 0 || pipe == nil || !pipe.Valid() {
						return
					}
					gp.SetPipeline(pipe)
					gp.SetBindGroup(render3d.CameraGroup, r.camBuf.BindGroup())
					r.lights.Bind(gp)
					r.palette.Bind(gp, render3d.PBRDrawGroup)
					var lastTG *gpu.BindGroup
					var lastVB, lastIB *gpu.Buffer
					for _, idx := range list {
						d := &draws[idx]
						tg := r.drawTexGroups[idx]
						if tg != lastTG {
							gp.SetBindGroup(baseColorGroup, tg)
							lastTG = tg
						}
						d.Draw(gp, &lastVB, &lastIB)
					}
				}
				drawGBuf(r.anime.gbufOpaquePipe, r.animeVisSet.DrawsFor(render3d.StaticPipeOpaque))
				drawGBuf(r.anime.gbufDoublePipe, r.animeVisSet.DrawsFor(render3d.StaticPipeDoubleSided))
				drawGBuf(r.anime.gbufMaskPipe, r.animeVisSet.DrawsFor(render3d.StaticPipeAlphaMask))
				drawGBuf(r.anime.gbufMaskPipe, r.animeVisSet.DrawsFor(render3d.StaticPipeCustom0))
				drawGBuf(r.anime.gbufOpaquePipe, r.animeVisSet.DrawsFor(render3d.StaticPipeCustom1))
				drawGBuf(r.anime.gbufWindowPipe, r.animeVisSet.DrawsFor(render3d.StaticPipeCustom2))
			}
			r.dyn.drawGBuf(gp, r.camBuf.BindGroup(), r.lights, r.palette, r.whiteBG)
			gp.End()
		}

		animeCfg := render3d.AnimePostConfigFromCamera(&cam)
		animeCfg.NightFactor = clamp01(atmo.NightGlow / 1.25)
		animeCfg.HazeInkColor = render3d.LinearToSRGB(atmo.FogColor)
		_ = r.post.SetAnime(true, animeCfg)
		r.post.SetAnimeGBuffer(r.anime.gbuf.ColorTexture(), r.anime.gbuf.DepthTexture())
	} else {
		_ = r.post.SetAnime(false, render3d.AnimePostConfig{})
		r.post.SetAnimeGBuffer(nil, nil)
	}
	t2 := time.Now()

	// Run PostStack3D (Bloom in PBR mode, or Colored-Pencil / Cel-Ink + 1980s Rostrum Film Halation in AnimeMode) and upscale cleanly to the full Retina swapchain.
	if err := r.post.Apply(r.dev, frame, postSrc, nil, nil); err != nil {
		fmt.Printf("post Apply err: %v\n", err)
	}
	t3 := time.Now()

	r.lastCsmMs = float64(t1.Sub(t0).Microseconds()) / 1000.0
	r.lastMainMs = float64(t2.Sub(t1).Microseconds()) / 1000.0
	r.lastPostMs = float64(t3.Sub(t2).Microseconds()) / 1000.0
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

func (r *Renderer) ensureSSRTargets(w, h uint32) bool {
	if r.dev == nil || r.ssrLayout == nil || r.compLayout == nil || w == 0 || h == 0 {
		return false
	}
	sceneOut := r.msaa.OutputTexture()
	if sceneOut == nil || !sceneOut.Valid() {
		return false
	}
	if r.ssrW == w && r.ssrH == h && r.ssrSceneTex == sceneOut &&
		r.ssrDepthRT != nil && r.ssrDepthRT.Valid() &&
		r.ssrOccDepthRT != nil && r.ssrOccDepthRT.Valid() &&
		r.wetSSRRT != nil && r.wetSSRRT.Valid() &&
		r.ssrCompRT != nil && r.ssrCompRT.Valid() &&
		r.ssrBG != nil && r.compBG != nil {
		return true
	}
	dw := max(w/2, 1)
	dh := max(h/2, 1)

	depthRT, err := r.dev.CreateRenderTarget(r.cx, gpu.RenderTargetDesc{
		Label:       "street.ssr_ray_depth_half",
		Width:       dw,
		Height:      dh,
		DepthFormat: gpu.FormatDepth32Float,
		SampleCount: 1,
		Retained:    true,
	})
	if err != nil {
		fmt.Printf("ensureSSRTargets depthRT err: %v\n", err)
		return false
	}
	occDepthRT, err := r.dev.CreateRenderTarget(r.cx, gpu.RenderTargetDesc{
		Label:       "street.ssr_occ_depth_half",
		Width:       dw,
		Height:      dh,
		DepthFormat: gpu.FormatDepth32Float,
		SampleCount: 1,
		Retained:    true,
	})
	if err != nil {
		_ = depthRT.Close()
		fmt.Printf("ensureSSRTargets occDepthRT err: %v\n", err)
		return false
	}
	wetRT, err := r.dev.CreateRenderTarget(r.cx, gpu.RenderTargetDesc{
		Label:       "street.wet_ssr_half",
		Width:       dw,
		Height:      dh,
		ColorFormat: r.msaa.ColorFormat(),
		SampleCount: 1,
		Retained:    true,
	})
	if err != nil {
		_ = depthRT.Close()
		_ = occDepthRT.Close()
		fmt.Printf("ensureSSRTargets wetRT err: %v\n", err)
		return false
	}
	compRT, err := r.dev.CreateRenderTarget(r.cx, gpu.RenderTargetDesc{
		Label:       "street.wet_ssr_comp",
		Width:       w,
		Height:      h,
		ColorFormat: r.msaa.ColorFormat(),
		SampleCount: 1,
		Retained:    true,
	})
	if err != nil {
		_ = depthRT.Close()
		_ = occDepthRT.Close()
		_ = wetRT.Close()
		fmt.Printf("ensureSSRTargets compRT err: %v\n", err)
		return false
	}
	ssrBG, err := r.dev.CreateBindGroupDesc(r.cx, gpu.BindGroupDesc{
		Label:  "street.ssr_bg",
		Layout: r.ssrLayout,
		Entries: []gpu.BindGroupEntry{
			{Binding: 0, Texture: sceneOut},
			{Binding: 1, Texture: depthRT.Depth},
			{Binding: 2, Sampler: r.ssrLinearSamp},
			{Binding: 3, Sampler: r.ssrPointSamp},
		},
	})
	if err != nil {
		_ = depthRT.Close()
		_ = occDepthRT.Close()
		_ = wetRT.Close()
		_ = compRT.Close()
		fmt.Printf("ensureSSRTargets ssrBG err: %v\n", err)
		return false
	}
	compBG, err := r.dev.CreateBindGroupDesc(r.cx, gpu.BindGroupDesc{
		Label:  "street.wet_comp_bg",
		Layout: r.compLayout,
		Entries: []gpu.BindGroupEntry{
			{Binding: 0, Texture: sceneOut},
			{Binding: 1, Texture: wetRT.Color},
			{Binding: 2, Sampler: r.ssrLinearSamp},
		},
	})
	if err != nil {
		_ = depthRT.Close()
		_ = occDepthRT.Close()
		_ = wetRT.Close()
		_ = compRT.Close()
		fmt.Printf("ensureSSRTargets compBG err: %v\n", err)
		return false
	}
	for _, old := range []*gpu.RenderTarget{r.ssrDepthRT, r.ssrOccDepthRT, r.wetSSRRT, r.ssrCompRT} {
		if old != nil {
			_ = old.Close()
		}
	}
	r.ssrDepthRT = depthRT
	r.ssrOccDepthRT = occDepthRT
	r.wetSSRRT = wetRT
	r.ssrCompRT = compRT
	r.ssrBG = ssrBG
	r.compBG = compBG
	r.ssrSceneTex = sceneOut
	r.ssrW = w
	r.ssrH = h
	r.ssrDepthReady = false
	return true
}
