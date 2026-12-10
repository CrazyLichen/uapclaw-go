//go:build integration && llm

// domain31_enhance_e2e_ark_suite_test.go 2026-12-10 增强批真链 E2E（ark coding plan）：
// 真实 doubao-embedding-vision（coding base /api/coding/v3，dim 2048）+
// 真实 doubao-seed-2.1-lite（增强问题生成/图三元组抽取）：
//
//	①业务库（document/hybrid/父子分块/enhance 开）：真文档上传 → enhance 问题
//	  生成 → kb.search.stream 组合召回——命中全为子块正文（父块不进召回，仅
//	  父块回捞供 LLM 渲染）、gq_hit/questions 标记、legs 徽标并存
//	②图库（graph）：tripleStep 真 LLM 抽取三元组 → 图扩展命中带
//	  graph_source_triples 且正文换回（gq 行不独立出现，merge 归并）
//	③日志巡检：终态后扫 logs ERROR/WARN——关键失败模式（问题生成失败/三元组
//	  抽取失败/无可用默认模型）零出现，其余 WARN/ERROR 汇总打印人工判读
//
// key 从环境变量 ARK_CODING_API_KEY 读取（未注入即 Skip，密钥不落仓库）；
// 配额类错误按套件惯例 Skip。
//
//	运行：ARK_CODING_API_KEY=ark-xxx CGO_ENABLED=1 go test \
//	  -tags "sqlite_fts5 test integration llm" ./tests/integration/kbadmin/ \
//	  -run TestKBEnhanceE2EArkSuite -v
package kbadmin

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	kbadminserver "github.com/uapclaw/uapclaw-go/internal/swarm/server"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// arkCodingBase coding plan 网关（chat 与 embedding 同源——2026-12-10 实测）
const arkCodingBase = "https://ark.cn-beijing.volces.com/api/coding/v3"

// arkChatModel coding plan lite 实测可调的轻量对话模型（思考关闭语义由
// 客户端默认；deepseek/glm 系列同 key 未开通）
const arkChatModel = "doubao-seed-2-1-lite-260915"

// arkEmbedModel coding plan 嵌入模型别名（dim=2048）
const arkEmbedModel = "doubao-embedding-vision"

// KBEnhanceE2EArkSuite 增强批真链 E2E 套件（独立 config.yaml——真实
// models.defaults 驱动 enhance/graph 抽取链）。
type KBEnhanceE2EArkSuite struct {
	suite.Suite
	env      *testhelpers.ServerEnv
	dataDir  string
	embedURL string
	startAt  time.Time
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestKBEnhanceE2EArkSuite 套件入口。
func TestKBEnhanceE2EArkSuite(t *testing.T) {
	suite.Run(t, new(KBEnhanceE2EArkSuite))
}

// arkKey 真链门控（未注入即跳过整套）。
func arkKey() (string, bool) {
	key := strings.TrimSpace(os.Getenv("ARK_CODING_API_KEY"))
	return key, key != ""
}

// arkEmbedCfgJSON embedding 段（coding base OpenAI 兼容协议）。
func arkEmbedCfgJSON(key string) string {
	return fmt.Sprintf(`{"provider":"openai","model_name":%q,"base_url":%q,"api_key":%q}`,
		arkEmbedModel, arkCodingBase, key)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// SetupSuite 独立工作区 + 真实 models.defaults config.yaml + AgentServer 环境。
func (s *KBEnhanceE2EArkSuite) SetupSuite() {
	key, ok := arkKey()
	if !ok {
		s.T().Skip("ARK_CODING_API_KEY 未注入，跳过 ark 真模型 E2E")
	}
	s.startAt = time.Now()
	s.dataDir = s.T().TempDir()
	cfgDir := filepath.Join(s.dataDir, "config")
	require.NoError(s.T(), os.MkdirAll(cfgDir, 0o755))
	// 真实模型 config.yaml：embed=ark coding 嵌入；models.defaults=ark chat
	// （is_default——enhance/gq/三元组抽取共源）；rerank 不配（无 ark rerank
	// 端点——三项缺省即跳过，不打告警）
	yaml := fmt.Sprintf(`workspace:
  path: %s
embed:
  embed_api_key: %s
  embed_base_url: %s
  embed_model: %s
models:
  defaults:
    - model_client_config:
        model_name: %s
        client_provider: OpenAI
        api_key: %s
        api_base: %s
        verify_ssl: false
        timeout: 180
        stream_first_chunk_timeout: 150
        stream_idle_timeout: 90
      is_default: true
`, s.dataDir, key, arkCodingBase, arkEmbedModel,
		arkChatModel, key, arkCodingBase)
	require.NoError(s.T(), os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(yaml), 0o644))

	s.T().Setenv(pathutil.EnvDataDir, s.dataDir)
	s.T().Setenv("UAPCLAW_NO_BROWSER", "1")
	if _, err := workspace.Prepare(workspace.InitOption{}); err != nil {
		s.T().Logf("workspace.Prepare（已初始化可忽略）: %v", err)
	}
	pathutil.ResetCache()
	s.T().Cleanup(func() { pathutil.ResetCache() })
	kbadminserver.ResetKBDomainForTest()
	s.T().Cleanup(func() { kbadminserver.ResetKBDomainForTest() })
	cfg, err := config.New("")
	require.NoError(s.T(), err)
	// 套件日志落 dataDir/logs（debug 级——真链排障依赖漏斗日志；
	// scanWindowLogs 巡检消费同目录）
	require.NoError(s.T(), logger.Setup(logger.WithConfig(cfg), logger.WithLogLevel("debug"), logger.WithOutputDir(s.dataDir+"/logs")))
	s.env = testhelpers.NewServerEnv(s.T(), cfg, nil)
	_ = s.embedURL
}

// arkKBConfig 业务/图库共用 config（hybrid 默认 index_type；父子分块；enhance 开）。
func (s *KBEnhanceE2EArkSuite) arkKBConfig() string {
	key, _ := arkKey()
	return fmt.Sprintf(`{"embedding":%s,"chunker":{"type":"auto","chunk_size":500,"chunk_overlap":50,
		"enable_parent_child":true,"parent_chunk_size":4096},"enhance":{"enabled":true,"question_count":3}}`,
		arkEmbedCfgJSON(key))
}

// createKB 建库。
func (s *KBEnhanceE2EArkSuite) createKB(kbID, kbType string) {
	rid := s.env.Send("kb.kb.create", map[string]any{
		"id": kbID, "name": "ark增强E2E-" + kbID, "type": kbType,
		"config_json": s.arkKBConfig(),
	}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "create(%s/%s) 应成功: %v", kbID, kbType, resp.Payload)
}

// e2eDocContent 真实业务文档（多段落——触发多子块 + 可抽取三元组的关系句）。
func e2eDocContent() string {
	return `# 版本组网设计手册

## 总体说明
本手册描述园区平台产品的版本组网方案与详细设计文档编写规范。版本组网是版本发布前的重要环节，用于确认各网元之间的组网关系与版本配套。

## 版本组网
版本组网指在版本发布前明确本次版本涉及的网元、网元间组网拓扑以及版本配套关系。版本组网方案应包括组网拓扑图、网元清单、版本配套表、升级顺序说明。编写版本组网方案时应先确认基线版本，再逐网元确认升级路径。网元清单由配置管理组维护，配置管理组隶属于质量与流程部。

## 详细设计文档规范
详细设计文档是设计阶段的产物。详细设计文档的组成部分之一是架构设计，架构设计章节应描述系统整体拓扑、模块划分与关键接口。详细设计文档的组成部分还包括接口设计、数据模型设计与部署方案。架构设计评审由系统架构组负责，系统架构组属于平台研发中心。

## 审核流程
版本组网方案与详细设计文档均需经过评审。版本组网方案由配置管理组初审，详细设计文档由系统架构组评审。评审通过后方可进入编码阶段。
`
}

// uploadAndAwait 上传 → 等终态（failed 打印 doc error；配额类 Skip）。
func (s *KBEnhanceE2EArkSuite) uploadAndAwait(kbID, fileName string) string {
	return s.uploadAndAwaitTimeout(kbID, fileName, 300*time.Second)
}

// uploadAndAwaitTimeout 指定轮询窗口的变体（图库真链 triple+enhance 分钟级）。
func (s *KBEnhanceE2EArkSuite) uploadAndAwaitTimeout(kbID, fileName string, timeout time.Duration) string {
	content := e2eDocContent()
	uploadID, _ := s.uploadFile(kbID, fileName, []byte(content))
	rid := s.env.Send("kb.file.upload_complete", map[string]any{"upload_id": uploadID}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "upload_complete 应成功: %v", resp.Payload)
	task := s.awaitE2EStatus(kbID, timeout)
	s.Require().NotNil(task)
	if task["status"] != "completed" {
		msg := s.logDocError(task["doc_id"])
		if isQuotaErr(msg) {
			s.T().Skipf("ark 配额不可用，跳过: %s", msg)
		}
	}
	s.Require().Equal("completed", task["status"], "解析任务应完成: %v", task)
	docID, _ := task["doc_id"].(string)
	return docID
}

// awaitE2EStatus 轮询任务终态。
func (s *KBEnhanceE2EArkSuite) awaitE2EStatus(kbID string, timeout time.Duration) map[string]any {
	s.T().Helper()
	deadline := time.Now().Add(timeout)
	var last map[string]any
	for time.Now().Before(deadline) {
		rid := s.env.Send("kb.task.progress", map[string]any{"kb_id": kbID}, "", false)
		resp := s.env.AwaitUnary(rid)
		if resp.OK {
			if tasks, ok := resp.Payload["tasks"].([]any); ok {
				for _, t := range tasks {
					tm, _ := t.(map[string]any)
					last = tm
					if st, _ := tm["status"].(string); st == "completed" || st == "failed" || st == "cancelled" {
						s.T().Logf("任务终态: %v progress=%v stage=%v", tm["status"], tm["progress"], tm["stage_desc"])
						return tm
					}
				}
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	s.T().Logf("任务超时未终态: %v", last)
	return last
}

// uploadFile 分帧上传（copy 自 parse_pipeline_suite，指向本套件 env）。
func (s *KBEnhanceE2EArkSuite) uploadFile(kbID, fileName string, data []byte) (string, string) {
	s.T().Helper()
	hash := kbSha256Hex(data)
	rid := s.env.Send("kb.doc.upload", map[string]any{
		"kb_id": kbID, "file_name": fileName,
		"size": len(data), "file_hash": hash,
	}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "upload 发起失败: %v", resp.Payload)
	upload := resp.Payload["upload"].(map[string]any)
	uploadID := upload["upload_id"].(string)
	resolved := upload["resolved_path"].(string)
	for off := 0; off < len(data); off += 512 {
		end := off + 512
		if end > len(data) {
			end = len(data)
		}
		final := end >= len(data)
		rid = s.env.Send("file.upload_chunk", map[string]any{
			"upload_id": uploadID, "resolved_path": resolved,
			"target_rel_path": "kb_parse_tmp/" + fileName,
			"data":            kbB64(data[off:end]), "final": final,
		}, "", false)
		resp = s.env.AwaitUnary(rid)
		s.Require().True(resp.OK, "分帧 %d 落盘失败: %v", off, resp.Payload)
	}
	return uploadID, resolved
}

// logDocError 失败诊断。
func (s *KBEnhanceE2EArkSuite) logDocError(docID any) string {
	rid := s.env.Send("kb.doc.get", map[string]any{"id": fmt.Sprint(docID)}, "", false)
	resp := s.env.AwaitUnary(rid)
	if resp.OK {
		if doc, ok := resp.Payload["doc"].(map[string]any); ok {
			msg, _ := doc["error_msg"].(string)
			s.T().Logf("doc error_msg=%v stages=%v", doc["error_msg"], doc["stages_json"])
			return msg
		}
	}
	return ""
}

// listChunkRows 文档台账行（含 chunk_type）。
func (s *KBEnhanceE2EArkSuite) listChunkRows(kbID, docID string) []map[string]any {
	rid := s.env.Send("kb.chunk.list", map[string]any{"kb_id": kbID, "doc_id": docID}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "chunk.list 应成功: %v", resp.Payload)
	var rows []map[string]any
	if items, ok := resp.Payload["chunks"].([]any); ok {
		for _, it := range items {
			if m, ok := it.(map[string]any); ok {
				rows = append(rows, m)
			}
		}
	}
	if rows == nil {
		if items, ok := resp.Payload["items"].([]any); ok {
			for _, it := range items {
				if m, ok := it.(map[string]any); ok {
					rows = append(rows, m)
				}
			}
		}
	}
	return rows
}

// searchOnce kb.search.stream 收集 hits 原始 map 列表。
func (s *KBEnhanceE2EArkSuite) searchOnce(kbID, query string) []map[string]any {
	rawHits, _, errCode, errMsg := s.env.AwaitSearchStream(s.env.Send("kb.search.stream", map[string]any{
		"kb_id": kbID, "query": query, "top_k": 8,
	}, "", false))
	s.Require().Empty(errMsg, "kb.search.stream 应成功: %s (code=%s)", errMsg, errCode)
	out := make([]map[string]any, 0, len(rawHits))
	for _, h := range rawHits {
		if m, ok := h.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// scanWindowLogs 巡检测试窗口内 logs 下的 ERROR/WARN 行：关键失败模式零出现
// （硬断言），其余汇总打印人工判读。
func (s *KBEnhanceE2EArkSuite) scanWindowLogs(stage string) {
	s.T().Helper()
	logDir := filepath.Join(s.dataDir, "logs")
	entries, err := os.ReadDir(logDir)
	if err != nil {
		s.T().Logf("[%s] logs 目录不可读（%v）——跳过日志巡检", stage, err)
		return
	}
	hardPatterns := []string{
		"question generation failed",
		"archive_case_questions",
		"no usable default models",
		"graph triple extraction disabled",
		"kb enhance question generation failed",
	}
	hits := map[string][]string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".log") {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join(logDir, e.Name()))
		if rerr != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			isEW := strings.Contains(line, "[ERROR]") || strings.Contains(line, "[WARN]")
			if !isEW || line == "" {
				continue
			}
			lower := strings.ToLower(line)
			for _, p := range hardPatterns {
				if strings.Contains(lower, p) {
					hits[p] = append(hits[p], fmt.Sprintf("%s: %s", e.Name(), line))
				}
			}
		}
	}
	for p, lines := range hits {
		s.Require().Empty(lines, "[%s] 日志出现关键失败模式 %q：\n%s", stage, p, strings.Join(lines, "\n"))
	}
	s.T().Logf("[%s] 日志巡检通过（关键失败模式零出现）", stage)
}

// TestArkE2E_业务库hybrid_gq父子 业务库组合召回主用例。
func (s *KBEnhanceE2EArkSuite) TestArkE2E_业务库hybrid_gq父子() {
	if _, ok := arkKey(); !ok {
		s.T().Skip("ARK_CODING_API_KEY 未注入")
	}
	s.createKB("e2e-biz", "document")
	docID := s.uploadAndAwait("e2e-biz", "版本组网设计手册.md")

	// 台账形态：父子分块——应有 parent_text 行 + 多个子块行
	rows := s.listChunkRows("e2e-biz", docID)
	s.Require().NotEmpty(rows, "台账应有行")
	parentCount, childCount := 0, 0
	childIDs := map[string]bool{}
	for _, r := range rows {
		ct, _ := r["chunk_type"].(string)
		id, _ := r["id"].(string)
		if ct == "parent_text" {
			parentCount++
			continue
		}
		childCount++
		if id != "" {
			childIDs[id] = true
		}
	}
	s.T().Logf("台账形态：parent=%d children=%d（共 %d 行）", parentCount, childCount, len(rows))
	s.Require().Greater(parentCount, 0, "父子分块应有父块行")
	s.Require().Greater(childCount, 0, "父子分块应有子块行")
	// gq 素材落台账：锚点子块 QuestionsJSON 非空（enhance 真实生成）
	gqAnchored := 0
	for _, r := range rows {
		if qs, ok := r["questions_json"].(string); ok && strings.Contains(qs, "版本组网") {
			gqAnchored++
		}
	}
	s.T().Logf("台账含『版本组网』问题的行数=%d", gqAnchored)

	// 组合召回：语义问句（向量+关键词+gq 三源同题）
	hits := s.searchOnce("e2e-biz", "版本组网方案应该包含哪些内容")
	s.Require().NotEmpty(hits, "真链组合召回应有命中")
	s.T().Logf("命中数=%d", len(hits))
	gqHits, legsHits := 0, 0
	for i, h := range hits {
		id, _ := h["chunk_id"].(string)
		text, _ := h["text"].(string)
		gq, _ := h["gq_hit"].(bool)
		qs, _ := h["questions"].([]any)
		legs, _ := h["legs"].(string)
		s.T().Logf("hit[%d] chunk=%s legs=%s gq_hit=%v questions=%v text_len=%d text=%.60q",
			i, id, legs, gq, len(qs), len(text), text)
		s.Require().NotEmpty(text, "命中应带正文（gq 换回正文语义）")
		s.Require().True(childIDs[id], "命中 chunk 应为子块（父块不进召回）：%s", id)
		s.Require().NotEqual("generated_question", h["source"], "gq 独立行不应出现")
		if gq && len(qs) > 0 {
			gqHits++
		}
		if legs != "" {
			legsHits++
		}
	}
	s.Require().Greater(gqHits, 0, "应有问题增强命中（真链 gq 生成 + 换回正文）")
	s.Require().Greater(legsHits, 0, "应有向量/关键词腿徽标命中")
	s.scanWindowLogs("业务库组合召回")
}

// TestArkE2E_图库三元组图扩展 图库组合召回主用例。
func (s *KBEnhanceE2EArkSuite) TestArkE2E_图库三元组图扩展() {
	if _, ok := arkKey(); !ok {
		s.T().Skip("ARK_CODING_API_KEY 未注入")
	}
	s.createKB("e2e-graph", "graph")
	// 图库解析含 tripleStep（真 LLM 逐块抽三元组）+ enhance 逐块问题生成——
	// 真链耗时分钟级，轮询窗口放宽到 10 分钟
	s.uploadAndAwaitTimeout("e2e-graph", "版本组网设计手册图库.md", 600*time.Second)

	// 组合召回：跨段落关系问句（触发三元组锚定 + 图扩展）
	hits := s.searchOnce("e2e-graph", "版本组网方案由谁初审，详细设计文档由谁评审")
	s.Require().NotEmpty(hits, "图库真链组合召回应有命中")
	s.T().Logf("命中数=%d", len(hits))
	tripleHits, gqHits := 0, 0
	for i, h := range hits {
		text, _ := h["text"].(string)
		ge, _ := h["graph_expanded"].(bool)
		triplesRaw, hasTriples := h["graph_source_triples"].([]any)
		gq, _ := h["gq_hit"].(bool)
		qs, _ := h["questions"].([]any)
		summary := ""
		if hasTriples && len(triplesRaw) > 0 {
			if t0, ok := triplesRaw[0].(map[string]any); ok {
				summary = fmt.Sprint(t0["subject"], t0["predicate"], t0["object"])
			}
		}
		s.T().Logf("hit[%d] graph_expanded=%v triples=%d(%s) gq_hit=%v questions=%d text_len=%d text=%.60q",
			i, ge, len(triplesRaw), summary, gq, len(qs), len(text), text)
		s.Require().NotEmpty(text, "命中应带正文（图扩回/gq 换回正文语义）")
		if kind, _ := h["kind"].(string); kind == "generated_question" {
			s.Fail("gq 独立行不应出现（应已归并为正文行）")
		}
		if ge && len(triplesRaw) > 0 {
			tripleHits++
		}
		if gq && len(qs) > 0 {
			gqHits++
		}
	}
	s.Require().Greater(tripleHits, 0, "应有图扩展+三元组溯源命中（真 LLM 抽取）")
	_ = gqHits // 图库 gq 也开（同 config）——命中与否取决于问法，不作硬断言
	s.scanWindowLogs("图库三元组图扩展")
}
