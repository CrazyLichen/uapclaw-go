//go:build integration

// 17.9 RSI 基线兜底/未接入场景拒绝 集成用例（分发层 + 服务域 + 物化器）：
// 新工作区无激活 Harness → 经 BuiltRsiServiceContext + refs provider 走内置
// native Agent 基线并物化；ARTIFACT 分支在 HARNESS-only 装配下创建期返回
// SCENARIO_NOT_SUPPORTED。
//
// 跨子系统 ≥3：server/rsi（18 method 分发）+ agents/harness/common/rsi
// （服务域/物化器/模型解析）+ agents/harness/common/rsi 内 materializer 落盘链。

package rsi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rsi"
	rsihandlers "github.com/uapclaw/uapclaw-go/internal/swarm/server/rsi"
)

// ──────────────────────────── 结构体 ────────────────────────────

// RsiBaselineSuite 内置基线 + ARTIFACT 拒绝集成套件。
type RsiBaselineSuite struct {
	suite.Suite
	handlers  *rsihandlers.AgentServerHandlers
	tasksRoot string
}

// RsiBaselineSuite 入口。
func TestRsiBaselineSuite(t *testing.T) {
	suite.Run(t, new(RsiBaselineSuite))
}

// SetupTest 隔离工作区并用内置基线 refs provider 装配服务域分发层。
func (s *RsiBaselineSuite) SetupTest() {
	t := s.T()
	home := t.TempDir()
	dataDir := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("UAPCLAW_DATA_DIR", dataDir)
	t.Setenv("RSI_ENABLED", "true")
	t.Setenv("RSI_HARNESS_ROOT", "")
	pathutil.ResetCache()
	t.Cleanup(pathutil.ResetCache)

	cfgDir := filepath.Join(dataDir, "config")
	s.Require().NoError(os.MkdirAll(cfgDir, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(
		"rsi:\n  enabled: true\nmodels:\n  defaults:\n    - model_client_config:\n        model_name: m1\n        client_provider: OpenAI\n        api_key: sk-test\n        api_base: https://example.invalid\n        verify_ssl: false\n      model_config_obj:\n        model: m1\n"), 0o644))

	s.tasksRoot = filepath.Join(home, ".uapclawswarm", "rsi", "tasks")
	ctx := rsi.BuildRsiServiceContext(s.tasksRoot, true, false)
	ctx.BindTaskService(func(map[string]any) (string, error) {
		return rsi.ResolveNativeHarnessBaseline(), nil
	})
	s.handlers = rsihandlers.NewAgentServerHandlers(ctx, nil, nil, "web")
}

// callRPC 分发层调用并断言成功。
func (s *RsiBaselineSuite) callRPC(method string, params map[string]any) map[string]any {
	s.T().Helper()
	out := s.handlers.Handle(map[string]any{
		"req_method": method, "params": params, "session_id": "sess-baseline",
	})
	s.Require().Equal(true, out["ok"], "method=%s out=%v", method, out)
	payload, _ := out["payload"].(map[string]any)
	return payload
}

// TestBaselineFallbackAndArtifactReject 新工作区自动使用内置基线；ARTIFACT 明确拒绝。
func (s *RsiBaselineSuite) TestBaselineFallbackAndArtifactReject() {
	t := s.T()
	ds := filepath.Join(t.TempDir(), "ds.json")
	s.Require().NoError(os.WriteFile(ds, []byte(`{"cases":[{"case_id":"c1","input":"1+1=?"}]}`), 0o644))

	created := s.callRPC("rsi.task.create", map[string]any{
		"scenario": "HARNESS", "name": "baseline-fallback", "input_file": ds,
		"model_refs":     map[string]any{"optimizer": "m1", "tester": "m1"},
		"max_iterations": 1,
	})
	taskID, _ := created["task_id"].(string)
	if taskID == "" {
		t.Fatalf("无激活 Harness 时应使用内置基线创建成功: %v", created)
	}
	if status, _ := created["status"].(string); status != "CREATED" {
		t.Fatalf("创建状态漂移: %v", created)
	}
	// 任务目录应物化出内置基线副本与 harness refs。
	taskDir := filepath.Join(s.tasksRoot, taskID)
	var baselineFound bool
	_ = filepath.Walk(taskDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr == nil && info != nil && !info.IsDir() && info.Name() == "harness_config.yaml" {
			data, readErr := os.ReadFile(path)
			if readErr == nil && strings.Contains(string(data), "rsi-native-agent-baseline") {
				baselineFound = true
			}
		}
		return nil
	})
	if !baselineFound {
		t.Fatalf("任务目录未物化内置基线配置: %s", taskDir)
	}
	listed := s.callRPC("rsi.task.list", map[string]any{})
	tasks, _ := listed["tasks"].([]map[string]any)
	if len(tasks) != 1 {
		t.Fatalf("task.list 应含 1 个任务: %v", listed)
	}

	artifact := filepath.Join(t.TempDir(), "paper.tex")
	s.Require().NoError(os.WriteFile(artifact, []byte("\\section{x}"), 0o644))
	out := s.handlers.Handle(map[string]any{
		"req_method": "rsi.task.create",
		"session_id": "sess-baseline",
		"params": map[string]any{
			"scenario": "ARTIFACT", "artifact_type": "PAPER", "name": "paper-reject",
			"artifact_path": artifact,
			"model_refs":    map[string]any{"optimizer": "m1"},
		},
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("ARTIFACT 创建应被拒绝: %v", out)
	}
	code, _ := out["code"].(string)
	errText, _ := out["error"].(string)
	if code != "SCENARIO_NOT_SUPPORTED" || !strings.Contains(errText, "ARTIFACT") {
		t.Fatalf("拒绝语义漂移: code=%q error=%q", code, errText)
	}
}
