package main

import "strings"

// windowParallaxMode maps procedural window material names to Interior Mapping mode IDs:
// 0 = living_warm, 1 = modern_led, 2 = office_cool, 3 = amber_shoji, 4 = unlit_curtain, 5 = unlit_blinds.
func windowParallaxMode(matName string) (int, bool) {
	nl := strings.ToLower(matName)
	switch {
	case strings.HasPrefix(nl, "window_lit_warm"):
		return 0, true
	case strings.HasPrefix(nl, "window_lit_modern"):
		return 1, true
	case strings.HasPrefix(nl, "window_lit_office"):
		return 2, true
	case strings.HasPrefix(nl, "window_lit_amber"):
		return 3, true
	case strings.HasPrefix(nl, "window_unlit_blinds"):
		return 5, true
	case strings.HasPrefix(nl, "window_unlit"):
		return 4, true
	default:
		return 0, false
	}
}

// streetWindowShaderWGSL implements procedural 3D parallax Interior Mapping for residential
// and commercial windows (ported from blender-works/streets/web/interior-mapping.js),
// preserving PBR Fresnel sky reflections, street lighting, and NightGlow transitions.
var streetWindowShaderWGSL = streetShaderCommonWGSL + `
struct ImPalette {
	back_col: vec3<f32>,
	side_col: vec3<f32>,
	ceil_col: vec3<f32>,
	floor_col: vec3<f32>,
	light_col: vec3<f32>,
}

fn im_hash12(p: vec2<f32>) -> f32 {
	var p3 = fract(vec3<f32>(p.x, p.y, p.x) * 0.1031);
	p3 = p3 + vec3<f32>(dot(p3, vec3<f32>(p3.y, p3.z, p3.x) + vec3<f32>(33.33, 33.33, 33.33)));
	return fract((p3.x + p3.y) * p3.z);
}

fn im_hash31(p: f32) -> vec3<f32> {
	var p3 = fract(vec3<f32>(p, p, p) * vec3<f32>(0.1031, 0.1030, 0.0973));
	p3 = p3 + vec3<f32>(dot(p3, vec3<f32>(p3.y, p3.z, p3.x) + vec3<f32>(33.33, 33.33, 33.33)));
	return fract((vec3<f32>(p3.x, p3.x, p3.y) + vec3<f32>(p3.y, p3.z, p3.z)) * vec3<f32>(p3.z, p3.y, p3.x));
}

fn im_box(p: vec2<f32>, lo: vec2<f32>, hi: vec2<f32>) -> f32 {
	let s = step(lo, p) * step(p, hi);
	return s.x * s.y;
}

fn im_palette(mode_id: u32, r1: vec3<f32>, r2: vec3<f32>) -> ImPalette {
	var pal: ImPalette;
	if (mode_id == 0u) {
		let back_col = mix(vec3<f32>(0.64, 0.46, 0.28), vec3<f32>(0.74, 0.56, 0.36), r2.x);
		pal.back_col = back_col;
		pal.side_col = back_col * vec3<f32>(0.52, 0.48, 0.44);
		pal.ceil_col = vec3<f32>(0.42, 0.36, 0.30);
		pal.floor_col = mix(vec3<f32>(0.15, 0.08, 0.035), vec3<f32>(0.24, 0.14, 0.06), r2.y);
		pal.light_col = mix(vec3<f32>(1.00, 0.72, 0.40), vec3<f32>(1.00, 0.80, 0.52), r2.z);
		return pal;
	}
	if (mode_id == 1u) {
		let back_col = mix(vec3<f32>(0.56, 0.54, 0.50), vec3<f32>(0.70, 0.65, 0.58), r2.x);
		pal.back_col = back_col;
		pal.side_col = back_col * vec3<f32>(0.50, 0.51, 0.54);
		pal.ceil_col = vec3<f32>(0.40, 0.40, 0.42);
		pal.floor_col = mix(vec3<f32>(0.18, 0.12, 0.07), vec3<f32>(0.13, 0.12, 0.11), r2.y);
		pal.light_col = mix(vec3<f32>(1.00, 0.86, 0.66), vec3<f32>(0.94, 0.92, 0.86), r2.z);
		return pal;
	}
	if (mode_id == 2u) {
		let back_col = mix(vec3<f32>(0.52, 0.58, 0.66), vec3<f32>(0.66, 0.70, 0.74), r2.x);
		pal.back_col = back_col;
		pal.side_col = back_col * vec3<f32>(0.50, 0.54, 0.60);
		pal.ceil_col = vec3<f32>(0.36, 0.40, 0.45);
		pal.floor_col = vec3<f32>(0.10, 0.12, 0.15);
		pal.light_col = mix(vec3<f32>(0.74, 0.88, 1.00), vec3<f32>(0.86, 0.94, 1.00), r2.z);
		return pal;
	}
	if (mode_id == 3u) {
		pal.back_col = vec3<f32>(0.46, 0.39, 0.30);
		pal.side_col = vec3<f32>(0.24, 0.20, 0.15);
		pal.ceil_col = vec3<f32>(0.32, 0.26, 0.20);
		pal.floor_col = vec3<f32>(0.14, 0.10, 0.06);
		pal.light_col = mix(vec3<f32>(0.96, 0.56, 0.22), vec3<f32>(1.00, 0.68, 0.32), r1.z);
		return pal;
	}
	let back_col = mix(vec3<f32>(0.14, 0.17, 0.21), vec3<f32>(0.20, 0.19, 0.17), r2.x);
	pal.back_col = back_col;
	pal.side_col = back_col * 0.58;
	pal.ceil_col = vec3<f32>(0.16, 0.19, 0.23);
	pal.floor_col = vec3<f32>(0.07, 0.06, 0.055);
	pal.light_col = vec3<f32>(0.0, 0.0, 0.0);
	return pal;
}

fn eval_window_albedo(
	mode_id: u32,
	n: vec3<f32>,
	ray_world: vec3<f32>,
	dist_sq: f32,
	raw_uv: vec2<f32>,
) -> vec3<f32> {
	if (abs(n.y) > 0.92) {
		return vec3<f32>(0.025, 0.025, 0.025);
	}
	let is_office = (mode_id == 2u || mode_id == 5u);
	let is_unlit = (mode_id >= 4u);
	let cell = floor(raw_uv);
	let uv = fract(raw_uv);
	let seed = cell.x + cell.y * 0.37 + im_hash12(cell + vec2<f32>(17.3, 41.7)) * 97.0;
	let r1 = im_hash31(seed + 1.13);
	let r2 = im_hash31(seed + 19.71);

	let ndotv = clamp(dot(n, -ray_world), 0.0, 1.0);
	let fresnel = pow(1.0 - ndotv, 4.0);
	let pal = im_palette(mode_id, r1, r2);

	if (mode_id == 3u) {
		let aspect = select(1.2, clamp(cell.y * 0.1, 0.4, 3.6), cell.y >= 2.0);
		let gx = abs(fract(uv.x * max(3.0, floor(aspect * 3.5 + 0.5))) - 0.5);
		let gy = abs(fract(uv.y * 5.0) - 0.5);
		let wood_grid = clamp(1.0 - (step(0.445, gx) + step(0.445, gy)), 0.0, 1.0);
		let jamb_vig = smoothstep(0.0, 0.07, min(min(uv.x, 1.0 - uv.x), min(uv.y, 1.0 - uv.y)));
		let shoji_alb = mix(vec3<f32>(0.04, 0.02, 0.01), pal.back_col * (0.72 + jamb_vig * 0.28), wood_grid);
		return shoji_alb * (1.0 - fresnel * 0.35);
	}

	let jamb_vig = smoothstep(0.0, 0.055, min(min(uv.x, 1.0 - uv.x), min(uv.y, 1.0 - uv.y)));
	var base_alb = pal.back_col * (0.11 + uv.y * 0.08);

	if (dist_sq < 30625.0) {
		let b_up = vec3<f32>(0.0, 1.0, 0.0);
		let t_vec = normalize(cross(b_up, n));
		let dz = min(dot(ray_world, n), -0.05);
		let p_off = (uv - vec2<f32>(0.5, 0.5)) + vec2<f32>(dot(ray_world, t_vec), dot(ray_world, b_up)) * (-0.45 / dz);
		let wall_grad = smoothstep(-0.6, 0.55, p_off.y);
		base_alb = mix(pal.floor_col, pal.back_col, wall_grad) * 0.20;

		if (is_office) {
			let drop_frac = 0.22 + r2.x * 0.34;
			if (uv.y > 1.0 - drop_frac) {
				let slat = 0.70 + sin(uv.y * 140.0) * 0.30;
				base_alb = mix(base_alb, vec3<f32>(0.26, 0.29, 0.33) * slat, 0.80);
			}
		} else {
			let drape_l = 0.11 + r2.x * 0.14;
			let drape_r = 0.11 + r2.y * 0.14;
			let edge_mask = 1.0 - smoothstep(drape_l - 0.015, drape_l + 0.01, uv.x) *
				smoothstep(drape_r - 0.015, drape_r + 0.01, 1.0 - uv.x);
			base_alb = mix(base_alb, vec3<f32>(0.22, 0.20, 0.18), edge_mask * 0.82);
		}
	}

	if (is_unlit) {
		base_alb = base_alb + vec3<f32>(0.025, 0.038, 0.055) * (0.35 + fresnel * 0.65);
	}
	return base_alb * (0.58 + jamb_vig * 0.42) * (1.0 - fresnel * 0.48);
}

fn eval_window_emission(
	mode_id: u32,
	n: vec3<f32>,
	ray_world: vec3<f32>,
	dist_sq: f32,
	raw_uv: vec2<f32>,
) -> vec3<f32> {
	if (mode_id > 3u || abs(n.y) > 0.92) {
		return vec3<f32>(0.0, 0.0, 0.0);
	}
	let is_office = (mode_id == 2u);
	let cell = floor(raw_uv);
	let uv = fract(raw_uv);
	let seed = cell.x + cell.y * 0.37 + im_hash12(cell + vec2<f32>(17.3, 41.7)) * 97.0;
	let r1 = im_hash31(seed + 1.13);
	let r2 = im_hash31(seed + 19.71);

	let ndotv = clamp(dot(n, -ray_world), 0.0, 1.0);
	let fresnel = pow(1.0 - ndotv, 4.0);
	let glass_transmit = 1.0 - fresnel * 0.46;
	let jamb_vig = smoothstep(0.0, 0.055, min(min(uv.x, 1.0 - uv.x), min(uv.y, 1.0 - uv.y)));
	let vig_factor = 0.58 + jamb_vig * 0.42;
	let pal = im_palette(mode_id, r1, r2);
	let room_bright = 0.74 + r1.z * 0.44;

	let far_grad = 0.30 + smoothstep(0.05, 0.92, uv.y) * 0.34;
	let far_col = pal.back_col * pal.light_col * far_grad * vig_factor * glass_transmit * room_bright;

	if (dist_sq >= 30625.0) {
		return far_col;
	}

	let aspect = select(1.2, clamp(cell.y * 0.1, 0.4, 3.6), cell.y >= 2.0);
	let r3 = im_hash31(seed + 53.29);
	let b_up = vec3<f32>(0.0, 1.0, 0.0);
	let t_vec = normalize(cross(b_up, n));
	let d = vec3<f32>(
		dot(ray_world, t_vec),
		dot(ray_world, b_up),
		min(dot(ray_world, n), -0.002),
	);

	var near_col = vec3<f32>(0.0, 0.0, 0.0);
	if (mode_id == 3u) {
		let p_shoji = vec2<f32>((uv.x - 0.5) * aspect, uv.y - 0.5);
		let inner_off = p_shoji + d.xy * (-0.55 / d.z);
		let lamp_delta = (inner_off - vec2<f32>((r1.x - 0.5) * 0.35, 0.32)) * vec2<f32>(1.5, 1.9);
		let lamp_glow = exp(-dot(lamp_delta, lamp_delta));
		let low_shadow = smoothstep(-0.52, 0.0, inner_off.y);
		let plant_x = (inner_off.x - (r1.y - 0.5) * 0.65) * 4.5;
		let plant_sil = 1.0 - 0.45 * exp(-(plant_x * plant_x)) * smoothstep(0.10, -0.35, inner_off.y);
		let gx = abs(fract(uv.x * max(3.0, floor(aspect * 3.5 + 0.5))) - 0.5);
		let gy = abs(fract(uv.y * 5.0) - 0.5);
		let wood_grid = clamp(1.0 - (step(0.445, gx) + step(0.445, gy)), 0.0, 1.0);
		let warm_level = (0.24 + lamp_glow * 0.52 + low_shadow * 0.16) * plant_sil;
		let shoji_emit = mix(vec3<f32>(0.01, 0.005, 0.002), pal.light_col * warm_level, wood_grid);
		near_col = shoji_emit * vig_factor * (0.78 + r2.x * 0.38) * glass_transmit;
	} else {
		let hw = aspect * 0.5;
		let rx = hw * (1.05 + r1.x * 0.16);
		let ry = 0.54 + r1.y * 0.08;
		let rz = 1.05 + r1.z * 0.65;
		let p = vec3<f32>((uv.x - 0.5) * aspect, uv.y - 0.47, 0.0);

		let tx_wall = select(-rx, rx, d.x > 0.0);
		let tx = select(1e6, (tx_wall - p.x) / d.x, abs(d.x) > 1e-4);
		let ty_wall = select(-ry, ry, d.y > 0.0);
		let ty = select(1e6, (ty_wall - p.y) / d.y, abs(d.y) > 1e-4);
		let tz = (-rz - p.z) / d.z;

		let t = min(tz, min(tx, ty));
		let hit = p + d * t;

		let is_side = (t == tx);
		let is_vert = (t == ty) && !is_side;
		let is_ceil = is_vert && (d.y > 0.0);
		let is_floor = is_vert && (d.y <= 0.0);

		let u_back = clamp((hit.x / rx) * 0.5 + 0.5, 0.0, 1.0);
		let v_vert = clamp((hit.y / ry) * 0.5 + 0.5, 0.0, 1.0);
		let u_depth = clamp(-hit.z / rz, 0.0, 1.0);

		let ao_x = smoothstep(0.0, 0.14, 1.0 - abs(hit.x) / rx);
		let ao_y = smoothstep(0.0, 0.14, 1.0 - abs(hit.y) / ry);
		let ao_z = smoothstep(0.0, 0.16, 1.0 - u_depth);
		let ao_term = select(select(ao_x * ao_y, ao_x * ao_z, is_vert), ao_y * ao_z, is_side);
		let corner_ao = 0.28 + ao_term * 0.72;

		let lamp_pos = vec3<f32>(0.0, ry * 0.98, -rz * 0.42);
		let lamp_dist = length((hit - lamp_pos) / vec3<f32>(rx * 1.1, ry * 1.2, rz * 0.85));
		let lamp_falloff = 1.0 / (0.65 + lamp_dist * lamp_dist * 1.45);

		var surf_col = pal.back_col;
		var fixture_boost: f32 = 0.0;

		if (is_side) {
			let side_shade = select(1.08, 0.92, hit.x > 0.0);
			surf_col = pal.side_col * side_shade * (1.08 - u_depth * 0.32);
			if (r3.z > 0.40) {
				let door_mask = im_box(vec2<f32>(u_depth, v_vert), vec2<f32>(0.36, 0.10), vec2<f32>(0.82, 0.85));
				surf_col = mix(surf_col, pal.floor_col * 0.52, door_mask * 0.72);
			}
		} else if (is_ceil) {
			surf_col = pal.ceil_col * (0.82 - u_depth * 0.25);
			if (is_office) {
				let strip1 = im_box(vec2<f32>(u_back, u_depth), vec2<f32>(0.18, 0.18), vec2<f32>(0.36, 0.78));
				let strip2 = im_box(vec2<f32>(u_back, u_depth), vec2<f32>(0.64, 0.18), vec2<f32>(0.82, 0.78));
				fixture_boost = max(strip1, strip2) * 2.1;
			} else {
				let cd = vec2<f32>((u_back - 0.5) * max(aspect, 0.85), (u_depth - 0.42) * 1.15);
				let rad = length(cd);
				let disc = 1.0 - smoothstep(0.15, 0.19, rad);
				let halo = 1.0 - smoothstep(0.18, 0.52, rad);
				fixture_boost = disc * 2.2 + halo * 0.24;
			}
		} else if (is_floor) {
			surf_col = pal.floor_col;
		} else {
			if (!is_office) {
				if (r3.x < 0.45) {
					let art_x = 0.30 + r3.y * 0.40;
					let frame = im_box(vec2<f32>(u_back, v_vert), vec2<f32>(art_x - 0.15, 0.52), vec2<f32>(art_x + 0.15, 0.80));
					surf_col = mix(surf_col, vec3<f32>(0.24, 0.19, 0.14), frame * 0.75);
				} else if (r3.x < 0.82) {
					let side = select(0.60, 0.06, r3.y < 0.5);
					let cab = im_box(vec2<f32>(u_back, v_vert), vec2<f32>(side, 0.10), vec2<f32>(side + 0.34, 0.86));
					let shelf_line = step(0.80, fract(v_vert * 6.5));
					surf_col = mix(surf_col, mix(vec3<f32>(0.12, 0.07, 0.04), vec3<f32>(0.34, 0.24, 0.16), shelf_line), cab);
				}
			} else {
				let board = im_box(vec2<f32>(u_back, v_vert), vec2<f32>(0.18, 0.48), vec2<f32>(0.82, 0.82));
				let cabs = im_box(vec2<f32>(u_back, v_vert), vec2<f32>(0.08, 0.10), vec2<f32>(0.92, 0.38));
				surf_col = mix(surf_col, vec3<f32>(0.86, 0.90, 0.94), board * 0.85);
				surf_col = mix(surf_col, vec3<f32>(0.14, 0.17, 0.22), cabs * 0.85);
			}
		}

		let face_gain = select(select(select(0.62, 0.38, is_floor), 0.36, is_ceil), 0.52, is_side);
		var room_emit = surf_col * pal.light_col * (face_gain * lamp_falloff * corner_ao) + pal.light_col * fixture_boost;

		let z_mid = -rz * (0.34 + r3.y * 0.22);
		let t_mid = (z_mid - p.z) / d.z;
		if (t_mid > 0.0 && t_mid < t) {
			let mid_pos = p.xy + d.xy * t_mid;
			if (abs(mid_pos.x) < rx && abs(mid_pos.y) < ry) {
				let mx = (mid_pos.x / rx) * 0.5 + 0.5;
				let my = (mid_pos.y / ry) * 0.5 + 0.5;
				var furn_mask: f32 = 0.0;
				var furn_emit = vec3<f32>(0.0, 0.0, 0.0);
				let furn_tint = select(vec3<f32>(0.028, 0.022, 0.018), vec3<f32>(0.03, 0.04, 0.055), is_office);

				if (is_office) {
					let desk = im_box(vec2<f32>(mx, my), vec2<f32>(0.10, 0.0), vec2<f32>(0.90, 0.32));
					let mon1 = im_box(vec2<f32>(mx, my), vec2<f32>(0.20, 0.32), vec2<f32>(0.44, 0.52));
					let mon2 = im_box(vec2<f32>(mx, my), vec2<f32>(0.56, 0.32), vec2<f32>(0.78, 0.50));
					furn_mask = max(desk, max(mon1, mon2));
					if (r3.x > 0.40) {
						let scr = im_box(vec2<f32>(mx, my), vec2<f32>(0.22, 0.34), vec2<f32>(0.42, 0.50));
						furn_emit = furn_emit + vec3<f32>(0.22, 0.48, 0.82) * (scr * 0.65);
					}
				} else {
					let furn_layout = fract(r1.x * 3.17 + r2.y * 2.41);
					if (furn_layout < 0.5) {
						let table = im_box(vec2<f32>(mx, my), vec2<f32>(0.16, 0.0), vec2<f32>(0.70, 0.27));
						let sofa = im_box(vec2<f32>(mx, my), vec2<f32>(0.22, 0.24), vec2<f32>(0.64, 0.42));
						let lamp_stem = im_box(vec2<f32>(mx, my), vec2<f32>(0.785, 0.0), vec2<f32>(0.805, 0.56));
						let lamp_shade = im_box(vec2<f32>(mx, my), vec2<f32>(0.73, 0.54), vec2<f32>(0.86, 0.67));
						furn_mask = max(max(table, sofa), max(lamp_stem, lamp_shade));
						furn_emit = furn_emit + pal.light_col * (lamp_shade * 1.15);
					} else {
						let cord = im_box(vec2<f32>(mx, my), vec2<f32>(0.490, 0.70), vec2<f32>(0.510, 1.0));
						let shade = im_box(vec2<f32>(mx, my), vec2<f32>(0.39, 0.60), vec2<f32>(0.61, 0.71));
						let table = im_box(vec2<f32>(mx, my), vec2<f32>(0.22, 0.0), vec2<f32>(0.78, 0.30));
						furn_mask = max(cord, max(shade, table));
						let bulb = im_box(vec2<f32>(mx, my), vec2<f32>(0.42, 0.59), vec2<f32>(0.58, 0.65));
						furn_emit = furn_emit + pal.light_col * (bulb * 1.65);
					}
				}

				if (furn_mask > 0.01) {
					let lit_furn = furn_tint * pal.light_col * 0.35 + furn_emit;
					room_emit = mix(room_emit, lit_furn, furn_mask * 0.95);
				}
			}
		}

		if (is_office) {
			let drop_frac = 0.22 + r2.x * 0.34;
			if (uv.y > 1.0 - drop_frac) {
				let slat = 0.65 + sin(uv.y * 150.0) * 0.35;
				room_emit = mix(room_emit, pal.light_col * (0.22 * slat), 0.74);
			}
		} else {
			let pleat = 0.70 + sin(uv.x * 68.0 + r1.y * 6.28) * 0.30;
			let drape_l = 0.11 + r2.x * 0.14;
			let drape_r = 0.11 + r2.y * 0.14;
			let edge_mask = 1.0 - smoothstep(drape_l - 0.015, drape_l + 0.01, uv.x) *
				smoothstep(drape_r - 0.015, drape_r + 0.01, 1.0 - uv.x);
			if (edge_mask > 0.01) {
				let fg_emit = pal.light_col * mix(vec3<f32>(0.14, 0.11, 0.08), vec3<f32>(0.26, 0.22, 0.18), r3.y) * pleat;
				room_emit = mix(room_emit, fg_emit, edge_mask * 0.82);
			}
		}

		near_col = room_emit * vig_factor * glass_transmit * room_bright;
	}

	let lod_fade = smoothstep(18225.0, 30625.0, dist_sq);
	return mix(near_col, far_col, lod_fade);
}

@fragment
fn fs_window(in: VertexOut) -> @location(0) vec4<f32> {
	let pbr_draw = static_palette_entry(in.mat_id);
	let em_texel = textureSample(emissive_tex, base_samp, in.uv);
	let mode_id = u32(max(pbr_draw.pbr_params.w, 0.0) + 0.5);

	let to_eye = camera.eye.xyz - in.world_pos * camera.eye.w;
	let dist = length(to_eye);
	let dist_sq = dot(to_eye, to_eye);
	let view_dir = select(vec3<f32>(0.0, 0.0, 1.0), to_eye / dist, dist > 0.0001);
	let ray_world = -view_dir;

	let geom_n = normalize(in.world_normal);
	let base_color = eval_window_albedo(mode_id, geom_n, ray_world, dist_sq, in.uv);
	let mat_metal = clamp(pbr_draw.pbr_params.x, 0.0, 1.0);
	let mat_rough = clamp(pbr_draw.pbr_params.y, 0.04, 1.0);

	let night_t = clamp(atmo.fog_color.w / 1.25, 0.0, 1.0);
	let v_depth = csm_view_depth(in.world_pos);
	var shadow_vis = 1.0;
	if (v_depth > 0.0 && v_depth < csm.light_dir.w && night_t < 0.88) {
		shadow_vis = sample_csm_shadow(in.world_pos, in.world_normal);
	}
	let eff_shadow = mix(shadow_vis, 1.0, night_t * 0.85);

	let street_lit = eval_street_lights(
		in.world_pos,
		geom_n,
		view_dir,
		base_color,
		mat_metal,
		mat_rough,
		0.0,
		dist,
	);

	let em_raw = pbr_draw.emissive_cutoff.rgb * em_texel.rgb * atmo.fog_color.w;
	let window_em = eval_window_emission(mode_id, geom_n, ray_world, dist_sq, in.uv) * em_raw;
	let glass_coord = (in.world_pos.x + in.world_pos.z + in.world_pos.y * 1.18) * 0.22;
	let glass_fw = abs(dpdx(glass_coord)) + abs(dpdy(glass_coord));

	if (atmo.hemi_ground.w > 0.5) {
		// 80s Cel/Gouache Window: posterized warm room flat + twin diagonal white/sky glass reflection bands!
		let room_lum = max(window_em.r, max(window_em.g, window_em.b));
		let room_hue = select(vec3<f32>(1.0, 0.78, 0.48), window_em / max(room_lum, 1e-4), room_lum > 0.002);
		let cel_room = room_hue * (smoothstep(0.03, 0.10, room_lum) * 0.34 + smoothstep(0.18, 0.34, room_lum) * 0.58 + room_lum * 0.28);

		let bands = anime_glass_bands(glass_coord, glass_fw);
		let sky_pane = mix(vec3<f32>(0.10, 0.18, 0.38), atmo.sky_mid.rgb * 0.85 + vec3<f32>(0.04, 0.07, 0.16), 1.0 - night_t * 0.72);
		let band_col = mix(vec3<f32>(0.78, 0.88, 1.05), atmo.glow_color.rgb + vec3<f32>(0.65, 0.62, 0.68), atmo.sky_sun_dir.w * 0.55);
		var a_lit = base_color * 0.45 + sky_pane * (0.42 + 0.38 * eff_shadow) +
			band_col * (bands * mix(0.42, 0.16, night_t)) +
			anime_posterize_light_pool(street_lit, 0.5) * 0.85 +
			cel_room * 1.15;
		a_lit = anime_apply_aerial_haze(a_lit, dist, view_dir);
		let a_exp = a_lit * atmo.params.z;
		let a_srgb = anime_tonemap_srgb(a_exp);
		let a_hdr = min(max(a_exp - vec3<f32>(0.95), vec3<f32>(0.0)) * 0.32, vec3<f32>(0.65));
		return vec4<f32>(a_srgb + a_hdr, 1.0);
	}

	let direct_lit = shade_pbr_shadowed(
		in.world_pos,
		geom_n,
		view_dir,
		base_color,
		mat_metal,
		mat_rough,
		eff_shadow,
	);
	let ibl_lit = eval_hemisphere_ibl(
		geom_n,
		view_dir,
		base_color,
		mat_metal,
		mat_rough,
	);

	var lit = direct_lit + ibl_lit + street_lit + window_em;
	lit = apply_aerial_fog(lit, dist, view_dir);

	let mapped = aces_tonemap(lit * atmo.params.z);
	let srgb = min(linear_to_srgb(mapped), vec3<f32>(0.97, 0.97, 0.97));
	return vec4<f32>(srgb, 1.0);
}
`
