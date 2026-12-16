package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/MoeForge/moejs"
	"github.com/MoeForge/moejs/engine"
	"github.com/nsgo-dev/game/pkg/math3d"
)

const defaultTownSimJSPath = "../street-web/share/town-sim.js"

var esmImportRe = regexp.MustCompile(`(?ms)^\s*import\s+[\s\S]*?from\s+['"][^'"]+['"];?\s*$`)

func stripESMForScript(src string) string {
	src = esmImportRe.ReplaceAllString(src, "")
	src = strings.TrimPrefix(src, "export ")
	src = strings.ReplaceAll(src, "\nexport ", "\n")
	return src
}

type simCarMeta struct {
	ModelKey  string
	ColorSeed float64
}

type simCarPose struct {
	Pos   math3d.Vec3
	Yaw   float32
	Pitch float32
	Roll  float32
}

type townJSSim struct {
	mu          sync.Mutex
	rt          *moejs.Runtime
	stepFn      engine.Value
	tourFn      engine.Value
	carMetas    []simCarMeta
	tourDurSec  float64
}

func newTownJSSim(jsPath string) (*townJSSim, error) {
	if jsPath == "" {
		jsPath = defaultTownSimJSPath
	}
	shareDir := filepath.Dir(jsPath)
	parts := []struct {
		label string
		path  string
	}{
		{"town-spec.js", filepath.Join(shareDir, "town-spec.js")},
		{"terrain.js", filepath.Join(shareDir, "terrain.js")},
		{"town-sim.js", jsPath},
	}
	var srcBuf strings.Builder
	for _, p := range parts {
		raw, err := os.ReadFile(p.path)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p.label, err)
		}
		srcBuf.WriteString(stripESMForScript(string(raw)))
		srcBuf.WriteByte('\n')
	}
	src := srcBuf.String()

	bridge := `
var __trafficSim = createClosedLoopTrafficSim({
  seed: 1337,
  availableModels: ['nbox', 'r32', 'fc3s', 'century'],
});
function __getCarMeta() {
  var out = [];
  var cars = __trafficSim.cars;
  for (var i = 0; i < cars.length; i++) {
    out.push(cars[i].modelKey, cars[i].colorSeed);
  }
  return out;
}
function __stepTraffic(dt) {
  var cars = __trafficSim.step(dt);
  var out = new Array(cars.length * 6);
  for (var i = 0; i < cars.length; i++) {
    var c = cars[i];
    var o = i * 6;
    out[o] = c.x;
    out[o + 1] = c.y;
    out[o + 2] = c.z;
    out[o + 3] = c.yaw;
    out[o + 4] = c.pitch;
    out[o + 5] = c.roll;
  }
  return out;
}
function __getTourDuration() {
  return STACK_SUNSET_KEYFRAMES[STACK_SUNSET_KEYFRAMES.length - 1].t;
}
function __sampleTour(t) {
  var k = sampleTourTimeline(t, STACK_SUNSET_KEYFRAMES);
  return [k.pos[0], k.pos[1], k.pos[2], k.yawDeg, k.pitchDeg, k.hour];
}
`

	rt := moejs.NewRuntime(moejs.Options{MutableIntrinsics: true})
	compiled, err := moejs.CompileScript("town-sim.js", src+"\n"+bridge)
	if err != nil {
		return nil, fmt.Errorf("compile town-sim.js: %w", err)
	}
	if _, err := rt.RunScript(compiled); err != nil {
		return nil, fmt.Errorf("run town-sim.js: %w", err)
	}

	global := engine.ObjectValue(rt.Realm().Global)
	metaFn, err := rt.Get(global, "__getCarMeta")
	if err != nil {
		return nil, err
	}
	stepFn, err := rt.Get(global, "__stepTraffic")
	if err != nil {
		return nil, err
	}
	tourDurFn, err := rt.Get(global, "__getTourDuration")
	if err != nil {
		return nil, err
	}
	tourFn, err := rt.Get(global, "__sampleTour")
	if err != nil {
		return nil, err
	}

	metaRes, err := rt.CallFunction(metaFn, engine.Undefined())
	if err != nil {
		return nil, fmt.Errorf("__getCarMeta: %w", err)
	}
	metaSlice, _ := rt.Realm().ToGo(metaRes).([]any)
	metas := make([]simCarMeta, 0, len(metaSlice)/2)
	for i := 0; i+1 < len(metaSlice); i += 2 {
		mk, _ := metaSlice[i].(string)
		cs := toFloat64(metaSlice[i+1])
		metas = append(metas, simCarMeta{ModelKey: mk, ColorSeed: cs})
	}

	durRes, err := rt.CallFunction(tourDurFn, engine.Undefined())
	if err != nil {
		return nil, fmt.Errorf("__getTourDuration: %w", err)
	}
	durSec := toFloat64(rt.Realm().ToGo(durRes))

	return &townJSSim{
		rt:         rt,
		stepFn:     stepFn,
		tourFn:     tourFn,
		carMetas:   metas,
		tourDurSec: durSec,
	}, nil
}

func toFloat64(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int64:
		return float64(n)
	case int:
		return float64(n)
	default:
		return 0
	}
}

func (s *townJSSim) CarMetas() []simCarMeta {
	return s.carMetas
}

func (s *townJSSim) TourDuration() float64 {
	return s.tourDurSec
}

func (s *townJSSim) StepTraffic(dt float64) []simCarPose {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.rt.CallFunction(s.stepFn, engine.Undefined(), engine.NumberValue(dt))
	if err != nil {
		return nil
	}
	arr, ok := s.rt.Realm().ToGo(res).([]any)
	if !ok || len(arr) < 6 {
		return nil
	}
	poses := make([]simCarPose, len(arr)/6)
	for i := range poses {
		o := i * 6
		poses[i] = simCarPose{
			Pos: math3d.Vec3{
				X: float32(toFloat64(arr[o])),
				Y: float32(toFloat64(arr[o+1])),
				Z: float32(toFloat64(arr[o+2])),
			},
			Yaw:   float32(toFloat64(arr[o+3])),
			Pitch: float32(toFloat64(arr[o+4])),
			Roll:  float32(toFloat64(arr[o+5])),
		}
	}
	return poses
}

func (s *townJSSim) SampleTour(t float64) (pos math3d.Vec3, yawRad, pitchRad, hour float64, done bool) {
	if s == nil {
		return math3d.Vec3{}, 0, 0, 12, true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.rt.CallFunction(s.tourFn, engine.Undefined(), engine.NumberValue(t))
	if err != nil {
		return math3d.Vec3{}, 0, 0, 12, true
	}
	arr, ok := s.rt.Realm().ToGo(res).([]any)
	if !ok || len(arr) < 6 {
		return math3d.Vec3{}, 0, 0, 12, true
	}
	pos = math3d.Vec3{
		X: float32(toFloat64(arr[0])),
		Y: float32(toFloat64(arr[1])),
		Z: float32(toFloat64(arr[2])),
	}
	yawRad = -toFloat64(arr[3]) * math.Pi / 180.0
	pitchRad = toFloat64(arr[4]) * math.Pi / 180.0
	hour = toFloat64(arr[5])
	done = t >= s.tourDurSec
	return pos, yawRad, pitchRad, hour, done
}
