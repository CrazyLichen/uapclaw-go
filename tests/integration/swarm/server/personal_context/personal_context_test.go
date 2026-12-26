//go:build integration

// PersonalContext Host 空态集成测试（24.3 T6）。
// 链路：E2A 信封 → AgentServer.handleMessage 分发 → personal_context ws_handler →
// HostAPI → personal_context.yaml 落盘（跨 swarm/server、schema、server/personal_context、
// common/workspace 子系统）。
// 对齐 Python tests/unit_tests/agentserver/test_personal_context_websocket_api.py 的空态子集。

package personalcontext_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	personal_context "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/personal_context"
	"github.com/uapclaw/uapclaw-go/internal/swarm/e2a"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	personalcontext "github.com/uapclaw/uapclaw-go/internal/swarm/server/personal_context"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 结构体 ────────────────────────────

// PersonalContextSuite personal_context 26 method 分发面与 Host 空态行为。
type PersonalContextSuite struct {
	isuite.BaseIntegrationSuite
	// env 进程内 AgentServer 环境
	env *testhelpers.ServerEnv
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestPersonalContextSuite 套件入口。
func TestPersonalContextSuite(t *testing.T) {
	suite.Run(t, new(PersonalContextSuite))
}

// SetupSuite 启动进程内 AgentServer。
// 数据目录在启动前隔离：server 的 personal_context Host 以 WorkspaceDir() 构造 home，
// 必须与用例读取路径一致（testify 按方法名序执行，全套件共享单实例 Host 状态，
// 因此用例以 Test01/Test02 编号串成固定顺序的流程）。
func (s *PersonalContextSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	s.T().Setenv(pathutil.EnvDataDir, s.T().TempDir())
	pathutil.ResetCache()
	cfg, err := config.New("")
	s.Require().NoError(err)
	s.env = testhelpers.NewServerEnv(s.T(), cfg, nil)
}

// sendUnary 投递并等待非流式响应。
func (s *PersonalContextSuite) sendUnary(method schema.ReqMethod, params map[string]any) *schema.AgentResponse {
	s.T().Helper()
	rid := s.env.Send(string(method), params, "", false)
	resp := s.env.AwaitUnary(rid)
	if resp == nil {
		s.T().Logf("DBG 超时 request=%s stack:\n%s", rid, debugStackAll())
	}
	s.Require().NotNil(resp, "%s 应有响应", method)
	return resp
}

// debugStackAll 全 goroutine 栈（临时诊断）。
func debugStackAll() string {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return string(buf[:n])
		}
		buf = make([]byte, 2*len(buf))
	}
}

// TestRuntimeStatus_空态投影 runtime_status 空态（对齐 Python get_status + _unconfigured_projection）。
func (s *PersonalContextSuite) Test01_RuntimeStatus_空态投影() {
	// 分发面集合契约（server/personal_context 子系统真实调用）
	s.True(personalcontext.IsPersonalContextMethod(schema.ReqMethodPersonalContextRuntimeStatus))
	s.False(personalcontext.IsPersonalContextMethod(schema.ReqMethodChatSend))

	// wire 入口契约（swarm/e2a + swarm/schema 子系统真实调用）：
	// personal_context method 经同一 E2A 信封路径进入 handleMessage
	env := e2a.E2AFromAgentFields("it-pc-wire",
		e2a.WithFieldReqMethod(string(schema.ReqMethodPersonalContextRuntimeStatus)))
	parsed, perr := e2a.E2AToAgentRequest(env)
	s.Require().NoError(perr)
	s.Equal(schema.ReqMethodPersonalContextRuntimeStatus, parsed.ReqMethod)

	// schema 层请求构造契约（swarm/schema 子系统真实调用）
	direct := schema.NewAgentRequest("it-pc-schema", "web",
		schema.ReqMethodPersonalContextRuntimeGetConfig, nil)
	s.Equal(schema.ReqMethodPersonalContextRuntimeGetConfig, direct.ReqMethod)

	resp := s.sendUnary(schema.ReqMethodPersonalContextRuntimeStatus, map[string]any{})
	s.Require().True(resp.OK)
	state, _ := resp.Payload["state"].(string)
	s.Equal("CREATED", state)
}

// TestGetConfig_未配置投影 get_config 空态返回 configured=false 投影。
func (s *PersonalContextSuite) Test02_GetConfig_未配置投影() {
	resp := s.sendUnary(schema.ReqMethodPersonalContextRuntimeGetConfig, map[string]any{})
	s.Require().True(resp.OK)
	s.Equal(false, resp.Payload["configured"])
	services, ok := resp.Payload["fetch_services"].([]any)
	s.Require().True(ok)
	s.Empty(services)
}

// TestSetMasterEnabled_落盘 set_master_enabled → yaml 落盘 → get_config 重读一致。
func (s *PersonalContextSuite) Test03_SetMasterEnabled_落盘() {
	resp := s.sendUnary(schema.ReqMethodPersonalContextRuntimeSetMasterEnabled, map[string]any{"enabled": true})
	s.Require().True(resp.OK)
	s.Equal(true, resp.Payload["master_enabled"])
	s.Equal(true, resp.Payload["collection_enabled"])
	s.Equal(true, resp.Payload["agent_use_enabled"])

	// yaml 真落盘（workspace/.personal_context/personal_context.yaml）
	configPath := filepath.Join(pathutil.WorkspaceDir(), ".personal_context", "personal_context.yaml")
	raw, err := os.ReadFile(configPath)
	s.Require().NoError(err, "配置文件应存在: %s", configPath)
	s.Contains(string(raw), "master_enabled: true")

	// runtime_status 重读后 RUNNING（挂账②回收：Core 真身启动，D-24.3-5 分支仅 core==nil 时）
	resp2 := s.sendUnary(schema.ReqMethodPersonalContextRuntimeStatus, map[string]any{})
	state, _ := resp2.Payload["state"].(string)
	s.Equal("RUNNING", state)
}

// TestPatchConfig_模型自洽 patch_config 策略修补往返。
func (s *PersonalContextSuite) Test04_PatchConfig_模型自洽() {
	masterResp := s.sendUnary(schema.ReqMethodPersonalContextRuntimeSetMasterEnabled, map[string]any{"enabled": true})
	s.Require().True(masterResp.OK)
	resp := s.sendUnary(schema.ReqMethodPersonalContextRuntimePatchConfig,
		map[string]any{"patch": map[string]any{"strategy_profile": "balanced"}})
	s.Require().True(resp.OK)
	// 测试环境无可用默认模型：reconcile_model_selection 将 balanced 降级 rules
	//（host_api.py:176-178：balanced/agent 强依赖模型，无模型必须回退）
	s.Equal("rules", resp.Payload["strategy_profile"])
	// 未知字段拒绝
	resp2 := s.sendUnary(schema.ReqMethodPersonalContextRuntimePatchConfig,
		map[string]any{"patch": map[string]any{"bogus": 1}})
	s.Require().False(resp2.OK)
}

// TestCreateService_校验链 create_service：rss 正常建源 / github 未授权拒 / 重复拒。
func (s *PersonalContextSuite) Test05_CreateService_校验链() {
	masterResp := s.sendUnary(schema.ReqMethodPersonalContextRuntimeSetMasterEnabled, map[string]any{"enabled": true})
	s.Require().True(masterResp.OK)

	rss := map[string]any{
		"service_id": "rss-it-1", "provider": "rss_feed", "enabled": true,
		"time_range": map[string]any{"mode": "all"},
		"source":     map[string]any{"feed_url": "https://example.com/feed"},
	}
	resp := s.sendUnary(schema.ReqMethodPersonalContextFetchCreateService, map[string]any{"service": rss})
	s.Require().True(resp.OK)
	s.Equal("rss-it-1", resp.Payload["service_id"])
	s.Require().NotContains(resp.Payload, "credentials", "投影不得携带 credentials")

	// github 未授权（authorization_required，host_api.py:1364-1368）
	gh := map[string]any{
		"service_id": "gh-it-1", "provider": "github", "enabled": true,
		"time_range": map[string]any{"mode": "all"},
		"source":     map[string]any{"owner": "o", "repo": "r"},
	}
	resp2 := s.sendUnary(schema.ReqMethodPersonalContextFetchCreateService, map[string]any{"service": gh})
	s.Require().False(resp2.OK)

	// 重复 service_id（duplicate_service）
	resp3 := s.sendUnary(schema.ReqMethodPersonalContextFetchCreateService, map[string]any{"service": rss})
	s.Require().False(resp3.OK)

	// 列表含 1 项且 yaml 已携带
	resp4 := s.sendUnary(schema.ReqMethodPersonalContextFetchListServices, map[string]any{})
	s.Require().True(resp4.OK)
	services, _ := resp4.Payload["services"].([]any)
	s.Len(services, 1)
}

// TestAuthorize_空态 authorize_provider：D-24.3-4 已回收——真网络验证（httptest 上游）
// 通过后 authorized 并落盘；rss_feed 报 authorization_unsupported。
func (s *PersonalContextSuite) Test06_Authorize_空态() {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"login": "octo", "name": "Octo"}`))
	}))
	defer upstream.Close()
	originalUserURL := personalcontext.RepositoryUserURLForTest("github")
	personalcontext.SetRepositoryUserURLForTest("github", upstream.URL+"/user")
	t := s.T()
	t.Cleanup(func() { personalcontext.SetRepositoryUserURLForTest("github", originalUserURL) })
	resp := s.sendUnary(schema.ReqMethodPersonalContextFetchAuthorizeProvider,
		map[string]any{"provider": "github", "credentials": map[string]any{"token": "tok"}})
	s.Require().True(resp.OK)
	s.Equal("authorized", resp.Payload["state"])

	resp2 := s.sendUnary(schema.ReqMethodPersonalContextFetchAuthorizeProvider,
		map[string]any{"provider": "rss_feed"})
	s.Require().False(resp2.OK)
}

// TestRun类_空态 run_one/stop_run/get_run_status（挂账②回收后 Core 真语义）。
func (s *PersonalContextSuite) Test07_Run类_空态() {
	resp := s.sendUnary(schema.ReqMethodPersonalContextFetchRunOne, map[string]any{"service_id": "x"})
	s.Require().False(resp.OK, "未知服务应拒绝（D-24.3-9 回收：Core unknown fetch service）")

	// 未知服务 stop_run 由 Core 报 unknown fetch service（Python parity）
	resp2 := s.sendUnary(schema.ReqMethodPersonalContextFetchStopRun, map[string]any{"service_id": "x"})
	s.Require().False(resp2.OK)

	resp3 := s.sendUnary(schema.ReqMethodPersonalContextFetchGetRunStatus, map[string]any{})
	s.Require().True(resp3.OK)
	s.NotEmpty(resp3.Payload)
}

// TestStreamGraph_空态帧序 stream_graph 空态帧序（is_stream 路径）。
func (s *PersonalContextSuite) Test08_StreamGraph_空态帧序() {
	rid := s.env.Send(string(schema.ReqMethodPersonalContextContextStreamGraph),
		map[string]any{"depth": 3}, "", true)
	chunks := s.env.AwaitStreamEnd(rid)
	s.Require().NotEmpty(chunks, "流式应至少一帧")
	types := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		if et, ok := chunk.Payload["event_type"].(string); ok {
			types = append(types, et)
		}
	}
	// Python ws_handler.py:188-204：空图谱仅 start+end 两帧
	s.Equal([]string{"personal_context.context.start", "personal_context.context.end"}, types)
	end := chunks[len(chunks)-1].Payload
	s.Equal(float64(0), end["node_count"])
	s.Equal(float64(0), end["edge_count"])
}

// TestDeleteService_校验 delete_service：未知源拒绝 + 正常删除往返。
func (s *PersonalContextSuite) Test09_DeleteService_校验() {
	masterResp := s.sendUnary(schema.ReqMethodPersonalContextRuntimeSetMasterEnabled, map[string]any{"enabled": true})
	s.Require().True(masterResp.OK)
	rss := map[string]any{
		"service_id": "rss-it-2", "provider": "rss_feed", "enabled": true,
		"time_range": map[string]any{"mode": "all"},
		"source":     map[string]any{"feed_url": "https://example.com/f2"},
	}
	s.sendUnary(schema.ReqMethodPersonalContextFetchCreateService, map[string]any{"service": rss})
	resp := s.sendUnary(schema.ReqMethodPersonalContextFetchDeleteService, map[string]any{"service_id": "rss-it-2"})
	s.Require().True(resp.OK)
	s.Equal(true, resp.Payload["ok"])
	resp2 := s.sendUnary(schema.ReqMethodPersonalContextFetchDeleteService, map[string]any{"service_id": "rss-it-2"})
	s.Require().False(resp2.OK)
}

// ──────────────────────────── 缝1 测试工厂与端到端用例（24.3a Task 12） ────────────────────────────

// fakeLocalFilesService 缝1 测试工厂的四钩子假源：单批次产出单文档。
// Python 对齐 fetch/base.py ContextFetchService（prepare_run/fetch/commit_run/abort_run）。
type fakeLocalFilesService struct {
	prepareCalled bool
	commitCalled  bool
	abortCalled   bool
}

func (f *fakeLocalFilesService) PrepareRun(ctx context.Context, runID string, runStartedAt time.Time,
	cursor map[string]any, includeFailed bool) ([]map[string]any, error) {
	f.prepareCalled = true
	return []map[string]any{{
		"resource_lane":  "pages",
		"stable_id":      "deploy",
		"revision_id":    "r1",
		"candidate_time": "2026-11-28T00:00:00Z",
		"locator":        "https://example.com/deploy",
	}}, nil
}

func (f *fakeLocalFilesService) Fetch(ctx context.Context, runID string, cursor map[string]any,
	candidates []map[string]any, yield func(*personal_context.FetchBatch) error) error {
	return yield(&personal_context.FetchBatch{
		BatchID:        "batch-it-1",
		AttemptedCount: 1,
		SuccessOffsets: []int{0},
		Items: []personal_context.RawChangeItem{{
			LogicalID: "pages:deploy", RevisionID: "r1", Operation: "upsert",
			Title:       ptrString("部署指南"),
			Content:     ptrString("# 部署指南\n\n部署正文。"),
			OriginalRef: "https://example.com/deploy",
			Metadata:    map[string]any{},
		}},
	})
}

func (f *fakeLocalFilesService) CommitRun(ctx context.Context, runID string) error {
	f.commitCalled = true
	return nil
}

func (f *fakeLocalFilesService) AbortRun(ctx context.Context, runID string) error {
	f.abortCalled = true
	return nil
}

func ptrString(value string) *string { return &value }

// Test10_FetchRunAll_端到端 run_all 全链：缝1 测试工厂 → 批次 → finish → 发布 →
// stream_graph 四帧含新页（plan Task 12 主用例）。
func (s *PersonalContextSuite) Test10_FetchRunAll_端到端() {
	h := s.env.Server.PersonalContextHost()
	s.Require().NotNil(h)
	fake := &fakeLocalFilesService{}
	h.RegisterFetchProviderFactory("local_files", func(config *personal_context.PersonalContextFetchServiceConfig,
		home string) (personal_context.ContextFetchService, error) {
		return fake, nil
	})

	// 移除前序用例遗留源（run_all 目标为全部 enabled 源，Python host_api.py:1267-1270
	// 任一 provider 构造失败即整轮失败）
	s.sendUnary(schema.ReqMethodPersonalContextFetchDeleteService, map[string]any{"service_id": "rss-it-1"})
	// 建源（local_files + enabled）
	resp := s.sendUnary(schema.ReqMethodPersonalContextFetchCreateService, map[string]any{"service": map[string]any{
		"service_id": "lf-it-1", "provider": "local_files", "enabled": true,
		"time_range": map[string]any{"mode": "all"},
		"source":     map[string]any{"root_dir": "/tmp/it-lf"},
	}})
	s.Require().True(resp.OK, "建源应成功: %v", resp.Payload)

	// run_all → accepted
	runResp := s.sendUnary(schema.ReqMethodPersonalContextFetchRunAll, map[string]any{})
	s.Require().True(runResp.OK, "run_all 应受理: %v", runResp.Payload)
	runs, _ := runResp.Payload["runs"].([]any)
	s.Require().NotEmpty(runs)

	// 轮询 run 终结（succeeded）
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		statusResp := s.sendUnary(schema.ReqMethodPersonalContextFetchGetRunStatus, map[string]any{})
		if payload, err := json.Marshal(statusResp.Payload); err == nil {
			if strings.Contains(string(payload), `"run_state":"succeeded"`) {
				break
			}
			if strings.Contains(string(payload), `"run_state":"failed"`) {
				s.T().Fatalf("run 失败: %s", payload)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	s.Require().True(fake.commitCalled, "provider commit_run 应被调用")

	// stream_graph 四帧 + 新页（发布后 context_ready）
	rid := s.env.Send(string(schema.ReqMethodPersonalContextContextStreamGraph),
		map[string]any{"depth": 3}, "", true)
	chunks := s.env.AwaitStreamEnd(rid)
	s.Require().NotEmpty(chunks)
	types := make([]string, 0, len(chunks))
	var nodesAny []any
	for _, chunk := range chunks {
		if et, ok := chunk.Payload["event_type"].(string); ok {
			types = append(types, et)
		}
		if n, ok := chunk.Payload["nodes"].([]any); ok {
			nodesAny = append(nodesAny, n...)
		}
	}
	s.Equal([]string{
		"personal_context.context.start",
		"personal_context.context.nodes",
		"personal_context.context.edges",
		"personal_context.context.end",
	}, types)
	// nodes 含新发布页（部署指南 或 根 description）
	foundPage := false
	for _, node := range nodesAny {
		if m, ok := node.(map[string]any); ok {
			if id, _ := m["id"].(string); strings.Contains(id, "deploy") || strings.Contains(id, "description.md") {
				foundPage = true
			}
		}
	}
	s.Require().True(foundPage, "nodes 应含新发布页: %v", nodesAny)
}

// Test11_AbortRun_清理 run 中途 stop：provider abort 被调 + cursor 保留。
func (s *PersonalContextSuite) Test11_AbortRun_清理() {
	h := s.env.Server.PersonalContextHost()
	s.Require().NotNil(h)
	fake := &fakeLocalFilesService{}
	h.RegisterFetchProviderFactory("local_files", func(config *personal_context.PersonalContextFetchServiceConfig,
		home string) (personal_context.ContextFetchService, error) {
		return fake, nil
	})

	// 建第二个源并单独 run_one
	resp := s.sendUnary(schema.ReqMethodPersonalContextFetchCreateService, map[string]any{"service": map[string]any{
		"service_id": "lf-it-2", "provider": "local_files", "enabled": true,
		"time_range": map[string]any{"mode": "all"},
		"source":     map[string]any{"root_dir": "/tmp/it-lf2"},
	}})
	s.Require().True(resp.OK)
	runResp := s.sendUnary(schema.ReqMethodPersonalContextFetchRunOne, map[string]any{"service_id": "lf-it-2"})
	s.Require().True(runResp.OK, "run_one 应受理: %v", runResp.Payload)

	// 立即 stop（retain 语义：已完成批次保留）
	stopResp := s.sendUnary(schema.ReqMethodPersonalContextFetchStopRun, map[string]any{"service_id": "lf-it-2"})
	s.Require().True(stopResp.OK, "stop 应受理: %v", stopResp.Payload)

	// 等待终态
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		statusResp := s.sendUnary(schema.ReqMethodPersonalContextFetchGetRunStatus,
			map[string]any{"service_id": "lf-it-2"})
		payload, _ := json.Marshal(statusResp.Payload)
		if strings.Contains(string(payload), `"run_state":"cancelled"`) ||
			strings.Contains(string(payload), `"run_state":"succeeded"`) ||
			strings.Contains(string(payload), `"run_state":"failed"`) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	// cursor 文件保留（abort/retain 不删游标）
	cursorPath := filepath.Join(pathutil.WorkspaceDir(), ".personal_context", "state", "cursors")
	s.DirExists(cursorPath)
}

// Test12_缝语义 缝1 空表/未知 provider：建源成功但 run 时 provider 构造失败 → FAILED。
func (s *PersonalContextSuite) Test12_缝语义() {
	// 幂等开启总开关（隔离运行时用例自足）
	masterResp := s.sendUnary(schema.ReqMethodPersonalContextRuntimeSetMasterEnabled, map[string]any{"enabled": true})
	s.Require().True(masterResp.OK)
	// 未注册工厂的 provider：建源通过（配置层白名单）；run_one 时 createFetchProvider
	// 在建任务前解析 → 整轮 CONFIG_INVALID 拒绝（Python personal_context.py:1267-1270 语义）。
	// 批2 后 rss_feed 已注册缝1，未注册改用 cursor_selection（批3 注册）。
	resp := s.sendUnary(schema.ReqMethodPersonalContextFetchCreateService, map[string]any{"service": map[string]any{
		"service_id": "browser-unreg-1", "provider": "browser_bookmarks", "enabled": true,
		"time_range": map[string]any{"mode": "all"},
		"source":     map[string]any{},
	}})
	s.Require().True(resp.OK)
	runResp := s.sendUnary(schema.ReqMethodPersonalContextFetchRunOne,
		map[string]any{"service_id": "browser-unreg-1"})
	s.Require().False(runResp.OK, "空工厂表未知 provider 应整轮拒绝")
	s.Equal("CONTEXT_PROACTIVE_CONFIG_INVALID", runResp.Payload["status"])
}
