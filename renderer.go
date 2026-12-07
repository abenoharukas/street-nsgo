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
@group(3) @binding(9) var normal_tex: texture_2d<f32>;
@group(3) @binding(10) var mr_tex: texture_2d<f32>;
` + AtmosphereWGSLAt(baseColorGroup, 2) + render3d.CSMWGSLAt(baseColorGroup, 4) + StackLightWGSLAt(baseColorGroup, 7) + StreetLightWGSLAt(baseColorGroup, 8) + `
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
	let norm_sample = textureSample(normal_tex, base_samp, in.uv).rgb;
	let mr_sample = textureSample(mr_tex, base_samp, in.uv);

	let base_color = pbr_draw.base_color.rgb * texel.rgb;
	let mat_metal = clamp(pbr_draw.pbr_params.x * mr_sample.b, 0.0, 1.0);
	let mat_rough = clamp(pbr_draw.pbr_params.y * mr_sample.g, 0.04, 1.0);

	let to_eye = camera.eye.xyz - in.world_pos * camera.eye.w;
	let dist = length(to_eye);
	let view_dir = select(vec3<f32>(0.0, 0.0, 1.0), to_eye / dist, dist > 0.0001);

	let geom_n = normalize(in.world_normal);
	let mapped_n = eval_cotangent_normal(
		geom_n,
		dpdx(in.world_pos),
		dpdy(in.world_pos),
		dpdx(in.uv),
		dpdy(in.uv),
		norm_sample,
		0.48,
	);

	let dw = eval_drenched_wet(in.world_pos, geom_n, mapped_n, base_color, mat_rough, mat_metal, dist);
	let eff_base = dw.base;
	let eff_normal = dw.normal;
	let eff_rough = dw.roughness;
	let eff_metal = dw.metallic;

	let shadow_vis = sample_csm_shadow(in.world_pos, in.world_normal);
	let stack_occ = eval_stack_interior_occlusion(in.world_pos, in.world_normal);
	let night_t = clamp(atmo.fog_color.w / 1.25, 0.0, 1.0);
	let eff_shadow = mix(shadow_vis, 1.0, night_t * 0.85);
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
	let stack_lit = eval_stack_lights(
		in.world_pos,
		mapped_n,
		view_dir,
		eff_base,
		eff_metal,
		eff_rough,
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

	// Apply soft highlight roll-off only to self-emissive sign/window textures so signage text
	// never blows out, while real 3D PBR illumination on walls, ceilings, floors & mullions keeps full HDR contrast.
	let em_raw = pbr_draw.emissive.rgb * em_texel.rgb * atmo.fog_color.w;
	let em_luma = dot(em_raw, vec3<f32>(0.2126, 0.7152, 0.0722));
	let em_soft = em_raw / (1.0 + em_luma * 0.42 * night_t);

	var lit = direct_lit + ibl_lit + stack_lit + street_lit + corridor_gi + em_soft;
	lit = apply_aerial_fog(lit, dist, view_dir);

	let exposed = lit * atmo.params.z;
	let mapped = aces_tonemap(exposed);
	let srgb = min(linear_to_srgb(mapped), vec3<f32>(0.97, 0.97, 0.97));
	let hdr_boost = min(max(exposed - vec3<f32>(1.05, 1.05, 1.05), vec3<f32>(0.0, 0.0, 0.0)) * 0.18, vec3<f32>(0.28, 0.28, 0.28));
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

	let glass_scatter = eval_stack_glass_scatter(in.world_pos, in.world_normal, view_dir) +
		eval_street_glass_glow(in.world_pos, in.world_normal, view_dir);
	let stack_glass_lit = eval_stack_lights(
		in.world_pos,
		in.world_normal,
		view_dir,
		base_color,
		pbr_draw.pbr_params.x,
		pbr_draw.pbr_params.y,
	) * 0.45;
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
	) * night_glass_ibl + stack_glass_lit + street_glass_lit + glass_scatter + pbr_draw.emissive.rgb * em_texel.rgb * atmo.fog_color.w;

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

// streetLanternShaderWGSL renders translucent paper chochin lanterns with an internal center
// point-bulb hot core, warm amber-orange falloff toward the rims and caps, and crisp ink lettering.
var streetLanternShaderWGSL = streetShaderCommonWGSL + `
@fragment
fn fs_lantern(in: VertexOut) -> @location(0) vec4<f32> {
	let texel = textureSample(base_tex, base_samp, in.uv);
	if (texel.a < 0.45) {
		discard;
	}
	let base_color = pbr_draw.base_color.rgb * texel.rgb;
	let to_eye = camera.eye.xyz - in.world_pos * camera.eye.w;
	let dist = length(to_eye);
	let view_dir = select(vec3<f32>(0.0, 0.0, 1.0), to_eye / dist, dist > 0.0001);
	let shadow_vis = sample_csm_shadow(in.world_pos, in.world_normal);
	let night_t = clamp(atmo.fog_color.w / 1.25, 0.0, 1.0);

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

// streetSSRDepthWGSL renders a fast half-resolution position-only scene depth buffer for wet-road SSR.
var streetSSRDepthWGSL = render3d.CameraWGSL + `
struct PBRDrawUniform {
	model: mat4x4<f32>,
	normal_matrix: mat4x4<f32>,
	base_color: vec4<f32>,
	pbr_params: vec4<f32>,
	emissive: vec4<f32>,
	visibility: vec4<u32>,
}
@group(2) @binding(0) var<uniform> pbr_draw: PBRDrawUniform;

struct DepthVertexIn {
	@location(0) pos: vec3<f32>,
	@location(1) normal: vec3<f32>,
	@location(2) uv: vec2<f32>,
}

@vertex
fn vs_ssr_depth(in: DepthVertexIn) -> @builtin(position) vec4<f32> {
	return camera.view_proj * (pbr_draw.model * vec4<f32>(in.pos, 1.0));
}
`

// streetWetSSRShaderWGSL renders real 3D Screen-Space Reflections over wet roads/sidewalks/plazas,
// combining GLB herringbone granite paver normalMaps + playground-street.ts DRENCHED_WET_LAYER puddles & ripples.
var streetWetSSRShaderWGSL = render3d.CameraWGSL + `
struct PBRDrawUniform {
	model: mat4x4<f32>,
	normal_matrix: mat4x4<f32>,
	base_color: vec4<f32>,
	pbr_params: vec4<f32>,
	emissive: vec4<f32>,
	visibility: vec4<u32>,
}

@group(1) @binding(0) var ssr_scene_tex: texture_2d<f32>;
@group(1) @binding(1) var ssr_depth_tex: texture_depth_2d;
@group(1) @binding(2) var ssr_linear_samp: sampler;
@group(1) @binding(3) var ssr_point_samp: sampler;

@group(2) @binding(0) var<uniform> pbr_draw: PBRDrawUniform;

@group(3) @binding(0) var base_tex: texture_2d<f32>;
@group(3) @binding(1) var base_samp: sampler;
@group(3) @binding(3) var emissive_tex: texture_2d<f32>;
@group(3) @binding(9) var normal_tex: texture_2d<f32>;
@group(3) @binding(10) var mr_tex: texture_2d<f32>;
` + AtmosphereWGSLAt(baseColorGroup, 2) + render3d.CSMWGSLAt(baseColorGroup, 4) + StackLightWGSLAt(baseColorGroup, 7) + StreetLightWGSLAt(baseColorGroup, 8) + `
struct WetVertexIn {
	@location(0) pos: vec3<f32>,
	@location(1) normal: vec3<f32>,
	@location(2) uv: vec2<f32>,
}

struct WetVertexOut {
	@builtin(position) clip: vec4<f32>,
	@location(0) world_pos: vec3<f32>,
	@location(1) world_normal: vec3<f32>,
	@location(2) uv: vec2<f32>,
}

@vertex
fn vs_wet_coat(in: WetVertexIn) -> WetVertexOut {
	var out: WetVertexOut;
	let world = pbr_draw.model * vec4<f32>(in.pos, 1.0);
	out.clip = camera.view_proj * world;
	out.world_pos = world.xyz;
	out.world_normal = (pbr_draw.normal_matrix * vec4<f32>(in.normal, 0.0)).xyz;
	out.uv = in.uv;
	return out;
}

fn wet_srgb_encode(x: vec3<f32>) -> vec3<f32> {
	let c = clamp(x, vec3<f32>(0.0, 0.0, 0.0), vec3<f32>(1.0, 1.0, 1.0));
	let lo = c * 12.92;
	let hi = 1.055 * pow(c, vec3<f32>(1.0 / 2.4)) - vec3<f32>(0.055);
	return select(hi, lo, c <= vec3<f32>(0.0031308));
}

fn ssr_linear_z(d: f32) -> f32 {
	// PerspectiveProjection(near=1.0, far=6000.0) in [0, 1] NDC depth.
	return 6000.0 / max(6000.0 - d * 5999.0, 0.001);
}

// 16-tap smooth anisotropic GGX kernel so wet stone pavement blurs & stretches reflections
// vertically with zero stipple noise while puddles stay crisper.
fn sample_ssr_aniso(uv: vec2<f32>, rough: f32, hit_t: f32, jitter: f32) -> vec3<f32> {
	let dist_f = clamp(0.35 + hit_t * 0.025, 0.35, 1.65);
	let rx = min(rough * dist_f * 0.068, 0.015);
	let ry = min(rough * dist_f * 0.25, 0.052);
	let lo = vec2<f32>(0.002, 0.002);
	let hi = vec2<f32>(0.998, 0.998);
	let base_ang = jitter * 1.5707963;

	var acc = vec3<f32>(0.0, 0.0, 0.0);
	var wsum: f32 = 0.0;
	for (var i: i32 = 0; i < 16; i = i + 1) {
		let fi = f32(i);
		let r = sqrt((fi + 0.5) / 16.0);
		let theta = fi * 2.3999632 + base_ang;
		let offset = vec2<f32>(cos(theta) * r * rx, sin(theta) * r * ry);
		let suv = clamp(uv + offset, lo, hi);
		let w = 1.20 - 0.65 * r;
		let c = textureSampleLevel(ssr_scene_tex, ssr_linear_samp, suv, 0.0).rgb;
		let luma = dot(c, vec3<f32>(0.2126, 0.7152, 0.0722));
		let hdr_c = c * (1.0 + smoothstep(0.60, 1.12, luma) * 1.25);
		acc = acc + hdr_c * w;
		wsum = wsum + w;
	}
	return acc / max(wsum, 0.001);
}

@fragment
fn fs_wet_ssr_coat(in: WetVertexOut) -> @location(0) vec4<f32> {
	let geom_n = normalize(in.world_normal);
	if (geom_n.y < 0.92) {
		discard;
	}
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

	let dw = eval_drenched_wet(in.world_pos, geom_n, mapped_n, vec3<f32>(0.5), mat_rough, mat_metal, dist);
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
	var step_len: f32 = 0.28;
	var prev_t: f32 = 0.05;
	var t: f32 = step_len * (0.55 + 0.45 * ign);

	var hit = false;
	var hit_uv = vec2<f32>(0.5, 0.5);
	var hit_t: f32 = 40.0;
	var last_in_uv = vec2<f32>(0.5, 0.2);
	var had_in_uv = false;

	for (var i: i32 = 0; i < 36; i = i + 1) {
		if (t > 440.0) {
			break;
		}
		let spos = ray_orig + refl * t;
		let clip = camera.view_proj * vec4<f32>(spos, 1.0);
		if (clip.w <= 1.02) {
			break;
		}
		let ndc = clip.xyz / clip.w;
		let suv = vec2<f32>(ndc.x * 0.5 + 0.5, 0.5 - ndc.y * 0.5);
		if (suv.x < 0.0 || suv.x > 1.0 || suv.y < 0.0 || suv.y > 1.0) {
			break;
		}
		last_in_uv = suv;
		had_in_uv = true;

		let sd = textureSampleLevel(ssr_depth_tex, ssr_point_samp, suv, 0);
		if (sd < 0.9999 && ndc.z >= sd) {
			let scene_z = ssr_linear_z(sd);
			let diff = clip.w - scene_z;
			let tol = max(7.5, step_len * 2.8);
			if (diff >= -0.20 && diff <= tol) {
				var lo = prev_t;
				var hi = t;
				var best_uv = suv;
				var best_t = t;
				for (var b: i32 = 0; b < 5; b = b + 1) {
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
		step_len = step_len * 1.125;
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
		let ex = smoothstep(0.0, 0.03, hit_uv.x) * (1.0 - smoothstep(0.97, 1.0, hit_uv.x));
		let ey = smoothstep(0.0, 0.06, hit_uv.y) * (1.0 - smoothstep(0.96, 1.0, hit_uv.y));
		let edge_w = ex * ey;
		refl_col = mix(sky_srgb * 0.35, ssr_col, edge_w);
	} else if (had_in_uv) {
		let ex = smoothstep(0.0, 0.05, last_in_uv.x) * (1.0 - smoothstep(0.95, 1.0, last_in_uv.x));
		let ey = smoothstep(0.0, 0.08, last_in_uv.y) * (1.0 - smoothstep(0.94, 1.0, last_in_uv.y));
		let far_col = sample_ssr_aniso(last_in_uv, dw.roughness, 95.0, ign);
		refl_col = mix(sky_srgb * 0.65, far_col, ex * ey);
	}

	let dist_atten = 1.0 - smoothstep(220.0, 340.0, dist);
	let ndotv = clamp(dot(wet_n, view_dir), 0.001, 1.0);
	let omv = 1.0 - ndotv;
	let omv4 = omv * omv * omv * omv;
	// Thin dielectric water-film Fresnel: keeps granite stone paver texture visible in foreground
	// while bright blurred lantern/lamp/window reflections gleam on top, rising to glossy sheen in distance.
	let refl_luma = dot(refl_col, vec3<f32>(0.2126, 0.7152, 0.0722));
	let bright_lift = smoothstep(0.42, 1.20, refl_luma) * 0.28;
	let base_fres = mix(0.072, 0.58, omv4) * mix(0.58, 0.96, dw.puddle);
	let coat_fres = (base_fres + bright_lift * mix(0.60, 1.0, dw.puddle)) * dw.damp * dist_atten;
	return vec4<f32>(min(refl_col, vec3<f32>(1.40, 1.40, 1.40)), clamp(coat_fres, 0.0, 0.76));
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
	mesh         *render3d.GPUMesh
	texGroup     *gpu.BindGroup
	draw         *render3d.PBRDrawBuffer
	world        math3d.Mat4
	worldMin     math3d.Vec3
	worldMax     math3d.Vec3
	center       math3d.Vec3
	radius       float32
	diagSize     float32
	triCount     int
	castShadow   bool
	isFoliage    bool
	isEmissive   bool
	isLantern    bool
	isTower      bool
	isWetGround  bool
	skipSSRDepth bool
	doubleSide   bool
	blendKind    uint8
}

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

	camBuf       *render3d.CameraBuffer
	lights       *render3d.GPULightBuffer
	skyDome      *SkyDome
	csm          *render3d.CascadedShadowMap
	csmCfg       render3d.CSMConfig
	msaa         *render3d.MSAATarget
	post         *render3d.PostStack3D
	drawLayout   *gpu.BindGroupLayout
	texLayout    *gpu.BindGroupLayout
	pipe         *gpu.Pipeline
	pipeDouble   *gpu.Pipeline
	lanternPipe  *gpu.Pipeline
	alphaPipe    *gpu.Pipeline
	blendPipe    *gpu.Pipeline
	ssrDepthPipe *gpu.Pipeline
	wetCoatPipe  *gpu.Pipeline

	sampler        *render3d.GPUSampler
	whiteTex       *render3d.GPUTexture
	whiteLinearTex *render3d.GPUTexture
	flatNormTex    *render3d.GPUTexture
	whiteBG        *gpu.BindGroup

	ssrLayout      *gpu.BindGroupLayout
	ssrLinearSamp  *gpu.Sampler
	ssrPointSamp   *gpu.Sampler
	ssrSceneSnapRT *gpu.RenderTarget
	ssrDepthRT     *gpu.RenderTarget
	ssrBG          *gpu.BindGroup
	ssrW           uint32
	ssrH           uint32
	ssrDepthReady  bool
	lastSSRPos     math3d.Vec3
	lastSSRFwd     math3d.Vec3

	gpuTexs             []*render3d.GPUTexture
	pairBGs             map[texPairKey]*gpu.BindGroup
	meshes              [][]uploadedPrimitive
	drawables           []gpuDrawable
	shadowGrid          *render3d.StaticShadowGrid
	occ                 *render3d.OcclusionBuffer
	occluders           []occluderCell
	visOcc              []render3d.Occluder
	stackSys            *stackLightSystem
	streetSys           *streetLightSystem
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
	startTime    time.Time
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
		KeepDepth:   true,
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

	r.stackSys, err = NewStackLightSystem(cx, dev)
	if err != nil {
		return fmt.Errorf("stack light system: %w", err)
	}
	r.streetSys, err = NewStreetLightSystem(cx, dev)
	if err != nil {
		return fmt.Errorf("street light system: %w", err)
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
	r.lanternPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.lantern_pbr",
		Layouts:       layouts,
		Vertex:        gpu.ShaderStage{Module: lanternMod, EntryPoint: "vs_main"},
		Fragment:      gpu.ShaderStage{Module: lanternMod, EntryPoint: "fs_lantern"},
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
		return fmt.Errorf("create lantern pipeline: %w", err)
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

	ssrDepthMod, err := gpu.CompileWGSL(streetSSRDepthWGSL)
	if err != nil {
		return fmt.Errorf("compile ssr depth wgsl: %w", err)
	}
	r.ssrDepthPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.ssr_depth",
		Layouts:       []*gpu.BindGroupLayout{r.camBuf.Layout(), r.lights.Layout(), r.drawLayout},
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

	wetCoatMod, err := gpu.CompileWGSL(streetWetSSRShaderWGSL)
	if err != nil {
		return fmt.Errorf("compile wet coat wgsl: %w", err)
	}
	r.wetCoatPipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:         "street.wet_ssr_coat",
		Layouts:       []*gpu.BindGroupLayout{r.camBuf.Layout(), r.ssrLayout, r.drawLayout, r.texLayout},
		Vertex:        gpu.ShaderStage{Module: wetCoatMod, EntryPoint: "vs_wet_coat"},
		Fragment:      gpu.ShaderStage{Module: wetCoatMod, EntryPoint: "fs_wet_ssr_coat"},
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
		return fmt.Errorf("create wet coat pipeline: %w", err)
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
	r.stackLights = nil
	r.stackLightsReady = false
	r.streetLightsReady = false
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
				key := texPairKey{base: mat.BaseTexIdx, em: mat.EmissiveTexIdx, norm: mat.NormalTexIdx, mr: mat.MRTexIdx}
				if key.base >= 0 || key.em >= 0 || key.norm >= 0 || key.mr >= 0 {
					if bg, ok := r.pairBGs[key]; ok {
						tg = bg
					} else {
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
						if bg, err := r.dev.CreateBindGroupDesc(r.cx, gpu.BindGroupDesc{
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
			isEmissive := false
			isLantern := false
			isWetGround := false
			skipSSRDepth := false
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
				isLantern = blendKind == blendOpaque && (strings.Contains(nameLower, "lantern") || strings.Contains(nameLower, "chochin"))
				isEmissive = sm.PBR.Emissive.LenSq() > 0.01 || sm.EmissiveTexIdx >= 0 || isLantern ||
					strings.Contains(nameLower, "shop3d") || strings.Contains(nameLower, "lamp")
				if blendKind == blendOpaque && !strings.Contains(nameLower, "grass") && !strings.Contains(nameLower, "lawn") {
					for _, kw := range []string{"promenade_paver", "road", "lane", "asphalt", "sidewalk", "plaza", "lot_pad"} {
						if strings.Contains(nameLower, kw) {
							isWetGround = true
							skipSSRDepth = true
							break
						}
					}
				}
			}
			db, err := render3d.NewPBRDrawBuffer(r.cx, r.dev, r.drawLayout, render3d.NewPBRDrawUniform(inst.World, mat), true)
			if err != nil {
				fmt.Printf("NewPBRDrawBuffer %d err: %v\n", r.nextDrawable, err)
				continue
			}
			if up.materialID >= 0 && up.materialID < len(r.scene.Materials) {
				matName := r.scene.Materials[up.materialID].Name
				if isStackGroupedLight(matName) {
					em, _ := stackCircuitColor(matName, mat.Emissive)
					if matName == "Stack_Ceiling_Slab" {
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
			isTower := r.nextDrawable >= r.scene.TowerInstStart
			r.drawables = append(r.drawables, gpuDrawable{
				mesh:         up.mesh,
				texGroup:     up.texGroup,
				draw:         db,
				world:        inst.World,
				worldMin:     wmin,
				worldMax:     wmax,
				center:       center,
				radius:       diag * 0.5,
				diagSize:     diag,
				triCount:     up.triCount,
				castShadow:   castShadow,
				isFoliage:    isFoliage,
				isEmissive:   isEmissive,
				isLantern:    isLantern,
				isTower:      isTower,
				isWetGround:  isWetGround,
				skipSSRDepth: skipSSRDepth && !isTower,
				doubleSide:   doubleSide,
				blendKind:    blendKind,
			})
		}
		r.nextDrawable++
		ops++
	}

	total := len(r.scene.Images) + len(r.scene.Meshes) + len(r.scene.Instances)
	cur := r.nextTex + r.nextMesh + r.nextDrawable
	if total == 0 || cur >= total {
		r.uploadDone = true
		if r.stackSys != nil {
			r.stackSys.BuildFromScene(r.scene)
		}
		if r.streetSys != nil {
			r.streetSys.BuildFromScene(r.scene)
		}
		r.buildMergedShadowCells(64.0)
		occTris := r.buildOccluders(64.0)
		fmt.Printf("Upload done: %d drawables, %d merged shadow cells, %d occluder cells (%d tris), Stack %d 3D lights, Street %d 3D lights (lamps:%d lanterns:%d windows:%d shops:%d signs:%d)\n",
			len(r.drawables), r.shadowGrid.CellCount(), len(r.occluders), occTris, r.stackSys.ClusterCount(), r.streetSys.TotalCount(),
			r.streetSys.counts[streetKindLamp], r.streetSys.counts[streetKindLantern], r.streetSys.counts[streetKindWindow], r.streetSys.counts[streetKindShop], r.streetSys.counts[streetKindSign])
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
func (r *Renderer) Draw(frame *gpu.Frame, cam scene3d.Camera, hour float64, exposure float32, fogEnabled, shadowsEnabled, postFXEnabled, rainEnabled bool) {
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
	r.skyDome.Update(r.dev, atmo, cam, aspect, r.fogNear, r.fogFar, exposure, fogEnabled, rainAmount, rainTime)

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
			} else {
				emScale := float32(intensity) / nightGlow
				if emScale > 3.5 {
					emScale = 3.5
				}
				mat.Emissive = sl.baseEmissive.Scale(emScale)
			}
			sl.draw.Write(r.dev, render3d.NewPBRDrawUniform(sl.world, mat))
		}
		if r.stackSys != nil {
			r.stackSys.Update(r.dev, hour, atmo)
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

	// Frustum + Hi-Z visibility classification up front so both SSR depth and main MSAA pass share exact lists.
	var opaqueList []int
	var doubleList []int
	var lanternList []int
	var alphaList []int
	var additiveList []int
	var wetGroundList []int

	if r.uploadDone && len(r.drawables) > 0 {
		frustum := cam.Frustum()
		viewProj := cam.ViewProj()
		eye := cam.Pos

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

		occCulled := 0
		occCulledTris := 0
		for i := range r.drawables {
			d := &r.drawables[i]
			if !aabbInFrustum(frustum, d.worldMin, d.worldMax) {
				continue
			}
			if d.isFoliage && !d.isTower {
				if d.center.Sub(eye).LenSq() > 140.0*140.0 {
					continue
				}
			} else if !d.isTower && !d.isEmissive && d.radius < 2.8 && !render3d.VisibleByScreenRatio(d.center, d.radius, eye, 0.008, 75.0) {
				continue
			} else if d.isTower && d.radius < 1.2 && !render3d.VisibleByScreenRatio(d.center, d.radius, eye, 0.0016, 120.0) {
				continue
			}
			if occActive && !r.occ.TestAABB(math3d.AABB{Min: d.worldMin, Max: d.worldMax}, viewProj) {
				occCulled++
				occCulledTris += d.triCount
				continue
			}
			if d.isWetGround && !d.isTower {
				wetGroundList = append(wetGroundList, i)
			}
			switch d.blendKind {
			case blendAlpha:
				alphaList = append(alphaList, i)
				continue
			case blendAdditive:
				additiveList = append(additiveList, i)
				continue
			}
			if d.isLantern {
				lanternList = append(lanternList, i)
				continue
			}
			if d.doubleSide {
				doubleList = append(doubleList, i)
				continue
			}
			opaqueList = append(opaqueList, i)
		}
		r.lastOccCulled = occCulled
		r.lastOccCulledTris = occCulledTris
		r.lastOccMs = float64(time.Since(tOcc0).Microseconds()) / 1000.0
	}

	ssrActive := false
	if rainEnabled && r.uploadDone && len(wetGroundList) > 0 && r.msaa.ResolveTexture() != nil && w > 0 && h > 0 {
		if r.ensureSSRTargets(uint32(w), uint32(h)) {
			ssrActive = true
			view := cam.ViewMatrix()
			camFwd := math3d.Vec3{X: -view[2], Y: -view[6], Z: -view[10]}.Norm()
			camMoved := !r.ssrDepthReady ||
				cam.Pos.Sub(r.lastSSRPos).LenSq() > 0.01 ||
				camFwd.Sub(r.lastSSRFwd).LenSq() > 1e-5
			if camMoved && r.ssrDepthPipe != nil && r.ssrDepthPipe.Valid() {
				dp := frame.BeginRenderPass(gpu.RenderPassDesc{
					Label: "street.ssr_depth_pass",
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
					r.lights.Bind(dp)
					for _, list := range [][]int{opaqueList, doubleList, lanternList} {
						for _, idx := range list {
							d := &r.drawables[idx]
							if d.skipSSRDepth {
								continue
							}
							dp.SetBindGroup(render3d.PBRDrawGroup, d.draw.BindGroup())
							d.mesh.Draw(dp)
						}
					}
					dp.End()
					r.ssrDepthReady = true
					r.lastSSRPos = cam.Pos
					r.lastSSRFwd = camFwd
				}
			}
		}
	}

	// Render main 3D scene into hardware 4x MSAA HDR target.
	// When ssrActive is true, Pass 1 keeps MSAA Color + Depth and resolves a clean scene snapshot into r.ssrSceneSnapRT.Color.
	msaaDesc, err := r.msaa.RenderPassDesc(r.skyColor, 1.0)
	if err != nil {
		return
	}
	if ssrActive {
		msaaDesc.ColorAttachments[0].StoreOp = gpu.StoreStore
		msaaDesc.ColorAttachments[0].ResolveTarget = r.ssrSceneSnapRT.Color
	}
	pass := frame.BeginRenderPass(msaaDesc)
	if pass == nil {
		return
	}

	r.skyDome.Draw(pass)

	if r.uploadDone && len(r.drawables) > 0 {
		drawn := 0
		mainTris := 0
		if len(opaqueList) > 0 {
			pass.SetPipeline(r.pipe)
			pass.SetBindGroup(render3d.CameraGroup, r.camBuf.BindGroup())
			r.lights.Bind(pass)
			for _, idx := range opaqueList {
				d := &r.drawables[idx]
				pass.SetBindGroup(render3d.PBRDrawGroup, d.draw.BindGroup())
				pass.SetBindGroup(baseColorGroup, d.texGroup)
				d.mesh.Draw(pass)
				drawn++
				mainTris += d.triCount
			}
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
		if len(lanternList) > 0 && r.lanternPipe != nil && r.lanternPipe.Valid() {
			pass.SetPipeline(r.lanternPipe)
			pass.SetBindGroup(render3d.CameraGroup, r.camBuf.BindGroup())
			r.lights.Bind(pass)
			for _, idx := range lanternList {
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
	}

	if rainEnabled && !ssrActive {
		r.skyDome.DrawRain(pass)
	}

	pass.End()

	// Pass 2 (Rain only): composite real 3D Screen-Space Reflections onto wet pavers/roads + rain streaks,
	// depth-tested against the exact 4x MSAA scene depth buffer and hardware-resolved into r.msaa.OutputTexture().
	if ssrActive && r.wetCoatPipe != nil && r.wetCoatPipe.Valid() && r.ssrBG != nil {
		coatPass := frame.BeginRenderPass(gpu.RenderPassDesc{
			Label: "street.wet_ssr_coat_pass",
			ColorAttachments: []gpu.ColorAttachment{{
				Texture:       r.msaa.ColorTexture(),
				ResolveTarget: r.msaa.OutputTexture(),
				LoadOp:        gpu.LoadLoad,
				StoreOp:       gpu.StoreDiscard,
			}},
			DepthStencil: &gpu.DepthStencilAttachment{
				Texture:      r.msaa.DepthTexture(),
				DepthLoadOp:  gpu.LoadLoad,
				DepthStoreOp: gpu.StoreDiscard,
			},
		})
		if coatPass != nil {
			coatPass.SetPipeline(r.wetCoatPipe)
			coatPass.SetBindGroup(render3d.CameraGroup, r.camBuf.BindGroup())
			coatPass.SetBindGroup(render3d.LightGroup, r.ssrBG)
			for _, idx := range wetGroundList {
				d := &r.drawables[idx]
				coatPass.SetBindGroup(render3d.PBRDrawGroup, d.draw.BindGroup())
				coatPass.SetBindGroup(baseColorGroup, d.texGroup)
				d.mesh.Draw(coatPass)
			}
			r.skyDome.DrawRain(coatPass)
			coatPass.End()
		}
	}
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

func (r *Renderer) ensureSSRTargets(w, h uint32) bool {
	if r.dev == nil || r.ssrLayout == nil || w == 0 || h == 0 {
		return false
	}
	if r.ssrW == w && r.ssrH == h && r.ssrSceneSnapRT != nil && r.ssrSceneSnapRT.Valid() && r.ssrDepthRT != nil && r.ssrDepthRT.Valid() && r.ssrBG != nil {
		return true
	}
	dw := max(w/2, 1)
	dh := max(h/2, 1)

	snapRT, err := r.dev.CreateRenderTarget(r.cx, gpu.RenderTargetDesc{
		Label:       "street.ssr_scene_snap",
		Width:       w,
		Height:      h,
		ColorFormat: r.msaa.ColorFormat(),
		SampleCount: 1,
		Retained:    true,
	})
	if err != nil {
		fmt.Printf("ensureSSRTargets snapRT err: %v\n", err)
		return false
	}
	depthRT, err := r.dev.CreateRenderTarget(r.cx, gpu.RenderTargetDesc{
		Label:       "street.ssr_depth_half",
		Width:       dw,
		Height:      dh,
		DepthFormat: gpu.FormatDepth32Float,
		SampleCount: 1,
		Retained:    true,
	})
	if err != nil {
		_ = snapRT.Close()
		fmt.Printf("ensureSSRTargets depthRT err: %v\n", err)
		return false
	}
	bg, err := r.dev.CreateBindGroupDesc(r.cx, gpu.BindGroupDesc{
		Label:  "street.ssr_bg",
		Layout: r.ssrLayout,
		Entries: []gpu.BindGroupEntry{
			{Binding: 0, Texture: snapRT.Color},
			{Binding: 1, Texture: depthRT.Depth},
			{Binding: 2, Sampler: r.ssrLinearSamp},
			{Binding: 3, Sampler: r.ssrPointSamp},
		},
	})
	if err != nil {
		_ = snapRT.Close()
		_ = depthRT.Close()
		fmt.Printf("ensureSSRTargets bindgroup err: %v\n", err)
		return false
	}
	if r.ssrSceneSnapRT != nil {
		_ = r.ssrSceneSnapRT.Close()
	}
	if r.ssrDepthRT != nil {
		_ = r.ssrDepthRT.Close()
	}
	r.ssrSceneSnapRT = snapRT
	r.ssrDepthRT = depthRT
	r.ssrBG = bg
	r.ssrW = w
	r.ssrH = h
	r.ssrDepthReady = false
	return true
}
