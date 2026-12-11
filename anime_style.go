package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"strings"

	"github.com/nsgo-dev/game/pkg/render3d"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/gpu"
)

// Anime dual-track material classes packed into StaticPaletteSlot.CustomTag = wetFlag + float32(kind)*8.0
// for non-window pipelines (windowParallaxMode keeps CustomTag 0..5 on StaticPipeCustom2).
const (
	animeKindGouacheArch    = 0 // Hand-painted poster-color / gouache buildings, concrete, wood, towers
	animeKindGouacheGround  = 1 // Gouache roads, sidewalks, granite promenade, plazas
	animeKindGouacheFoliage = 2 // Poster-color clustered foliage, hedges, trees, flowers
	animeKindCelSubject     = 3 // 80s cel-painted foreground vehicles, vending machines, signs, street props (12fps line boil)
	animeKindLuminous       = 4 // Glowing lanterns, lamps, neon & light fixtures (suppresses ink lines, emits film halation)
)

const animePostUniformSize = 48 // 3 * vec4<f32>

// classifyAnimeMaterialKind assigns each scene material to either the static Gouache Background track
// or the dynamic 80s Cel-Paint track (or luminous no-ink emitter).
func classifyAnimeMaterialKind(matName string, isTower, isWetGround bool) int {
	nl := strings.ToLower(matName)

	// Luminous fixtures, lanterns, lamps, neon signage: suppress ink lines across glowing cores.
	if _, isEm := classifyEmissiveMaterial(matName); isEm {
		return animeKindLuminous
	}
	for _, kw := range []string{"lantern", "chochin", "warm_lamp", "neon", "bulb", "halo", "glow", "light_strip", "headlight", "taillight"} {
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

	// Foreground street props, vehicles, signs, awnings, noren curtains: 80s Cel-Paint with 12fps line boil!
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

// animeSurfaceHelpersWGSL provides dual-track 1980s Japanese animation surface shading:
//   1. Gouache / Poster-Color Background Art (buildings, towers, streets, trees):
//      diagonal flat-brush bristle streaks, vertical concrete rain-wash stains, paper grain,
//      feathered brushwork shadow terminators, and luminous ultramarine/violet shadow shifts.
//   2. 1980s Cel-Paint Foreground Subjects (vehicles, street props, shop signs):
//      razor-sharp derivative-AA 3-band cel shading, crisp specular band, and binary backlight rim.
const animeSurfaceHelpersWGSL = `
fn anime_unpack_wet_flag(raw_tag: f32) -> f32 {
	let kind = floor(raw_tag * 0.125 + 0.001);
	return clamp(raw_tag - kind * 8.0, 0.0, 1.0);
}

fn anime_unpack_kind(raw_tag: f32) -> i32 {
	return clamp(i32(floor(raw_tag * 0.125 + 0.001)), 0, 4);
}

fn anime_hash21(p: vec2<f32>) -> f32 {
	var p3 = fract(vec3<f32>(p.x, p.y, p.x) * 0.1031);
	p3 = p3 + dot(p3, vec3<f32>(p3.y + 33.33, p3.z + 33.33, p3.x + 33.33));
	return fract((p3.x + p3.y) * p3.z);
}

fn anime_vnoise(p: vec2<f32>) -> f32 {
	let i = floor(p);
	let f = fract(p);
	let u = f * f * (3.0 - 2.0 * f);
	let a = anime_hash21(i);
	let b = anime_hash21(i + vec2<f32>(1.0, 0.0));
	let c = anime_hash21(i + vec2<f32>(0.0, 1.0));
	let d = anime_hash21(i + vec2<f32>(1.0, 1.0));
	return mix(mix(a, b, u.x), mix(c, d, u.x), u.y);
}

fn anime_fbm3(p_in: vec2<f32>) -> f32 {
	var v = 0.0;
	var p = p_in;
	var a = 0.52;
	for (var i: i32 = 0; i < 3; i = i + 1) {
		v = v + anime_vnoise(p) * a;
		p = p * 2.07 + vec2<f32>(13.7, 7.9);
		a = a * 0.5;
	}
	return v;
}

// Triplanar 2D world coordinates so brush strokes never stretch even on box-mapped GLB meshes.
fn anime_world_uv(world_pos: vec3<f32>, geom_n: vec3<f32>) -> vec2<f32> {
	let an = abs(geom_n);
	if (an.y >= an.x && an.y >= an.z) {
		return world_pos.xz;
	}
	if (an.x >= an.z) {
		return vec2<f32>(world_pos.z, world_pos.y);
	}
	return world_pos.xy;
}

// Poster-color pigment curve: enriches midtone saturation & lifts muddy darks so colors read like opaque gouache.
fn anime_gouache_pigment(c_in: vec3<f32>, sat_boost: f32) -> vec3<f32> {
	let luma = dot(c_in, vec3<f32>(0.2126, 0.7152, 0.0722));
	let sat = mix(vec3<f32>(luma, luma, luma), c_in, sat_boost);
	// Opaque gouache titanium-white chalkiness in darks prevents dead CG black-crush.
	return clamp(sat * 0.94 + vec3<f32>(0.012, 0.013, 0.020), vec3<f32>(0.0), vec3<f32>(1.2));
}

// Iconic 80s anime glass reflection: twin parallel diagonal white/sky highlight bands (one wide + one thin).
fn anime_glass_bands(x: f32, fw: f32) -> f32 {
	let f = fract(x);
	let w = clamp(fw * 1.2, 0.006, 0.08);
	let b1 = smoothstep(0.18 - w, 0.18 + w, f) * (1.0 - smoothstep(0.40 - w, 0.40 + w, f));
	let b2 = smoothstep(0.49 - w, 0.49 + w, f) * (1.0 - smoothstep(0.56 - w, 0.56 + w, f));
	return max(b1, b2);
}

// Quantizes continuous 3D point/room light pools into 2-3 painted airbrush + gouache bands.
fn anime_posterize_light_pool(local_lit: vec3<f32>, brush_jitter: f32) -> vec3<f32> {
	let lum = max(local_lit.r, max(local_lit.g, local_lit.b));
	if (lum <= 0.0005) {
		return vec3<f32>(0.0, 0.0, 0.0);
	}
	let hue = local_lit / lum;
	let j = lum * (1.0 + (brush_jitter - 0.5) * 0.18);
	let b1 = smoothstep(0.025, 0.075, j) * 0.16;
	let b2 = smoothstep(0.14, 0.24, j) * 0.34;
	let b3 = smoothstep(0.42, 0.62, j) * 0.58;
	let soft_carry = lum * 0.32;
	return hue * (b1 + b2 + b3 + soft_carry);
}

// Layered 80s background-art aerial perspective haze (cerulean by day, rose-violet at dusk, deep cobalt at night).
fn anime_apply_aerial_haze(lit: vec3<f32>, dist: f32, view_dir: vec3<f32>) -> vec3<f32> {
	if (atmo.params.w <= 0.5) {
		return lit;
	}
	let night_t = clamp(atmo.fog_color.w / 1.25, 0.0, 1.0);
	let afterglow = clamp(atmo.sky_sun_dir.w, 0.0, 1.0);
	let raw_t = clamp((dist - 75.0) / max(atmo.params.y * 0.58 - 75.0, 120.0), 0.0, 0.84);
	// Slight stepped layering in far haze mimics painted background planes.
	let layered_t = mix(raw_t, floor(raw_t * 6.0 + 0.35) / 6.0, 0.14);

	let ray = -view_dir;
	let sun_d = normalize(atmo.sky_sun_dir.xyz);
	let scatter = pow(max(dot(ray, sun_d), 0.0), 3.2) * 0.62 * atmo.glow_color.w;

	let day_haze = mix(atmo.fog_color.rgb, vec3<f32>(0.22, 0.50, 0.92), 0.58 * (1.0 - night_t));
	let dusk_haze = mix(day_haze, atmo.rose_color.rgb * 0.78 + vec3<f32>(0.10, 0.07, 0.24), clamp(afterglow * 0.62, 0.0, 0.65));
	let night_haze = mix(dusk_haze, vec3<f32>(0.024, 0.046, 0.145) + atmo.fog_color.rgb * 0.35, night_t * 0.78);
	let haze_col = night_haze + atmo.glow_color.rgb * scatter;

	// Preserve warm distant window lights & neon even through atmospheric cobalt haze!
	let lit_peak = max(lit.r, max(lit.g, lit.b));
	let keep_em = smoothstep(0.45, 1.15, lit_peak) * night_t * 0.55;
	return mix(lit, haze_col, layered_t * (1.0 - keep_em));
}

// Softer anime tonemap: preserves saturated poster-color blues/reds/yellows instead of ACES gray-desaturation.
fn anime_tonemap_srgb(hdr_in: vec3<f32>) -> vec3<f32> {
	let x = max(hdr_in, vec3<f32>(0.0, 0.0, 0.0));
	// Gentle shoulder rolloff starting above 0.72 so sunlit gouache flats stay vivid and colorful.
	let mapped = (x * (1.0 + x * 0.18)) / (1.0 + x * 0.88);
	return linear_to_srgb(clamp(mapped, vec3<f32>(0.0), vec3<f32>(1.0)));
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
	let kind = anime_unpack_kind(raw_tag);
	let is_cel = (kind == 3);
	let is_foliage = (kind == 2);
	let is_ground = (kind == 1);
	let is_luminous = (kind == 4);

	let night_t = clamp(atmo.fog_color.w / 1.25, 0.0, 1.0);
	let afterglow = clamp(atmo.sky_sun_dir.w, 0.0, 1.0);
	let detail_fade = 1.0 - smoothstep(42.0, 155.0, dist);

	let wuv = anime_world_uv(world_pos, geom_n);
	// Diagonal 42-degree flat-brush gouache bristle strokes (anisotropic: fine across bristles, long along stroke).
	let rot_uv = vec2<f32>(wuv.x * 0.74 + wuv.y * 0.67, -wuv.x * 0.67 + wuv.y * 0.74);
	let brush_str = anime_vnoise(vec2<f32>(rot_uv.x * 5.8, rot_uv.y * 0.72));
	let brush_med = anime_fbm3(wuv * 0.42);
	let paper_tooth = anime_vnoise(wuv * 11.5) - 0.5;

	var albedo = anime_gouache_pigment(raw_base, select(1.24, 1.32, is_cel));

	// Craft 1: Hand-painted Gouache Background surface brushwork (disabled on sleek cel objects).
	if (!is_cel && !is_luminous) {
		if (is_ground) {
			// Street & plaza gouache: large warm-dry vs cool-damp painted color washes + subtle aggregate tooth.
			let big_wash = anime_fbm3(world_pos.xz * 0.085 + vec2<f32>(3.1, 7.4));
			let damp_tint = albedo * vec3<f32>(0.74, 0.74, 0.90);
			let sun_warm_wash = albedo * vec3<f32>(1.10, 1.04, 0.94) + vec3<f32>(0.018, 0.010, 0.0);
			albedo = mix(albedo, damp_tint, smoothstep(0.47, 0.70, big_wash) * 0.52);
			albedo = mix(albedo, sun_warm_wash, (1.0 - smoothstep(0.28, 0.50, big_wash)) * 0.42 * (1.0 - damp * 0.6));
			albedo = albedo * (1.0 + ((brush_str - 0.5) * 0.08 + paper_tooth * 0.045) * detail_fade);
		} else if (is_foliage) {
			// Poster-color foliage dabs: discrete painted leaf clusters with cyan-emerald shadow shift & yellow-lime sun dabs.
			let leaf_dab = anime_fbm3(wuv * 1.65 + vec2<f32>(world_pos.y * 0.7, 2.3));
			let dab_hi = smoothstep(0.52, 0.60, leaf_dab);
			let dab_lo = 1.0 - smoothstep(0.36, 0.45, leaf_dab);
			albedo = mix(albedo, albedo * vec3<f32>(1.22, 1.26, 0.82) + vec3<f32>(0.02, 0.035, 0.0), dab_hi * 0.55);
			albedo = mix(albedo, albedo * vec3<f32>(0.55, 0.72, 0.88), dab_lo * 0.50);
		} else {
			// Architecture / concrete / towers: vertical rain-drip staining + diagonal gouache flat-brush streaks.
			let is_vert = step(abs(geom_n.y), 0.55);
			let rain_drip = anime_vnoise(vec2<f32>(wuv.x * 1.45, world_pos.y * 0.24) + vec2<f32>(4.2, 1.7));
			let stain_mask = smoothstep(0.54, 0.76, rain_drip) * is_vert * detail_fade;
			albedo = mix(albedo, albedo * vec3<f32>(0.78, 0.77, 0.90), stain_mask * 0.34);
			let stroke = ((brush_str - 0.5) * 0.11 + (brush_med - 0.5) * 0.08 + paper_tooth * 0.04) * detail_fade;
			albedo = albedo * (1.0 + stroke);
		}
	}

	if (damp > 0.01) {
		// Rain-darkened gouache shifts cooler indigo-slate rather than muddy grey.
		albedo = mix(albedo, albedo * vec3<f32>(0.64, 0.68, 0.84), damp * 0.52);
	}

	// Key directional sun/moon light vector from shared AtmosphereUniform.
	let to_key = normalize(atmo.sun_dir.xyz);
	let key_col = atmo.sun_color.rgb;
	let key_int = clamp(max(key_col.r, max(key_col.g, key_col.b)) * 1.35, 0.35, 1.85);

	let ndl_raw = dot(geom_n, to_key);
	let hemi = clamp(geom_n.y * 0.5 + 0.5, 0.0, 1.0);
	let occ = clamp(stack_occ, 0.15, 1.0);

	// 80s Anime Color Theory:
	// Shadows purposefully shift toward cool cobalt / ultramarine-violet; lit flats warm toward creamy sunlight!
	let day_shadow_tint = mix(
		vec3<f32>(0.36, 0.49, 0.86), // Crisp 80s daytime cerulean-cobalt shadow
		vec3<f32>(0.38, 0.31, 0.76), // Sunset violet-indigo shadow
		afterglow,
	);
	let night_shadow_tint = vec3<f32>(0.10, 0.17, 0.44);
	let shadow_tint = mix(day_shadow_tint, night_shadow_tint, night_t);

	let day_lit_tint = mix(
		vec3<f32>(1.10, 1.05, 0.95),
		vec3<f32>(1.24, 0.90, 0.68),
		afterglow * 0.82,
	);
	let night_lit_tint = vec3<f32>(0.24, 0.36, 0.76); // Rich 80s OVA cobalt-blue moonlight planes at night
	let lit_tint = mix(day_lit_tint, night_lit_tint, night_t);

	let sky_bounce = (atmo.hemi_sky.rgb * (0.30 + 0.55 * hemi) + vec3<f32>(0.020, 0.040, 0.105) * (1.0 - night_t * 0.35)) * occ;
	let shadow_rgb = albedo * (shadow_tint * (0.68 + 0.32 * hemi) * occ + sky_bounce * 0.38) +
		vec3<f32>(0.008, 0.016, 0.048) * (1.0 - eff_shadow) * (0.4 + 0.6 * night_t);
	let mid_rgb = mix(shadow_rgb, albedo * lit_tint, 0.46);
	let bright_rgb = albedo * (lit_tint * clamp(0.75 + key_int * 0.24, 0.55, 1.32) + key_col * 0.14 * (1.0 - night_t * 0.6));

	var surface_rgb = shadow_rgb;

	if (is_cel) {
		// Craft 2: 1980s Cel-Paint — hard-edged 3-band flat paint with 1px derivative antialiasing!
		let cel_signal = clamp(ndl_raw * 0.62 + 0.38, 0.0, 1.0) * mix(0.22, 1.0, eff_shadow) * occ;
		let fw = clamp(fw_hint * 1.15, 0.010, 0.075);
		let band1 = smoothstep(0.32 - fw, 0.32 + fw, cel_signal);
		let band2 = smoothstep(0.56 - fw, 0.56 + fw, cel_signal);
		surface_rgb = mix(shadow_rgb, mid_rgb, band1);
		surface_rgb = mix(surface_rgb, bright_rgb, band2);

		// Crisp Cel Specular Highlight Band (metallic/glossy car bodies & painted props)
		let half_v = normalize(to_key + view_dir);
		let ndh = max(dot(geom_n, half_v), 0.0);
		let spec_pow = mix(42.0, 14.0, mat_rough);
		let spec_val = pow(ndh, spec_pow) * eff_shadow * (1.0 - mat_rough * 0.55);
		let spec_band = smoothstep(0.46 - fw, 0.46 + fw, spec_val);
		let spec_col = mix(vec3<f32>(1.0, 0.98, 0.92), key_col * 0.6 + vec3<f32>(0.55), 0.35);
		surface_rgb = surface_rgb + spec_col * (spec_band * (0.34 + 0.30 * mat_metal));

		// Binary 80s Backlight Rim Highlight (逆光の縁光)
		let fres = 1.0 - clamp(dot(geom_n, view_dir), 0.0, 1.0);
		let backlit = clamp(-ndl_raw * 0.5 + 0.55, 0.0, 1.0);
		let rim_val = fres * fres * (0.55 + 0.45 * backlit) * (0.35 + 0.65 * eff_shadow);
		let rim_band = smoothstep(0.56 - fw, 0.56 + fw, rim_val);
		let rim_tint = mix(vec3<f32>(0.82, 0.90, 1.05), vec3<f32>(1.15, 0.78, 0.52), afterglow);
		surface_rgb = surface_rgb + rim_tint * (rim_band * 0.24);
	} else {
		// Gouache Background: brushwork-modulated 3-tone poster-color wash!
		let brush_edge = ((brush_str - 0.5) * 0.15 + (brush_med - 0.5) * 0.11) * detail_fade;
		let g_signal = clamp((ndl_raw * 0.58 + 0.42) * mix(0.24, 1.0, eff_shadow) * occ + brush_edge, 0.0, 1.0);
		let b1 = smoothstep(0.28, 0.40, g_signal);
		let b2 = smoothstep(0.52, 0.66, g_signal);
		surface_rgb = mix(shadow_rgb, mid_rgb, b1);
		surface_rgb = mix(surface_rgb, bright_rgb, b2);

		// Subtle painted highlight strip on architectural metal mullions / railings / wet stone
		if (mat_metal > 0.35 || mat_rough < 0.28) {
			let half_v = normalize(to_key + view_dir);
			let ndh = max(dot(geom_n, half_v), 0.0);
			let gloss_band = smoothstep(0.76, 0.83, ndh) * eff_shadow;
			surface_rgb = surface_rgb + mix(vec3<f32>(0.85, 0.92, 1.0), key_col, 0.4) * (gloss_band * 0.28);
		}
	}

	// Posterized 3D local night lights (Shotengai lanterns/lamps, Highrise rooms/arcade, The Stack 64 circuits)
	// Warm up interior/street light pools slightly toward 80s golden-apricot against the cobalt night!
	let warm_local = local_3d_lights * mix(vec3<f32>(1.0), vec3<f32>(1.14, 0.94, 0.74), night_t * 0.65);
	let warm_em = em_soft * mix(vec3<f32>(1.0), vec3<f32>(1.16, 0.92, 0.70), night_t * 0.55);
	let painted_local = anime_posterize_light_pool(warm_local, brush_str);
	var lit = surface_rgb + painted_local * 1.18 + warm_em * 1.24;

	lit = anime_apply_aerial_haze(lit, dist, view_dir);

	let exposed = lit * atmo.params.z;
	let srgb = anime_tonemap_srgb(exposed);
	// Preserve extra HDR energy above 1.05 so 80s amber-crimson Film Halation blooms glowing lamps & neon!
	let hdr_carry = min(max(exposed - vec3<f32>(1.05, 1.05, 1.05), vec3<f32>(0.0)) * 0.36, vec3<f32>(0.85));
	return vec4<f32>(srgb + hdr_carry, 1.0);
}
`

// animeGBufShaderWGSL renders a lightweight 1x full-resolution Normal + AnimeClass + Depth32Float buffer
// from the already-culled StaticMegaBatch draw lists:
//   - out.rgb = geometric world normal * 0.5 + 0.5 (smooth flat planes, crisp architectural creases)
//   - out.a   = material class:
//       0.00 = sky (cleared background, no ink lines)
//       0.22 = thin gouache ground / paving
//       0.32 = gouache foliage clusters
//       0.46 = standard gouache architecture (static hand-drawn colored-pencil wobble & brush-pressure gaps)
//       0.76 = 80s cel foreground subject (crisp dark cel ink + 12fps temporal line boil!)
//       0.94 = luminous core (suppresses ink lines across glowing lamps, lanterns & neon)
var animeGBufCommonWGSL = render3d.CameraWGSL + render3d.LightWGSL + render3d.DepthLayerWGSL + render3d.StaticPaletteWGSLAt(render3d.PBRDrawGroup, 0) + `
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

fn eval_anime_gbuf_class(entry: StaticPaletteEntry, em_sample: vec3<f32>, force_arch: bool) -> f32 {
	if (force_arch) {
		return 0.46;
	}
	let em = entry.emissive_cutoff.rgb * em_sample * atmo.fog_color.w;
	let em_lum = max(em.r, max(em.g, em.b));
	if (em_lum > 0.55) {
		return 0.94;
	}
	let kind = clamp(i32(floor(entry.pbr_params.w * 0.125 + 0.001)), 0, 4);
	if (kind == 4) {
		if (atmo.fog_color.w > 0.25) {
			return 0.94;
		}
		return 0.76;
	}
	if (kind == 3) {
		return 0.76;
	}
	if (kind == 2) {
		return 0.32;
	}
	if (kind == 1) {
		return 0.22;
	}
	return 0.46;
}
`

var animeGBufOpaqueWGSL = animeGBufCommonWGSL + `
@fragment
fn fs_anime_gbuf(in: GBufVertexOut, @builtin(front_facing) front_facing: bool) -> @location(0) vec4<f32> {
	let entry = static_palette_entry(in.mat_id);
	let em_s = textureSample(emissive_tex, base_samp, in.uv).rgb;
	let raw_n = normalize(in.world_normal);
	let n = select(-raw_n, raw_n, front_facing);
	let cls = eval_anime_gbuf_class(entry, em_s, false);
	return vec4<f32>(n * 0.5 + 0.5, cls);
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
	let em_s = textureSample(emissive_tex, base_samp, in.uv).rgb;
	let raw_n = normalize(in.world_normal);
	let n = select(-raw_n, raw_n, front_facing);
	let cls = eval_anime_gbuf_class(entry, em_s, false);
	return vec4<f32>(n * 0.5 + 0.5, cls);
}
`

var animeGBufWindowWGSL = animeGBufCommonWGSL + `
@fragment
fn fs_anime_gbuf_window(in: GBufVertexOut, @builtin(front_facing) front_facing: bool) -> @location(0) vec4<f32> {
	let entry = static_palette_entry(in.mat_id);
	let raw_n = normalize(in.world_normal);
	let n = select(-raw_n, raw_n, front_facing);
	let cls = eval_anime_gbuf_class(entry, vec3<f32>(0.0), true);
	return vec4<f32>(n * 0.5 + 0.5, cls);
}
`

const animeFullscreenVertexWGSL = `
struct AnimeFSOut {
	@builtin(position) clip: vec4<f32>,
	@location(0) uv: vec2<f32>,
}

@vertex
fn vs_anime_fs(@builtin(vertex_index) vid: u32) -> AnimeFSOut {
	let x = f32(i32(vid & 1u) * 4 - 1);
	let y = f32(i32(vid >> 1u) * 4 - 1);
	var out: AnimeFSOut;
	out.clip = vec4<f32>(x, y, 0.0, 1.0);
	out.uv = vec2<f32>(x * 0.5 + 0.5, 0.5 - y * 0.5);
	return out;
}
`

const animePostCommonWGSL = `
struct AnimePostUniform {
	// x = 1/width, y = 1/height, z = near_plane, w = far_plane
	screen: vec4<f32>,
	// x = time_sec, y = time_12fps, z = night_t, w = rain_amt
	timing: vec4<f32>,
	// rgb = srgb haze ink blend color, w = exposure
	haze: vec4<f32>,
}

fn anime_post_hash(p: vec2<f32>) -> f32 {
	var p3 = fract(vec3<f32>(p.x, p.y, p.x) * 0.1031);
	p3 = p3 + dot(p3, vec3<f32>(p3.y + 33.33, p3.z + 33.33, p3.x + 33.33));
	return fract((p3.x + p3.y) * p3.z);
}

fn anime_post_noise(p: vec2<f32>) -> f32 {
	let i = floor(p);
	let f = fract(p);
	let u = f * f * (3.0 - 2.0 * f);
	let a = anime_post_hash(i);
	let b = anime_post_hash(i + vec2<f32>(1.0, 0.0));
	let c = anime_post_hash(i + vec2<f32>(0.0, 1.0));
	let d = anime_post_hash(i + vec2<f32>(1.0, 1.0));
	return mix(mix(a, b, u.x), mix(c, d, u.x), u.y);
}
`

// animeInkPassWGSL draws screen-space hand-drawn outlines & colored-pencil background strokes:
//   - Linear inverse depth 1/z (planar-invariant, zero false contours on angled streets/facades!) + 3D normal creases
//   - Gouache background: static screen-space hand-drawn micro-bend (~0.65px), brush-pressure thick/thin & broken gaps,
//     and 55% local paint color tinting (colored-pencil look!)
//   - Cel subjects: crisp warm-sepia/charcoal cel ink with 12fps stepped temporal Line Boil!
//   - Far lines dissolve into atmospheric haze; bright glowing lamps/lanterns suppress black lines automatically.
var animeInkPassWGSL = animeFullscreenVertexWGSL + animePostCommonWGSL + `
@group(0) @binding(0) var<uniform> u: AnimePostUniform;
@group(0) @binding(1) var scene_tex: texture_2d<f32>;
@group(0) @binding(2) var gbuf_tex: texture_2d<f32>;
@group(0) @binding(3) var depth_tex: texture_depth_2d;
@group(0) @binding(4) var lin_samp: sampler;
@group(0) @binding(5) var pt_samp: sampler;

// Linear inverse view depth (1 / z_meters) for [0, 1] perspective depth buffer.
// Linear in screen space across any flat 3D polygon!
fn anime_inv_z(uv: vec2<f32>) -> f32 {
	let d = textureSampleLevel(depth_tex, pt_samp, uv, 0);
	let near_z = u.screen.z;
	let far_z = u.screen.w;
	// For standard [0, 1] perspective projection: d = far*(z - near) / (z*(far - near))
	// => 1/z = (far - d*(far - near)) / (near * far)
	return max((far_z - d * (far_z - near_z)) / (near_z * far_z), 1e-6);
}

@fragment
fn fs_anime_ink(in: AnimeFSOut) -> @location(0) vec4<f32> {
	let texel = u.screen.xy;
	let px = in.uv / max(texel, vec2<f32>(1e-5, 1e-5));
	let g0 = textureSampleLevel(gbuf_tex, pt_samp, in.uv, 0.0);
	let cls0 = g0.a;

	let is_sky = (cls0 < 0.05);
	let is_cel = (cls0 >= 0.62 && cls0 < 0.88);
	let is_lum = (cls0 >= 0.88);

	// 1. Static hand-drawn paper micro-bend on Gouache Background (~0.62px, fixed in time like a painted board)
	let bg_wx = anime_post_noise(px * 0.032 + vec2<f32>(11.3, 4.7)) - 0.5;
	let bg_wy = anime_post_noise(px * 0.032 + vec2<f32>(37.9, 19.1)) - 0.5;
	let static_wobble = vec2<f32>(bg_wx, bg_wy) * texel * 1.25 * select(1.0, 0.35, is_cel);

	// 2. 12fps Stepped Temporal Line-Boil ONLY on Cel Subjects (two/three-frame animation cel registration jitter)
	let t12 = u.timing.y * 12.0;
	let boil_seed = floor(t12 + 0.01) * 17.13;
	let bx = anime_post_noise(px * 0.055 + vec2<f32>(boil_seed, boil_seed * 0.73)) - 0.5;
	let by = anime_post_noise(px * 0.055 + vec2<f32>(boil_seed * 1.31 + 9.2, boil_seed)) - 0.5;
	let cel_boil = vec2<f32>(bx, by) * texel * 1.15 * select(0.0, 1.0, is_cel);

	let uv_min = texel * 0.5;
	let uv_max = vec2<f32>(1.0, 1.0) - uv_min;
	let uv = clamp(in.uv + static_wobble + cel_boil, uv_min, uv_max);

	let src = textureSampleLevel(scene_tex, lin_samp, uv, 0.0);
	let luma = dot(src.rgb, vec3<f32>(0.2126, 0.7152, 0.0722));
	let peak = max(src.r, max(src.g, src.b));

	// Extract HDR / bright light energy into alpha for downstream 80s Film Halation & Starburst pass.
	let hal_energy = clamp(smoothstep(0.76, 1.28, peak) * 0.85 + select(0.0, 0.45, is_lum && peak > 0.62), 0.0, 1.5);

	let zc = anime_inv_z(uv);
	let dist_m = 1.0 / max(zc, 1e-5);
	if (is_sky && dist_m > 3500.0) {
		// Check immediate neighbors so outer silhouette edges against the sky still catch cleanly!
	}

	// Radius tapers gently with distance: delicate colored-pencil strokes on Gouache Background, bolder pen on Cel Subjects.
	let base_rad = select(0.92, 1.15, is_cel);
	let r_scale = base_rad * mix(1.0, 0.58, smoothstep(22.0, 190.0, dist_m));
	let step_uv = texel * r_scale;

	let uv_n = clamp(uv + vec2<f32>(0.0, -step_uv.y), uv_min, uv_max);
	let uv_s = clamp(uv + vec2<f32>(0.0,  step_uv.y), uv_min, uv_max);
	let uv_w = clamp(uv + vec2<f32>(-step_uv.x, 0.0), uv_min, uv_max);
	let uv_e = clamp(uv + vec2<f32>( step_uv.x, 0.0), uv_min, uv_max);

	let zn = anime_inv_z(uv_n);
	let zs = anime_inv_z(uv_s);
	let zw = anime_inv_z(uv_w);
	let ze = anime_inv_z(uv_e);

	// Planar-compensated second-difference depth jump (cancels constant perspective slope on flat streets/walls!)
	let lap_h = abs((zw + ze) - 2.0 * zc);
	let lap_v = abs((zn + zs) - 2.0 * zc);
	let z_max = max(zc, max(max(zn, zs), max(zw, ze)));
	let z_min = min(zc, min(min(zn, zs), min(zw, ze)));
	let rel_lap = max(lap_h, lap_v) / max(z_max, 1e-5);
	let rel_span = (z_max - z_min) / max(z_max, 1e-5);

	let silhouette = smoothstep(0.055, 0.17, rel_lap) * smoothstep(0.08, 0.24, rel_span);
	let big_sil = smoothstep(0.18, 0.48, rel_span);

	// 3D geometric normal crease detection
	let gc = textureSampleLevel(gbuf_tex, pt_samp, uv, 0.0);
	let gn = textureSampleLevel(gbuf_tex, pt_samp, uv_n, 0.0);
	let gs = textureSampleLevel(gbuf_tex, pt_samp, uv_s, 0.0);
	let gw = textureSampleLevel(gbuf_tex, pt_samp, uv_w, 0.0);
	let ge = textureSampleLevel(gbuf_tex, pt_samp, uv_e, 0.0);

	let max_cls = max(gc.a, max(max(gn.a, gs.a), max(gw.a, ge.a)));
	if (max_cls < 0.05) {
		return vec4<f32>(src.rgb, hal_energy);
	}

	let nc = normalize(gc.rgb * 2.0 - 1.0);
	let nn = normalize(gn.rgb * 2.0 - 1.0);
	let ns = normalize(gs.rgb * 2.0 - 1.0);
	let nw = normalize(gw.rgb * 2.0 - 1.0);
	let ne = normalize(ge.rgb * 2.0 - 1.0);

	var n_diff = 0.0;
	if (gc.a > 0.05) {
		if (gn.a > 0.05) { n_diff = max(n_diff, 1.0 - dot(nc, nn)); }
		if (gs.a > 0.05) { n_diff = max(n_diff, 1.0 - dot(nc, ns)); }
		if (gw.a > 0.05) { n_diff = max(n_diff, 1.0 - dot(nc, nw)); }
		if (ge.a > 0.05) { n_diff = max(n_diff, 1.0 - dot(nc, ne)); }
	}
	// Suppress internal normal creases at long distance where sub-pixel mullions/diamond grids would clutter.
	let crease_dist_fade = 1.0 - smoothstep(42.0, 145.0, dist_m);
	let crease = smoothstep(0.34, 0.68, n_diff) * 0.56 * crease_dist_fade;

	let edge_cel = (max_cls >= 0.62 && max_cls < 0.88);
	let edge_thin = (gc.a > 0.05 && gc.a < 0.36 && max_cls < 0.60);

	var edge = max(silhouette * (0.72 + 0.28 * big_sil), crease);
	if (edge_thin) {
		edge = edge * 0.46;
	}

	// Brush pressure & natural broken-line gaps on Gouache Background (cel lines stay unbroken!)
	if (!edge_cel) {
		let pressure = anime_post_noise(px * 0.018 + vec2<f32>(5.4, 21.8)) * 0.65 +
			anime_post_noise(px * 0.062 + vec2<f32>(19.3, 2.7)) * 0.35;
		// Allow outer silhouettes to stay mostly continuous while inner creases swell and break like colored pencil.
		let gap_mask = smoothstep(0.32, 0.60, pressure + big_sil * 0.28);
		edge = edge * gap_mask * mix(0.48, 0.86, pressure);
	} else {
		edge = clamp(edge * 1.14, 0.0, 1.0);
	}

	// Distance atmospheric fade & luminous light-source line suppression (never draw black wire through glowing lamps!)
	let far_fade = 1.0 - smoothstep(105.0, 380.0, dist_m) * 0.86;
	let lum_suppress = (1.0 - smoothstep(0.76, 1.16, max(luma, peak * 0.85))) * select(1.0, 0.06, gc.a >= 0.88);
	let max_edge = select(0.68, 0.92, edge_cel);
	edge = clamp(edge * far_fade * lum_suppress, 0.0, max_edge);

	// Colored-pencil tinting on Gouache Background (70% shifted toward cobalt/umber darkened local paint color)
	// vs warm dark sumi/cel ink on Cel Subjects.
	let base_ink = mix(vec3<f32>(0.13, 0.10, 0.17), vec3<f32>(0.07, 0.09, 0.20), u.timing.z);
	let colored_pencil = min(src.rgb, vec3<f32>(1.0)) * vec3<f32>(0.36, 0.37, 0.52);
	var ink_col = mix(base_ink, colored_pencil, select(0.70, 0.20, edge_cel));
	// Distant lines soften toward atmospheric cobalt/sunset haze ink color.
	let haze_blend = smoothstep(70.0, 280.0, dist_m) * 0.72;
	ink_col = mix(ink_col, u.haze.rgb * 0.68 + vec3<f32>(0.03, 0.05, 0.12), haze_blend);

	let out_rgb = mix(src.rgb, ink_col, edge);
	return vec4<f32>(out_rgb, hal_energy);
}
`

// animeGlowHPassWGSL & animeGlowVPassWGSL build the half-resolution 1980s Film Halation + Pro-Mist + Starburst buffer.
var animeGlowHPassWGSL = animeFullscreenVertexWGSL + animePostCommonWGSL + `
@group(0) @binding(0) var<uniform> u: AnimePostUniform;
@group(0) @binding(1) var ink_tex: texture_2d<f32>;
@group(0) @binding(2) var lin_samp: sampler;

fn extract_glow(uv: vec2<f32>) -> vec4<f32> {
	let s = textureSampleLevel(ink_tex, lin_samp, uv, 0.0);
	let peak = max(s.r, max(s.g, s.b));
	let mist_w = smoothstep(0.64, 1.15, peak);
	let hal_w = max(s.a, smoothstep(0.85, 1.35, peak));
	let rgb = min(s.rgb, vec3<f32>(1.8)) * (mist_w * 0.55 + hal_w * 0.85);
	return vec4<f32>(rgb, hal_w);
}

@fragment
fn fs_anime_glow_h(in: AnimeFSOut) -> @location(0) vec4<f32> {
	let dx = vec2<f32>(u.screen.x * 2.35, 0.0);
	let uv_min = u.screen.xy * 0.5;
	let uv_max = vec2<f32>(1.0, 1.0) - uv_min;

	var acc = extract_glow(in.uv) * 0.227027;
	acc = acc + extract_glow(clamp(in.uv + dx * 1.0, uv_min, uv_max)) * 0.194595;
	acc = acc + extract_glow(clamp(in.uv - dx * 1.0, uv_min, uv_max)) * 0.194595;
	acc = acc + extract_glow(clamp(in.uv + dx * 2.2, uv_min, uv_max)) * 0.121622;
	acc = acc + extract_glow(clamp(in.uv - dx * 2.2, uv_min, uv_max)) * 0.121622;
	acc = acc + extract_glow(clamp(in.uv + dx * 3.6, uv_min, uv_max)) * 0.054054;
	acc = acc + extract_glow(clamp(in.uv - dx * 3.6, uv_min, uv_max)) * 0.054054;
	acc = acc + extract_glow(clamp(in.uv + dx * 5.2, uv_min, uv_max)) * 0.016216;
	acc = acc + extract_glow(clamp(in.uv - dx * 5.2, uv_min, uv_max)) * 0.016216;
	return acc;
}
`

var animeGlowVPassWGSL = animeFullscreenVertexWGSL + animePostCommonWGSL + `
@group(0) @binding(0) var<uniform> u: AnimePostUniform;
@group(0) @binding(1) var glow_h_tex: texture_2d<f32>;
@group(0) @binding(2) var ink_tex: texture_2d<f32>;
@group(0) @binding(3) var lin_samp: sampler;

@fragment
fn fs_anime_glow_v(in: AnimeFSOut) -> @location(0) vec4<f32> {
	let dy = vec2<f32>(0.0, u.screen.y * 2.35);
	let uv_min = u.screen.xy * 0.5;
	let uv_max = vec2<f32>(1.0, 1.0) - uv_min;

	var acc = textureSampleLevel(glow_h_tex, lin_samp, in.uv, 0.0) * 0.227027;
	acc = acc + textureSampleLevel(glow_h_tex, lin_samp, clamp(in.uv + dy * 1.0, uv_min, uv_max), 0.0) * 0.194595;
	acc = acc + textureSampleLevel(glow_h_tex, lin_samp, clamp(in.uv - dy * 1.0, uv_min, uv_max), 0.0) * 0.194595;
	acc = acc + textureSampleLevel(glow_h_tex, lin_samp, clamp(in.uv + dy * 2.2, uv_min, uv_max), 0.0) * 0.121622;
	acc = acc + textureSampleLevel(glow_h_tex, lin_samp, clamp(in.uv - dy * 2.2, uv_min, uv_max), 0.0) * 0.121622;
	acc = acc + textureSampleLevel(glow_h_tex, lin_samp, clamp(in.uv + dy * 3.6, uv_min, uv_max), 0.0) * 0.054054;
	acc = acc + textureSampleLevel(glow_h_tex, lin_samp, clamp(in.uv - dy * 3.6, uv_min, uv_max), 0.0) * 0.054054;
	acc = acc + textureSampleLevel(glow_h_tex, lin_samp, clamp(in.uv + dy * 5.2, uv_min, uv_max), 0.0) * 0.016216;
	acc = acc + textureSampleLevel(glow_h_tex, lin_samp, clamp(in.uv - dy * 5.2, uv_min, uv_max), 0.0) * 0.016216;

	// Classic 80s anime optical cross-starburst streaks along slightly tilted vertical/horizontal axes on intense lights!
	let dir1 = vec2<f32>(u.screen.x * 0.24, u.screen.y * 2.85);
	let dir2 = vec2<f32>(u.screen.x * 2.85, -u.screen.y * 0.24);
	var star = vec3<f32>(0.0);
	for (var i: i32 = 1; i <= 4; i = i + 1) {
		let fi = f32(i);
		let w = (1.0 - fi * 0.20) * 0.11;
		let s1a = textureSampleLevel(ink_tex, lin_samp, clamp(in.uv + dir1 * (fi * 2.4), uv_min, uv_max), 0.0);
		let s1b = textureSampleLevel(ink_tex, lin_samp, clamp(in.uv - dir1 * (fi * 2.4), uv_min, uv_max), 0.0);
		let s2a = textureSampleLevel(ink_tex, lin_samp, clamp(in.uv + dir2 * (fi * 1.7), uv_min, uv_max), 0.0);
		let s2b = textureSampleLevel(ink_tex, lin_samp, clamp(in.uv - dir2 * (fi * 1.7), uv_min, uv_max), 0.0);
		star = star + (s1a.rgb * s1a.a + s1b.rgb * s1b.a) * w + (s2a.rgb * s2a.a + s2b.rgb * s2b.a) * (w * 0.62);
	}
	return vec4<f32>(acc.rgb + star, acc.a);
}
`

// animeStandPassWGSL simulates the 1980s Rostrum Photography Stand & 35mm Fujicolor Film optical pass:
//   - Subtle 12fps film-gate micro-weave (~0.16px) & edge-only optical chromatic fringe
//   - 0.7px rostrum stand micro-softness (20% neighbor bleed melts harsh digital pixels into painted acrylic warmth)
//   - Amber -> Crimson film-base Halation + creamy Pro-Mist diffusion (screen-wrapped into shadows, keeping light cores crisp)
//   - Vintage cobalt-violet shadow film-base lift + delicate 12fps 35mm film grain & warm vignette.
var animeStandPassWGSL = animeFullscreenVertexWGSL + animePostCommonWGSL + `
@group(0) @binding(0) var<uniform> u: AnimePostUniform;
@group(0) @binding(1) var ink_tex: texture_2d<f32>;
@group(0) @binding(2) var glow_tex: texture_2d<f32>;
@group(0) @binding(3) var lin_samp: sampler;

@fragment
fn fs_anime_stand(in: AnimeFSOut) -> @location(0) vec4<f32> {
	let texel = u.screen.xy;
	let uv_min = texel * 0.5;
	let uv_max = vec2<f32>(1.0, 1.0) - uv_min;

	// 1. 12fps Rostrum film-gate weave (ultra-subtle ~0.16px organic frame registration)
	let f12 = floor(u.timing.y * 12.0 + 0.01);
	let gw_x = (anime_post_hash(vec2<f32>(f12, 3.7)) - 0.5) * 0.30;
	let gw_y = (anime_post_hash(vec2<f32>(f12, 19.3)) - 0.5) * 0.30;
	let uv = clamp(in.uv + vec2<f32>(gw_x, gw_y) * texel, uv_min, uv_max);

	// 2. Peripheral lens chromatic fringe (0 at center, ~0.48px near corners)
	let centered = uv - vec2<f32>(0.5, 0.5);
	let r2 = dot(centered, centered);
	let ca_off = centered * (r2 * 1.85) * texel;

	let c0 = textureSampleLevel(ink_tex, lin_samp, uv, 0.0);
	let cr = textureSampleLevel(ink_tex, lin_samp, clamp(uv + ca_off, uv_min, uv_max), 0.0).r;
	let cb = textureSampleLevel(ink_tex, lin_samp, clamp(uv - ca_off, uv_min, uv_max), 0.0).b;
	var col = vec3<f32>(mix(c0.r, cr, 0.65), c0.g, mix(c0.b, cb, 0.65));

	// 3. Rostrum photography stand 0.7px micro-softness (blends 20% of 0.7px neighborhood)
	let s_off = texel * 0.70;
	let n1 = textureSampleLevel(ink_tex, lin_samp, clamp(uv + vec2<f32>( s_off.x,  s_off.y), uv_min, uv_max), 0.0).rgb;
	let n2 = textureSampleLevel(ink_tex, lin_samp, clamp(uv + vec2<f32>(-s_off.x,  s_off.y), uv_min, uv_max), 0.0).rgb;
	let n3 = textureSampleLevel(ink_tex, lin_samp, clamp(uv + vec2<f32>( s_off.x, -s_off.y), uv_min, uv_max), 0.0).rgb;
	let n4 = textureSampleLevel(ink_tex, lin_samp, clamp(uv + vec2<f32>(-s_off.x, -s_off.y), uv_min, uv_max), 0.0).rgb;
	col = mix(col, (n1 + n2 + n3 + n4) * 0.25, 0.20);

	// 4. 80s Film Halation (inner warm amber -> outer crimson-red film-base bounce) + Pro-Mist diffusion
	let g_inner = textureSampleLevel(glow_tex, lin_samp, uv, 0.0);
	let h_step = texel * 6.5;
	let g_wide = (
		textureSampleLevel(glow_tex, lin_samp, clamp(uv + vec2<f32>( h_step.x, 0.0), uv_min, uv_max), 0.0) +
		textureSampleLevel(glow_tex, lin_samp, clamp(uv + vec2<f32>(-h_step.x, 0.0), uv_min, uv_max), 0.0) +
		textureSampleLevel(glow_tex, lin_samp, clamp(uv + vec2<f32>(0.0,  h_step.y), uv_min, uv_max), 0.0) +
		textureSampleLevel(glow_tex, lin_samp, clamp(uv + vec2<f32>(0.0, -h_step.y), uv_min, uv_max), 0.0)
	) * 0.25;

	// Keep the light source core's own color intact while emitting amber-crimson halation into surrounding darks.
	let self_mask = clamp(c0.a * 0.85, 0.0, 0.82);
	let hal_amber = g_inner.a * vec3<f32>(1.00, 0.56, 0.20) * 0.20;
	let hal_crimson = g_wide.a * vec3<f32>(0.96, 0.20, 0.16) * 0.24;
	let pro_mist = (g_inner.rgb * 0.20 + g_wide.rgb * 0.14) * mix(vec3<f32>(1.0, 0.97, 0.94), vec3<f32>(0.92, 0.95, 1.04), u.timing.z);
	let optical_add = (hal_amber + hal_crimson) * (1.0 - self_mask) + pro_mist * (1.0 - self_mask * 0.45);

	// Screen-like optical wrap: blooms gently into surrounding cobalt shadows without blowing out white paint.
	col = col + optical_add * (1.0 - 0.58 * clamp(col, vec3<f32>(0.0), vec3<f32>(1.0)));

	// 5. Vintage 80s Fujicolor film shadow lift (subtle cobalt-violet shadow floor) + 12fps 35mm film grain + vignette
	let lift = mix(vec3<f32>(0.010, 0.012, 0.026), vec3<f32>(0.014, 0.015, 0.034), u.timing.z);
	col = col + lift * (1.0 - clamp(col, vec3<f32>(0.0), vec3<f32>(1.0)));

	let px = uv / max(texel, vec2<f32>(1e-5, 1e-5));
	let grain_n = anime_post_hash(floor(px) + vec2<f32>(f12 * 13.7, f12 * 7.3)) - 0.5;
	let luma = dot(clamp(col, vec3<f32>(0.0), vec3<f32>(1.0)), vec3<f32>(0.2126, 0.7152, 0.0722));
	let grain_weight = 0.022 * (1.0 - abs(luma * 2.0 - 1.0) * 0.55);
	col = col + vec3<f32>(grain_n * grain_weight, grain_n * grain_weight * 0.95, grain_n * grain_weight * 1.06);

	let vig = 1.0 - smoothstep(0.18, 0.78, r2) * 0.16;
	col = clamp(col * vig, vec3<f32>(0.0), vec3<f32>(1.0));
	return vec4<f32>(col, 1.0);
}
`

// animeStylePipeline owns the GPU pipelines and render targets for the 1980s Gouache + Cel-Anime rendering mode.
type animeStylePipeline struct {
	gbufOpaquePipe *gpu.Pipeline
	gbufDoublePipe *gpu.Pipeline
	gbufMaskPipe   *gpu.Pipeline
	gbufWindowPipe *gpu.Pipeline

	postBuf     *gpu.Buffer
	inkLayout   *gpu.BindGroupLayout
	glowHLayout *gpu.BindGroupLayout
	glowVLayout *gpu.BindGroupLayout
	standLayout *gpu.BindGroupLayout

	inkPipe   *gpu.Pipeline
	glowHPipe *gpu.Pipeline
	glowVPipe *gpu.Pipeline
	standPipe *gpu.Pipeline

	gbufRT     *gpu.RenderTarget
	inkRT      *gpu.RenderTarget
	glowTempRT *gpu.RenderTarget
	glowRT     *gpu.RenderTarget
	finalRT    *gpu.RenderTarget

	inkBG   *gpu.BindGroup
	glowHBG *gpu.BindGroup
	glowVBG *gpu.BindGroup
	standBG *gpu.BindGroup

	boundSrc *gpu.Texture
	w, h     uint32
	uScratch [animePostUniformSize]byte
}

func (a *animeStylePipeline) init(
	cx *core.Scope,
	dev *gpu.Device,
	sceneLayouts []*gpu.BindGroupLayout,
	colorFmt gpu.TextureFormat,
) error {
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
			DepthStencil: &gpu.DepthStencilState{
				Format:       gpu.FormatDepth32Float,
				DepthWrite:   true,
				DepthCompare: gpu.CompareLess,
			},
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

	a.postBuf, err = dev.CreateBuffer(cx, gpu.BufferDesc{
		Label:    "street.anime_post_u",
		Usage:    gpu.UsageUniform,
		Size:     animePostUniformSize,
		Retained: true,
	})
	if err != nil {
		return err
	}

	a.inkLayout, err = dev.CreateBindGroupLayoutDesc(cx, gpu.BindGroupLayoutDesc{
		Label: "street.anime_ink_layout",
		Entries: []gpu.BindGroupLayoutEntry{
			{Binding: 0, Visibility: gpu.StageFragment, Type: gpu.BindingUniform},
			{Binding: 1, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
			{Binding: 2, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
			{Binding: 3, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
			{Binding: 4, Visibility: gpu.StageFragment, Type: gpu.BindingSampler},
			{Binding: 5, Visibility: gpu.StageFragment, Type: gpu.BindingSampler},
		},
		Retained: true,
	})
	if err != nil {
		return err
	}

	a.glowHLayout, err = dev.CreateBindGroupLayoutDesc(cx, gpu.BindGroupLayoutDesc{
		Label: "street.anime_glow_h_layout",
		Entries: []gpu.BindGroupLayoutEntry{
			{Binding: 0, Visibility: gpu.StageFragment, Type: gpu.BindingUniform},
			{Binding: 1, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
			{Binding: 2, Visibility: gpu.StageFragment, Type: gpu.BindingSampler},
		},
		Retained: true,
	})
	if err != nil {
		return err
	}

	a.glowVLayout, err = dev.CreateBindGroupLayoutDesc(cx, gpu.BindGroupLayoutDesc{
		Label: "street.anime_glow_v_layout",
		Entries: []gpu.BindGroupLayoutEntry{
			{Binding: 0, Visibility: gpu.StageFragment, Type: gpu.BindingUniform},
			{Binding: 1, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
			{Binding: 2, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
			{Binding: 3, Visibility: gpu.StageFragment, Type: gpu.BindingSampler},
		},
		Retained: true,
	})
	if err != nil {
		return err
	}

	a.standLayout = a.glowVLayout

	inkMod, err := gpu.CompileWGSL(animeInkPassWGSL)
	if err != nil {
		return fmt.Errorf("compile anime ink wgsl: %w", err)
	}
	glowHMod, err := gpu.CompileWGSL(animeGlowHPassWGSL)
	if err != nil {
		return fmt.Errorf("compile anime glow_h wgsl: %w", err)
	}
	glowVMod, err := gpu.CompileWGSL(animeGlowVPassWGSL)
	if err != nil {
		return fmt.Errorf("compile anime glow_v wgsl: %w", err)
	}
	standMod, err := gpu.CompileWGSL(animeStandPassWGSL)
	if err != nil {
		return fmt.Errorf("compile anime stand wgsl: %w", err)
	}

	mkFSPipe := func(label string, layout *gpu.BindGroupLayout, mod *gpu.ShaderModule, ep string) (*gpu.Pipeline, error) {
		return dev.CreatePipeline(cx, gpu.PipelineDesc{
			Label:       label,
			Layouts:     []*gpu.BindGroupLayout{layout},
			Vertex:      gpu.ShaderStage{Module: mod, EntryPoint: "vs_anime_fs"},
			Fragment:    gpu.ShaderStage{Module: mod, EntryPoint: ep},
			SampleCount: 1,
			Primitive: gpu.PrimitiveState{
				Topology: gpu.TopologyTriangleList,
				CullMode: gpu.CullNone,
			},
			Targets: []gpu.ColorTargetState{{
				Format:    colorFmt,
				WriteMask: gpu.ColorWriteAll,
			}},
		})
	}

	if a.inkPipe, err = mkFSPipe("street.anime_ink_pipe", a.inkLayout, inkMod, "fs_anime_ink"); err != nil {
		return err
	}
	if a.glowHPipe, err = mkFSPipe("street.anime_glow_h_pipe", a.glowHLayout, glowHMod, "fs_anime_glow_h"); err != nil {
		return err
	}
	if a.glowVPipe, err = mkFSPipe("street.anime_glow_v_pipe", a.glowVLayout, glowVMod, "fs_anime_glow_v"); err != nil {
		return err
	}
	if a.standPipe, err = mkFSPipe("street.anime_stand_pipe", a.standLayout, standMod, "fs_anime_stand"); err != nil {
		return err
	}
	return nil
}

func (a *animeStylePipeline) ensureTargets(
	cx *core.Scope,
	dev *gpu.Device,
	w, h uint32,
	colorFmt gpu.TextureFormat,
	srcTex *gpu.Texture,
	linSamp, ptSamp *gpu.Sampler,
) bool {
	if dev == nil || srcTex == nil || !srcTex.Valid() || w == 0 || h == 0 || a.inkPipe == nil {
		return false
	}
	needResize := a.w != w || a.h != h ||
		a.gbufRT == nil || !a.gbufRT.Valid() ||
		a.inkRT == nil || !a.inkRT.Valid() ||
		a.glowTempRT == nil || !a.glowTempRT.Valid() ||
		a.glowRT == nil || !a.glowRT.Valid() ||
		a.finalRT == nil || !a.finalRT.Valid()

	if !needResize && a.boundSrc == srcTex && a.inkBG != nil && a.glowHBG != nil && a.glowVBG != nil && a.standBG != nil {
		return true
	}

	if needResize {
		hw := max(w/2, 1)
		hh := max(h/2, 1)

		gbufRT, err := dev.CreateRenderTarget(cx, gpu.RenderTargetDesc{
			Label:       "street.anime_gbuf",
			Width:       w,
			Height:      h,
			ColorFormat: gpu.FormatRGBA8Unorm,
			DepthFormat: gpu.FormatDepth32Float,
			SampleCount: 1,
			Retained:    true,
		})
		if err != nil {
			fmt.Printf("anime gbufRT err: %v\n", err)
			return false
		}
		mkColorRT := func(label string, rw, rh uint32) (*gpu.RenderTarget, error) {
			return dev.CreateRenderTarget(cx, gpu.RenderTargetDesc{
				Label:       label,
				Width:       rw,
				Height:      rh,
				ColorFormat: colorFmt,
				SampleCount: 1,
				Retained:    true,
			})
		}
		inkRT, err := mkColorRT("street.anime_ink", w, h)
		if err != nil {
			_ = gbufRT.Close()
			return false
		}
		glowTempRT, err := mkColorRT("street.anime_glow_h", hw, hh)
		if err != nil {
			_ = gbufRT.Close()
			_ = inkRT.Close()
			return false
		}
		glowRT, err := mkColorRT("street.anime_glow_v", hw, hh)
		if err != nil {
			_ = gbufRT.Close()
			_ = inkRT.Close()
			_ = glowTempRT.Close()
			return false
		}
		finalRT, err := mkColorRT("street.anime_final", w, h)
		if err != nil {
			_ = gbufRT.Close()
			_ = inkRT.Close()
			_ = glowTempRT.Close()
			_ = glowRT.Close()
			return false
		}

		for _, old := range []*gpu.RenderTarget{a.gbufRT, a.inkRT, a.glowTempRT, a.glowRT, a.finalRT} {
			if old != nil {
				_ = old.Close()
			}
		}
		a.gbufRT = gbufRT
		a.inkRT = inkRT
		a.glowTempRT = glowTempRT
		a.glowRT = glowRT
		a.finalRT = finalRT
		a.w = w
		a.h = h
	}

	inkBG, err := dev.CreateBindGroupDesc(cx, gpu.BindGroupDesc{
		Label:  "street.anime_ink_bg",
		Layout: a.inkLayout,
		Entries: []gpu.BindGroupEntry{
			{Binding: 0, Buffer: a.postBuf, Size: animePostUniformSize},
			{Binding: 1, Texture: srcTex},
			{Binding: 2, Texture: a.gbufRT.Color},
			{Binding: 3, Texture: a.gbufRT.Depth},
			{Binding: 4, Sampler: linSamp},
			{Binding: 5, Sampler: ptSamp},
		},
	})
	if err != nil {
		fmt.Printf("anime inkBG err: %v\n", err)
		return false
	}

	glowHBG, err := dev.CreateBindGroupDesc(cx, gpu.BindGroupDesc{
		Label:  "street.anime_glow_h_bg",
		Layout: a.glowHLayout,
		Entries: []gpu.BindGroupEntry{
			{Binding: 0, Buffer: a.postBuf, Size: animePostUniformSize},
			{Binding: 1, Texture: a.inkRT.Color},
			{Binding: 2, Sampler: linSamp},
		},
	})
	if err != nil {
		return false
	}

	glowVBG, err := dev.CreateBindGroupDesc(cx, gpu.BindGroupDesc{
		Label:  "street.anime_glow_v_bg",
		Layout: a.glowVLayout,
		Entries: []gpu.BindGroupEntry{
			{Binding: 0, Buffer: a.postBuf, Size: animePostUniformSize},
			{Binding: 1, Texture: a.glowTempRT.Color},
			{Binding: 2, Texture: a.inkRT.Color},
			{Binding: 3, Sampler: linSamp},
		},
	})
	if err != nil {
		return false
	}

	standBG, err := dev.CreateBindGroupDesc(cx, gpu.BindGroupDesc{
		Label:  "street.anime_stand_bg",
		Layout: a.standLayout,
		Entries: []gpu.BindGroupEntry{
			{Binding: 0, Buffer: a.postBuf, Size: animePostUniformSize},
			{Binding: 1, Texture: a.inkRT.Color},
			{Binding: 2, Texture: a.glowRT.Color},
			{Binding: 3, Sampler: linSamp},
		},
	})
	if err != nil {
		return false
	}

	a.inkBG = inkBG
	a.glowHBG = glowHBG
	a.glowVBG = glowVBG
	a.standBG = standBG
	a.boundSrc = srcTex
	return true
}

func (a *animeStylePipeline) updateUniform(
	dev *gpu.Device,
	w, h uint32,
	nearZ, farZ float32,
	timeSec, time12, nightT, rainAmt float32,
	atmo AtmosphereState,
	exposure float32,
) {
	if a.postBuf == nil || w == 0 || h == 0 {
		return
	}
	linToSRGB := func(c float32) float32 {
		if c <= 0 {
			return 0
		}
		if c >= 1 {
			return 1
		}
		return float32(math.Pow(float64(c), 1.0/2.2))
	}
	vals := [12]float32{
		1.0 / float32(w), 1.0 / float32(h), nearZ, farZ,
		timeSec, time12, nightT, rainAmt,
		linToSRGB(atmo.FogColor.X), linToSRGB(atmo.FogColor.Y), linToSRGB(atmo.FogColor.Z), exposure,
	}
	for i, v := range vals {
		binary.LittleEndian.PutUint32(a.uScratch[i*4:(i+1)*4], math.Float32bits(v))
	}
	dev.WriteBuffer(a.postBuf, 0, a.uScratch[:])
}
