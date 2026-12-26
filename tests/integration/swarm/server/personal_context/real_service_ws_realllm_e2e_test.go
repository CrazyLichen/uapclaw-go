//go:build integration

// PersonalContext 真 LLM 真实服务 WS 端到端（24.3c Task 11，环境变量门控）。
// 仅在 OPENUAPCLAW_TEST_REAL_SERVICE=1 且 LLM_API_KEY 非空时运行；测试临时
// config.yaml 只写 ${LLM_*} 占位，不落真实 key。

package personalcontext_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// resetRunningApp 关闭上一用例遗留的 WS/进程，为本用例重新装配隔离环境。
func (s *RealServicePersonalContextSuite) resetRunningApp() {
	if s.conn != nil {
		_ = s.conn.Close()
		s.conn = nil
	}
	if s.stopApp != nil {
		if cmd := s.stopApp(); cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
		s.stopApp = nil
	}
	s.frames = nil
}

func (s *RealServicePersonalContextSuite) seedRealLLMFixture() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.fixtureDir, "零信任网关.md"),
		[]byte("# 零信任网关\n\n零信任网关部署在总部数据中心，默认监听 443 端口，证书每 90 天轮换一次。\n"), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(s.fixtureDir, "证书轮换.md"),
		[]byte("# 证书轮换\n\n证书轮换由运维平台自动执行，轮换窗口为每周三凌晨 2 点。\n"), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(s.fixtureDir, "应急联系.md"),
		[]byte("# 应急联系\n\n零信任网关故障时联系网络运维组，值班电话分机 8021。\n"), 0o644))
}

// writeRealConfigWithEnvPlaceholders 写占位配置（${VAR:-default} 由仓库 config 解析）。
func (s *RealServicePersonalContextSuite) writeRealConfigWithEnvPlaceholders() {
	configYaml := `models:
  defaults:
    - model_id: "mdl_real"
      name: "real-model"
      model_client_config:
        client_id: "pc-real-llm-model"
        client_provider: "OpenAI"
        model_name: "${LLM_MODEL_NAME:-deepseek-v4.1-flash}"
        api_key: "${LLM_API_KEY}"
        api_base: "${LLM_API_BASE:-https://ark.cn-beijing.volces.com/api/coding/v3}"
        timeout: 180
        max_retries: 2
        verify_ssl: true
      model_config_obj:
        model: "${LLM_MODEL_NAME:-deepseek-v4.1-flash}"
      is_default: true
`
	if os.Getenv("EMBED_MODEL_NAME") != "" && os.Getenv("EMBED_API_KEY") != "" {
		baseURL := os.Getenv("EMBED_BASE_URL")
		if baseURL == "" {
			baseURL = os.Getenv("EMBED_API_BASE")
		}
		configYaml += fmt.Sprintf(`embed:
  embed_model: "${EMBED_MODEL_NAME}"
  embed_base_url: "${EMBED_BASE_URL:-%s}"
  embed_api_key: "${EMBED_API_KEY}"
`, baseURL)
	}
	cfgDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(cfgDir, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(configYaml), 0o600))
}

func (s *RealServicePersonalContextSuite) TestRealLLM_全流程() {
	if os.Getenv("OPENUAPCLAW_TEST_REAL_SERVICE") != "1" {
		s.T().Skip("OPENUAPCLAW_TEST_REAL_SERVICE 未设置，跳过真 LLM 真实服务 E2E")
	}
	if strings.TrimSpace(os.Getenv("LLM_API_KEY")) == "" {
		s.T().Skip("LLM_API_KEY 未设置，跳过真 LLM 真实服务 E2E")
	}
	startedAt := time.Now()
	s.resetRunningApp()
	s.dataDir = s.T().TempDir()
	s.fixtureDir = s.T().TempDir()
	s.seedRealLLMFixture()
	s.writeRealConfigWithEnvPlaceholders()
	s.requireWorkspaceClean()

	s.startAppProcess()
	s.dialWS()
	sessionID := "sess_pc_real_llm"

	s.call(string(schema.ReqMethodPersonalContextRuntimeSetMasterEnabled), sessionID,
		map[string]any{"enabled": true})
	patch := s.call(string(schema.ReqMethodPersonalContextRuntimePatchConfig), sessionID,
		map[string]any{"patch": map[string]any{"strategy_profile": "agent"}})
	s.Require().Equal("agent", patch["strategy_profile"], "真模型配置下 patch_config 不应回落 rules: %v", patch)

	s.call(string(schema.ReqMethodPersonalContextFetchCreateService), sessionID,
		map[string]any{"service": map[string]any{
			"service_id": "pc-real-llm-1", "provider": "local_files", "enabled": true,
			"time_range": map[string]any{"mode": "all"},
			"source":     map[string]any{"root_dir": s.fixtureDir},
		}})
	s.call(string(schema.ReqMethodPersonalContextFetchRunAll), sessionID, map[string]any{})
	record := s.waitRunTerminal("pc-real-llm-1", 360*time.Second)
	if record["run_state"] != "succeeded" {
		raw, _ := json.Marshal(record)
		s.T().Fatalf("真 LLM run 未成功（耗时 %s）: %s", time.Since(startedAt), raw)
	}
	s.Require().Equal("agent", record["actual_profile"], "真 LLM 应以 agent 档发布: %v", record)

	contextRoot := filepath.Join(s.dataDir, ".personal_context", "workspace", "context")
	pages := collectOrdinaryContextPages(contextRoot)
	s.Require().NotEmpty(pages, "真 LLM 发布后应生成知识页")
	factFound := false
	for _, pagePath := range pages {
		raw, err := os.ReadFile(pagePath)
		if err != nil {
			continue
		}
		text := string(raw)
		if strings.Contains(text, "零信任") && (strings.Contains(text, "90") || strings.Contains(text, "九十")) {
			factFound = true
			break
		}
	}
	s.Require().True(factFound, "生成页面应含 fixture 事实（零信任网关 90 天轮换），pages=%v", pages)
	_, err := os.Stat(filepath.Join(contextRoot, "description.md"))
	s.Require().NoError(err, "根 description.md 应存在")
	sourceEntries, err := os.ReadDir(filepath.Join(s.dataDir, ".personal_context", "workspace", "source-meta"))
	s.Require().NoError(err, "真链发布后应有 source-meta")
	s.Require().NotEmpty(sourceEntries, "source-meta 不应为空")

	search := s.call(string(schema.ReqMethodPersonalContextContextSearchPages), sessionID,
		map[string]any{"query": "零信任网关"})
	results, _ := search["results"].([]any)
	s.Require().NotEmpty(results, "search_pages 应命中真链发布页: %v", search)
	payloads := s.collectStreamGraph("graph-real-llm-1")
	s.Require().NotEmpty(payloads, "stream_graph 应有帧")
	s.assertNoServiceResidue()

	// 聊天消费真链：开启 agent_use 后提问需检索个人知识库的问题。
	s.Require().NotEmpty(results, "pcs_search 应有可检索内容")
	s.frames = nil
	chatID := "chat-pc-real-llm"
	s.sendReq(chatID, "chat.send", sessionID, map[string]any{
		"query": "请检索我的个人知识库：零信任网关的证书多少天轮换一次？",
	})
	chatRes := s.awaitRes(chatID, 120*time.Second)
	s.Require().Equal(true, chatRes["ok"], "chat.send 应受理: %v", chatRes)
	waitSessionIdle(s, sessionID, "real-llm-idle", 180*time.Second)

	answerFound := false
	pcsSearchSeen := false
	for _, frame := range s.frames {
		data, _ := json.Marshal(frame)
		text := string(data)
		if strings.Contains(text, "90") || strings.Contains(text, "九十") {
			answerFound = true
		}
		if strings.Contains(text, "pcs_search") {
			pcsSearchSeen = true
		}
	}
	s.Require().True(answerFound, "真 LLM 聊天回答应命中 fixture 事实（90 天轮换）")
	s.T().Logf("real LLM e2e succeeded elapsed=%s pages=%d pcsSearchSeen=%v frames=%d model=%s",
		time.Since(startedAt), len(pages), pcsSearchSeen, len(s.frames), os.Getenv("LLM_MODEL_NAME"))
}

func (s *RealServicePersonalContextSuite) requireWorkspaceClean() {
	ctxRoot := filepath.Join(s.dataDir, ".personal_context", "workspace", "context")
	if _, err := os.Stat(ctxRoot); err == nil {
		entries, readErr := os.ReadDir(ctxRoot)
		s.Require().NoError(readErr)
		s.Require().Empty(entries, "新隔离数据目录不应预置 context 内容")
	}
}

func collectOrdinaryContextPages(root string) []string {
	var pages []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".personal_context" || strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(strings.ToLower(p), ".md") && !strings.EqualFold(d.Name(), "description.md") {
			pages = append(pages, p)
		}
		return nil
	})
	return pages
}

func waitSessionIdle(s *RealServicePersonalContextSuite, sessionID, reqPrefix string, timeout time.Duration) {
	s.T().Helper()
	deadline := time.Now().Add(timeout)
	idleStreak := 0
	pollN := 0
	for time.Now().Before(deadline) {
		pollN++
		meta := s.call("session.get_metadata", sessionID, nil)
		if proc, _ := meta["is_processing"].(bool); !proc {
			idleStreak++
			if idleStreak >= 2 {
				return
			}
		} else {
			idleStreak = 0
		}
		time.Sleep(300 * time.Millisecond)
	}
	s.T().Fatalf("%s 内会话未空闲（poll=%d）", timeout, pollN)
}
