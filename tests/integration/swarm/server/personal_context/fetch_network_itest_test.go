//go:build integration

// PersonalContext 批2 网络源集成测试（24.3b 批2 T9）。
// 链路：E2A 信封 → AgentServer.handleMessage → personal_context ws_handler →
// HostAPI（缝1 工厂表五源）→ Core run 生命周期。
// 真链用例凭据经环境变量注入（github=OPENUAPCLAW_TEST_GITHUB_PAT 等），缺失 Skip。
// 跨子系统：swarm/server、schema、openuapclaw/harness/personal_context。

package personalcontext_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	corepc "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/personal_context"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 结构体 ────────────────────────────

// FetchNetworkSuite 批2 网络源缝1 注册与配置链（24.3b 批2）。
type FetchNetworkSuite struct {
	isuite.BaseIntegrationSuite
	env *testhelpers.ServerEnv
}

// SetupSuite 启动进程内 AgentServer（与批1 套件同构，批次独立不共用状态）。
func (s *FetchNetworkSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	s.T().Setenv(pathutil.EnvDataDir, s.T().TempDir())
	pathutil.ResetCache()
	cfg, err := config.New("")
	s.Require().NoError(err)
	s.env = testhelpers.NewServerEnv(s.T(), cfg, nil)
}

// sendUnary 投递并等待非流式响应。
func (s *FetchNetworkSuite) sendUnary(method schema.ReqMethod, params map[string]any) *schema.AgentResponse {
	s.T().Helper()
	rid := s.env.Send(string(method), params, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().NotNil(resp, "%s 应有响应", method)
	return resp
}

// patFromEnv 读取环境变量凭据。
func patFromEnv(key string) string {
	return os.Getenv(key)
}

// waitRunTerminal 轮询等待 run 终态。
func (s *FetchNetworkSuite) waitRunTerminal(serviceID string, timeoutSeconds int) {
	s.T().Helper()
	deadline := time.Now().Add(time.Duration(timeoutSeconds) * time.Second)
	for time.Now().Before(deadline) {
		resp := s.sendUnary(schema.ReqMethodPersonalContextFetchGetRunStatus, map[string]any{})
		if !resp.OK {
			time.Sleep(2 * time.Second)
			continue
		}
		groups, _ := resp.Payload["services"].([]any)
		terminal := false
		for _, groupAny := range groups {
			group, ok := groupAny.(map[string]any)
			if !ok || group["service_id"] != serviceID {
				continue
			}
			runs, _ := group["runs"].([]any)
			if len(runs) == 0 {
				return
			}
			if latest, ok := runs[0].(map[string]any); ok {
				switch latest["run_state"] {
				case "succeeded", "partial_succeeded", "failed", "cancelled":
					terminal = true
				}
			}
		}
		if terminal {
			return
		}
		time.Sleep(2 * time.Second)
	}
	s.T().Fatalf("run %s 未在 %ds 内到达终态", serviceID, timeoutSeconds)
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestFetchNetworkSuite 套件入口。
func TestFetchNetworkSuite(t *testing.T) {
	suite.Run(t, new(FetchNetworkSuite))
}

// ──────────────────────────── 用例 ────────────────────────────

// Test01_四源工厂注册 无凭据前置源 create_service 经缝1 工厂表建立成功
// （批3 后 8 源全注册）。
func (s *FetchNetworkSuite) Test01_四源工厂注册() {
	master := s.sendUnary(schema.ReqMethodPersonalContextRuntimeSetMasterEnabled, map[string]any{"enabled": true})
	s.Require().True(master.OK)

	// 仓库类 provider（github/gitcode）创建前置要求凭据授权，真链用例覆盖；
	// 此处覆盖无凭据前置的两类 + 缝1 注册面。
	cases := []struct {
		serviceID string
		provider  string
		source    map[string]any
	}{
		{"feishu-it-1", "feishu", map[string]any{"mode": "wiki_space", "wiki_space_id": "712345"}},
		{"rss-it-1", "rss_feed", map[string]any{"feed_url": "https://example.com/feed.xml"}},
		{"bookmarks-it-1", "browser_bookmarks", map[string]any{
			"profile": "Default", "bookmarks_path": s.T().TempDir() + "/Bookmarks",
			"include_subfolders": true, "fetch_page_content": false,
		}},
		{"zhihu-it-1", "zhihu_reader", map[string]any{"column_url": "https://www.zhihu.com/column/c_123456"}},
		{"toutiao-it-1", "toutiao_reader", map[string]any{"profile_url": "https://www.toutiao.com/c/user/token/MS4wLjABAAAAxabC=/"}},
	}
	for _, tc := range cases {
		service := map[string]any{
			"service_id": tc.serviceID, "provider": tc.provider, "enabled": false,
			"time_range": map[string]any{"mode": "all"},
			"source":     tc.source,
		}
		resp := s.sendUnary(schema.ReqMethodPersonalContextFetchCreateService, map[string]any{"service": service})
		s.Require().True(resp.OK, "%s 建源应成功（缝1 已注册）: %v", tc.provider, resp.Payload)
	}
}

// Test02_未注册provider拒绝 未知 provider → 配置应被拒（缝1 空表语义；
// 批3 后 8 源全注册，改用不在白名单的非法 provider 名）。
func (s *FetchNetworkSuite) Test02_未注册provider拒绝() {
	service := map[string]any{
		"service_id": "unknown-it-1", "provider": "unknown_provider", "enabled": false,
		"time_range": map[string]any{"mode": "all"},
		"source":     map[string]any{},
	}
	resp := s.sendUnary(schema.ReqMethodPersonalContextFetchCreateService, map[string]any{"service": service})
	s.Require().False(resp.OK, "未知 provider 应拒绝（配置白名单）")
}

// Test03_rss非https拒绝 rss feed_url 强制 https。
func (s *FetchNetworkSuite) Test03_rss非https拒绝() {
	service := map[string]any{
		"service_id": "rss-bad-1", "provider": "rss_feed", "enabled": false,
		"time_range": map[string]any{"mode": "all"},
		"source":     map[string]any{"feed_url": "http://example.com/feed.xml"},
	}
	resp := s.sendUnary(schema.ReqMethodPersonalContextFetchCreateService, map[string]any{"service": service})
	s.Require().False(resp.OK, "非 https feed 应拒绝")
}

// Test04_github真链 可选：环境提供 PAT 时跑真链采集。
func (s *FetchNetworkSuite) Test04_github真链() {
	pat := patFromEnv("OPENUAPCLAW_TEST_GITHUB_PAT")
	if pat == "" {
		s.T().Skip("OPENUAPCLAW_TEST_GITHUB_PAT 未设置，跳过 github 真链")
	}
	master := s.sendUnary(schema.ReqMethodPersonalContextRuntimeSetMasterEnabled, map[string]any{"enabled": true})
	s.Require().True(master.OK)
	// Python 流：仓库凭据由 authorize_provider 管理（host_api.py:1554-1557 禁止
	// service payload 携带 credentials）→ 先 authorize 落盘再建源
	authResp := s.sendUnary(schema.ReqMethodPersonalContextFetchAuthorizeProvider,
		map[string]any{"provider": "github", "credentials": map[string]any{"token": pat}})
	s.Require().True(authResp.OK, "authorize: %v", authResp.Payload)
	s.Require().Equal("authorized", authResp.Payload["state"])
	service := map[string]any{
		"service_id": "github-real-1", "provider": "github", "enabled": true,
		"time_range": map[string]any{"mode": "all"},
		"source":     map[string]any{"owner": "octocat", "repo": "hello-world", "resources": []any{"readme"}},
	}
	createResp := s.sendUnary(schema.ReqMethodPersonalContextFetchCreateService, map[string]any{"service": service})
	s.Require().True(createResp.OK, "github 建源: %v", createResp.Payload)
	runResp := s.sendUnary(schema.ReqMethodPersonalContextFetchRunOne, map[string]any{"service_id": "github-real-1"})
	s.Require().True(runResp.OK, "run_one 受理: %v", runResp.Payload)
	s.waitRunTerminal("github-real-1", 120)
}

// Test05_gitcode真链 可选：环境提供 PAT 时跑真链采集。
func (s *FetchNetworkSuite) Test05_gitcode真链() {
	pat := patFromEnv("OPENUAPCLAW_TEST_GITCODE_PAT")
	if pat == "" {
		s.T().Skip("OPENUAPCLAW_TEST_GITCODE_PAT 未设置，跳过 gitcode 真链")
	}
	master := s.sendUnary(schema.ReqMethodPersonalContextRuntimeSetMasterEnabled, map[string]any{"enabled": true})
	s.Require().True(master.OK)
	authResp := s.sendUnary(schema.ReqMethodPersonalContextFetchAuthorizeProvider,
		map[string]any{"provider": "gitcode", "credentials": map[string]any{"pat": pat}})
	s.Require().True(authResp.OK, "gitcode authorize: %v", authResp.Payload)
	s.Require().Equal("authorized", authResp.Payload["state"])
	service := map[string]any{
		"service_id": "gitcode-real-1", "provider": "gitcode", "enabled": true,
		"time_range": map[string]any{"mode": "all"},
		"source":     map[string]any{"owner": "mindspore", "repo": "docs", "resources": []any{"readme"}},
	}
	createResp := s.sendUnary(schema.ReqMethodPersonalContextFetchCreateService, map[string]any{"service": service})
	s.Require().True(createResp.OK, "gitcode 建源: %v", createResp.Payload)
	runResp := s.sendUnary(schema.ReqMethodPersonalContextFetchRunOne, map[string]any{"service_id": "gitcode-real-1"})
	s.Require().True(runResp.OK, "run_one 受理: %v", runResp.Payload)
	s.waitRunTerminal("gitcode-real-1", 120)
}

// Test06_feishu真链 可选：环境有已授权 lark-cli 时跑发现面（授权态由真实 CLI 持有）。
func (s *FetchNetworkSuite) Test06_feishu真链() {
	if patFromEnv("OPENUAPCLAW_TEST_FEISHU_READY") == "" {
		s.T().Skip("OPENUAPCLAW_TEST_FEISHU_READY 未设置（首次设备码扫码为人工验证步骤，见 spec §5 方案 A）")
	}
	master := s.sendUnary(schema.ReqMethodPersonalContextRuntimeSetMasterEnabled, map[string]any{"enabled": true})
	s.Require().True(master.OK)
	service := map[string]any{
		"service_id": "feishu-real-1", "provider": "feishu", "enabled": true,
		"time_range": map[string]any{"mode": "all"},
		"source":     map[string]any{"resources": []any{"tasks"}},
	}
	createResp := s.sendUnary(schema.ReqMethodPersonalContextFetchCreateService, map[string]any{"service": service})
	s.Require().True(createResp.OK, "feishu 建源: %v", createResp.Payload)
	runResp := s.sendUnary(schema.ReqMethodPersonalContextFetchRunOne, map[string]any{"service_id": "feishu-real-1"})
	s.Require().True(runResp.OK, "run_one 受理: %v", runResp.Payload)
	s.waitRunTerminal("feishu-real-1", 120)
}

// Test07_authorize真态 github authorize_provider 端到端（真网络验证 + 落盘）。
func (s *FetchNetworkSuite) Test07_authorize真态() {
	pat := patFromEnv("OPENUAPCLAW_TEST_GITHUB_PAT")
	if pat == "" {
		s.T().Skip("OPENUAPCLAW_TEST_GITHUB_PAT 未设置，跳过 authorize 真态")
	}
	resp := s.sendUnary(schema.ReqMethodPersonalContextFetchAuthorizeProvider,
		map[string]any{"provider": "github", "credentials": map[string]any{"token": pat}})
	s.Require().True(resp.OK, "authorize 应成功: %v", resp.Payload)
	s.Require().Equal("authorized", resp.Payload["state"], "真 PAT 应 authorized")
	status := s.sendUnary(schema.ReqMethodPersonalContextFetchGetAuthorizationStatus, map[string]any{"provider": "github"})
	s.Require().True(status.OK, "status 应成功: %v", status.Payload)
	s.Require().Equal("authorized", status.Payload["state"], "已落盘 PAT 应 authorized")
}

// ─── 24.3b 批3 真链验证补充（原 real_chain_itest_test.go，2026-12 合并入本文件）───

// realNetworkEnabled 真网络门控（zhihu/toutiao 公开 API 反爬抖动防护）。
func realNetworkEnabled() bool {
	return os.Getenv("OPENUAPCLAW_TEST_REAL_NETWORK") == "1"
}

// Test08_pcs_search真链 github 真链发布产物经 SearchContextGraph（rail _search 委托面）检索。
func (s *FetchNetworkSuite) Test08_pcs_search真链() {
	pat := patFromEnv("OPENUAPCLAW_TEST_GITHUB_PAT")
	if pat == "" {
		s.T().Skip("OPENUAPCLAW_TEST_GITHUB_PAT 未设置")
	}
	// 前置：Test04 已在同 suite 环境发布 github README 上下文（按字母序 Test04 < Test08）。
	// 防御：确认发布产物存在。
	contextRoot := filepath.Join(pathutil.WorkspaceDir(), ".personal_context", "workspace", "context")
	deadline := time.Now().Add(30 * time.Second)
	published := false
	for time.Now().Before(deadline) {
		if entries, err := os.ReadDir(contextRoot); err == nil && len(entries) > 0 {
			published = true
			break
		}
		time.Sleep(2 * time.Second)
	}
	s.Require().True(published, "发布产物应存在（依赖 Test04 github 真链）")

	// rail _search 委托面：Core SearchContextGraph（pcs_search 工具同一读路径）
	results, err := corepc.SearchContextGraph(contextRoot, "hello")
	s.Require().NoError(err)
	s.Require().NotEmpty(results, "pcs_search 真链应检索到 github README 发布内容")
	s.T().Logf("pcs_search 命中 %d 条，首条: %s", len(results), results[0].Path)
}

// Test09_zhihu真链 真实专栏 API 采集全链（PrepareRun 候选 + Fetch 正文）。
func (s *FetchNetworkSuite) Test09_zhihu真链() {
	if !realNetworkEnabled() {
		s.T().Skip("OPENUAPCLAW_TEST_REAL_NETWORK 未设置")
	}
	master := s.sendUnary(schema.ReqMethodPersonalContextRuntimeSetMasterEnabled, map[string]any{"enabled": true})
	s.Require().True(master.OK)
	service := map[string]any{
		"service_id": "zhihu-real-1", "provider": "zhihu_reader", "enabled": true,
		"time_range": map[string]any{"mode": "all"},
		"source":     map[string]any{"column_url": "https://www.zhihu.com/column/daily"},
	}
	createResp := s.sendUnary(schema.ReqMethodPersonalContextFetchCreateService, map[string]any{"service": service})
	s.Require().True(createResp.OK, "zhihu 建源: %v", createResp.Payload)
	runResp := s.sendUnary(schema.ReqMethodPersonalContextFetchRunOne, map[string]any{"service_id": "zhihu-real-1"})
	s.Require().True(runResp.OK, "run_one 受理: %v", runResp.Payload)
	s.waitRunTerminal("zhihu-real-1", 120)
	// 真实专栏文章应发布出非空 context
	contextRoot := filepath.Join(pathutil.WorkspaceDir(), ".personal_context", "workspace", "context")
	entries, err := os.ReadDir(contextRoot)
	s.Require().NoError(err)
	s.Require().NotEmpty(entries, "zhihu 真链采集应发布 context")
}

// Test10_toutiao真链 真实主页 feed 采集全链。
func (s *FetchNetworkSuite) Test10_toutiao真链() {
	if !realNetworkEnabled() {
		s.T().Skip("OPENUAPCLAW_TEST_REAL_NETWORK 未设置")
	}
	master := s.sendUnary(schema.ReqMethodPersonalContextRuntimeSetMasterEnabled, map[string]any{"enabled": true})
	s.Require().True(master.OK)
	service := map[string]any{
		"service_id": "toutiao-real-1", "provider": "toutiao_reader", "enabled": true,
		"time_range": map[string]any{"mode": "all"},
		"source": map[string]any{"profile_url": strings.TrimSpace(
			"https://www.toutiao.com/c/user/token/MS4wLjABAAAAE4FJs8wejyyNoExVgL7J8ke7CIcFTZS8grqi8YAluzZqiqpefo_F6aYZR9muvEK6/")},
	}
	createResp := s.sendUnary(schema.ReqMethodPersonalContextFetchCreateService, map[string]any{"service": service})
	s.Require().True(createResp.OK, "toutiao 建源: %v", createResp.Payload)
	runResp := s.sendUnary(schema.ReqMethodPersonalContextFetchRunOne, map[string]any{"service_id": "toutiao-real-1"})
	s.Require().True(runResp.OK, "run_one 受理: %v", runResp.Payload)
	s.waitRunTerminal("toutiao-real-1", 120)
	contextRoot := filepath.Join(pathutil.WorkspaceDir(), ".personal_context", "workspace", "context")
	entries, err := os.ReadDir(contextRoot)
	s.Require().NoError(err)
	s.Require().NotEmpty(entries, "toutiao 真链采集应发布 context")
}
