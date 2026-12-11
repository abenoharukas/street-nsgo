# Street-NSGo 渲染架构文档

本文档记录 `street-nsgo` 基于 `nsgo-game` (`render3d` / `gpu`) 的完整实时渲染管线、昼夜天气系统、自定义 Shader（灯笼、路灯辉光、窗户 3D 视差）以及远近纹理清晰度与性能优化的实现原理。

---

## 1. 整体架构与模块划分

| 文件 | 职责 |
| :--- | :--- |
| [main.go](file:///Users/raku/repos/others/street-nsgo/main.go) | 窗口、输入控制（Walk/Fly 相机、1/2/0 机位、3–7 时间快捷键）、UI 面板与主循环调度 |
| [scene_data.go](file:///Users/raku/repos/others/street-nsgo/scene_data.go) | 程序化街道流（`--hide-plots` 地块避让、逐实例调色板与发光校准）与 `.optimized.glb`（`EXT_meshopt_compression` + `KHR_mesh_quantization`）场景解析、材质预处理、Highrise 菱格斜梁世界空间去共面、`DetailTier` 提取 |
| [renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go) | GPU 资源初始化、分帧贴图上传、三级空间分块静态合批（`StaticMegaBatch`）、`vs_main` 屏幕不变 NDC 深度分层、Hi-Z 遮挡剔除、CSM 阴影、湿路面 SSR、前向 PBR / 80s Cel 绘制、`Emissive_Realtime_*` 灯具 3D 光源提取与 `PostStack3D` 后处理 |
| [sky_atmosphere.go](file:///Users/raku/repos/others/street-nsgo/sky_atmosphere.go) | 24 小时气象关键帧、蓝调/月光主光与晚霞方向计算、静态 PMREM 等价漫反射环境光（`eval_hemisphere_ibl`）、程序化天空盒与 `ACESFilmicToneMapping` |
| [atmosphere.go](file:///Users/raku/repos/others/street-nsgo/atmosphere.go) | 统一 `Emissive_<Baked\|Realtime>_*` 材质分类路由、The Stack 64 路 `Baked` 分组电路（`stackLightSystem`）、Highrise House 混合照明系统（`highriseLightSystem`）、全镇 + 双塔 `Realtime` 1024 盏 3D 光源系统（`streetLightSystem`）以及 1m 3D 体素遮挡网格（`voxelOccSystem`，`600×288×600`） |
| [anime_style.go](file:///Users/raku/repos/others/street-nsgo/anime_style.go) | 80 年代赛璐珞水粉（Gouache + Cel）渲染分类与发光晕染规则 |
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
2. **分帧上传贴图与 Mipmap 生成**（[renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go#L1595-L1636)）
   - `StepUpload` 每帧按预算将 CPU 图像上传到 GPU，所有贴图均开启 `Mipmaps: true` 并按材质用途区分 `SRGB` / 线性空间（法线、金属粗糙度走线性）。
3. **材质调色板与三级空间分块 `StaticMegaBatch` 合批**（[renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go#L1775-L1945)）
   - 材质参数写入 `paletteSlots`：
     - `CustomTag`（`pbr_params.w`）：商店街湿滑地面标记（`1.0`，自动排除 `distant_*` 远景网格）或窗户 3D 视差模式（`1..5`）；
     - `DepthLayer`（引擎 `render3d.StaticPaletteSlot.DepthLayer`）：同时覆盖 Highrise House 跨材质建筑外壳（`+2.0` / `+1.0` / `0.0`）以及城镇道路标线、连通灰色干道、站台盲道、院落基座与村庄四面贴墙窗户的屏幕不变 NDC 深度层级（详见第 6 节）。
   - 配合 `camFarPlane = 16000m` 远裁剪面，所有静态图元按空间跨度分三级网格合并进 `render3d.StaticMegaBatch`（无贴图不透明材质在同一空间格内通过逐顶点 `mat_id` 合并为 **1 次 Draw Call**）：
     - 全图跨度构件（`ground`、`distant_road_network`、`z = 124` `±11,800m` 四线高架箱梁与远端桥墩）：`24000×24000m` 常驻块（`StaticFlagPinned`），旋转视角时地平线与铁道永不闪断；
     - 外围 `±2,280m` 村庄蔓延区：`360×360m` 视锥分块（`StaticFlagSkipOcclusion`）；
     - 核心区空地填充街区（`distant_*`）采用 `180×180m` 分块，核心商店街与双塔保持 `64×64m` 精细 Hi-Z 遮挡分块。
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
1. **CSM 级联阴影缓存**（[renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go#L2667-L2696)）
   - 仅当相机移动、时间变化或开关阴影时重绘阴影贴图，静止帧零额外阴影开销。
2. **软件 Hi-Z 遮挡剔除 + 静止帧零开销缓存**（[renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go#L2703-L2773)）
   - 相机未移动时直接复用上一帧 `visSet` 绘制列表（`0.00 ms` CPU）。
   - 相机移动时，将 `185m` 内且在视锥内的遮挡块光栅化到软件深度金字塔（`OcclusionBuffer`），再调用 `megaBatch.FilterVisible` 一次性完成视锥剔除、`DetailTier` 距离剔除、小物体屏幕占比剔除与 Hi-Z 遮挡剔除。

### 阶段 D：湿路面 SSR 预通道（雨天开启时）
- 当 `Rain > 0` 且视野内存在湿润路面时，先渲染半分辨率世界坐标深度缓冲（`ssrDepthPipe` + `ssrOccDepthPipe`），供后续屏幕空间反射光线步进使用，避免水面自相交。

### 阶段 E：主场景前向渲染（4x MSAA）
主 RenderPass 按以下顺序绘制：
1. **程序化天空盒**（`fs_sky` in [sky_atmosphere.go](file:///Users/raku/repos/others/street-nsgo/sky_atmosphere.go)）
   - 绘制天际线渐变（支持 80s Cel / 赛璐珞水粉天空色阶）、西方三段式晚霞、太阳/月亮圆盘与光晕、闪烁星空、从地平线入道云到 90° 天顶无缝衔接的 3D 各向同性积云系统（$L^4$ 平滑球冠并集 `sky_puffs3` + 三轴旋转 `sky_dome_macro` 4 阶赛璐珞体积光影）以及穿过云隙的丁达尔光束。
2. **静态合批各管线桶**（[renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go#L2852-L2859)）
   - `Opaque` / `DoubleSided` / `AlphaMask`：执行 `shade_street_surface`，累加 CSM 阴影、半球 IBL、The Stack 3D 室内光 + 天光反弹、商店街 1024 盏 3D 灯光 + 街巷漫反射 GI、以及雨天湿润压暗/降粗糙度效果。
   - `Custom0`（灯笼）：中心灯泡高光 + 和纸次表面散射渐变。
   - `Custom1`（球形街灯）：在真实 PBR 表面上叠加 HDR 光晕，使其能量越过 Bloom 阈值。
   - `Custom2`（窗户视差）：运行 [window_parallax.go](file:///Users/raku/repos/others/street-nsgo/window_parallax.go) 的单面 3D 房间盒 Raycast。
   - `AlphaBlend` / `Additive`：渲染大楼与店铺透明玻璃（含内部灯光透射与边缘散射）。
3. **湿路面反射叠加与雨丝**（`wetCoatPipe` / `wetCompPipe` / `DrawRain`）
4. **色调映射**：全部 Shader 统一采用 Three.js 同款 Stephen Hill `ACESFilmicToneMapping`（`sRGB -> AP1 -> RRT/ODT -> sRGB`）+ `linear_to_srgb`，保证高光自然向中性白收敛、避免过饱和。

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

## 6. 共面建筑与城镇地表构件消除 Z-fighting 方案

`highrise_house.glb` 与 `16km` 远裁剪下的程序化城镇中存在典型的建筑外壳、道路标线、连通灰色干道及远景贴墙窗户共面结构，若直接送入光栅化会在中远景产生闪烁或明暗条纹：

1. **跨材质建筑外壳、城镇道路网与远景贴墙窗（`render3d.DepthLayerWGSL` + `StaticPaletteSlot.DepthLayer`）**
   - 例如 Highrise 拱廊外皮 `Pilotis_Arcades (Spandrel)` 与结构柱 `Concrete` 共面；城镇中 `road_tomare` / `road_paint` 标线、`distant_road_asphalt` 连通灰色干道、`distant_urban_ground` / `lot_pad` 地块基座与 `ground` 地形共面；外围村庄四面贴墙窗户 `distant_win_*` 仅距 `distant_proxy_body#*` 外墙 `20mm` 且横跨 `±2,280m`。
   - **引擎层面的通用根治方案**：
     - 在 [renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go#L1798-L1838) 中统一配置 `StaticPaletteSlot.DepthLayer`：
       - 双塔材质：`LouvreMetal` 与嵌入灯具设为 `2.0`，`Spandrel` 外皮与花坛绿植设为 `1.0`，`Concrete` 保持 `0.0`；
       - 城镇与村庄材质：`road_tomare` 设为 `2.0`；`distant_road_asphalt`、`distant_win_*`、`road_paint`、`tactile_yellow`（高架站台盲道）、`ditch_slab`、`drain_grate`、`manhole_cover` 设为 `1.0`；`distant_urban_ground`、`lot_pad`、`asphalt_apron` 设为 `0.5`；`plaza_lawn`、`plaza`、`plaza_border`、`park_grass` 设为 `0.25`。
     - 在顶点着色器 `vs_main`（[renderer.go](file:///Users/raku/repos/others/street-nsgo/renderer.go#L45-L55)）中调用引擎导出的 `apply_depth_layer(clip, camera.proj, static_palette_depth_layer(entry))`，由引擎根据 `camera.proj` 自动推导透视/正交深度偏导并施加微小的负向 NDC 深度偏置（近处每层上限 `4e-6`，对应 32 位深度缓冲约 `67 ULP`；中景世界深度上限 `10mm`；千米远景下限 `5e-7`，约 `8.4 ULP`）。
     - **优势**：屏幕投影坐标 `(clip.x / clip.w, clip.y / clip.w)` **零像素偏移**、零裂角、完全不依赖网格法线朝向，即使在 `camFarPlane = 16000m` 俯瞰千米外村庄窗户与灰色干道网也彻底消除闪烁。

2. **同材质交叉斜梁共面（裙楼弧形菱格 `PodiumDiamondWhite`）**
   - 裙楼外侧 `Podium_Diamond_Grid`（82,224 个三角形，全朝外一致绕序）中 `/` 与 `\` 斜向方梁在每个交叉节点处正背面完全共面，且 GLB 默认带有 `doubleSided: true`。
   - 在 [scene_data.go](file:///Users/raku/repos/others/street-nsgo/scene_data.go#L434-L500) 的 `deZFightHighriseScene` 中：
     - 将 `PodiumDiamondWhite` 的 `DoubleSide` 设为 `false`（走背面剔除 `StaticPipeOpaque`），消除远距离 `0.32m` 细梁在 4x MSAA 下的背面渗漏；
     - 将索引网格展开为独立三角形后，先通过 `inst.World` 变换到真实世界米制空间计算最长边斜率与面法线，沿面法线错开 `12mm（±6mm）` 后再经 `invWorld` 变回局部坐标（兼容 `.optimized.glb` 的 `KHR_mesh_quantization` `[-1, 1]` 归一化顶点），彻底消除弧形裙楼菱格的摩尔暗带与节点闪烁。
   - 同时在 [main.go](file:///Users/raku/repos/others/street-nsgo/main.go#L38-L39) 中采用 `camNearPlane = 1.2m, camFarPlane = 16000.0m` 配合 `gpu.FormatDepth32Float` 浮点深度缓冲，兼顾近景建筑细节与 `±11.8km` 四线高架铁道地平线。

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
