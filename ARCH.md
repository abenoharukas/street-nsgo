# Street-NSGo 渲染架构文档

本文档记录 `street-nsgo` 基于 `nsgo-game` (`render3d` / `gpu`) 的完整实时渲染管线、昼夜天气系统、自定义 Shader（灯笼、路灯辉光、窗户 3D 视差）以及远近纹理清晰度与性能优化的实现原理。

---

## 1. 整体架构与模块划分

| 文件 | 职责 |
| :--- | :--- |
| [main.go](file:///Users/raku/repos/others/street-nsgo/main.go) | 窗口、输入控制（Walk/Fly 相机、1/2/0 机位、3–7 时间快捷键）、UI 面板与主循环调度 |
| [scene_data.go](file:///Users/raku/repos/others/street-nsgo/scene_data.go) | 程序化街道流（`--hide-plots` 地块避让、逐实例调色板与发光校准）与 `.optimized.glb`（`EXT_meshopt_compression` + `KHR_mesh_quantization`）场景解析、材质预处理、Highrise 菱格斜梁世界空间去共面、`DetailTier` 提取 |
| [renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go) | GPU 资源初始化、分帧贴图上传、三级空间分块静态合批（`StaticMegaBatch`）、`vs_main` 屏幕不变 NDC 深度分层、Hi-Z 遮挡剔除、CSM 阴影、湿路面 SSR、前向 PBR / 80s Cel 绘制、`Emissive_Realtime_*` 灯具 3D 光源提取与 `PostStack3D` 后处理 |
| [sky_atmosphere.go](file:///Users/raku/repos/others/street-nsgo/sky_atmosphere.go) | 24 小时气象关键帧、蓝调/月光主光与晚霞方向计算、静态 PMREM 等价漫反射环境光（`eval_hemisphere_ibl`）、利用硬件 Early-Z 的延后程序化天空盒（含云顶包络提前剔除）与 `ACESFilmicToneMapping` |
| [atmosphere.go](file:///Users/raku/repos/others/street-nsgo/atmosphere.go) | 统一 `Emissive_<Baked\|Realtime>_*` 材质分类路由、The Stack 64 路 `Baked` 分组电路（`stackLightSystem`）、Highrise House 混合照明系统（`highriseLightSystem`）、全镇 + 双塔 `Realtime` 1024 盏 3D 光源系统（`streetLightSystem`）以及 1m 3D 体素遮挡网格（`voxelOccSystem`，`600×288×600`） |
| [anime_style.go](file:///Users/raku/repos/others/street-nsgo/anime_style.go) | 80 年代赛璐珞水粉（Gouache + Cel）双轨表面着色（按距离/Nyquist 按需计算水粉笔触）、365m 视锥裁剪 1x 描边 G-Buffer、天空/远景提前退出的彩铅描边以及硬件双线性 5-tap 胶片光晕与摄影台合成管线 |
| [window_parallax.go](file:///Users/raku/repos/others/street-nsgo/window_parallax.go) | 商店街建筑窗户的程序化 3D 视差室内映射 Shader（`StaticPipeCustom2`） |
| [clock_dial.go](file:///Users/raku/repos/others/street-nsgo/clock_dial.go) | 右上角可拖拽 24 小时表盘 UI 组件 |
| [scene_data_test.go](file:///Users/raku/repos/others/street-nsgo/scene_data_test.go) | 街道流加载断言（多色村庄民宅调色板、发光校准、全图四线高架铁道跨度）与离屏硬件/软件 WGSL 光栅化视觉回归自检 |

---

## 2. 一帧是怎么渲染出来的（Step-by-Step）

### 阶段 A：启动期场景加载与静态合批（一次性 / 分帧）
1. **程序化街道流地块避让、实例着色与双主体建筑加载**（[scene_data.go](file:///Users/raku/repos/others/street-nsgo/scene_data.go)）
   - 默认优先加载 `model_viewer/assets/the_stack.optimized.glb` 与 `highrise_house.optimized.glb`（由 `nsgo-game/pkg/gltf` 原生解码 `EXT_meshopt_compression` 与 `KHR_mesh_quantization`，缺失时自动回退至 `works/*/out/*.glb`）。
   - 调用 `export_street_stream.mjs` 生成程序化城镇时：
     - 若存在 `Highrise House`（默认放置在 Plot A2：`(-264.3, 0.14, -1.5)`，`yaw = π`），自动传入 `--hide-plots 1` 隐藏该地块的低模占位街区 `plotFillers.get(1)`（缓存升级为 `street_stream_v2.nstr` / `street_stream_hr_v2.nstr`，同时校验 `offline_emissive.json` 与 `.glb` 修改时间），与 Web 版 `reservedPlots` 保持一致；
     - 完整保留 `InstancedMesh.instanceColor` 逐实例调色板（`distant_proxy_body#<hex>` 12 色当代日本住宅外墙、`distant_proxy_roof#<hex>` 8 色五类坡屋顶/平屋顶），以及四面错落窗户（`distant_win_dark/warm/cool`）、街灯亮点（`distant_street_lamp`）、拓扑连通灰色干道网（`distant_road_asphalt` / `distant_urban_ground`）与 `z = 124` 全图贯穿 `±11,800m` 四线高架铁道及 `スタック前駅`；
     - 对 `offline_emissive.json` 中显式标定为 `0.0` 的非背光木质招牌（如 `shop_fascia_0, 3, 8, 12, 31`）保持夜间零自发光，仅点亮真实发光窗户、灯箱与街灯。
   - 按实例区间严格切分三套子场景：商店街与外围城镇（`[0, TowerInstStart)`）、The Stack（`[TowerInstStart, TowerInstEnd)`）与 Highrise House（`[HighriseInstStart, HighriseInstEnd)`）。
   - 解析节点 `DetailTier`（0–3 级细节），并对 `window_lit*` 材质把白天 `BaseColor` 压暗为深色反光玻璃（`Roughness = 0.08, Metallic = 0.12`），避免白天出现贴图自带的假亮色。
2. **分帧上传贴图与 Mipmap 生成**（[renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go)）
   - `StepUpload` 每帧按预算将 CPU 图像上传到 GPU，所有贴图均开启 `Mipmaps: true` 并按材质用途区分 `SRGB` / 线性空间（法线、金属粗糙度走线性）。
3. **材质调色板与多级空间分块 `StaticMegaBatch` 合批**（[renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go)）
   - 材质参数写入 `paletteSlots`：
     - `CustomTag`（`pbr_params.w`）：商店街湿滑地面标记（`1.0`，自动排除 `distant_*` 远景网格）或窗户 3D 视差模式（`1..5`），并在高位编码 80s 赛璐珞/水粉材质类别（`animeKind*`）；
     - `DepthLayer`（引擎 `render3d.StaticPaletteSlot.DepthLayer`）：由引擎 `render3d.ResolveStaticCoplanarConflicts` 在 `BuildStaticMegaBatch` 时自动检测跨材质世界空间共面并推导层次（同时支持读取 glTF 材质 `extras.depthLayer` 显式钉死层级，详见第 6 节）。
   - 配合 `camFarPlane = 16000m` 远裁剪面，所有静态图元按空间跨度分多级网格合并进 `render3d.StaticMegaBatch`（无贴图不透明材质在同一空间格内通过逐顶点 `mat_id` 合并为 **1 次 Draw Call**）：
     - 全图地形（`ground`）：`24000×24000m` 常驻块（`StaticFlagPinned`），保证地平线永不闪断，且在赛璐珞描边 `anime_gbuf` 中保留山体深度遮挡；全图长跨度四线高架箱梁与远端 `> 2.4km` 桥墩分别按 `24000×24000m` / `1200×1200m` 视锥分块（`StaticFlagSkipOcclusion`），连通灰色干道与地块平铺贴花标记为 `streetCatFlatOverlay`（在 `anime_gbuf` 中直接跳过）；
     - 双主体摩天楼（`The Stack` 与 `Highrise House`）：`256×256m` 视锥分块（`streetCatHeroTower` + `StaticFlagSkipOcclusion`），背对镜头时在主通道与 `anime_gbuf` 同步视锥剔除，超出 `365m` 时在 `anime_gbuf` 自动剔除；
     - 外围 `±2,280m` 村庄蔓延区采用 `240×240m` 视锥分块（`streetCatDistantSprawl`），核心区空地填充街区（`distant_*`）采用 `180×180m` 分块，核心商店街保持 `36×64m` 精细 Hi-Z 遮挡分块。
   - 按渲染状态拆分为不同管线桶（`Pipeline Bucket`）：
     - `StaticPipeOpaque` / `StaticPipeDoubleSided` / `StaticPipeAlphaMask`：常规不透明与镂空建筑/地面/植被
     - `StaticPipeCustom0`（`lanternPipe`）：灯笼/提灯和纸透光 Shader
     - `StaticPipeCustom1`（`lampPipe`）：球形街灯及花园立杆路灯（`Emissive_Realtime_Warm_Garden*`）HDR 辉光 Shader
     - `StaticPipeCustom2`（`windowPipe`）：窗户 3D 视差室内映射 Shader
     - `StaticPipeAlphaBlend` / `StaticPipeAdditive`：大楼玻璃幕墙、光晕等半透明物体
4. **空间加速结构与 `Baked` / `Realtime` 光源构建**
   - 64m 合并阴影网格（`StaticShadowGrid`）、48m 湿路面 SSR 深度网格（`ssrDepthCells`）、64m 软件 Hi-Z 遮挡体（`occluders`）、1m 分辨率 3D 体素遮挡网格（`voxelOccSystem`，`X ∈ [-460, 140)` 共 `600×288×600` 位图，约 12.4 MB，完整覆盖商店街、The Stack 与 Highrise House 东西双塔，且自动排除 `Emissive_*` 灯具与 `distant_*` 远景代理网格）。
   - 按统一材质命名契约 `Emissive_<Baked|Realtime>_*` 自动分流：
     - `Baked` 材质进入 The Stack 64 层 Y-Slice 室内电路（`stackLightSystem`）与 Highrise House `64×128` 房间光照贴图 / 裙楼商场暖光（`highriseLightSystem`）；
     - `Realtime` 材质（如花园立杆灯与花坛灯环 `Emissive_Realtime_Warm_Garden*`、拱廊嵌入灯 `Emissive_Realtime_*_Arcade*`）与商店街近景发光体一并经 `render3d.ExtractEmissiveClusterLights` 自动聚类为真实 3D 点光源，注入全镇 128 段 Z-Slice 3D 光源系统（`streetLightSystem`）；外围数千扇 `distant_win_*` 与 `distant_street_lamp` 仅走自发光与赛璐珞发光材质桶（`animeKindLuminous`），不挤占近景 1,024 盏 3D 点光配额。

### 阶段 B：每帧大气与动态光源更新
1. **24 小时大气与蓝调/月光主光插值**（[sky_atmosphere.go](file:///Users/raku/repos/others/street-nsgo/sky_atmosphere.go)）
   - `SampleAtmosphere(hour)` 对齐 Web 版的 12 个 `TIME_KEYFRAMES`：
     - 蓝调时刻（`18:00–20:05`，峰值 `18:45`）平滑切向西方 `-112°`、`25°` 仰角的 `#7aaeff` 暮光主方向光（强度 `0.78`），深夜平滑过渡至 `#8eb4eb` 月光主光（强度 `0.48`），保证屋顶、山坡与建筑体块在傍晚/夜间依然立体清晰。
     - `eval_hemisphere_ibl` 同时累加半球天光漫反射与对齐 Web 版静态 PMREM 天空球的 `env_diff` 漫反射环境光（随 `envIntensity` 缩放），避免背光面、地面与外围民宅在蓝调/夜间死黑。
2. **双塔大楼与全镇 `Baked` / `Realtime` 灯光刷新**（[atmosphere.go](file:///Users/raku/repos/others/street-nsgo/atmosphere.go), [renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go)）
   - 当时间或相机位置变化时刷新：
     - `stackLightSystem.Update`：按 24 小时作息曲线更新 The Stack 64 路 `Baked` 分组电路与 3D 室内光源。
     - `highriseLightSystem.Update`：烘焙 Highrise House 双塔 `64×128` `Baked` 房间亮度纹理、裙楼商场 `podium_glow` 与可选 `sky_garden_glow`。
     - `streetLightSystem.Update`：按相机距离与优先级动态筛选最多 1,024 盏实时 3D 灯光（同时涵盖商店街路灯/灯笼/招牌以及 The Stack、Highrise House 中所有 `Emissive_Realtime_*` 室外花园灯与拱廊灯）。

### 阶段 C：可见性剔除与级联阴影缓存（CSM）
1. **CSM 级联阴影缓存**（[renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go)）
   - 仅当相机移动、时间变化或开关阴影时重绘阴影贴图，静止帧零额外阴影开销。
2. **软件 Hi-Z 遮挡剔除 + 赛璐珞 365m 专用可见集缓存**（[renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go)）
   - 相机未移动时直接复用上一帧 `visSet`（及赛璐珞模式下的 `animeVisSet`）绘制列表（`0.00 ms` CPU）。
   - 相机移动时，将 `185m` 内且在视锥内的遮挡块光栅化到软件深度金字塔（`OcclusionBuffer`），主通道调用 `megaBatch.FilterVisible` 生成全视距 `visSet`；若开启 `AnimeMode`，复用同一 `OcclusionBuffer` 以 `365m` 远裁剪面与 `animeGBufCategoryMaxDist` 过滤出轻量级 `animeVisSet`（剔除 `> 365m` 远景村庄/摩天楼/桥墩及共面道路贴花）。

### 阶段 D：湿路面 SSR 预通道（雨天开启时）
- 当 `Rain > 0` 且视野内存在湿润路面时，先渲染半分辨率世界坐标深度缓冲（`ssrDepthPipe` + `ssrOccDepthPipe`），供后续屏幕空间反射光线步进使用，避免水面自相交。

### 阶段 E：主场景前向渲染（4x MSAA）与赛璐珞双轨后处理
主 RenderPass 按以下顺序绘制：
1. **不透明与镂空写深度管线桶**（[renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go)）
   - `Opaque` / `DoubleSided` / `AlphaMask`：执行 `shade_street_surface`；在 PBR 模式下累加 CSM 阴影、Cook-Torrance 直接光、半球 IBL、双塔与商店街 3D 灯光及湿润路面；在 80s 赛璐珞模式下**直接跳过冗余的 PBR BRDF 与半球 IBL 计算**，仅将按距离与 Nyquist 频率门控的水粉笔触、色阶阴影及 3D 局部灯光送入 `shade_anime_surface`。
   - `Custom0`（灯笼）：中心灯泡高光 + 和纸次表面散射渐变。
   - `Custom1`（球形街灯）：在真实表面上叠加 HDR 光晕，使其能量越过光晕阈值。
   - `Custom2`（窗户视差）：运行 [window_parallax.go](file:///Users/raku/repos/others/street-nsgo/window_parallax.go) 的单面 3D 房间盒 Raycast（赛璐珞模式下同样跳过冗余 PBR/IBL）。
2. **利用硬件 Early-Z 的延后程序化天空盒**（`fs_sky` in [sky_atmosphere.go](file:///Users/raku/repos/others/street-nsgo/sky_atmosphere.go)）
   - 在所有写深度的不透明/镂空几何体之后、透明玻璃幕墙（`AlphaBlend` / `Additive`）之前，以 `clip.z = 0.0` + `CompareGreaterEqual`（Reversed-Z 下经 `render3d.DepthStencilEqualState(..., streetReversedZ)`，`DepthWrite: false`）绘制天空盒。Apple Silicon TBDR 与硬件 Early-Z 自动跳过 60%–75% 被建筑和地面遮挡的屏幕采样点，配合云层高度包络提前返回，大幅降低 3D 体积积云（`sky_puffs3`）片元开销，同时保证透明幕墙背后的天空正常透出。
3. **半透明玻璃幕墙、湿路面反射叠加与雨丝**（`AlphaBlend` / `Additive` / `wetCoatPipe` / `wetCompPipe` / `DrawRain`）
4. **80s 赛璐珞水粉后处理管线（`AnimeMode` 开启时）**（[anime_style.go](file:///Users/raku/repos/others/street-nsgo/anime_style.go)）
   - `street.anime_gbuf`：仅提交 `365m` 内 `animeVisSet` 批次（白天跳过发光贴图采样）；
   - `street.anime_ink`：对天空与 `>= 355m` 远景像素提前退出（省去邻域深度采样与法线归一化），描边权重在 `355m` 平滑归零，确保 `365m` G-Buffer 边界零接缝；
   - `street.anime_glow_h` / `glow_v` / `stand`：采用硬件双线性配对 5-tap 高斯模糊 + 8-tap 十字星芒与对角双线性摄影台胶片光晕合成。
5. **色调映射与输出**：PBR 模式采用 Stephen Hill `ACESFilmicToneMapping` + `PostStack3D` HDR Bloom（`Threshold = 0.86, Intensity = 0.26`）；赛璐珞模式使用保留高饱和海报色的柔和肩部曲线与胶片红琥珀色 Halation 晕染。

### 阶段 F：后处理与 UI
- `render3d.PostStack3D` 执行 **SSAO（环境光遮蔽）+ HDR Bloom**（`Threshold = 0.86, Intensity = 0.26`，主要让路灯与灯笼核心产生柔和光晕），最后叠加 24 小时表盘与调试 HUD。

---

## 3. 为什么远处的招牌文字自然变糊、走近时又很清晰？

这并不是额外写了一套“文字模糊特效”，而是现代 GPU 纹理采样管线在 `street-nsgo` 中正确配置后的物理结果，由以下三部分共同作用：

1. **全贴图生成 Mipmap 金字塔 + 三线性过滤（最核心原因）**
   - 在 [renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go#L1600-L1605) 与 [renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go#L1678-L1683) 上传贴图时，全部开启了 `Mipmaps: true`（例如 1024×1024 的招牌贴图会自动生成 512、256、128、64… 直到 1×1 的多级缩略图）。
   - 采样器使用 `render3d.SamplerLinearRepeat()`（[renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go#L1044-L1047)），开启线性过滤与 Mipmap 级别间线性插值（Trilinear Filtering）。
   - **远处看招牌时**：一块招牌在屏幕上只占几十个像素，相邻屏幕像素对应的 UV 跨度很大（硬件自动计算 `dpdx(uv)` / `dpdy(uv)`）。GPU 会自动选择较粗糙的 Mipmap 层级（如 64×64）进行采样——文字笔画自然柔和模糊，同时彻底消除了远景文字闪烁、锯齿和摩尔纹。
   - **走近看招牌时**：招牌占据屏幕数百像素，UV 导数变小，GPU 平滑过渡到 Mip 0 原始高分辨率贴图，日文/英文笔画边缘立刻变得锐利清晰。

2. **近距离才开启切线空间法线扰动**
   - 在 [renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go#L77-L79) 中，只有当片元距离相机 `< 52.0m` 时才计算 `eval_cotangent_normal`（法线贴图微表面凹凸）。远景省去屏幕空间偏导数与 TBN 矩阵运算，近景招牌边框和墙面质感则保持清晰立体。

3. **分级细节剔除保障流畅度（60 fps）**
   - 配合 `StaticMegaBatch`（将上万个绘制调用合批后按材质/管线高效提交）、静止帧零 CPU 剔除缓存、以及 `FilterVisible` 中的 `TierMaxDist: {0, 220, 95, 95}` 与小物体屏幕占比剔除（`MinScreenRatio: 0.0085`），即使在全 4x MSAA + 1398 盏 3D 灯光 + 窗户视差下也能稳定流畅运行。

---

## 4. 窗户 3D 视差室内映射（Interior Mapping）原理

在 [window_parallax.go](file:///Users/raku/repos/others/street-nsgo/window_parallax.go) 中，我们将 6 类窗户材质通过 `CustomTag` 路由到 `StaticPipeCustom2`，在不增加任何三角形的前提下实现室内纵深：

- **UV 分格随机化**：用 `floor(uv)` 作为房间编号种子，为每扇窗独立生成房间宽高比、深浅、壁纸色调、窗帘开合度或百叶窗高度。
- **单面 3D 盒求交（Ray-Box）**：将视线转换到窗户切线空间后，与虚拟房间盒（左右墙、天花板、地板、背墙）求交，并计算墙角 AO 与吸顶灯/办公灯带衰减。
- **中景家具剪影与前景遮挡**：在房间中段深度插入桌面/沙发/落地灯/吊灯/双屏显示器剪影，在玻璃平面叠加窗帘褶皱或百叶窗条纹，再结合表层 Fresnel 天空反射。
- **距离 LOD 平滑退化**：`135m–175m` 之间平滑过渡为低开销的远景房间发光渐变，保证高处俯瞰与街道漫游时的性能。

---

## 5. 统一 `Baked` / `Realtime` 灯光命名契约与双塔混合照明架构

为对齐 Web 版（`streets/web/atmosphere.js`）与最新导出的 `.optimized.glb` 模型，`street-nsgo` 采用统一的发光材质命名解析器 `classifyEmissiveMaterial`（[atmosphere.go](file:///Users/raku/repos/others/street-nsgo/atmosphere.go)），严格区分“预烘焙分区室内光”与“自然点亮的实时 3D 光源”：

### 5.1 统一材质命名契约
```text
Emissive_<Baked|Realtime>_<Warm|Daylight|Cool>[_<Office|Apt|Mall|Podium|Garden|Arcade>][_G<NN>][_Web|_glTF]
```
（同时向下兼容旧版 `Stack_*`、`CeilingLight_*`、`PodiumCeilingLight_*` 别名）
- **`Baked`（预计算分区室内光）**：驱动按作息曲线亮灭的封闭室内或大进深内透分区（如 The Stack 办公/公寓层 `Emissive_Baked_*_Office_G01..G64`、Highrise 公寓房间 `Emissive_Baked_*_Apt_G01..G32`、裙楼商场内透 `Emissive_Baked_*_Podium`），以及灯具自身随所属分组电路同步亮灭的自发光材质。
- **`Realtime`（自然点亮的实时 3D 光）**：绝不写入预烘焙房间网格，而是由 [renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go) 的 `extractStreetEmissiveNodes` 扫描世界空间灯具几何体（兼容 `KHR_mesh_quantization` 节点缩放矩阵），按空间网格自动聚类出真实 3D 点光源并送入 `streetLightSystem`，结合 `600×288×600` `voxelOccSystem` 进行 1m 3D 体素射线遮挡与 PBR 受光计算。

### 5.2 上层住宅塔楼（`y > 38m`）：`64×128` 预计算房间光照贴图（`Baked`）
- **一对一房间网格映射**：双塔每层按 `4m` 开间划分为独立隔断房间：
  - `col 0..19` / `20..39`：南、北两侧长边外周房间；
  - `col 40..46` / `47..53`：东、西两端短边房间；
  - `row 0..63`：Tower 1 楼层 `f = floor((y - 34) / 4)`；`row 64..127`：Tower 2 楼层 `f + 64`（自动跳过避难层）。
- **从 `Baked` 灯具自动绑定电路**：`BuildFromScene` 通过 `toT1 = invT1 * inst.World` 将量化顶点精确还原至 Tower 1 局部米制坐标，仅扫描 `mode == "baked" && group >= 0`（`Emissive_Baked_(Warm|Daylight)_Apt_G01..G32`）吸顶灯网格落入的 `(col, row)` 房间格；时间变化时按作息曲线将亮灯颜色写入 `64×128` `RGBA8` 纹理 `house_room_tex`（`Nearest` 采样，零跨格渗色）。
- **视线半球法线步进**：因为 `build_house.py` 的 `_BOX_FACES` 导出的墙体/楼板原始顶点法线朝向墙体内部，Shader 中先将法线翻转至朝向相机的半球（`facing_n`），再把采样点向室内空气推进 `0.25m`（`sample_world = world_pos + facing_n * 0.25`），使内墙、天花板与地面精准采样所属房间亮度——**隔墙如刀切般干脆、绝不穿墙漏光到隔壁暗房间或外墙**。

### 5.3 下层裙楼商场（`Baked`）+ 露天花园与凯旋门拱廊（`Realtime` 真实 3D 光源）
- **裙楼三层玻璃商场（`7.9..25.8m`，`Emissive_Baked_*_Podium`）**：采用连续 `smoothstep` 垂直包络（`pilotis_env`、`mall_env`）驱动 `podium_glow`，商场内部每 `6m` 层高形成天花板至地面的柔和内透渐变，并在 `y = 25.2..25.82m` 平滑收零，配合 `floor_keep_dark` 保持 `y = 26.0m` 露天空中花园地面深色不泛白。
- **露天花园与避难层（`Emissive_Realtime_Warm_Garden*`）**：3m 立杆路灯与花坛灯环不仅走 `StaticPipeCustom1` 呈现 HDR Bloom 灯芯辉光，同时按 `4.0m × 3.8m` 网格聚类为高度抬升 `+0.55m`、半径 `18m` 的暖色真实 3D 点光源，自然照亮树冠、花坛石材与周边地面。
- **凯旋门拱廊与首层架空柱廊（`Emissive_Realtime_(Cool|Warm)_Arcade*`）**：拱顶与柱廊嵌入式圆盘灯按 `4.2m × 4.0m` 网格聚类为向下偏移 `-0.65m`、半径 `22m` 的真实 3D 点光源（仅保留 `0.24×` 微弱环境漫反射基底 `arcadeBounceScale`），配合沿视线半球表面法线外推的 `eval_voxel_visibility` 体素射线采样（消除水平屋面与圆弧拱腹的 1m 体素阶梯自遮挡），沿圆弧拱腹与立柱内侧产生平滑真实的物理受光衰减；双塔外立面 `Spandrel` 在 `y = 26..38m` 与 `y > 38m` 之间 **100% 连续一致、零明暗断层**。

---

## 6. 引擎级 Reversed-Z 与自动共面去冲突（零业务补丁）

`street-nsgo` 自身不保留任何针对特定模型或材质名的 Z-fighting 几何补丁，深度精度与共面消隐全部下沉至 `nsgo-game` 引擎（`pkg/math3d`、`pkg/scene3d`、`pkg/gltf`、`pkg/render3d`）：

1. **全管线 Reversed-Z 浮点深度（`scene3d.PerspectiveReversedProjection` + `Depth32Float` + `render3d.DepthHelpersWGSL`）**
   - [main.go](file:///Users/raku/repos/others/street-nsgo/main.go) 采用自然近裁剪面 `camNearPlane = 0.25m, camFarPlane = 16000.0m` 并开启 Reversed-Z（近平面 `1.0` → 远平面 `0.0`），配合 `gpu.FormatDepth32Float` 在千米级视距下彻底消除中远景深度精度坍缩与非共面贴墙构件（如外围村庄 `60mm` 偏移窗框）的闪烁。
   - 渲染管道统一复用引擎 `render3d.DepthStencilState` / `DepthStencilEqualState` / `ClearDepth`、`OcclusionBuffer.ReversedZ`、`PostStack3D` 自动投影矩阵识别以及 `render3d.DepthHelpersWGSL`（`linear_view_depth`、`depth_occludes`）。

2. **引擎自动静态共面冲突消解（`render3d.StaticMegaBatchOptions.ResolveCoplanar` + `DepthLayerWGSL`）**
   - [renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go) 在调用 `render3d.BuildStaticMegaBatch` 时直接开启 `ResolveCoplanar: true` 并传入 `PaletteSlots` / `Palette`，由引擎 `render3d.ResolveStaticCoplanarConflicts` 在合批期自动完成三类处理：
     1. **封闭外向流形自动升格为单面剔除**：`IsClosedOutwardMesh` 识别如 `Podium_Diamond_Grid` 等封闭向外绕序实体网格，将其从 `StaticPipeDoubleSided` 自动升格为 `StaticPipeOpaque`，消除 4x MSAA 下的细梁背面渗漏；
     2. **同材质交叉共面面片自动分离**：以平移/量化不变的局部 3D 网格与 2D 裁剪面积检测同材质自交叠共面区域（如斜交 `/` 与 `\` 菱格方梁），沿各自法线自动错开 `±5mm`；
     3. **跨材质共面自动推导 `DepthLayer`（兼支持 glTF `extras.depthLayer`）**：`scene_data.go` 通过 `gltf.Material.DepthLayer()` 读取资产显式标注，未标注材质则由引擎在 3D 空间网格中检测严格共面交叠的跨材质表面（如 `Concrete` / `Spandrel` / `LouvreMetal` 建筑外皮、道路基层 / 标线 / 镂空停止线）并按拓扑序写入 `StaticPaletteSlot.DepthLayer`，在 `vs_main` 经 `apply_depth_layer`（Reversed-Z 下按当前深度 ULP 等比缩放）完成零屏幕偏移的深度分层。

---

## 7. 无头硬件/软件离屏视觉自检（Headless Offscreen Render Verification）

为避免在不打开桌面窗口时“盲改”着色器，[scene_data_test.go](file:///Users/raku/repos/others/street-nsgo/scene_data_test.go) 提供了优先调用 `gpu.NewHardwareRenderer`（macOS Metal 离屏硬件光栅，无 GPU 环境自动回退至 `gpu.NewSoftwareRenderer`）的真实 WGSL 管线自检与全场景截图测试：

```bash
# Highrise 双机位快速回归验证（< 2s Metal 离屏）
STREET_OUT_DIR=/tmp/street_verify go test -v -run TestRenderHighriseVerification .

# 村庄低模民宅（12 色墙体 / 5 类屋顶 / 四面窗 / 灰色干道网）+ z=124 四线高架铁道与车站 PBR/Cel 同步验证
STREET_SYNC_VERIFY_DIR=/tmp/street_sync go test -v -run TestRenderVillageAndRailwaySync .

# 全场景（商店街 + The Stack + Highrise）5 张 1440×900 4x MSAA + CSM + SSAO + Bloom 展示截图（~7s）
STREET_SCREENSHOT_DIR=/tmp/street_shots go test -v -run TestRenderSceneScreenshots .
```

- 默认 `go test ./...` 会自动跳过离屏截图测试，仅校验程序化城镇流加载、多色调色板材质、发光校准与全图铁道跨度断言；
- 开启环境变量后，在真实 GPU 上完整运行 `Renderer` 的全部 WGSL 着色器与后处理栈，直接验证 `Baked` 分户/分组电路、`Realtime` 花园/拱廊 3D 点光、村庄多色民宅与四线高架铁道同步效果以及跨材质 `DepthLayer` 零 Z-fighting。

---

## 8. 80s 水粉背景 + 赛璐珞双轨表面与摄影台胶片后处理（下沉至 `nsgo-game/pkg/render3d`）

`AnimeMode`（`[anime_style.go](file:///Users/raku/repos/others/street-nsgo/anime_style.go)` + `[renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go)`）的通用着色与后处理管线已整体下沉至引擎 `github.com/nsgo-dev/game/pkg/render3d`（与 `pkg/scenemodel` 面向单物体的 `ToonMaterial` + 背面法线外推描边互补，零符号与绑定槽冲突）：

1. **五轨材质槽打包与无绑定 WGSL 双轨表面库（`render3d.AnimeSurfaceWGSL`）**
   - `classifyAnimeMaterialKind` 将场景材质映射为引擎标准枚举 `render3d.AnimeMaterialKind`（`AnimeKindGouacheArch`、`AnimeKindGouacheGround`、`AnimeKindGouacheFoliage`、`AnimeKindCelSubject`、`AnimeKindLuminous`），并通过 `render3d.PackAnimeCustomTag(kind, wetFlag)` 打包进 64B `StaticPaletteSlot.CustomTag`（`StaticPipeCustom2` 视差窗户仍保留 `0..5` 子槽）。
   - `anime_style.go` 直接拼接零 `@group` 绑定的 `render3d.AnimeSurfaceWGSL`，仅保留 25 行 `street_anime_env()` 将 `AtmosphereUniform` 映射至 `AnimeEnv`：水粉背景轨提供三平面扁笔刷纹理、纸纹颗粒、混凝土雨痕、叶片色斑与羽化群青/紫罗兰阴影交界；前景赛璐珞轨提供导数抗锯齿三阶色块、高光色带与逆光轮廓；同时复用 `anime_posterize_light_pool`、`anime_glass_bands`、`anime_apply_layered_haze` 与 `anime_tonemap_srgb`（CPU 侧由 `render3d.EvaluateAnimeSurface` 1:1 镜像）。

2. **1x 风格 G-Buffer 与 `PostStack3D` 第 5 阶段摄影台胶片后处理（`render3d.AnimeGBufferTarget` + `render3d.AnimePostPass`）**
   - `animeStylePipeline` 复用 `render3d.AnimeGBufferTarget` 与 `render3d.AnimeGBufferHelpersWGSL`（`eval_anime_gbuf_class`、`encode_anime_gbuf`）将已剔除的 `StaticMegaBatch` 绘制列表渲染为 1x `RGBA8Unorm`（世界几何法线 + 5 类风格掩码）与 `Depth32Float`。
   - 帧尾通过 `r.post.SetAnime(true, animeCfg)`（`render3d.AnimePostConfigFromCamera(&cam)` + `NightFactor` + `render3d.LinearToSRGB(atmo.FogColor)`）与 `r.post.SetAnimeGBuffer(...)` 交由 `render3d.PostStack3D` 统一执行平面不变 `1/z` 彩铅/赛璐珞墨线、半分辨率 9-tap 高斯 + 倾斜十字星芒以及 80 年代摄影台（Rostrum Stand）琥珀→绯红胶片基底 Halation 与钴紫暗部托底，并一次性上采样输出至 Retina 交换链。

---

## 9. TODO：引擎能力下沉拆分计划（分段 PR 路线）

以“**引擎提供通用底层机制与开关，业务层保留美术风格与具体内容定义**”为原则，暂不将偏特定户外美术风格的 `SkyDome` / 天气系统强行塞入 `nsgo-game` 核心；重点抽离真正通用的**3D 视差（Interior Mapping）底层能力**，分两段推进：

- [ ] **PR 1（引擎侧 `nsgo-game`）：通用 3D 视差室内映射（Interior Mapping）底层机制与开关**
  - 在 `nsgo-game/pkg/render3d` 中提供可开关的通用视差投影能力（如切线空间构建、Ray-Box 虚拟房间盒求交、深度/宽高比/房间格子随机化工具与距离 LOD 退化辅助，以及对应的 WGSL 通用函数库）。
  - **不包含**具体房间装潢/家具画法（如办公桌、双屏显示器、百叶窗、和纸障子等）和业务材质命名规则，仅暴露标准回调/采样接口或参数开关供业务自定义。
- [ ] **PR 2（业务侧 `street-nsgo`）：接入引擎视差能力，保留自定义房间画法**
  - 升级 `nsgo-game` 依赖后，将 [window_parallax.go](file:///Users/raku/repos/others/street-nsgo/window_parallax.go) 中重复的底层切线空间 Ray-Box 视差计算切换为调用引擎提供的 WGSL/管线能力。
  - `street-nsgo` 业务层继续保留 `windowParallaxMode` 材质命名映射（`window_lit_warm`、`window_lit_office` 等）以及 6 套自定义房间调色板与中景家具/窗帘/百叶窗绘制逻辑；[sky_atmosphere.go](file:///Users/raku/repos/others/street-nsgo/sky_atmosphere.go) 与场景灯光系统继续留在业务层维护。
