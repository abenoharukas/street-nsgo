package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/nsgo-dev/game/pkg/math3d"
	"github.com/nsgo-dev/game/pkg/render3d"
)

const (
	defaultGLBPath       = "/Users/raku/repos/blender-works/streets/native/out/playground_street_rt.glb"
	defaultTowerGLBPath  = "/Users/raku/repos/blender-works/works/the_stack/out/the_stack.glb"
	defaultSceneJSONPath = "/Users/raku/repos/blender-works/streets/native/playground-scene.json"
)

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
	Config         SceneConfig
	Images         []image.Image
	ImageIsLinear  []bool
	Materials      []streetMaterial
	Meshes         []streetMesh
	Instances      []streetInstance
	TowerMatStart  int
	TowerMeshStart int
	TowerInstStart int
	WalkGrid       *walkableGrid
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

type rawGLBDoc struct {
	Scenes []struct {
		Nodes []int `json:"nodes"`
	} `json:"scenes"`
	Scene int `json:"scene"`
	Nodes []struct {
		Name        string          `json:"name"`
		Mesh        *int            `json:"mesh"`
		Children    []int           `json:"children"`
		Matrix      []float32       `json:"matrix"`
		Translation [3]float32      `json:"translation"`
		Rotation    [4]float32      `json:"rotation"`
		Scale       []float32       `json:"scale"`
		Extras      json.RawMessage `json:"extras"`
	} `json:"nodes"`
	Meshes []struct {
		Name       string `json:"name"`
		Primitives []struct {
			Attributes map[string]int `json:"attributes"`
			Indices    *int           `json:"indices"`
			Material   *int           `json:"material"`
			Mode       *int           `json:"mode"`
		} `json:"primitives"`
	} `json:"meshes"`
	Materials []struct {
		Name                 string   `json:"name"`
		DoubleSided          bool     `json:"doubleSided"`
		AlphaMode            string   `json:"alphaMode"`
		AlphaCutoff          *float32 `json:"alphaCutoff"`
		PBRMetallicRoughness *struct {
			BaseColorFactor  []float32 `json:"baseColorFactor"`
			MetallicFactor   *float32  `json:"metallicFactor"`
			RoughnessFactor  *float32  `json:"roughnessFactor"`
			BaseColorTexture *struct {
				Index int `json:"index"`
			} `json:"baseColorTexture"`
			MetallicRoughnessTexture *struct {
				Index int `json:"index"`
			} `json:"metallicRoughnessTexture"`
		} `json:"pbrMetallicRoughness"`
		NormalTexture *struct {
			Index int      `json:"index"`
			Scale *float32 `json:"scale"`
		} `json:"normalTexture"`
		EmissiveFactor  []float32 `json:"emissiveFactor"`
		EmissiveTexture *struct {
			Index int `json:"index"`
		} `json:"emissiveTexture"`
		Extensions map[string]json.RawMessage `json:"extensions"`
	} `json:"materials"`
	Textures []struct {
		Source *int `json:"source"`
	} `json:"textures"`
	Images []struct {
		BufferView *int   `json:"bufferView"`
		MimeType   string `json:"mimeType"`
	} `json:"images"`
	BufferViews []struct {
		Buffer     int `json:"buffer"`
		ByteOffset int `json:"byteOffset"`
		ByteLength int `json:"byteLength"`
		ByteStride int `json:"byteStride"`
	} `json:"bufferViews"`
	Accessors []struct {
		BufferView    *int   `json:"bufferView"`
		ByteOffset    int    `json:"byteOffset"`
		ComponentType int    `json:"componentType"`
		Count         int    `json:"count"`
		Type          string `json:"type"`
	} `json:"accessors"`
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

	out.TowerMatStart = len(out.Materials)
	out.TowerMeshStart = len(out.Meshes)
	out.TowerInstStart = len(out.Instances)

	if towerGLBPath != "" {
		tPos := math3d.Vec3{X: cfg.Tower.Pos[0], Y: cfg.Tower.Pos[1], Z: cfg.Tower.Pos[2]}
		tRot := math3d.QuatFromAxisAngle(math3d.Vec3{X: 0, Y: 1, Z: 0}, cfg.Tower.Yaw)
		towerWorld := math3d.TRS(tPos, tRot, math3d.Vec3{X: 1, Y: 1, Z: 1})
		if err := appendGLB(out, towerGLBPath, towerWorld); err != nil {
			return nil, fmt.Errorf("tower glb: %w", err)
		}
	}

	out.WalkGrid = buildWalkableGrid(out)
	return out, nil
}

func appendGLB(out *streetScene, glbPath string, rootTransform math3d.Mat4) error {
	data, err := os.ReadFile(glbPath)
	if err != nil {
		return fmt.Errorf("read glb: %w", err)
	}
	if len(data) < 20 {
		return fmt.Errorf("glb too short")
	}
	if binary.LittleEndian.Uint32(data[0:4]) != 0x46546C67 {
		return fmt.Errorf("invalid glb magic")
	}

	totalLen := int(binary.LittleEndian.Uint32(data[8:12]))
	if totalLen > len(data) {
		totalLen = len(data)
	}
	var jsonChunk, binChunk []byte
	off := 12
	for off+8 <= totalLen {
		clen := int(binary.LittleEndian.Uint32(data[off : off+4]))
		ctype := binary.LittleEndian.Uint32(data[off+4 : off+8])
		off += 8
		if off+clen > totalLen {
			break
		}
		if ctype == 0x4E4F534A && jsonChunk == nil {
			jsonChunk = data[off : off+clen]
		} else if ctype == 0x004E4942 && binChunk == nil {
			binChunk = data[off : off+clen]
		}
		off += clen
	}
	if jsonChunk == nil {
		return fmt.Errorf("missing JSON chunk")
	}

	var doc rawGLBDoc
	if err := json.Unmarshal(jsonChunk, &doc); err != nil {
		return fmt.Errorf("parse glb json: %w", err)
	}

	imgBase := len(out.Images)
	matBase := len(out.Materials)
	meshBase := len(out.Meshes)
	out.Images = append(out.Images, make([]image.Image, len(doc.Images))...)
	out.ImageIsLinear = append(out.ImageIsLinear, make([]bool, len(doc.Images))...)
	out.Materials = append(out.Materials, make([]streetMaterial, len(doc.Materials))...)
	out.Meshes = append(out.Meshes, make([]streetMesh, len(doc.Meshes))...)

	// Decode embedded PNG/JPEG images in parallel.
	if len(doc.Images) > 0 {
		workers := runtime.NumCPU()
		if workers > 8 {
			workers = 8
		}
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
					img := doc.Images[i]
					if img.BufferView == nil {
						continue
					}
					bvIdx := *img.BufferView
					if bvIdx < 0 || bvIdx >= len(doc.BufferViews) {
						continue
					}
					bv := doc.BufferViews[bvIdx]
					if bv.ByteOffset+bv.ByteLength > len(binChunk) {
						continue
					}
					decoded, _, err := image.Decode(bytes.NewReader(binChunk[bv.ByteOffset : bv.ByteOffset+bv.ByteLength]))
					if err == nil {
						out.Images[imgBase+i] = decoded
					}
				}
			}()
		}
		imgWG.Wait()
	}

	// Parse materials.
	for i, m := range doc.Materials {
		cutoff := float32(0.5)
		if m.AlphaCutoff != nil {
			cutoff = *m.AlphaCutoff
		}
		mat := streetMaterial{
			Name: m.Name,
			PBR: render3d.PBRMaterial{
				BaseColor: math3d.Vec3{X: 1, Y: 1, Z: 1},
				Alpha:     1,
				Metallic:  0,
				Roughness: 0.7,
			},
			BaseTexIdx:     -1,
			EmissiveTexIdx: -1,
			NormalTexIdx:   -1,
			MRTexIdx:       -1,
			NormalScale:    1.0,
			AlphaMode:      m.AlphaMode,
			AlphaCutoff:    cutoff,
			DoubleSide:     m.DoubleSided,
		}
		if p := m.PBRMetallicRoughness; p != nil {
			if len(p.BaseColorFactor) >= 3 {
				mat.PBR.BaseColor = math3d.Vec3{X: p.BaseColorFactor[0], Y: p.BaseColorFactor[1], Z: p.BaseColorFactor[2]}
			}
			if len(p.BaseColorFactor) >= 4 {
				mat.PBR.Alpha = p.BaseColorFactor[3]
			}
			if p.MetallicFactor != nil {
				mat.PBR.Metallic = *p.MetallicFactor
			}
			if p.RoughnessFactor != nil {
				mat.PBR.Roughness = *p.RoughnessFactor
			}
			if p.BaseColorTexture != nil && p.BaseColorTexture.Index >= 0 && p.BaseColorTexture.Index < len(doc.Textures) {
				if src := doc.Textures[p.BaseColorTexture.Index].Source; src != nil && *src >= 0 && *src < len(doc.Images) {
					if out.Images[imgBase+*src] != nil {
						mat.BaseTexIdx = imgBase + *src
					}
				}
			}
			if p.MetallicRoughnessTexture != nil && p.MetallicRoughnessTexture.Index >= 0 && p.MetallicRoughnessTexture.Index < len(doc.Textures) {
				if src := doc.Textures[p.MetallicRoughnessTexture.Index].Source; src != nil && *src >= 0 && *src < len(doc.Images) {
					if out.Images[imgBase+*src] != nil {
						idx := imgBase + *src
						mat.MRTexIdx = idx
						out.ImageIsLinear[idx] = true
					}
				}
			}
		}
		if m.NormalTexture != nil && m.NormalTexture.Index >= 0 && m.NormalTexture.Index < len(doc.Textures) {
			if m.NormalTexture.Scale != nil {
				mat.NormalScale = *m.NormalTexture.Scale
			}
			if src := doc.Textures[m.NormalTexture.Index].Source; src != nil && *src >= 0 && *src < len(doc.Images) {
				if out.Images[imgBase+*src] != nil {
					idx := imgBase + *src
					mat.NormalTexIdx = idx
					out.ImageIsLinear[idx] = true
				}
			}
		}
		if m.EmissiveTexture != nil && m.EmissiveTexture.Index >= 0 && m.EmissiveTexture.Index < len(doc.Textures) {
			if src := doc.Textures[m.EmissiveTexture.Index].Source; src != nil && *src >= 0 && *src < len(doc.Images) {
				if out.Images[imgBase+*src] != nil {
					mat.EmissiveTexIdx = imgBase + *src
				}
			}
		}
		if len(m.EmissiveFactor) >= 3 {
			strength := float32(1.0)
			if rawExt, ok := m.Extensions["KHR_materials_emissive_strength"]; ok {
				var es struct {
					EmissiveStrength float32 `json:"emissiveStrength"`
				}
				if json.Unmarshal(rawExt, &es) == nil && es.EmissiveStrength > 0 {
					strength = es.EmissiveStrength
				}
			}
			// playground_street_rt.glb bakes emissive in physical nits (up to 5800 nits) for ThreeRT;
			// compress and hard-cap emissive strength so no billboard or window ever blows out to chalky white.
			if strength > 1.0 {
				strength = 0.45 + float32(math.Log1p(float64(strength-1.0)))*0.11
			}
			if strength > 1.05 {
				strength = 1.05
			}
			mat.PBR.Emissive = math3d.Vec3{
				X: m.EmissiveFactor[0] * strength,
				Y: m.EmissiveFactor[1] * strength,
				Z: m.EmissiveFactor[2] * strength,
			}
		}
		// Honor KHR_materials_transmission on architectural/vehicle glass (e.g. shop_glass, car_glass)
		// so 1F storefronts reveal their real 3D furnished & lit interiors behind translucent tinted glass.
		if rawTrans, ok := m.Extensions["KHR_materials_transmission"]; ok {
			var tr struct {
				TransmissionFactor float32 `json:"transmissionFactor"`
			}
			nameLower := strings.ToLower(m.Name)
			isGlass := strings.Contains(nameLower, "glass") || strings.Contains(nameLower, "lens")
			if isGlass && json.Unmarshal(rawTrans, &tr) == nil && tr.TransmissionFactor > 0.35 {
				mat.AlphaMode = "BLEND"
				alpha := 1.0 - tr.TransmissionFactor*0.84
				if alpha < 0.14 {
					alpha = 0.14
				}
				if alpha > 0.45 {
					alpha = 0.45
				}
				mat.PBR.Alpha = alpha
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

	readVec3 := func(accIdx int) []math3d.Vec3 {
		if accIdx < 0 || accIdx >= len(doc.Accessors) {
			return nil
		}
		acc := doc.Accessors[accIdx]
		if acc.BufferView == nil || acc.ComponentType != 5126 || acc.Type != "VEC3" {
			return nil
		}
		bv := doc.BufferViews[*acc.BufferView]
		stride := bv.ByteStride
		if stride == 0 {
			stride = 12
		}
		base := bv.ByteOffset + acc.ByteOffset
		res := make([]math3d.Vec3, acc.Count)
		for i := range acc.Count {
			p := base + i*stride
			if p+12 > len(binChunk) {
				break
			}
			res[i] = math3d.Vec3{
				X: math.Float32frombits(binary.LittleEndian.Uint32(binChunk[p : p+4])),
				Y: math.Float32frombits(binary.LittleEndian.Uint32(binChunk[p+4 : p+8])),
				Z: math.Float32frombits(binary.LittleEndian.Uint32(binChunk[p+8 : p+12])),
			}
		}
		return res
	}

	readVec2 := func(accIdx int) []math3d.Vec2 {
		if accIdx < 0 || accIdx >= len(doc.Accessors) {
			return nil
		}
		acc := doc.Accessors[accIdx]
		if acc.BufferView == nil || acc.ComponentType != 5126 || acc.Type != "VEC2" {
			return nil
		}
		bv := doc.BufferViews[*acc.BufferView]
		stride := bv.ByteStride
		if stride == 0 {
			stride = 8
		}
		base := bv.ByteOffset + acc.ByteOffset
		res := make([]math3d.Vec2, acc.Count)
		for i := range acc.Count {
			p := base + i*stride
			if p+8 > len(binChunk) {
				break
			}
			res[i] = math3d.Vec2{
				X: math.Float32frombits(binary.LittleEndian.Uint32(binChunk[p : p+4])),
				Y: math.Float32frombits(binary.LittleEndian.Uint32(binChunk[p+4 : p+8])),
			}
		}
		return res
	}

	readIndices := func(accIdx int) []uint32 {
		if accIdx < 0 || accIdx >= len(doc.Accessors) {
			return nil
		}
		acc := doc.Accessors[accIdx]
		if acc.BufferView == nil {
			return nil
		}
		bv := doc.BufferViews[*acc.BufferView]
		base := bv.ByteOffset + acc.ByteOffset
		res := make([]uint32, acc.Count)
		switch acc.ComponentType {
		case 5121: // UNSIGNED_BYTE
			stride := bv.ByteStride
			if stride == 0 {
				stride = 1
			}
			for i := range acc.Count {
				p := base + i*stride
				if p < len(binChunk) {
					res[i] = uint32(binChunk[p])
				}
			}
		case 5123: // UNSIGNED_SHORT
			stride := bv.ByteStride
			if stride == 0 {
				stride = 2
			}
			for i := range acc.Count {
				p := base + i*stride
				if p+2 <= len(binChunk) {
					res[i] = uint32(binary.LittleEndian.Uint16(binChunk[p : p+2]))
				}
			}
		case 5125: // UNSIGNED_INT
			stride := bv.ByteStride
			if stride == 0 {
				stride = 4
			}
			for i := range acc.Count {
				p := base + i*stride
				if p+4 <= len(binChunk) {
					res[i] = binary.LittleEndian.Uint32(binChunk[p : p+4])
				}
			}
		}
		return res
	}

	// Build meshes.
	for mi, rm := range doc.Meshes {
		var sm streetMesh
		for _, rp := range rm.Primitives {
			if rp.Mode != nil && *rp.Mode != 4 {
				continue
			}
			posAcc, ok := rp.Attributes["POSITION"]
			if !ok {
				continue
			}
			pos := readVec3(posAcc)
			if len(pos) == 0 {
				continue
			}
			var nrm []math3d.Vec3
			if nAcc, ok := rp.Attributes["NORMAL"]; ok {
				nrm = readVec3(nAcc)
			}
			var uv []math3d.Vec2
			if tAcc, ok := rp.Attributes["TEXCOORD_0"]; ok {
				uv = readVec2(tAcc)
			}
			var idx []uint32
			if rp.Indices != nil {
				idx = readIndices(*rp.Indices)
			}
			// Drop primitives whose vertex/index count isn't valid triangles.
			if len(idx) > 0 && len(idx)%3 != 0 {
				continue
			}
			if len(idx) == 0 && len(pos)%3 != 0 {
				continue
			}

			lmin := pos[0]
			lmax := pos[0]
			for _, p := range pos[1:] {
				if p.X < lmin.X {
					lmin.X = p.X
				}
				if p.Y < lmin.Y {
					lmin.Y = p.Y
				}
				if p.Z < lmin.Z {
					lmin.Z = p.Z
				}
				if p.X > lmax.X {
					lmax.X = p.X
				}
				if p.Y > lmax.Y {
					lmax.Y = p.Y
				}
				if p.Z > lmax.Z {
					lmax.Z = p.Z
				}
			}
			matID := -1
			matLower := ""
			if rp.Material != nil && *rp.Material >= 0 && *rp.Material < len(doc.Materials) {
				matID = matBase + *rp.Material
				matLower = strings.ToLower(doc.Materials[*rp.Material].Name)
			}
			// Drop sub-centimeter offline-Cycles CAD micro-triangles on high-poly vehicles & blossoms.
			if meshBase == 0 && len(pos) >= 3 {
				minCrossSq := float32(0)
				if strings.Contains(matLower, "kei_car") || strings.Contains(matLower, "car_") {
					minCrossSq = 2.5e-5
				} else if strings.Contains(matLower, "flower_") {
					minCrossSq = 9.0e-6
				}
				if minCrossSq > 0 {
					var triCount int
					if len(idx) > 0 {
						triCount = len(idx) / 3
					} else {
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

	// Traverse scene graph to collect mesh instances with world matrices.
	nodeMatrix := func(ni int) math3d.Mat4 {
		n := doc.Nodes[ni]
		if len(n.Matrix) == 16 {
			var m math3d.Mat4
			copy(m[:], n.Matrix)
			return m
		}
		t := math3d.Vec3{X: n.Translation[0], Y: n.Translation[1], Z: n.Translation[2]}
		q := math3d.Quat{X: n.Rotation[0], Y: n.Rotation[1], Z: n.Rotation[2], W: n.Rotation[3]}
		if q.X == 0 && q.Y == 0 && q.Z == 0 && q.W == 0 {
			q = math3d.QuatIdentity()
		}
		s := math3d.Vec3{X: 1, Y: 1, Z: 1}
		if len(n.Scale) == 3 {
			s = math3d.Vec3{X: n.Scale[0], Y: n.Scale[1], Z: n.Scale[2]}
		}
		return math3d.TRS(t, q, s)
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

	var walk func(ni int, parent math3d.Mat4, inheritedTier uint8)
	walk = func(ni int, parent math3d.Mat4, inheritedTier uint8) {
		if ni < 0 || ni >= len(doc.Nodes) {
			return
		}
		world := parent.Mul(nodeMatrix(ni))
		n := doc.Nodes[ni]
		tier := parseNodeDetailTier(n.Name, n.Extras, inheritedTier)
		if n.Mesh != nil && *n.Mesh >= 0 && *n.Mesh < len(doc.Meshes) {
			globalMeshID := meshBase + *n.Mesh
			sm := out.Meshes[globalMeshID]
			if len(sm.Primitives) > 0 {
				wmin := math3d.Vec3{X: math.MaxFloat32, Y: math.MaxFloat32, Z: math.MaxFloat32}
				wmax := math3d.Vec3{X: -math.MaxFloat32, Y: -math.MaxFloat32, Z: -math.MaxFloat32}
				for _, p := range sm.Primitives {
					pmin, pmax := transformAABB(world, p.LocalMin, p.LocalMax)
					if pmin.X < wmin.X {
						wmin.X = pmin.X
					}
					if pmin.Y < wmin.Y {
						wmin.Y = pmin.Y
					}
					if pmin.Z < wmin.Z {
						wmin.Z = pmin.Z
					}
					if pmax.X > wmax.X {
						wmax.X = pmax.X
					}
					if pmax.Y > wmax.Y {
						wmax.Y = pmax.Y
					}
					if pmax.Z > wmax.Z {
						wmax.Z = pmax.Z
					}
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
			walk(ch, world, tier)
		}
	}

	if len(doc.Scenes) > 0 {
		scIdx := doc.Scene
		if scIdx < 0 || scIdx >= len(doc.Scenes) {
			scIdx = 0
		}
		for _, root := range doc.Scenes[scIdx].Nodes {
			walk(root, rootTransform, 0)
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
	invCell float64
	cells   map[walkCellKey][]walkTri
}

func isWalkableSurfaceMaterial(nameLower string, isTower bool) bool {
	if isTower {
		switch nameLower {
		case "stack_ground", "stack_lawn", "stack_track", "stack_slabs":
			return true
		}
		return false
	}
	switch nameLower {
	case "ground", "road_asphalt", "lane_asphalt", "asphalt_apron",
		"sidewalk", "promenade_paver", "plaza", "plaza_border",
		"park_grass", "lot_pad", "concrete", "charcoal_granite",
		"ivory_stone", "wood_warm", "ditch_slab":
		return true
	}
	return strings.Contains(nameLower, "paver") || strings.Contains(nameLower, "plaza") || strings.Contains(nameLower, "sidewalk")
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
				if gx1-gx0 > 96 || gz1-gz0 > 96 {
					continue
				}
				wt := walkTri{
					p0: wp0, p1: wp1, p2: wp2,
					minX: minX, maxX: maxX,
					minZ: minZ, maxZ: maxZ,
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

// sampleGroundHeight returns the walkable floor elevation (metres, excluding eye height) at (x, z),
// climbing curbs/stairs/ramps up to +1.25 m above footY while ignoring overhead roofs and bridges.
func sampleGroundHeight(sc *streetScene, x, z, footY float32, flying bool) float32 {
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
	if len(tris) == 0 {
		return baseY
	}
	maxStep := float32(1.25)
	if flying {
		maxStep = 0.35
	}
	maxY := footY + maxStep
	bestY := float32(-math.MaxFloat32)
	found := false
	const eps = 1e-3
	for i := range tris {
		t := &tris[i]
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
	if found {
		if bestY < baseY-0.6 && baseY <= maxY {
			return baseY
		}
		return bestY
	}
	return baseY
}
