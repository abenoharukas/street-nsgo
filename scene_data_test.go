package main

import (
	"testing"
	"time"
)

func TestLoadStreetProcedural(t *testing.T) {
	t0 := time.Now()
	sc, err := loadStreetProcedural(defaultStreamScriptPath, defaultTowerGLBPath, defaultSceneJSONPath)
	if err != nil {
		t.Fatalf("loadStreetProcedural failed: %v", err)
	}
	if len(sc.Images) == 0 || len(sc.Materials) == 0 || len(sc.Meshes) == 0 || len(sc.Instances) == 0 {
		t.Fatalf("unexpected empty scene: images=%d mats=%d meshes=%d instances=%d",
			len(sc.Images), len(sc.Materials), len(sc.Meshes), len(sc.Instances))
	}
	if sc.TowerInstStart <= 0 || sc.TowerInstStart >= len(sc.Instances) {
		t.Fatalf("expected both street and tower instances: towerInstStart=%d total=%d",
			sc.TowerInstStart, len(sc.Instances))
	}
	if sc.WalkGrid == nil {
		t.Fatalf("expected WalkGrid to be built")
	}
	t.Logf("loaded procedural street + tower in %.2fs: images=%d mats=%d meshes=%d instances=%d (towerStart=%d)",
		time.Since(t0).Seconds(), len(sc.Images), len(sc.Materials), len(sc.Meshes), len(sc.Instances), sc.TowerInstStart)
}
