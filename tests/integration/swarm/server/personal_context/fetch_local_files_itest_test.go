//go:build integration

// PersonalContext local_files 采集真链集成测试（24.3b 批1 T7）。
// 链路：E2A 信封 → AgentServer.handleMessage 分发 → personal_context ws_handler →
// HostAPI（缝1 工厂表 local_files）→ Core run 生命周期（prepare_run → fetch →
// 分块 → 发布 → 游标提交）→ context 树落盘。
// 跨子系统：swarm/server、schema、openuapclaw/harness/personal_context、common/workspace。

package personalcontext_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	personalcontext "github.com/uapclaw/uapclaw-go/internal/swarm/server/personal_context"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 结构体 ────────────────────────────

// FetchLocalFilesSuite local_files 采集真链（24.3b 批1）。
type FetchLocalFilesSuite struct {
	isuite.BaseIntegrationSuite
	// env 进程内 AgentServer 环境
	env *testhelpers.ServerEnv
	// sourceRoot 采集源目录（服务端进程同机可达）
	sourceRoot string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestFetchLocalFilesSuite 套件入口。
func TestFetchLocalFilesSuite(t *testing.T) {
	suite.Run(t, new(FetchLocalFilesSuite))
}

// SetupSuite 启动进程内 AgentServer 并准备采集源。
func (s *FetchLocalFilesSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	s.T().Setenv(pathutil.EnvDataDir, s.T().TempDir())
	pathutil.ResetCache()
	// 采集源目录：2 个 md 文件（服务端与本测试同进程，直接可达）
	s.sourceRoot = s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(s.sourceRoot, "note-a.md"), []byte("# 标题甲\n\n正文甲。"), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(s.sourceRoot, "note-b.md"), []byte("# 标题乙\n\n正文乙。"), 0o644))
	cfg, err := config.New("")
	s.Require().NoError(err)
	s.env = testhelpers.NewServerEnv(s.T(), cfg, nil)
}

// sendUnary 投递并等待非流式响应。
func (s *FetchLocalFilesSuite) sendUnary(method schema.ReqMethod, params map[string]any) *schema.AgentResponse {
	s.T().Helper()
	rid := s.env.Send(string(method), params, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().NotNil(resp, "%s 应有响应", method)
	return resp
}

// latestRunRecord 返回该服务最近一次 run 记录（未终结返回 nil）。
// 载荷形状：{"services": [{"service_id", "runs": [记录...]}]}（Core GetFetchRunStatus）。
func (s *FetchLocalFilesSuite) latestRunRecord(serviceID string) map[string]any {
	s.T().Helper()
	resp := s.sendUnary(schema.ReqMethodPersonalContextFetchGetRunStatus, map[string]any{})
	if !resp.OK {
		s.T().Fatalf("get_run_status 应成功: %v", resp.Payload)
	}
	groups, _ := resp.Payload["services"].([]any)
	for _, groupAny := range groups {
		group, ok := groupAny.(map[string]any)
		if !ok || group["service_id"] != serviceID {
			continue
		}
		runs, _ := group["runs"].([]any)
		if len(runs) == 0 {
			return nil
		}
		// runs 最新在前（identity 过滤把当前 run 放首位的 Core 排序语义）
		latest, _ := runs[0].(map[string]any)
		return latest
	}
	return nil
}

// ──────────────────────────── 用例 ────────────────────────────

// Test01_本地采集真链 启用主开关 → 建源 → run_one → 发布 → 游标推进。
func (s *FetchLocalFilesSuite) Test01_本地采集真链() {
	master := s.sendUnary(schema.ReqMethodPersonalContextRuntimeSetMasterEnabled, map[string]any{"enabled": true})
	s.Require().True(master.OK)

	service := map[string]any{
		"service_id": "local-it-1", "provider": "local_files", "enabled": true,
		"time_range": map[string]any{"mode": "all"},
		"source":     map[string]any{"root_dir": s.sourceRoot},
	}
	createResp := s.sendUnary(schema.ReqMethodPersonalContextFetchCreateService, map[string]any{"service": service})
	s.Require().True(createResp.OK, "local_files 建源应成功: %v", createResp.Payload)

	runResp := s.sendUnary(schema.ReqMethodPersonalContextFetchRunOne, map[string]any{"service_id": "local-it-1"})
	s.Require().True(runResp.OK, "run_one 应受理: %v", runResp.Payload)

	// 发布产物：context 树出现（Core 发布面）
	// Core home=WorkspaceDir()/.personal_context，contextRootPath=home/workspace/context
	contextPath := filepath.Join(pathutil.WorkspaceDir(), ".personal_context", "workspace", "context")
	deadline := time.Now().Add(30 * time.Second)
	published := false
	for time.Now().Before(deadline) {
		if _, err := os.Stat(contextPath); err == nil {
			entries, readErr := os.ReadDir(contextPath)
			if readErr == nil && len(entries) > 0 {
				published = true
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	s.Require().True(published, "context 树应在发布后出现: %s", contextPath)

	// 等待游标提交（shield 提交在发布后异步落地）
	cursorPath := filepath.Join(pathutil.WorkspaceDir(), ".personal_context", "state", "cursors", "local-it-1.json")
	cursorDeadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(cursorDeadline) {
		if _, err := os.Stat(cursorPath); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.Require().NoError(func() error {
		if _, err := os.Stat(cursorPath); err != nil {
			return err
		}
		return nil
	}(), "游标应在提交后落盘")

	// 运行记录：run_state=succeeded
	deadline2 := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline2) {
		record := s.latestRunRecord("local-it-1")
		if record != nil {
			runState, _ := record["run_state"].(string)
			if runState == "succeeded" {
				return
			}
			if runState == "failed" {
				s.T().Fatalf("采集轮失败: %v", record)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	s.T().Fatal("采集轮未在 30s 内终结")
}

// Test02_游标推进零重复 第二轮采集：无变更 → no_new_content。
func (s *FetchLocalFilesSuite) Test02_游标推进零重复() {
	// 第一轮 run_id（游标推进对比基准）
	first := s.latestRunRecord("local-it-1")
	s.Require().NotNil(first)
	firstRunID, _ := first["run_id"].(string)

	runResp := s.sendUnary(schema.ReqMethodPersonalContextFetchRunOne, map[string]any{"service_id": "local-it-1"})
	s.Require().True(runResp.OK)

	deadline := time.Now().Add(30 * time.Second)
	noNew := false
	for time.Now().Before(deadline) {
		record := s.latestRunRecord("local-it-1")
		if record != nil {
			runState, _ := record["run_state"].(string)
			runID, _ := record["run_id"].(string)
			if runID == firstRunID {
				// 第二轮尚未写史：等新 run 终结
				time.Sleep(100 * time.Millisecond)
				continue
			}
			if runState == "succeeded" {
				noNew, _ = record["no_new_content"].(bool)
				break
			}
			if runState == "failed" {
				s.T().Fatalf("第二轮采集失败: %v", record)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	s.Require().True(noNew, "第二轮采集应无新内容（游标推进）")
}

// 编译期锚定 HostAPI 引用（防止包路径漂移）。
var _ = personalcontext.NewPersonalContextHostAPI
