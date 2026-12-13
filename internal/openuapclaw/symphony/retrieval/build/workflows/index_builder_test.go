package workflows

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
)

// TestIndexBuilderBuildFull 无 LLM 回退全量
func TestIndexBuilderBuildFull(t *testing.T) {
	skillA := filepath.Join(t.TempDir(), "alpha")
	makeSkillRoot(t, skillA)
	outDir := filepath.Join(t.TempDir(), "out")
	got, err := IndexBuilderBuild([]string{skillA}, outDir, "skill", NewBuildConfig(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if got != outDir {
		t.Fatalf("输出漂移: %s", got)
	}
	if _, err := os.Stat(filepath.Join(outDir, build.TreeIndexFilename)); err != nil {
		t.Fatal("树索引缺失")
	}
	// output_dir 必填
	_, err = IndexBuilderBuild([]string{skillA}, "", "skill", NewBuildConfig(), nil, "")
	if err == nil || !strings.Contains(err.Error(), "output_dir is required") {
		t.Fatalf("校验漂移: %v", err)
	}
	// 双源互斥
	_, err = IndexBuilderBuild([]string{skillA}, outDir, "skill", NewBuildConfig(), NewBuildConfig(), "")
	if err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("互斥漂移: %v", err)
	}
}

// TestIndexBuilderAddIncremental 增量 add
func TestIndexBuilderAddIncremental(t *testing.T) {
	// 基线：先全量建 w1
	skillW1 := filepath.Join(t.TempDir(), "w1")
	makeSkillRoot(t, skillW1)
	baseDir := filepath.Join(t.TempDir(), "base")
	if _, err := IndexBuilderBuild([]string{skillW1}, baseDir, "skill", NewBuildConfig(), nil, ""); err != nil {
		t.Fatal(err)
	}
	// add w2
	skillW2 := filepath.Join(t.TempDir(), "w2")
	makeSkillRoot(t, skillW2)
	outDir := filepath.Join(t.TempDir(), "out")
	if _, err := IndexBuilderAdd([]string{skillW2}, baseDir, outDir, "skill", NewBuildConfig(), nil, ""); err != nil {
		t.Fatal(err)
	}
	catalogRaw, _ := os.ReadFile(filepath.Join(outDir, build.CatalogFilename))
	// w2 经低置信回退挂树 → 记录在册
	if !strings.Contains(string(catalogRaw), "w2") {
		t.Fatalf("新增记录缺失: %s", catalogRaw)
	}
	// base_index_dir 必填
	if _, err := IndexBuilderAdd(nil, "", outDir, "skill", NewBuildConfig(), nil, ""); err == nil || !strings.Contains(err.Error(), "base_index_dir is required") {
		t.Fatalf("校验漂移: %v", err)
	}
}

// TestIndexBuilderDeleteIncremental 增量 delete
func TestIndexBuilderDeleteIncremental(t *testing.T) {
	skillW1 := filepath.Join(t.TempDir(), "w1")
	makeSkillRoot(t, skillW1)
	skillW2 := filepath.Join(t.TempDir(), "w2")
	makeSkillRoot(t, skillW2)
	baseDir := filepath.Join(t.TempDir(), "base")
	if _, err := IndexBuilderBuild([]string{skillW1, skillW2}, baseDir, "skill", NewBuildConfig(), nil, ""); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(t.TempDir(), "out")
	got, err := IndexBuilderDelete([]string{skillW2}, baseDir, outDir, "skill", NewBuildConfig(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	catalogRaw, _ := os.ReadFile(filepath.Join(outDir, build.CatalogFilename))
	if strings.Contains(string(catalogRaw), `"worker_id":"w2"`) {
		t.Fatalf("w2 应被删: %s", catalogRaw)
	}
	if !strings.Contains(string(catalogRaw), `"worker_id":"w1"`) {
		t.Fatal("w1 应保留")
	}
	_ = got
}

// TestIndexBuilderLocalDirOutput 输出目录条件
func TestIndexBuilderLocalDirOutput(t *testing.T) {
	// 本地输出（非 S3）直建：与 S3 分支互斥形态验证
	skillA := filepath.Join(t.TempDir(), "alpha")
	makeSkillRoot(t, skillA)
	outDir := t.TempDir()
	got, err := IndexBuilderBuild([]string{skillA}, outDir, "skill", NewBuildConfig(), nil, "")
	if err != nil || got != outDir {
		t.Fatalf("本地输出漂移: %s %v", got, err)
	}
}
