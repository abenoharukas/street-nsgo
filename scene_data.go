package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nsgo-dev/game/pkg/gltf"
	"github.com/nsgo-dev/game/pkg/math3d"
	"github.com/nsgo-dev/game/pkg/render3d"
)

const (
	defaultGLBPath          = "/Users/raku/repos/blender-works/streets/native/out/playground_street_rt.glb"
	defaultStreamScriptPath = "/Users/raku/repos/blender-works/streets/native/export_street_stream.mjs"
	defaultTowerGLBPath     = "/Users/raku/repos/blender-works/model_viewer/assets/the_stack.optimized.glb"
	fallbackTowerGLBPath    = "/Users/raku/repos/blender-works/works/the_stack/out/the_stack.glb"
	defaultHighriseGLBPath  = "/Users/raku/repos/blender-works/model_viewer/assets/highrise_house.optimized.glb"
	fallbackHighriseGLBPath = "/Users/raku/repos/blender-works/works/highrise_house/out/highrise_house.glb"
	defaultSceneJSONPath    = "/Users/raku/repos/blender-works/streets/native/playground-scene.json"
)

func resolveModelGLBPath(primary, fallback string) string {
	if primary != "" {
		if _, err := os.Stat(primary); err == nil {
			return primary
		}
	}
	return fallback
}

// SceneConfig mirrors streets/native/playground-scene.json.
type SceneConfig struct {
	Directional struct {
		Color     string     `json:"color"`
		Intensity float32    `json:"intensity"`
		Pos       [3]float32 `json:"pos"`
	} `json:"directional"`
	Hemisphere struct {
		Sky       string  `json:"sky"`
		Ground    string  `json:"ground"`
		Intensity float32 `json:"intensity"`
	} `json:"hemisphere"`
	Points []struct {
		Color     string     `json:"color"`
		Intensity float32    `json:"intensity"`
		Distance  float32    `json:"distance"`
		Decay     float32    `json:"decay"`
		Pos       [3]float32 `json:"pos"`
	} `json:"points"`
	Sky struct {
		Zenith  string  `json:"zenith"`
		Horizon string  `json:"horizon"`
		Sun     string  `json:"sun"`
		Cloud   float32 `json:"cloud"`
	} `json:"sky"`
	Fog struct {
		Color string  `json:"color"`
		Near  float32 `json:"near"`
		Far   float32 `json:"far"`
	} `json:"fog"`
	Camera struct {
		Pos    [3]float32 `json:"pos"`
		Target [3]float32 `json:"target"`
		FOV    float32    `json:"fov"`
	} `json:"camera"`
	Tower struct {
		Pos [3]float32 `json:"pos"`
		Yaw float32    `json:"yaw"`
	} `json:"tower"`
}

type streetMaterial struct {
	Name           string
	PBR            render3d.PBRMaterial
	BaseTexIdx     int     // -1 if none
	EmissiveTexIdx int     // -1 if none
	NormalTexIdx   int     // -1 if none
	MRTexIdx       int     // -1 if none
	NormalScale    float32 // 1.0 default
	AlphaMode      string
	AlphaCutoff    float32
	DoubleSide     bool
}

type streetPrimitive struct {
	Mesh       render3d.Mesh
	MaterialID int
	LocalMin   math3d.Vec3
	LocalMax   math3d.Vec3
}

type streetMesh struct {
	Primitives []streetPrimitive
}

type streetInstance struct {
	MeshID     int
	DetailTier uint8
	World      math3d.Mat4
	WorldMin   math3d.Vec3
	WorldMax   math3d.Vec3
}

type streetScene struct {
	Config            SceneConfig
	Images            []image.Image
	ImageIsLinear     []bool
	Materials         []streetMaterial
	Meshes            []streetMesh
	Instances         []streetInstance
	TowerMatStart     int
	TowerMeshStart    int
	TowerInstStart    int
	TowerInstEnd      int
	HighriseMatStart  int
	HighriseInstStart int
	HighriseInstEnd   int
	HighriseWorld     math3d.Mat4
	WalkGrid          *walkableGrid
	DynVehicles       []dynVehicleProto
}

func loadSceneConfig(path string) (SceneConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return SceneConfig{}, err
	}
	var cfg SceneConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return SceneConfig{}, err
	}
	return cfg, nil
}

func parseHexRGB(s string, fallback math3d.Vec3) math3d.Vec3 {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	if len(s) != 6 {
		return fallback
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return fallback
	}
	r := srgbToLinear(float32((v>>16)&0xFF) / 255.0)
	g := srgbToLinear(float32((v>>8)&0xFF) / 255.0)
	b := srgbToLinear(float32(v&0xFF) / 255.0)
	return math3d.Vec3{X: r, Y: g, Z: b}
}

func srgbToLinear(c float32) float32 {
	if c <= 0.04045 {
		return c / 12.92
	}
	return float32(math.Pow(float64((c+0.055)/1.055), 2.4))
}

func loadStreetGLB(glbPath, towerGLBPath, jsonPath string) (*streetScene, error) {
	cfg, err := loadSceneConfig(jsonPath)
	if err != nil {
		return nil, fmt.Errorf("load scene json: %w", err)
	}

	out := &streetScene{Config: cfg}
	if err := appendGLB(out, glbPath, math3d.Mat4Identity()); err != nil {
		return nil, fmt.Errorf("street glb: %w", err)
	}

	if err := appendTowerAndFinalize(out, towerGLBPath); err != nil {
		return nil, err
	}
	return out, nil
}

// loadStreetProcedural invokes the shared Web procedural generator via Node.js
// (or reads a fresh cached NSTR v1 stream on disk) while concurrently loading
// The Stack and Highrise House GLBs, then merges them and builds the walkable grid.
func loadStreetProcedural(scriptPath, towerGLBPath, jsonPath string) (*streetScene, error) {
	cfg, err := loadSceneConfig(jsonPath)
	if err != nil {
		return nil, fmt.Errorf("load scene json: %w", err)
	}

	var (
		wg          sync.WaitGroup
		towerSc     *streetScene
		towerErr    error
		highriseSc  *streetScene
		highriseErr error
		houseWorld  math3d.Mat4
		hasHighrise bool
	)

	if towerGLBPath != "" {
		if towerGLBPath == defaultTowerGLBPath {
			towerGLBPath = resolveModelGLBPath(defaultTowerGLBPath, fallbackTowerGLBPath)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			tPos := math3d.Vec3{X: cfg.Tower.Pos[0], Y: cfg.Tower.Pos[1], Z: cfg.Tower.Pos[2]}
			tRot := math3d.QuatFromAxisAngle(math3d.Vec3{X: 0, Y: 1, Z: 0}, cfg.Tower.Yaw)
			towerWorld := math3d.TRS(tPos, tRot, math3d.Vec3{X: 1, Y: 1, Z: 1})
			sc := &streetScene{}
			if err := appendGLB(sc, towerGLBPath, towerWorld); err != nil {
				towerErr = fmt.Errorf("tower glb: %w", err)
				return
			}
			towerSc = sc
		}()
	}

	highriseGLBPath := resolveModelGLBPath(defaultHighriseGLBPath, fallbackHighriseGLBPath)
	if _, err := os.Stat(highriseGLBPath); err == nil {
		hasHighrise = true
		hPos := math3d.Vec3{X: -264.3, Y: 0.14, Z: -1.5}
		hRot := math3d.QuatFromAxisAngle(math3d.Vec3{X: 0, Y: 1, Z: 0}, float32(math.Pi))
		houseWorld = math3d.TRS(hPos, hRot, math3d.Vec3{X: 1, Y: 1, Z: 1})
		wg.Add(1)
		go func() {
			defer wg.Done()
			sc := &streetScene{}
			if err := appendGLB(sc, highriseGLBPath, houseWorld); err != nil {
				highriseErr = fmt.Errorf("highrise glb: %w", err)
				return
			}
			deZFightHighriseScene(sc)
			highriseSc = sc
		}()
	}

	out := &streetScene{Config: cfg}
	cachePath := streetStreamCachePath(hasHighrise)
	usedCache := false
	if cachePath != "" && isStreamCacheFresh(cachePath, scriptPath, jsonPath) {
		if f, err := os.Open(cachePath); err == nil {
			if err := appendStream(out, f); err == nil {
				usedCache = true
			} else {
				// Reset partial state and fall back to regenerating.
				*out = streetScene{Config: cfg}
			}
			_ = f.Close()
		}
	}

	if !usedCache {
		args := []string{scriptPath}
		if hasHighrise {
			args = append(args, "--hide-plots", "1")
		}
		cmd := exec.Command("node", args...)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			wg.Wait()
			return nil, fmt.Errorf("node stdout pipe: %w", err)
		}
		var stderrBuf bytes.Buffer
		cmd.Stderr = &stderrBuf
		if err := cmd.Start(); err != nil {
			wg.Wait()
			return nil, fmt.Errorf("start node generator: %w", err)
		}

		var reader io.Reader = stdout
		var tmpFile *os.File
		var tmpPath string
		var bw *bufio.Writer
		if cachePath != "" {
			if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err == nil {
				if tf, err := os.CreateTemp(filepath.Dir(cachePath), "street_stream_*.tmp"); err == nil {
					tmpFile = tf
					tmpPath = tf.Name()
					bw = bufio.NewWriterSize(tf, 1<<20)
					reader = io.TeeReader(stdout, bw)
				}
			}
		}

		streamErr := appendStream(out, reader)
		waitErr := cmd.Wait()
		if bw != nil {
			_ = bw.Flush()
		}
		if tmpFile != nil {
			_ = tmpFile.Close()
			if streamErr == nil && waitErr == nil {
				_ = os.Rename(tmpPath, cachePath)
			} else {
				_ = os.Remove(tmpPath)
			}
		}
		if streamErr != nil {
			wg.Wait()
			return nil, fmt.Errorf("procedural stream: %w (stderr: %s)", streamErr, strings.TrimSpace(stderrBuf.String()))
		}
		if waitErr != nil {
			wg.Wait()
			return nil, fmt.Errorf("node generator exited: %w (stderr: %s)", waitErr, strings.TrimSpace(stderrBuf.String()))
		}
	}

	wg.Wait()
	if towerErr != nil {
		return nil, towerErr
	}
	if highriseErr != nil {
		return nil, highriseErr
	}

	appendWebVehicles(out)

	out.TowerMatStart = len(out.Materials)
	out.TowerMeshStart = len(out.Meshes)
	out.TowerInstStart = len(out.Instances)
	if towerSc != nil {
		appendSubScene(out, towerSc)
	}
	out.TowerInstEnd = len(out.Instances)

	out.HighriseMatStart = len(out.Materials)
	out.HighriseInstStart = len(out.Instances)
	if hasHighrise && highriseSc != nil {
		out.HighriseWorld = houseWorld
		appendSubScene(out, highriseSc)
	}
	out.HighriseInstEnd = len(out.Instances)

	out.WalkGrid = buildWalkableGrid(out)
	return out, nil
}

func streetStreamCachePath(hasHighrise bool) string {
	dir, err := os.UserCacheDir()
	if err != nil || dir == "" {
		return ""
	}
	name := "street_stream_v2.nstr"
	if hasHighrise {
		name = "street_stream_hr_v2.nstr"
	}
	return filepath.Join(dir, "street-nsgo", name)
}

func isStreamCacheFresh(cachePath, scriptPath, jsonPath string) bool {
	cst, err := os.Stat(cachePath)
	if err != nil || cst.Size() < 1024 {
		return false
	}
	cacheTime := cst.ModTime()
	var newest time.Time
	checkFile := func(p string) {
		if st, err := os.Stat(p); err == nil && st.ModTime().After(newest) {
			newest = st.ModTime()
		}
	}
	checkFile(scriptPath)
	checkFile(jsonPath)
	checkFile(filepath.Join(filepath.Dir(scriptPath), "offline_emissive.json"))
	webDir := filepath.Clean(filepath.Join(filepath.Dir(scriptPath), "..", "web"))
	_ = filepath.WalkDir(webDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(p))
		if ext == ".js" || ext == ".mjs" || ext == ".json" || ext == ".glb" {
			if info, err := d.Info(); err == nil && info.ModTime().After(newest) {
				newest = info.ModTime()
			}
		}
		return nil
	})
	return !newest.IsZero() && cacheTime.After(newest)
}

func appendSubScene(out, src *streetScene) {
	imgBase := len(out.Images)
	matBase := len(out.Materials)
	meshBase := len(out.Meshes)

	out.Images = append(out.Images, src.Images...)
	out.ImageIsLinear = append(out.ImageIsLinear, src.ImageIsLinear...)

	for _, m := range src.Materials {
		if m.BaseTexIdx >= 0 {
			m.BaseTexIdx += imgBase
		}
		if m.EmissiveTexIdx >= 0 {
			m.EmissiveTexIdx += imgBase
		}
		if m.NormalTexIdx >= 0 {
			m.NormalTexIdx += imgBase
		}
		if m.MRTexIdx >= 0 {
			m.MRTexIdx += imgBase
		}
		out.Materials = append(out.Materials, m)
	}

	for _, sm := range src.Meshes {
		prims := make([]streetPrimitive, len(sm.Primitives))
		copy(prims, sm.Primitives)
		for i := range prims {
			if prims[i].MaterialID >= 0 {
				prims[i].MaterialID += matBase
			}
		}
		out.Meshes = append(out.Meshes, streetMesh{Primitives: prims})
	}

	for _, inst := range src.Instances {
		if inst.MeshID >= 0 {
			inst.MeshID += meshBase
		}
		out.Instances = append(out.Instances, inst)
	}
}

// deZFightHighriseScene applies tiny (4-8mm) deterministic geometric offsets to
// known coplanar junctions in highrise_house.glb (podium mullions on floor slabs,
// crossing diagonal diamond-grid beams, and arch spandrel seams) to eliminate
// distance Z-fighting without altering visual proportions.
func deZFightHighriseScene(sc *streetScene) {
	if sc == nil {
		return
	}
	meshWorld := make([]math3d.Mat4, len(sc.Meshes))
	hasMeshWorld := make([]bool, len(sc.Meshes))
	for _, inst := range sc.Instances {
		if inst.MeshID >= 0 && inst.MeshID < len(sc.Meshes) && !hasMeshWorld[inst.MeshID] {
			meshWorld[inst.MeshID] = inst.World
			hasMeshWorld[inst.MeshID] = true
		}
	}
	for mi := range sc.Meshes {
		sm := &sc.Meshes[mi]
		world := math3d.Mat4Identity()
		if hasMeshWorld[mi] {
			world = meshWorld[mi]
		}
		invWorld, hasInv := world.Inverse()
		for pi := range sm.Primitives {
			p := &sm.Primitives[pi]
			if p.MaterialID < 0 || p.MaterialID >= len(sc.Materials) {
				continue
			}
			matName := sc.Materials[p.MaterialID].Name
			pos := p.Mesh.Positions
			if len(pos) < 3 {
				continue
			}
			switch matName {
			case "PodiumDiamondWhite":
				// Separate crossing '/' and '\' diagonal beams by 12mm in true world meters
				// (transforming through inst.World so KHR_mesh_quantization node scales remain exact)
				// and disable double-sided rendering on this closed 3D beam mesh.
				sc.Materials[p.MaterialID].DoubleSide = false
				idx := p.Mesh.Indices
				if len(idx) > 0 {
					triCount := len(idx) / 3
					newPos := make([]math3d.Vec3, triCount*3)
					var newNrm []math3d.Vec3
					if len(p.Mesh.Normals) > 0 {
						newNrm = make([]math3d.Vec3, triCount*3)
					}
					var newUV []math3d.Vec2
					if len(p.Mesh.UVs) > 0 {
						newUV = make([]math3d.Vec2, triCount*3)
					}
					for t := range triCount {
						for k := range 3 {
							vi := int(idx[t*3+k])
							if vi < len(pos) {
								newPos[t*3+k] = pos[vi]
							}
							if newNrm != nil && vi < len(p.Mesh.Normals) {
								newNrm[t*3+k] = p.Mesh.Normals[vi]
							}
							if newUV != nil && vi < len(p.Mesh.UVs) {
								newUV[t*3+k] = p.Mesh.UVs[vi]
							}
						}
					}
					p.Mesh.Positions = newPos
					p.Mesh.Normals = newNrm
					p.Mesh.UVs = newUV
					p.Mesh.Indices = nil
					pos = newPos
				}
				if !hasInv {
					continue
				}
				for t := 0; t+2 < len(pos); t += 3 {
					w0 := world.TransformPoint(pos[t])
					w1 := world.TransformPoint(pos[t+1])
					w2 := world.TransformPoint(pos[t+2])
					e1 := w1.Sub(w0)
					e2 := w2.Sub(w0)
					e3 := w2.Sub(w1)
					fn := e1.Cross(e2)
					if fn.LenSq() < 1e-10 {
						continue
					}
					fn = fn.Norm()
					edge := e1
					if e2.LenSq() > edge.LenSq() {
						edge = e2
					}
					if e3.LenSq() > edge.LenSq() {
						edge = e3
					}
					lean := edge.Y * (edge.X*1.37 + edge.Z*0.73)
					bias := float32(0.006)
					if lean < 0 {
						bias = -0.006
					}
					off := fn.Scale(bias)
					pos[t] = invWorld.TransformPoint(w0.Add(off))
					pos[t+1] = invWorld.TransformPoint(w1.Add(off))
					pos[t+2] = invWorld.TransformPoint(w2.Add(off))
				}
			}
		}
	}
}

func appendTowerAndFinalize(out *streetScene, towerGLBPath string) error {
	out.TowerMatStart = len(out.Materials)
	out.TowerMeshStart = len(out.Meshes)
	out.TowerInstStart = len(out.Instances)

	if towerGLBPath != "" {
		tPos := math3d.Vec3{X: out.Config.Tower.Pos[0], Y: out.Config.Tower.Pos[1], Z: out.Config.Tower.Pos[2]}
		tRot := math3d.QuatFromAxisAngle(math3d.Vec3{X: 0, Y: 1, Z: 0}, out.Config.Tower.Yaw)
		towerWorld := math3d.TRS(tPos, tRot, math3d.Vec3{X: 1, Y: 1, Z: 1})
		if err := appendGLB(out, towerGLBPath, towerWorld); err != nil {
			return fmt.Errorf("tower glb: %w", err)
		}
	}
	out.TowerInstEnd = len(out.Instances)

	out.HighriseMatStart = len(out.Materials)
	out.HighriseInstStart = len(out.Instances)
	if _, err := os.Stat(defaultHighriseGLBPath); err == nil {
		// Default secondary plot placement matching Web/Cycles (`house@A2` at (-264.3, 0.14, -1.5), yaw = Pi).
		hPos := math3d.Vec3{X: -264.3, Y: 0.14, Z: -1.5}
		hRot := math3d.QuatFromAxisAngle(math3d.Vec3{X: 0, Y: 1, Z: 0}, float32(math.Pi))
		houseWorld := math3d.TRS(hPos, hRot, math3d.Vec3{X: 1, Y: 1, Z: 1})
		out.HighriseWorld = houseWorld
		sc := &streetScene{}
		if err := appendGLB(sc, defaultHighriseGLBPath, houseWorld); err != nil {
			return fmt.Errorf("highrise glb: %w", err)
		}
		deZFightHighriseScene(sc)
		appendSubScene(out, sc)
	}
	out.HighriseInstEnd = len(out.Instances)

	out.WalkGrid = buildWalkableGrid(out)
	return nil
}

func appendStream(out *streetScene, r io.Reader) error {
	br := bufio.NewReaderSize(r, 1<<20)
	var hdr [24]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return fmt.Errorf("read header: %w", err)
	}
	if string(hdr[0:4]) != "NSTR" {
		return fmt.Errorf("invalid stream magic %q", string(hdr[0:4]))
	}
	version := binary.LittleEndian.Uint32(hdr[4:8])
	if version != 1 {
		return fmt.Errorf("unsupported stream version %d", version)
	}
	numImages := int(binary.LittleEndian.Uint32(hdr[8:12]))
	numMaterials := int(binary.LittleEndian.Uint32(hdr[12:16]))
	numMeshes := int(binary.LittleEndian.Uint32(hdr[16:20]))
	numInstances := int(binary.LittleEndian.Uint32(hdr[20:24]))

	imgBase := len(out.Images)
	matBase := len(out.Materials)
	meshBase := len(out.Meshes)
	out.Images = append(out.Images, make([]image.Image, numImages)...)
	out.ImageIsLinear = append(out.ImageIsLinear, make([]bool, numImages)...)
	out.Materials = append(out.Materials, make([]streetMaterial, numMaterials)...)
	out.Meshes = append(out.Meshes, make([]streetMesh, numMeshes)...)

	// 1. Images (raw RGBA)
	var imgMeta [9]byte
	for i := range numImages {
		if _, err := io.ReadFull(br, imgMeta[:]); err != nil {
			return fmt.Errorf("read image %d meta: %w", i, err)
		}
		w := int(binary.LittleEndian.Uint32(imgMeta[0:4]))
		h := int(binary.LittleEndian.Uint32(imgMeta[4:8]))
		enc := imgMeta[8]
		if enc != 0 {
			return fmt.Errorf("unsupported image %d encoding %d", i, enc)
		}
		pix := make([]byte, w*h*4)
		if _, err := io.ReadFull(br, pix); err != nil {
			return fmt.Errorf("read image %d pixels: %w", i, err)
		}
		out.Images[imgBase+i] = &image.NRGBA{
			Pix:    pix,
			Stride: w * 4,
			Rect:   image.Rect(0, 0, w, h),
		}
	}

	// 2. Materials
	var u16 [2]byte
	var matBody [70]byte
	readF32 := func(b []byte, off int) float32 {
		return math.Float32frombits(binary.LittleEndian.Uint32(b[off : off+4]))
	}
	for i := range numMaterials {
		if _, err := io.ReadFull(br, u16[:]); err != nil {
			return fmt.Errorf("read mat %d name len: %w", i, err)
		}
		nameLen := int(binary.LittleEndian.Uint16(u16[:]))
		nameBuf := make([]byte, nameLen)
		if nameLen > 0 {
			if _, err := io.ReadFull(br, nameBuf); err != nil {
				return fmt.Errorf("read mat %d name: %w", i, err)
			}
		}
		if _, err := io.ReadFull(br, matBody[:]); err != nil {
			return fmt.Errorf("read mat %d body: %w", i, err)
		}
		name := string(nameBuf)
		baseColor := math3d.Vec3{X: readF32(matBody[:], 0), Y: readF32(matBody[:], 4), Z: readF32(matBody[:], 8)}
		alpha := readF32(matBody[:], 12)
		metallic := readF32(matBody[:], 16)
		roughness := readF32(matBody[:], 20)
		emissive := math3d.Vec3{X: readF32(matBody[:], 24), Y: readF32(matBody[:], 28), Z: readF32(matBody[:], 32)}
		strength := readF32(matBody[:], 36)
		normalScale := readF32(matBody[:], 40)
		alphaCutoff := readF32(matBody[:], 44)
		transmission := readF32(matBody[:], 48)
		alphaModeByte := matBody[52]
		doubleSide := matBody[53] != 0
		baseTex := int(int32(binary.LittleEndian.Uint32(matBody[54:58])))
		emisTex := int(int32(binary.LittleEndian.Uint32(matBody[58:62])))
		normTex := int(int32(binary.LittleEndian.Uint32(matBody[62:66])))
		mrTex := int(int32(binary.LittleEndian.Uint32(matBody[66:70])))

		if baseTex >= 0 {
			baseTex += imgBase
		}
		if emisTex >= 0 {
			emisTex += imgBase
		}
		if normTex >= 0 {
			normTex += imgBase
		}
		if mrTex >= 0 {
			mrTex += imgBase
		}

		alphaMode := string(gltf.AlphaOpaque)
		switch alphaModeByte {
		case 1:
			alphaMode = string(gltf.AlphaMask)
		case 2:
			alphaMode = string(gltf.AlphaBlend)
		}

		if strength <= 0 {
			strength = 0
		}
		if strength > 1.0 {
			strength = 0.45 + float32(math.Log1p(float64(strength-1.0)))*0.11
		}
		if strength > 1.05 {
			strength = 1.05
		}

		mat := streetMaterial{
			Name: name,
			PBR: render3d.PBRMaterial{
				BaseColor: baseColor,
				Alpha:     alpha,
				Metallic:  metallic,
				Roughness: roughness,
				Emissive:  emissive.Scale(strength),
			},
			BaseTexIdx:     baseTex,
			EmissiveTexIdx: emisTex,
			NormalTexIdx:   normTex,
			MRTexIdx:       mrTex,
			NormalScale:    normalScale,
			AlphaMode:      alphaMode,
			AlphaCutoff:    alphaCutoff,
			DoubleSide:     doubleSide,
		}
		if mat.MRTexIdx >= 0 {
			out.ImageIsLinear[mat.MRTexIdx] = true
		}
		if mat.NormalTexIdx >= 0 {
			out.ImageIsLinear[mat.NormalTexIdx] = true
		}
		if transmission > 0.35 {
			nameLower := strings.ToLower(name)
			if strings.Contains(nameLower, "glass") || strings.Contains(nameLower, "lens") {
				mat.AlphaMode = string(gltf.AlphaBlend)
				mat.PBR.Alpha = min(max(1.0-transmission*0.84, 0.14), 0.45)
				if mat.PBR.Roughness > 0.12 {
					mat.PBR.Roughness = 0.08
				}
			}
		}
		if strings.HasPrefix(strings.ToLower(name), "window_lit") && mat.EmissiveTexIdx >= 0 {
			mat.PBR.BaseColor = math3d.Vec3{X: 0.07, Y: 0.10, Z: 0.15}
			mat.PBR.Roughness = 0.08
			mat.PBR.Metallic = 0.12
		}
		out.Materials[matBase+i] = mat
	}

	// 3. Meshes
	var u32 [4]byte
	var primHdr [38]byte
	readF32Slice := func(count int) ([]float32, error) {
		raw := make([]byte, count*4)
		if _, err := io.ReadFull(br, raw); err != nil {
			return nil, err
		}
		res := make([]float32, count)
		for i := range count {
			res[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4 : i*4+4]))
		}
		return res, nil
	}
	for mi := range numMeshes {
		if _, err := io.ReadFull(br, u32[:]); err != nil {
			return fmt.Errorf("read mesh %d prim count: %w", mi, err)
		}
		numPrims := int(binary.LittleEndian.Uint32(u32[:]))
		var sm streetMesh
		for pi := range numPrims {
			if _, err := io.ReadFull(br, primHdr[:]); err != nil {
				return fmt.Errorf("read mesh %d prim %d hdr: %w", mi, pi, err)
			}
			localMatID := int(int32(binary.LittleEndian.Uint32(primHdr[0:4])))
			lmin := math3d.Vec3{X: readF32(primHdr[:], 4), Y: readF32(primHdr[:], 8), Z: readF32(primHdr[:], 12)}
			lmax := math3d.Vec3{X: readF32(primHdr[:], 16), Y: readF32(primHdr[:], 20), Z: readF32(primHdr[:], 24)}
			numVerts := int(binary.LittleEndian.Uint32(primHdr[28:32]))
			numIndices := int(binary.LittleEndian.Uint32(primHdr[32:36]))
			hasNormals := primHdr[36] != 0
			hasUVs := primHdr[37] != 0

			posF, err := readF32Slice(numVerts * 3)
			if err != nil {
				return fmt.Errorf("read mesh %d prim %d pos: %w", mi, pi, err)
			}
			pos := make([]math3d.Vec3, numVerts)
			for v := range numVerts {
				pos[v] = math3d.Vec3{X: posF[v*3], Y: posF[v*3+1], Z: posF[v*3+2]}
			}

			var nrm []math3d.Vec3
			if hasNormals {
				nrmF, err := readF32Slice(numVerts * 3)
				if err != nil {
					return fmt.Errorf("read mesh %d prim %d nrm: %w", mi, pi, err)
				}
				nrm = make([]math3d.Vec3, numVerts)
				for v := range numVerts {
					nrm[v] = math3d.Vec3{X: nrmF[v*3], Y: nrmF[v*3+1], Z: nrmF[v*3+2]}
				}
			}

			var uv []math3d.Vec2
			if hasUVs {
				uvF, err := readF32Slice(numVerts * 2)
				if err != nil {
					return fmt.Errorf("read mesh %d prim %d uv: %w", mi, pi, err)
				}
				uv = make([]math3d.Vec2, numVerts)
				for v := range numVerts {
					uv[v] = math3d.Vec2{X: uvF[v*2], Y: uvF[v*2+1]}
				}
			}

			var idx []uint32
			if numIndices > 0 {
				rawIdx := make([]byte, numIndices*4)
				if _, err := io.ReadFull(br, rawIdx); err != nil {
					return fmt.Errorf("read mesh %d prim %d idx: %w", mi, pi, err)
				}
				idx = make([]uint32, numIndices)
				for k := range numIndices {
					idx[k] = binary.LittleEndian.Uint32(rawIdx[k*4 : k*4+4])
				}
			}

			matID := -1
			matLower := ""
			if localMatID >= 0 && matBase+localMatID < len(out.Materials) {
				matID = matBase + localMatID
				matLower = strings.ToLower(out.Materials[matID].Name)
			}

			if meshBase == 0 {
				minCrossSq := float32(0)
				if strings.Contains(matLower, "kei_car") || strings.Contains(matLower, "car_") {
					minCrossSq = 2.5e-5
				} else if strings.Contains(matLower, "flower_") {
					minCrossSq = 9.0e-6
				}
				if minCrossSq > 0 {
					triCount := len(pos) / 3
					if len(idx) > 0 {
						triCount = len(idx) / 3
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
						p0, p1, p2 := pos[i0], pos[i1], pos[i2]
						if p1.Sub(p0).Cross(p2.Sub(p0)).LenSq() >= minCrossSq {
							kept = append(kept, i0, i1, i2)
						}
					}
					if len(kept) == 0 {
						continue
					}
					idx = kept
				}
			}

			sm.Primitives = append(sm.Primitives, streetPrimitive{
				Mesh: render3d.Mesh{
					Positions: pos,
					Normals:   nrm,
					UVs:       uv,
					Indices:   idx,
				},
				MaterialID: matID,
				LocalMin:   lmin,
				LocalMax:   lmax,
			})
		}
		out.Meshes[meshBase+mi] = sm
	}

	// 4. Instances
	var instRec [69]byte
	for i := range numInstances {
		if _, err := io.ReadFull(br, instRec[:]); err != nil {
			return fmt.Errorf("read instance %d: %w", i, err)
		}
		localMeshID := int(binary.LittleEndian.Uint32(instRec[0:4]))
		tier := instRec[4]
		var world math3d.Mat4
		for k := range 16 {
			world[k] = readF32(instRec[:], 5+k*4)
		}
		globalMeshID := meshBase + localMeshID
		if globalMeshID < 0 || globalMeshID >= len(out.Meshes) {
			continue
		}
		sm := out.Meshes[globalMeshID]
		if len(sm.Primitives) == 0 {
			continue
		}
		wmin := math3d.Vec3{X: math.MaxFloat32, Y: math.MaxFloat32, Z: math.MaxFloat32}
		wmax := math3d.Vec3{X: -math.MaxFloat32, Y: -math.MaxFloat32, Z: -math.MaxFloat32}
		for _, p := range sm.Primitives {
			pmin, pmax := transformAABB(world, p.LocalMin, p.LocalMax)
			wmin = math3d.Vec3{X: min(wmin.X, pmin.X), Y: min(wmin.Y, pmin.Y), Z: min(wmin.Z, pmin.Z)}
			wmax = math3d.Vec3{X: max(wmax.X, pmax.X), Y: max(wmax.Y, pmax.Y), Z: max(wmax.Z, pmax.Z)}
		}
		out.Instances = append(out.Instances, streetInstance{
			MeshID:     globalMeshID,
			DetailTier: tier,
			World:      world,
			WorldMin:   wmin,
			WorldMax:   wmax,
		})
	}

	return nil
}

func appendGLB(out *streetScene, glbPath string, rootTransform math3d.Mat4) error {
	data, err := os.ReadFile(glbPath)
	if err != nil {
		return fmt.Errorf("read glb: %w", err)
	}
	doc, err := gltf.LoadWithOptions(data, nil, gltf.LoadOptions{
		MaxDecodedBytes: 4 << 30,
	})
	if err != nil {
		return fmt.Errorf("gltf load: %w", err)
	}
	if err := doc.ComputeWorldMatrices(); err != nil {
		return fmt.Errorf("gltf compute world matrices: %w", err)
	}

	imgBase := len(out.Images)
	matBase := len(out.Materials)
	meshBase := len(out.Meshes)
	out.Images = append(out.Images, make([]image.Image, len(doc.Images))...)
	out.ImageIsLinear = append(out.ImageIsLinear, make([]bool, len(doc.Images))...)
	out.Materials = append(out.Materials, make([]streetMaterial, len(doc.Materials))...)
	out.Meshes = append(out.Meshes, make([]streetMesh, len(doc.Meshes))...)

	// Decode embedded PNG/JPEG images in parallel using gltf.Document.ImageBytes.
	if len(doc.Images) > 0 {
		workers := min(runtime.NumCPU(), 8)
		var imgMu sync.Mutex
		nextImg := 0
		var imgWG sync.WaitGroup
		for range workers {
			imgWG.Add(1)
			go func() {
				defer imgWG.Done()
				for {
					imgMu.Lock()
					i := nextImg
					nextImg++
					imgMu.Unlock()
					if i >= len(doc.Images) {
						return
					}
					rawImg, err := doc.ImageBytes(i)
					if err != nil || len(rawImg) == 0 {
						continue
					}
					decoded, _, err := image.Decode(bytes.NewReader(rawImg))
					if err == nil {
						out.Images[imgBase+i] = decoded
					}
				}
			}()
		}
		imgWG.Wait()
	}

	resolveTexImg := func(ref *gltf.TextureRef) int {
		if ref == nil || ref.TextureIndex < 0 || ref.TextureIndex >= len(doc.Textures) {
			return -1
		}
		src := doc.Textures[ref.TextureIndex].ImageIndex()
		if src < 0 || src >= len(doc.Images) || out.Images[imgBase+src] == nil {
			return -1
		}
		return imgBase + src
	}

	// Map gltf.Document.Materials to streetMaterial.
	for i, m := range doc.Materials {
		cutoff := m.AlphaCutoff
		if cutoff <= 0 {
			cutoff = 0.5
		}
		alphaMode := string(m.AlphaMode)
		if alphaMode == "" {
			alphaMode = string(gltf.AlphaOpaque)
		}
		mat := streetMaterial{
			Name: m.Name,
			PBR: render3d.PBRMaterial{
				BaseColor: math3d.Vec3{X: m.BaseColorFactor.X, Y: m.BaseColorFactor.Y, Z: m.BaseColorFactor.Z},
				Alpha:     m.BaseColorFactor.W,
				Metallic:  m.MetallicFactor,
				Roughness: m.RoughnessFactor,
			},
			BaseTexIdx:     resolveTexImg(m.BaseColorTexture),
			EmissiveTexIdx: resolveTexImg(m.EmissiveTexture),
			NormalTexIdx:   resolveTexImg(m.NormalTexture),
			MRTexIdx:       resolveTexImg(m.MetallicRoughnessTexture),
			NormalScale:    1.0,
			AlphaMode:      alphaMode,
			AlphaCutoff:    cutoff,
			DoubleSide:     m.DoubleSided,
		}
		if mat.MRTexIdx >= 0 {
			out.ImageIsLinear[mat.MRTexIdx] = true
		}
		if mat.NormalTexIdx >= 0 {
			out.ImageIsLinear[mat.NormalTexIdx] = true
			if m.NormalTexture != nil && m.NormalTexture.Scale > 0 {
				mat.NormalScale = m.NormalTexture.Scale
			}
		}

		strength, err := m.EmissiveStrength()
		if err != nil || strength <= 0 {
			strength = 1.0
		}
		// playground_street_rt.glb bakes emissive in physical nits (up to 5800 nits) for ThreeRT;
		// compress and hard-cap emissive strength so no billboard or window ever blows out to chalky white.
		if strength > 1.0 {
			strength = 0.45 + float32(math.Log1p(float64(strength-1.0)))*0.11
		}
		if strength > 1.05 {
			strength = 1.05
		}
		mat.PBR.Emissive = m.EmissiveFactor.Scale(strength)

		// Honor KHR_materials_transmission on architectural/vehicle glass (e.g. shop_glass, car_glass)
		// so 1F storefronts reveal their real 3D furnished & lit interiors behind translucent tinted glass.
		if m.Transmission != nil && m.Transmission.Factor > 0.35 {
			nameLower := strings.ToLower(m.Name)
			if strings.Contains(nameLower, "glass") || strings.Contains(nameLower, "lens") {
				mat.AlphaMode = string(gltf.AlphaBlend)
				mat.PBR.Alpha = min(max(1.0-m.Transmission.Factor*0.84, 0.14), 0.45)
				if mat.PBR.Roughness > 0.12 {
					mat.PBR.Roughness = 0.08
				}
			}
		}
		// Lit window materials bake warm interior colors into baseColorTexture as well as emissiveTexture;
		// darken their daytime diffuse albedo to dark reflective glass so they look unlit in daylight
		// and glow smoothly via emissiveTexture once NightGlow ramps up at dusk/night.
		if strings.HasPrefix(strings.ToLower(m.Name), "window_lit") && mat.EmissiveTexIdx >= 0 {
			mat.PBR.BaseColor = math3d.Vec3{X: 0.07, Y: 0.10, Z: 0.15}
			mat.PBR.Roughness = 0.08
			mat.PBR.Metallic = 0.12
		}
		out.Materials[matBase+i] = mat
	}

	// Build meshes from decoded gltf.Document.Meshes.
	for mi, gm := range doc.Meshes {
		var sm streetMesh
		for _, gp := range gm.Primitives {
			if gp.Mode != gltf.ModeTriangles || len(gp.Positions) < 3 {
				continue
			}
			pos := gp.Positions
			nrm := gp.Normals
			uv := gp.TexCoords0
			idx := gp.Indices
			if len(idx) > 0 && len(idx)%3 != 0 {
				continue
			}
			if len(idx) == 0 && len(pos)%3 != 0 {
				continue
			}

			lmin, lmax := gp.Bounds.Min, gp.Bounds.Max
			if lmax.X < lmin.X || lmax.Y < lmin.Y || lmax.Z < lmin.Z {
				lmin, lmax = pos[0], pos[0]
				for _, p := range pos[1:] {
					lmin = math3d.Vec3{X: min(lmin.X, p.X), Y: min(lmin.Y, p.Y), Z: min(lmin.Z, p.Z)}
					lmax = math3d.Vec3{X: max(lmax.X, p.X), Y: max(lmax.Y, p.Y), Z: max(lmax.Z, p.Z)}
				}
			}

			matID := -1
			matLower := ""
			if gp.Material >= 0 && gp.Material < len(doc.Materials) {
				matID = matBase + gp.Material
				matLower = strings.ToLower(doc.Materials[gp.Material].Name)
			}
			// Drop sub-centimeter offline-Cycles CAD micro-triangles on high-poly vehicles & blossoms.
			if meshBase == 0 {
				minCrossSq := float32(0)
				if strings.Contains(matLower, "kei_car") || strings.Contains(matLower, "car_") {
					minCrossSq = 2.5e-5
				} else if strings.Contains(matLower, "flower_") {
					minCrossSq = 9.0e-6
				}
				if minCrossSq > 0 {
					triCount := len(pos) / 3
					if len(idx) > 0 {
						triCount = len(idx) / 3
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
						p0, p1, p2 := pos[i0], pos[i1], pos[i2]
						if p1.Sub(p0).Cross(p2.Sub(p0)).LenSq() >= minCrossSq {
							kept = append(kept, i0, i1, i2)
						}
					}
					if len(kept) == 0 {
						continue
					}
					idx = kept
				}
			}
			sm.Primitives = append(sm.Primitives, streetPrimitive{
				Mesh: render3d.Mesh{
					Positions: pos,
					Normals:   nrm,
					UVs:       uv,
					Indices:   idx,
				},
				MaterialID: matID,
				LocalMin:   lmin,
				LocalMax:   lmax,
			})
		}
		out.Meshes[meshBase+mi] = sm
	}

	parseNodeDetailTier := func(name string, extras json.RawMessage, inherited uint8) uint8 {
		if len(extras) > 0 {
			var ex struct {
				LodTier *int `json:"lodTier"`
			}
			if json.Unmarshal(extras, &ex) == nil && ex.LodTier != nil {
				if *ex.LodTier >= 2 {
					return 2
				}
				if *ex.LodTier == 1 {
					return 1
				}
				return 0
			}
		}
		if strings.HasSuffix(name, "__t2") || strings.Contains(name, "__t2_") || strings.Contains(name, "__t2.") {
			return 2
		}
		if strings.HasSuffix(name, "__t1") || strings.Contains(name, "__t1_") || strings.Contains(name, "__t1.") {
			return 1
		}
		if strings.HasSuffix(name, "__t0") || strings.Contains(name, "__t0_") || strings.Contains(name, "__t0.") {
			return 0
		}
		return inherited
	}

	var walk func(ni int, inheritedTier uint8)
	walk = func(ni int, inheritedTier uint8) {
		if ni < 0 || ni >= len(doc.Nodes) {
			return
		}
		n := doc.Nodes[ni]
		world := rootTransform.Mul(n.WorldMatrix)
		tier := parseNodeDetailTier(n.Name, n.Extras, inheritedTier)
		if n.Mesh >= 0 && n.Mesh < len(doc.Meshes) {
			globalMeshID := meshBase + n.Mesh
			sm := out.Meshes[globalMeshID]
			if len(sm.Primitives) > 0 {
				wmin := math3d.Vec3{X: math.MaxFloat32, Y: math.MaxFloat32, Z: math.MaxFloat32}
				wmax := math3d.Vec3{X: -math.MaxFloat32, Y: -math.MaxFloat32, Z: -math.MaxFloat32}
				for _, p := range sm.Primitives {
					pmin, pmax := transformAABB(world, p.LocalMin, p.LocalMax)
					wmin = math3d.Vec3{X: min(wmin.X, pmin.X), Y: min(wmin.Y, pmin.Y), Z: min(wmin.Z, pmin.Z)}
					wmax = math3d.Vec3{X: max(wmax.X, pmax.X), Y: max(wmax.Y, pmax.Y), Z: max(wmax.Z, pmax.Z)}
				}
				out.Instances = append(out.Instances, streetInstance{
					MeshID:     globalMeshID,
					DetailTier: tier,
					World:      world,
					WorldMin:   wmin,
					WorldMax:   wmax,
				})
			}
		}
		for _, ch := range n.Children {
			walk(ch, tier)
		}
	}

	if len(doc.Scenes) > 0 {
		scIdx := doc.Scene
		if scIdx < 0 || scIdx >= len(doc.Scenes) {
			scIdx = 0
		}
		for _, root := range doc.Scenes[scIdx].Roots {
			walk(root, 0)
		}
	}

	return nil
}

func transformAABB(m math3d.Mat4, lmin, lmax math3d.Vec3) (math3d.Vec3, math3d.Vec3) {
	corners := [8]math3d.Vec3{
		{X: lmin.X, Y: lmin.Y, Z: lmin.Z},
		{X: lmax.X, Y: lmin.Y, Z: lmin.Z},
		{X: lmin.X, Y: lmax.Y, Z: lmin.Z},
		{X: lmax.X, Y: lmax.Y, Z: lmin.Z},
		{X: lmin.X, Y: lmin.Y, Z: lmax.Z},
		{X: lmax.X, Y: lmin.Y, Z: lmax.Z},
		{X: lmin.X, Y: lmax.Y, Z: lmax.Z},
		{X: lmax.X, Y: lmax.Y, Z: lmax.Z},
	}
	first := m.TransformPoint(corners[0])
	omin, omax := first, first
	for _, c := range corners[1:] {
		p := m.TransformPoint(c)
		if p.X < omin.X {
			omin.X = p.X
		}
		if p.Y < omin.Y {
			omin.Y = p.Y
		}
		if p.Z < omin.Z {
			omin.Z = p.Z
		}
		if p.X > omax.X {
			omax.X = p.X
		}
		if p.Y > omax.Y {
			omax.Y = p.Y
		}
		if p.Z > omax.Z {
			omax.Z = p.Z
		}
	}
	return omin, omax
}

type walkCellKey struct {
	gx, gz int32
}

type walkTri struct {
	p0, p1, p2 math3d.Vec3
	minX, maxX float32
	minZ, maxZ float32
}

type walkableGrid struct {
	invCell  float64
	cells    map[walkCellKey][]walkTri
	wideTris []walkTri
}

func isWalkableSurfaceMaterial(nameLower string, _ bool) bool {
	if nameLower == "" {
		return true
	}
	for _, skip := range []string{
		"distant_win_", "distant_street_lamp",
		"tree", "leaf", "leaves", "foliage", "canopy", "bush", "hedge", "flower", "sakura", "trunk", "branch",
		"kei_car_", "kei_plate_", "car_", "rolling stock", "wheel", "tire", "pantograph",
		"undercarriage", "headlamp", "taillamp", "clearlens", "platebacking", "plateface",
		"emissive_", "lantern", "lamp", "wire", "cable", "powerline", "fascia", "poster", "noren",
	} {
		if strings.Contains(nameLower, skip) {
			return false
		}
	}
	return true
}

func buildWalkableGrid(sc *streetScene) *walkableGrid {
	if sc == nil {
		return nil
	}
	const cellSize = 8.0
	const invCell = 1.0 / cellSize
	g := &walkableGrid{
		invCell: invCell,
		cells:   make(map[walkCellKey][]walkTri, 2048),
	}

	for instIdx, inst := range sc.Instances {
		if inst.MeshID < 0 || inst.MeshID >= len(sc.Meshes) {
			continue
		}
		isTower := instIdx >= sc.TowerInstStart
		c0 := math3d.Vec3{X: inst.World[0], Y: inst.World[1], Z: inst.World[2]}
		c1 := math3d.Vec3{X: inst.World[4], Y: inst.World[5], Z: inst.World[6]}
		c2 := math3d.Vec3{X: inst.World[8], Y: inst.World[9], Z: inst.World[10]}
		flipWinding := c0.Cross(c1).Dot(c2) < 0

		sm := &sc.Meshes[inst.MeshID]
		for _, p := range sm.Primitives {
			if p.MaterialID < 0 || p.MaterialID >= len(sc.Materials) {
				continue
			}
			mat := sc.Materials[p.MaterialID]
			if mat.AlphaMode == "BLEND" || mat.AlphaMode == "MASK" || mat.PBR.Alpha < 0.95 {
				continue
			}
			nl := strings.ToLower(mat.Name)
			if !isWalkableSurfaceMaterial(nl, isTower) {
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
				if flipWinding {
					i1, i2 = i2, i1
				}
				wp0 := inst.World.TransformPoint(pos[i0])
				wp1 := inst.World.TransformPoint(pos[i1])
				wp2 := inst.World.TransformPoint(pos[i2])
				n := wp1.Sub(wp0).Cross(wp2.Sub(wp0))
				nLenSq := n.LenSq()
				if nLenSq < 1e-8 {
					continue
				}
				ny := n.Y
				if mat.DoubleSide && ny < 0 {
					ny = -ny
				}
				// Keep upward-facing walkable floors, hillside streets, ramps, and stair treads (slope <= ~54 deg).
				if ny <= 0 || ny*ny < 0.34*nLenSq {
					continue
				}
				// Skip sub-12cm bevel slivers (projected XZ area < 0.015 m^2).
				if 0.5*ny < 0.015 {
					continue
				}
				minX := min(wp0.X, min(wp1.X, wp2.X))
				maxX := max(wp0.X, max(wp1.X, wp2.X))
				minZ := min(wp0.Z, min(wp1.Z, wp2.Z))
				maxZ := max(wp0.Z, max(wp1.Z, wp2.Z))
				gx0 := int32(math.Floor(float64(minX) * invCell))
				gx1 := int32(math.Floor(float64(maxX) * invCell))
				gz0 := int32(math.Floor(float64(minZ) * invCell))
				gz1 := int32(math.Floor(float64(maxZ) * invCell))
				wt := walkTri{
					p0: wp0, p1: wp1, p2: wp2,
					minX: minX, maxX: maxX,
					minZ: minZ, maxZ: maxZ,
				}
				if gx1-gx0 > 96 || gz1-gz0 > 96 {
					g.wideTris = append(g.wideTris, wt)
					continue
				}
				for gz := gz0; gz <= gz1; gz++ {
					for gx := gx0; gx <= gx1; gx++ {
						k := walkCellKey{gx: gx, gz: gz}
						g.cells[k] = append(g.cells[k], wt)
					}
				}
			}
		}
	}
	return g
}

func walkClamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func walkSmoothstep(e0, e1, x float64) float64 {
	t := walkClamp01((x - e0) / (e1 - e0))
	return t * t * (3 - 2*t)
}

// suzuranPromenadeCenterX matches streets/web/models.js promenadeCenterX(z).
func suzuranPromenadeCenterX(z float64) float64 {
	const toeZ = 136.0
	const endZ = 598.0
	if z <= toeZ {
		return 0
	}
	u := walkClamp01((z - toeZ) / (endZ - toeZ))
	env := walkSmoothstep(0.0, 0.14, u) * (1.0 - 0.18*walkSmoothstep(0.86, 1.0, u))
	const amp = 17.0
	const freq = 1.84
	const subAmp = 2.4
	sCurve := -amp*math.Sin(u*math.Pi*freq)*(1.0-0.22*u) + subAmp*math.Sin(u*math.Pi*(freq*0.5))
	return env * sCurve
}

// suzuranFallbackGroundY matches streets/web/models.js groundHeightAt(x, z) so camera walking
// sits accurately on the hillside street even before the GLB finishes parsing or outside road meshes.
func suzuranFallbackGroundY(x, z float64) float32 {
	const toeZ = 136.0
	const crestZ = 588.0
	const peakY = 54.0
	if z <= toeZ {
		if x > -150 && x < 150 && z > -115 && z < 135 {
			return 0.14
		}
		return 0.02
	}
	var hz float64
	if z <= crestZ {
		u := walkClamp01((z - toeZ) / (crestZ - toeZ))
		s := u * u * (3 - 2*u)
		profile := 0.66*math.Pow(u, 1.80) + 0.34*s
		toe := walkSmoothstep(0.0, 0.08, u)
		hz = peakY * profile * (0.20 + 0.80*toe)
	} else {
		crestSpan := math.Max(crestZ+172.0, 760.0)
		crest := 2.4 * walkSmoothstep(crestZ, crestSpan, z)
		southFade := 1.0 - walkSmoothstep(math.Max(1020.0, crestSpan+260.0), 2150.0, z)
		hz = (peakY + crest) * southFade
	}
	absX := math.Abs(x)
	envX := 1.0 - walkSmoothstep(575.0, 1380.0, absX)
	var base float64
	if hz > 1e-5 && envX > 1e-5 {
		dProm := math.Abs(x - suzuranPromenadeCenterX(z))
		bench := walkSmoothstep(20.0, 48.0, dProm)
		flankFade := 1.0 - walkSmoothstep(610.0, 960.0, absX)
		zRamp := walkSmoothstep(toeZ, toeZ+92.0, z)
		undul := bench * flankFade * zRamp * (2.2*math.Cos(x*0.0052) + 1.25*math.Sin(x*0.0125+z*0.0075))
		base = math.Max(0, (hz+undul)*envX)
	}
	dProm := math.Abs(x - suzuranPromenadeCenterX(z))
	if z <= 602.0 && dProm < 7.60 {
		if dProm > 4.8 {
			return float32(base + 0.22)
		}
		return float32(base + 0.13)
	}
	return float32(base + 0.08)
}

// sampleGroundHeight returns the highest walkable floor elevation (metres, excluding eye height)
// at (x, z) that is at or below footY + stepUp. Vertical walls are excluded from WalkGrid so
// the camera passes freely through walls, while floors act as one-way surfaces: pass stepUp=0
// when ascending to pass up through overhead slabs, and stepUp=0.25..0.95 when descending/walking.
func sampleGroundHeight(sc *streetScene, x, z, footY, stepUp float32) float32 {
	baseY := suzuranFallbackGroundY(float64(x), float64(z))
	if sc == nil || sc.WalkGrid == nil {
		return baseY
	}
	g := sc.WalkGrid
	k := walkCellKey{
		gx: int32(math.Floor(float64(x) * g.invCell)),
		gz: int32(math.Floor(float64(z) * g.invCell)),
	}
	tris := g.cells[k]
	if len(tris) == 0 && len(g.wideTris) == 0 {
		return baseY
	}
	maxY := footY + stepUp
	bestY := float32(-math.MaxFloat32)
	found := false
	const eps = 1e-3
	evalTris := func(list []walkTri) {
		for i := range list {
			t := &list[i]
			if x < t.minX-0.02 || x > t.maxX+0.02 || z < t.minZ-0.02 || z > t.maxZ+0.02 {
				continue
			}
			ax, az := t.p0.X, t.p0.Z
			bx, bz := t.p1.X, t.p1.Z
			cx, cz := t.p2.X, t.p2.Z
			det := (bz-cz)*(ax-cx) + (cx-bx)*(az-cz)
			if det > -1e-6 && det < 1e-6 {
				continue
			}
			invDet := 1.0 / det
			u := ((bz-cz)*(x-cx) + (cx-bx)*(z-cz)) * invDet
			v := ((cz-az)*(x-cx) + (ax-cx)*(z-cz)) * invDet
			w := 1.0 - u - v
			if u < -eps || v < -eps || w < -eps {
				continue
			}
			y := u*t.p0.Y + v*t.p1.Y + w*t.p2.Y
			if y <= maxY && y > bestY {
				bestY = y
				found = true
			}
		}
	}
	if len(g.wideTris) > 0 {
		evalTris(g.wideTris)
	}
	if len(tris) > 0 {
		evalTris(tris)
	}
	if found {
		if bestY < baseY-0.6 && baseY <= maxY {
			return baseY
		}
		return bestY
	}
	return baseY
}
