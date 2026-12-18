# street-nsgo

![street-nsgo — Rainy Night Shotengai (80s Cel-Anime + Wet SSR)](images/shotengai-rain-night.png)

A **pure-Go native 3D townscape & architectural client** (zero hand-written C / no `cgo`) built on [`nsgo`](https://github.com/nsgo-dev/nsgo) and [`nsgo-game`](https://github.com/nsgo-dev/game), driving **WebGPU / WGSL** directly from Go across a 16 km view frustum.

`street-nsgo` renders the full procedural Japanese townscape — sloped *Shotengai* commercial promenade, six *ikkodate* detached-house archetypes, `±11.8 km` 4-track elevated railway viaduct, dynamic street traffic, and 1:1 monumental architectural landmarks (**The Stack** & **Highrise House** dual skyscrapers) — with real-time switching between **Physical PBR** and **80s Gouache + Cel-Anime** rendering pipelines at 60 fps.

> Web counterpart (Three.js WebGPU / TSL): **<https://blenderworks.lumixraku.org>** ([`street-web`](https://github.com/abenoharukas/street-web))  
> Detailed frame-by-frame rendering architecture (简体中文): **[`ARCH.md`](ARCH.md)**

---

## Gallery (Native Go + WebGPU / WGSL Hardware Captures)

| Shotengai Slope — Day (`80s Cel-Anime`) | 4-Track Elevated Railway & Podium (`80s Cel-Anime`) |
| :---: | :---: |
| ![Shotengai Day Cel](images/shotengai-day-cel.png) | ![Railway Viaduct Cel](images/railway-viaduct-cel.png) |

| Wide Townscape Skyline — Sunset (`80s Cel-Anime`) | Hilltop Panorama — Dusk (`Physical PBR`) |
| :---: | :---: |
| ![Skyline Sunset Cel](images/skyline-sunset-cel.png) | ![Hilltop Dusk PBR](images/hilltop-dusk-pbr.png) |

---

## Key Engineering & Rendering Highlights

- **Pure-Go Native Client + WebGPU / WGSL (Zero `cgo`)** — Breaks the "Go is backend-only" convention: windowing, native HUD controls (`clockDial`, switches, sliders), asset decoding (`EXT_meshopt_compression` + `KHR_mesh_quantization`), spatial culling, lighting systems, and WGSL render passes all run in pure Go.
- **Dual Real-Time Style Pipeline (`Physical PBR` ↔ `80s Gouache + Cel-Anime`)**
  - **PBR**: Cook-Torrance direct sun/moon lighting, static PMREM-equivalent hemisphere IBL, Cascaded Shadow Maps (CSM), SSAO, Stephen Hill ACES Filmic tonemapping, and HDR Bloom.
  - **80s Cel-Anime**: Distance-gated triplanar gouache brushwork & paper grain, derivative-antialiased 3-band cel shading, `1/z` colored-pencil & cel ink outlines (`anime_gbuf`), half-res 9-tap bloom + tilted star flares, and Rostrum-stand film halation.
- **Multi-Tier `StaticMegaBatch` & `0.00 ms` Cached Software Hi-Z Occlusion** — Merges tens of thousands of static townscape and skyscraper instances into spatial chunks (`24 km` pinned terrain, `256 m` hero towers, `36×64 m` Shotengai Hi-Z blocks), collapsing untextured materials per cell into a single draw call via per-vertex `mat_id` and reusing cached visibility sets on stationary frames.
- **1 m 3D Voxel Ray Occlusion (`600×288×600`) + Hybrid `Baked` / `Realtime` Lighting** — Combines 1,024 active 3D point lights (clustered from `Emissive_Realtime_*` street lamps, *chochin* lanterns, garden poles, and arcade fixtures with voxel visibility) with The Stack's 64-circuit schedule system and Highrise House's `64×128` razor-sharp per-room interior lightmap (`Emissive_Baked_*`).
- **Zero-Triangle Ray-Box 3D Window Interior Mapping (`window_parallax.go`)** — Per-window randomized 3D rooms, ceiling lights, mid-depth furniture/monitor silhouettes, curtains/blinds, and Fresnel sky reflections evaluated entirely in WGSL with smooth distance LOD fade (`135–175 m`).
- **Engine-Level Reversed-Z (`Depth32Float`) & Automatic Coplanar Z-Fighting Resolution** — Full `0.25 m → 16,000 m` Reversed-Z depth precision paired with `ResolveStaticCoplanarConflicts` (automatic closed-manifold backface culling promotion, `±5 mm` self-crossing beam separation, and ULP-scaled NDC `DepthLayer` ordering for road markings and architectural facades) — zero per-model Z-fighting hacks.
- **Wet-Road Screen-Space Reflections (SSR) & Hardware Early-Z Volumetric Sky** — Half-res world-depth prepass for rainy asphalt reflections, plus deferred procedural 3D cumulus skybox (`clip.z = 0.0`, `CompareGreaterEqual`) skipping 60–75% of occluded screen fragments via Apple Silicon TBDR / Early-Z.

---

## Build & Run

Requires **Go 1.27+** and sibling/submodule assets (`blender-works` optimized GLBs and `street-web/share` procedural townscape stream):

```bash
# Build and launch the native desktop client (1280×820, 60 fps)
make run

# Or build standalone binary
go build -o street-nsgo .
./street-nsgo
```

### Headless GPU / Software Visual Regression Tests

`scene_data_test.go` runs the full WGSL rendering & post-processing stack headlessly via `gpu.NewHardwareRenderer` (with automatic software raster fallback):

```bash
# Fast procedural townscape + palette + railway span assertions
go test ./...

# Render 1280×800 hardware GPU showcase captures (Cel-Anime & PBR)
STREET_ANIME_DIR=/tmp/nsgo_shots go test -v -run TestRenderAnimeModeShowcase .
STREET_SYNC_VERIFY_DIR=/tmp/nsgo_shots go test -v -run TestRenderVillageAndRailwaySync .
```

---

## Controls

| Action | Control |
| :--- | :--- |
| **Look / Orbit** | Mouse drag |
| **Walk / Creative Flight** | `WASD` move (`1.7 m` eye height with stair/curb step-up) · `Space` jump · **Double-tap `Space`** toggle flight (`Space`/`E` climb, `Shift`/`Q` descend) |
| **Toggle `80s Cel` / `PBR`** | `C` or `9` (or HUD **80s Cel / 赛璐珞手绘** switch) |
| **Camera Presets** | `1` / `2` / `0` / `8` (or top-right HUD view buttons + scripted **Tour**) |
| **Time of Day** | `3`–`7` presets or drag the 24-hour **Clock Dial** |
| **Atmosphere & PostFX** | HUD switches for **CSM Shadows**, **SSAO + Bloom**, **Distance Fog**, **Rain / 下雨天**, and **Exposure** |

---

## Source Layout

| File | Responsibility |
| :--- | :--- |
| [`main.go`](main.go) | Window lifecycle, native HUD (`clockDial`, switches, telemetry), Minecraft-style Walk/Fly controller, and traffic/tour simulation loop |
| [`scene_data.go`](scene_data.go) | Procedural street stream (`street_stream_v2.nstr`), `EXT_meshopt_compression` + `KHR_mesh_quantization` GLB loader, palette & emissive calibration |
| [`renderer.go`](renderer.go) | Frame-budgeted GPU upload, multi-tier `StaticMegaBatch`, Hi-Z occlusion, CSM shadows, wet-road SSR, PBR/Cel forward passes, and `PostStack3D` |
| [`atmosphere.go`](atmosphere.go) | `Emissive_<Baked\|Realtime>_*` material router, 64-circuit Stack lights, `64×128` Highrise room lightmap, 1,024-light 3D cluster system, and `600×288×600` voxel grid |
| [`sky_atmosphere.go`](sky_atmosphere.go) | 24-hour keyframes, blue-hour/moonlight directional transitions, hemisphere IBL, and Early-Z procedural volumetric cloud skybox |
| [`anime_style.go`](anime_style.go) | 80s Gouache + Cel-Anime 5-track material tagging, `365 m` 1x style G-Buffer, colored-pencil ink outlines, and Rostrum film halation |
| [`window_parallax.go`](window_parallax.go) | Single-quad tangent-space Ray-Box 3D interior parallax mapping shader (`StaticPipeCustom2`) |
| [`ARCH.md`](ARCH.md) | Complete step-by-step rendering architecture & mathematical design notes |
