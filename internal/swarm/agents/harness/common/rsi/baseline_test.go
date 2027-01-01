package rsi

// baseline_test.go 内置 native Agent 基线 Harness 解析与物化测试。
// 对齐 Python tests/unit_tests/rsi/test_rsi_materialization.py
// test_native_harness_baseline_is_capability_free_and_materializable。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestResolveNativeHarnessBaseline_包内基线可物化 无激活/已装 Harness 时
// 返回内置基线并可直接被物化器复制进任务目录。
func TestResolveNativeHarnessBaseline_包内基线可物化(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	path := ResolveNativeHarnessBaseline()
	if path == "" {
		t.Fatal("内置基线路径不应为空")
	}
	if !strings.HasPrefix(path, filepath.Join(home, ".uapclawswarm", "rsi", "harness")) {
		t.Fatalf("基线应落在工作区 rsi/harness 下，got %s", path)
	}
	// 幂等：二次调用返回同一路径。
	if second := ResolveNativeHarnessBaseline(); second != path {
		t.Fatalf("基线路径应稳定: %s vs %s", path, second)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取基线失败: %v", err)
	}
	var payload map[string]any
	if err := yaml.Unmarshal(data, &payload); err != nil {
		t.Fatalf("基线 YAML 解析失败: %v", err)
	}
	if payload["id"] != "rsi-native-agent-baseline" {
		t.Fatalf("基线 id 漂移: %v", payload["id"])
	}
	for _, capability := range []string{"tools", "rails", "skills", "prompt_sections"} {
		if value, ok := payload[capability]; ok && value != nil {
			t.Fatalf("基线应为无能力包，%s 应为空/缺省，got %v", capability, value)
		}
	}

	tasksRoot := t.TempDir()
	materializer := NewTaskMaterializer(tasksRoot, "", "", false)
	result, err := materializer.MaterializeHarnessRefs("rsi-native-baseline", path, "")
	if err != nil {
		t.Fatalf("内置基线物化失败: %v", err)
	}
	refsPath := valueToString(result["path"])
	refsData, err := os.ReadFile(refsPath)
	if err != nil {
		t.Fatalf("读取物化 refs 失败: %v", err)
	}
	var refs map[string]any
	if err := yaml.Unmarshal(refsData, &refs); err != nil {
		t.Fatalf("refs 解析失败: %v", err)
	}
	harnessRefs, _ := refs["harness_refs"].(map[string]any)
	packagePath := valueToString(harnessRefs["validation_harness"])
	if packagePath == "" || !strings.HasPrefix(packagePath, filepath.Join(tasksRoot, "rsi-native-baseline")) {
		t.Fatalf("物化包应位于任务目录: %s", packagePath)
	}
	if _, err := os.Stat(filepath.Join(packagePath, "harness_config.yaml")); err != nil {
		t.Fatalf("物化包缺少 harness_config.yaml: %v", err)
	}
}

// TestResolveNativeHarnessBaseline_目标被改坏返回空串 目标文件与嵌入内容不一致时
// 按 Python「校验不过返回 None」语义视为不可用，不静默覆盖用户改动。
func TestResolveNativeHarnessBaseline_目标被改坏返回空串(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	target := filepath.Join(home, ".uapclawswarm", "rsi", "harness", "native_baseline", "harness_config.yaml")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	drifted := "id: rsi-native-agent-baseline\ntools: [drifted]\n"
	if err := os.WriteFile(target, []byte(drifted), 0o644); err != nil {
		t.Fatal(err)
	}
	// 缓存按 target 键控，本用例 target 独立，不污染其它用例。
	if got := ResolveNativeHarnessBaseline(); got != "" {
		t.Fatalf("改坏的目标应返回空串，got %s", got)
	}
	// 确认未被静默覆盖。
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != drifted {
		t.Fatal("改坏的目标不应被静默覆盖")
	}
}
