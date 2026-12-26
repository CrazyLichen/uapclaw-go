//go:build integration

// 24.3b 批3 真链验证补充（用户裁决方案 B）：
//   - Test08_pcs_search真链：github 真链发布后经 rail 读面（SearchContextGraph）检索
//   - Test09_zhihu真链：真实专栏 API 采集（需 OPENUAPCLAW_TEST_REAL_NETWORK=1 门控，防 CI 反爬抖动）
//   - Test10_toutiao真链：真实主页 feed 采集（同门控）

package personalcontext_test

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	corepc "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/personal_context"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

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
