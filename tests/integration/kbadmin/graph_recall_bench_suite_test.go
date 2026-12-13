//go:build integration && llm

// 图检索召回实测套件（2026-12-11 LightRAG 复刻 spec Part B）：真实文档
// （/home/opensource/LightRAG/docs）三库对比——hybrid（business 现状）vs
// graph-beam（13.23 现状）vs graph-onehop（LightRAG 复刻策略）。
// 指标：doc 级命中 / Recall@5、chunk 级 Recall@5、MRR、延迟。
//
//	运行：ARK_CODING_API_KEY=ark-xxx CGO_ENABLED=1 go test \
//	  -tags "sqlite_fts5 test integration llm" ./tests/integration/kbadmin/ \
//	  -run TestGraphRecallBenchSuite -v
//
// 三库真链耗时显著（embedding 全量语料），配额不足按套件惯例 Skip。
package kbadmin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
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

// ──────────────────────────── 常量 ────────────────────────────

const (
	// lightRAGDocsDir LightRAG 真实文档语料根
	lightRAGDocsDir = "/home/opensource/LightRAG/docs"
	// benchTopK 检索 top_k
	benchTopK = 10
	// benchCorpusCap 语料收敛上限（ark 免费档限速：429 AccountRateLimitExceeded
	// 实测，26 篇连发必触；收敛到 15 篇 + 文档间步调）
	benchCorpusCap = 8
	// benchUploadPace 文档间上传步调（限速窗内匀速）
	benchUploadPace = 20 * time.Second
)

// benchQuerySet 实测查询集（单跳/多跳/条件混合；golden=期望命中文档名子串，
// 标注依据语料文档标题——doc 级 Recall 判定口径）。
var benchQuerySet = []struct {
	Query  string
	Golden []string
	// All true=golden 全部命中才算 doc 命中（跨文档多跳判定——答案要串
	// 多篇文档）；false（默认）=任一命中
	All bool
}{
	{Query: "如何在 Apple container 上运行 LightRAG 存储栈", Golden: []string{"AppleContainerSetup"}},
	{Query: "查询和文档使用不同嵌入模型怎么配置", Golden: []string{"AsymmetricEmbedding"}},
	{Query: "CLI 客户端怎么传 API key 认证", Golden: []string{"ClientCLI"}},
	{Query: "WebUI 前端如何构建", Golden: []string{"FrontendBuildGuide"}},
	{Query: "交互式配置向导怎么启动", Golden: []string{"InteractiveSetup"}},
	{Query: "MCP 服务器怎么安装到 Claude Desktop", Golden: []string{"MCPServer"}},
	{Query: "Milvus 索引参数通过什么方式配置", Golden: []string{"MilvusConfigurationGuide"}},
	{Query: "离线环境怎么部署 LightRAG", Golden: []string{"OfflineDeployment"}},
	{Query: "离线部署时镜像已经预配置了什么", Golden: []string{"OfflineDeployment", "DockerDeployment"}},
	{Query: "MCP 服务器安装时会带上哪些额外依赖", Golden: []string{"MCPServer"}},
}

// ops2QuerySet 跨文档多跳查询集（BENCH_QUERYSET=ops2——答案需串两篇
// 文档，All=true 全命中判定；图策略差异化场景的最终口径）。
var ops2QuerySet = []struct {
	Query  string
	Golden []string
	All    bool
}{
	{Query: "升级前证书检查用什么命令，过期后怎么续期", Golden: []string{"kubeadm-upgrade", "kubeadm-certs"}, All: true},
	{Query: "控制平面组件间通信加密依赖哪些证书，这些证书怎么轮换", Golden: []string{"control-plane-node-communication", "kubeadm-certs"}, All: true},
	{Query: "StatefulSet 排障时看哪些事件，失败原因怎么定位", Golden: []string{"debug-statefulset", "determine-reason-pod-failure"}, All: true},
	{Query: "PVC 动态供给失败和 Pod 失败原因分别怎么查", Golden: []string{"dynamic-provisioning", "determine-reason-pod-failure"}, All: true},
	{Query: "证书审批的 CSR 和 kubeadm 证书轮换是什么关系", Golden: []string{"certificates", "kubeadm-certs"}, All: true},
	{Query: "网络策略声明式下发生效后怎么排障 Pod 连通", Golden: []string{"declare-network-policy", "determine-reason-pod-failure"}, All: true},
	{Query: "升级集群时哪些证书要备份，备份在哪里", Golden: []string{"kubeadm-upgrade", "kubeadm-certs"}, All: true},
	{Query: "控制平面节点通信的端口和证书分别由什么管理", Golden: []string{"control-plane-node-communication", "kubeadm-certs"}, All: true},
	{Query: "StatefulSet 卡住和 Pod 失败原因分别要看哪些字段", Golden: []string{"debug-statefulset", "determine-reason-pod-failure"}, All: true},
	{Query: "动态供给存储类怎么声明，网络策略怎么声明下发", Golden: []string{"dynamic-provisioning", "declare-network-policy"}, All: true},
}

// opsQuerySet 企业产品运维部署文档多跳/条件查询集（k8s 真实运维文档
// 语料，BENCH_QUERYSET=ops 消费——单跳事实集测不出图策略差异，本集
// 侧重跨文档关联与条件链路）。
var opsQuerySet = []struct {
	Query  string
	Golden []string
	All    bool
}{
	{Query: "kubeadm 升级控制平面之前必须先检查什么", Golden: []string{"kubeadm-upgrade"}},
	{Query: "控制平面升级后证书还没换会出什么问题", Golden: []string{"kubeadm-certs", "kubeadm-upgrade"}},
	{Query: "控制平面节点之间通信依赖哪些证书", Golden: []string{"control-plane-node-communication", "kubeadm-certs"}},
	{Query: "StatefulSet 排障时要先看哪个字段", Golden: []string{"debug-statefulset"}},
	{Query: "Pod 重建失败要先确认哪个事件字段", Golden: []string{"determine-reason-pod-failure"}},
	{Query: "动态供给存储类由什么字段决定", Golden: []string{"dynamic-provisioning"}},
	{Query: "证书轮换失败时怎么手动签发", Golden: []string{"kubeadm-certs", "certificates"}},
	{Query: "升级集群和备份证书的先后顺序怎么安排", Golden: []string{"kubeadm-upgrade", "kubeadm-certs"}},
	{Query: "声明式网络策略怎么下发生效", Golden: []string{"declare-network-policy"}},
	{Query: "排障 Pod 失败原因时要和哪些事件对照", Golden: []string{"determine-reason-pod-failure", "debug-statefulset"}},
}

// benchQuerySetFor 按 BENCH_QUERYSET 返回查询集（lightrag 默认 / ops 运维多跳）。
func benchQuerySetFor(name string) []struct {
	Query  string
	Golden []string
	All    bool
} {
	switch name {
	case "ops":
		return opsQuerySet
	case "ops2":
		return ops2QuerySet
	}
	return benchQuerySet
}

// ──────────────────────────── 结构体 ────────────────────────────

// GraphRecallBenchSuite 三库召回对比套件（挂 enhance e2e ark 基座——真实
// config.yaml models.defaults 提供 chat LLM，graph 库三元组抽取依赖它；
// KBParsePipelineSuite 基座无 models.defaults，graph 库抽取静默跳过）。
type GraphRecallBenchSuite struct {
	KBEnhanceE2EArkSuite
}

// benchResult 单库实测结果。
type benchResult struct {
	name        string
	docHits     int
	chunkRecall int // 命中 golden 的查询数（chunk 级 Recall@5 用命中数近似）
	mrrSum      float64
	latencySum  time.Duration
	queries     int
}

// ──────────────────────────── 导出函数 ────────────────────────────

// SetupSuite 固定持久工作区（跨 go test 调用累积进度——graph 库 triple
// 阶段分钟级/文档，单次工具调用跑不完全量；复制 enhance 基座装配仅换
// dataDir 为固定路径）。
func (s *GraphRecallBenchSuite) SetupSuite() {
	if _, ok := arkKey(); !ok {
		s.T().Skip("ARK_CODING_API_KEY 未注入，跳过实测")
	}
	s.dataDir = "/tmp/uapclaw-graph-bench"
	_ = os.MkdirAll(s.dataDir, 0o755)
	cfgDir := filepath.Join(s.dataDir, "config")
	_ = os.MkdirAll(cfgDir, 0o755)
	// chat = 智谱免费档 glm-4.5-flash（零成本；65s 步调可过其账号 RPM——
	// 12:39 beam 全量一轮成功先例）；embedding = ark coding（doubao-embedding-vision）
	embJSON, embOK := arkEmbedCfgEmbedding()
	if !embOK {
		s.T().Skip("ARK_CODING_API_KEY 未注入，跳过实测")
	}
	yaml := fmt.Sprintf(`workspace:
  path: %s
embed:
  embed_api_key: %s
  embed_base_url: %s
  embed_model: %s
models:
  defaults:
    - model_client_config:
        model_name: glm-4.5-flash
        client_provider: OpenAI
        api_key: 248437165669436c974ec48bb225ea46.1TijBhebTLsPkzuc
        api_base: https://open.bigmodel.cn/api/paas/v4
        verify_ssl: true
        timeout: 180
        stream_first_chunk_timeout: 150
        stream_idle_timeout: 90
      is_default: true
`, s.dataDir,
		extractJSONField(embJSON, "api_key"),
		extractJSONField(embJSON, "base_url"),
		extractJSONField(embJSON, "model_name"))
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
	require.NoError(s.T(), logger.Setup(logger.WithConfig(cfg), logger.WithLogLevel("debug"), logger.WithOutputDir(s.dataDir+"/logs")))
	s.env = testhelpers.NewServerEnv(s.T(), cfg, nil)
}

// TestGraphRecallBenchSuite 套件入口。
func TestGraphRecallBenchSuite(t *testing.T) {
	suite.Run(t, new(GraphRecallBenchSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// loadBenchCorpus 读语料（存在性检查，缺失 Skip——语料在仓库外）。
func (s *GraphRecallBenchSuite) loadBenchCorpus() map[string][]byte {
	t := s.T()
	docsDir := os.Getenv("BENCH_DOCS_DIR")
	if docsDir == "" {
		docsDir = lightRAGDocsDir
	}
	entries, err := os.ReadDir(docsDir)
	if err != nil {
		t.Skipf("LightRAG 语料不可读，跳过实测: %v", err)
	}
	corpus := make(map[string][]byte, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") || strings.Contains(e.Name(), "-zh") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(docsDir, e.Name()))
		if err != nil || len(data) < 500 {
			continue
		}
		corpus[e.Name()] = data
	}
	if len(corpus) < 10 {
		t.Skipf("语料文档不足（%d 篇），跳过实测", len(corpus))
	}
	// 语料收敛：仅取 ≤40KB 中小文档（大文档单篇 chunk 数即触发 ark 账号级
	// RPM 限速——FileProcessingPipeline 160KB 实测 429）+ 上限 N + 按名排序
	maxDocBytes := int64(20 << 10)
	if v := os.Getenv("BENCH_MAX_DOC_BYTES"); v != "" {
		if n, _ := strconv.Atoi(v); n > 0 {
			maxDocBytes = int64(n)
		}
	}
	names := make([]string, 0, len(corpus))
	for name := range corpus {
		if int64(len(corpus[name])) > maxDocBytes {
			delete(corpus, name)
		}
	}
	for name := range corpus {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(corpus) > benchCorpusCap {
		capped := make(map[string][]byte, benchCorpusCap)
		for _, name := range names[:benchCorpusCap] {
			capped[name] = corpus[name]
		}
		corpus = capped
	}
	return corpus
}

// setupBenchKB 建库（kind=document 简单库 / kind=graph 图库 + graph_strategy）。
func (s *GraphRecallBenchSuite) setupBenchKB(kbID, kind, strategy string) {
	if _, ok := arkKey(); !ok {
		s.T().Skip("ARK_CODING_API_KEY 未注入，跳过实测")
	}
	cfgJSON := fmt.Sprintf(
		`{"graph_strategy":%q,"chunker":{"chunk_size":6144,"chunk_overlap":200},"retrieval":{"index_type":"hybrid","use_generated_questions":false}}`,
		strategy)
	rid := s.env.Send("kb.kb.create", map[string]any{
		"id": kbID, "name": "召回实测-" + kbID, "type": kind, "config_json": cfgJSON,
	}, "", false)
	resp := s.env.AwaitUnary(rid)
	if !resp.OK && strings.Contains(fmt.Sprint(resp.Payload), "UNIQUE constraint failed") {
		// 断点续跑：库已存在（持久工作区），幂等通过
		s.T().Logf("%s: 库已存在，续跑（strategy=%s）", kbID, strategy)
		return
	}
	s.Require().True(resp.OK, "create(%s,%s) 应成功: %v", kind, strategy, resp.Payload)
}

// uploadBenchCorpus 断点续跑：已完成文档跳过；failed 先 batch_reparse；
// 429 等一个窗口重试。跨调用累积——每次 go test 只消化增量。
func (s *GraphRecallBenchSuite) uploadBenchCorpus(kbID string, corpus map[string][]byte) {
	names := make([]string, 0, len(corpus))
	for name := range corpus {
		names = append(names, name)
	}
	sort.Strings(names)
	// 已有文档状态（kb.doc.list：断点续跑依据）
	docStatus := s.docStatusByName(kbID)
	for _, name := range names {
		if st, ok := docStatus[name]; ok && st == "completed" {
			s.T().Logf("%s: 已完成，跳过（断点续跑）", name)
			continue
		}
		if docID, ok := docStatus[name]; ok && s.isDocFailed(kbID, docID) {
			s.T().Logf("%s: failed，等待 65s 后 reparse", name)
			time.Sleep(65 * time.Second)
			rid := s.env.Send("kb.doc.batch_reparse", map[string]any{"ids": []any{docID}}, "", false)
			resp := s.env.AwaitUnary(rid)
			if resp.OK {
				task := s.awaitE2EStatus(kbID, 300*time.Second)
				if task != nil && task["status"] == "completed" {
					time.Sleep(benchUploadPace)
					continue
				}
			}
			s.T().Logf("%s: reparse 后仍未完成，跳过本轮", name)
			time.Sleep(benchUploadPace)
			continue
		}
		uploadID, _ := s.uploadFile(kbID, name, corpus[name])
		rid := s.env.Send("kb.file.upload_complete", map[string]any{"upload_id": uploadID}, "", false)
		resp := s.env.AwaitUnary(rid)
		if !resp.OK {
			s.T().Logf("%s: upload_complete 失败: %v", name, resp.Payload)
			continue
		}
		task := s.awaitE2EStatus(kbID, 300*time.Second)
		if task == nil || task["status"] != "completed" {
			msg := s.logDocError(task["doc_id"])
			if isQuotaErr(msg) || strings.Contains(msg, "429") {
				s.T().Logf("%s: 限速/配额，等待 65s 重试", name)
				time.Sleep(65 * time.Second)
				rid2 := s.env.Send("kb.doc.batch_reparse", map[string]any{"ids": []any{task["doc_id"]}}, "", false)
				resp2 := s.env.AwaitUnary(rid2)
				if resp2.OK {
					task = s.awaitE2EStatus(kbID, 300*time.Second)
				}
			}
			if task == nil || task["status"] != "completed" {
				s.T().Logf("%s: 解析未完成 status=%v msg=%s", name, task["status"], s.logDocError(task["doc_id"]))
			}
		}
		time.Sleep(benchUploadPace)
	}
}

// purgeFailedDocs 删除 failed 状态文档行（阻断域启动自动重跑烧配额）。
func (s *GraphRecallBenchSuite) purgeFailedDocs(kbID string) {
	rid := s.env.Send("kb.doc.list", map[string]any{"kb_id": kbID}, "", false)
	resp := s.env.AwaitUnary(rid)
	if !resp.OK {
		return
	}
	docs, _ := resp.Payload["docs"].([]any)
	for _, d := range docs {
		m, _ := d.(map[string]any)
		if st, _ := m["status"].(string); st == "failed" {
			id, _ := m["id"].(string)
			drid := s.env.Send("kb.doc.delete", map[string]any{"id": id}, "", false)
			dresp := s.env.AwaitUnary(drid)
			s.T().Logf("purge failed doc %s (%s): ok=%v", m["file_name"], id, dresp.OK)
		}
	}
}

// docStatusByName 文档名 → doc_id（kb.doc.list）。
func (s *GraphRecallBenchSuite) docStatusByName(kbID string) map[string]string {
	out := make(map[string]string)
	rid := s.env.Send("kb.doc.list", map[string]any{"kb_id": kbID}, "", false)
	resp := s.env.AwaitUnary(rid)
	if !resp.OK {
		return out
	}
	if docs, ok := resp.Payload["docs"].([]any); ok {
		for _, d := range docs {
			m, _ := d.(map[string]any)
			name, _ := m["file_name"].(string)
			id, _ := m["id"].(string)
			if name != "" && id != "" {
				out[name] = id
			}
		}
	}
	return out
}

// isDocFailed 文档台账状态是否 failed。
func (s *GraphRecallBenchSuite) isDocFailed(kbID, docID string) bool {
	rid := s.env.Send("kb.doc.get", map[string]any{"id": docID}, "", false)
	resp := s.env.AwaitUnary(rid)
	if !resp.OK {
		return false
	}
	if doc, ok := resp.Payload["doc"].(map[string]any); ok {
		st, _ := doc["status"].(string)
		return st == "failed"
	}
	return false
}

// runBenchQueries 跑查询集并统计指标（golden 不在语料中的查询跳过——
// 语料按尺寸收敛后部分文档可能缺席）。
func (s *GraphRecallBenchSuite) runBenchQueries(kbID string, corpus map[string][]byte) benchResult {
	result := benchResult{name: kbID}
	// BENCH_QUERY_SKIP/BENCH_QUERY_LIMIT：分段跑查询集（关键词 LLM 每条 ~50s，
	// 10 条一次跑不进单次工具调用窗口）
	skip, limit := 0, len(benchQuerySet)
	if v := os.Getenv("BENCH_QUERY_SKIP"); v != "" {
		fmt.Sscanf(v, "%d", &skip)
	}
	if v := os.Getenv("BENCH_QUERY_LIMIT"); v != "" {
		fmt.Sscanf(v, "%d", &limit)
	}
	querySet := benchQuerySetFor(os.Getenv("BENCH_QUERYSET"))
	for i, qc := range querySet {
		if i < skip || i >= skip+limit {
			continue
		}
		inCorpus := false
		for name := range corpus {
			for _, g := range qc.Golden {
				if strings.Contains(name, g) {
					inCorpus = true
				}
			}
		}
		if !inCorpus {
			continue
		}
		start := time.Now()
		hits, _, errCode, errMsg := s.env.AwaitSearchStream(s.env.Send("kb.search.stream", map[string]any{
			"kb_id": kbID, "query": qc.Query, "top_k": benchTopK, "use_generated_questions": false,
		}, "", false))
		elapsed := time.Since(start)
		s.Require().Empty(errMsg, "search.stream 应成功: %s (code=%s)", errMsg, errCode)
		result.queries++
		result.latencySum += elapsed

		// doc 级命中 + MRR（golden 子串匹配 file_name；All 模式=全部 golden
		// 命中才算 doc 命中——跨文档多跳口径）
		rank := 0
		chunkHit := false
		if qc.All {
			matched := make(map[string]struct{}, len(qc.Golden))
			hitFiles := make([]string, 0, len(hits))
			for i, h := range hits {
				m, _ := h.(map[string]any)
				fileName := fmt.Sprint(m["file_name"])
				hitFiles = append(hitFiles, fileName)
				for _, g := range qc.Golden {
					if _, done := matched[g]; !done && strings.Contains(fileName, g) {
						matched[g] = struct{}{}
						if len(matched) == 1 {
							rank = i + 1
						}
					}
				}
			}
			s.T().Logf("[files] len=%d %v", len(hits), hitFiles)
			if len(matched) == len(qc.Golden) {
				chunkHit = true
			}
		} else {
			for i, h := range hits {
				m, _ := h.(map[string]any)
				fileName := fmt.Sprint(m["file_name"])
				for _, g := range qc.Golden {
					if strings.Contains(fileName, g) {
						if rank == 0 {
							rank = i + 1
						}
						chunkHit = true
						break
					}
				}
				if chunkHit {
					break
				}
			}
		}
		// All 模式：doc 命中=全部 golden 命中（chunkHit）；MRR 取全部命中时
		// 的首个命中排名。非 All：rank>0 即命中。此前 All 模式误用 rank>0
		// 计 docHits（任一 golden 命中即计）——跨文档口径失真（2026-12-13 修正）
		if qc.All {
			if chunkHit {
				result.docHits++
				result.mrrSum += 1.0 / float64(rank)
			}
		} else if rank > 0 {
			result.docHits++
			result.mrrSum += 1.0 / float64(rank)
		}
		if chunkHit {
			result.chunkRecall++
		}
		s.T().Logf("[%s] %s → doc_hit=%v rank=%d latency=%s", kbID, qc.Query, rank > 0, rank, elapsed)
	}
	return result
}

// logBenchReport 汇总对比表。
func (s *GraphRecallBenchSuite) logBenchReport(results []benchResult, corpusCount int) {
	s.T().Logf("====== 图检索召回实测对比（语料=%s %d 篇, top_k=%d）======",
		lightRAGDocsDir, corpusCount, benchTopK)
	for _, r := range results {
		if r.queries == 0 {
			continue
		}
		s.T().Logf("%-28s doc命中=%d/%d (%.0f%%) chunkRecall@5=%d/%d MRR=%.3f 平均延迟=%s",
			r.name, r.docHits, r.queries, 100*float64(r.docHits)/float64(r.queries),
			r.chunkRecall, r.queries, r.mrrSum/float64(r.queries), r.latencySum/time.Duration(r.queries))
	}
}

// extractJSONField 从 embedding config JSON 提字段（SetupSuite 拼 config.yaml 用）。
func extractJSONField(cfgJSON, field string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(cfgJSON), &m); err != nil {
		return ""
	}
	v, _ := m[field].(string)
	return v
}

// runBenchLib 单库实测（语料载入 + 建库 + 上传 + 查询 + 报告；三库拆三
// 用例分次运行——单次 go test 须在 10 分钟工具超时内完成）。
func (s *GraphRecallBenchSuite) runBenchLib(kbID, kind, strategy string) {
	_ = os.Getenv("BENCH_QUERYSET")
	corpus := s.loadBenchCorpus()
	s.T().Logf("语料文档数=%d 库=%s kind=%s strategy=%s", len(corpus), kbID, kind, strategy)
	s.setupBenchKB(kbID, kind, strategy)
	if os.Getenv("BENCH_SKIP_UPLOAD") == "" {
		s.uploadBenchCorpus(kbID, corpus)
	} else {
		// 纯查询模式：清除 failed 文档行——否则域启动自动重跑 failed 文档
		// （triple 抽取分钟级）会吞掉整个查询窗口（实测教训）
		s.purgeFailedDocs(kbID)
		s.T().Logf("BENCH_SKIP_UPLOAD=1，纯查询模式（库数据沿用既有索引）")
	}
	r := s.runBenchQueries(kbID, corpus)
	s.logBenchReport([]benchResult{r}, len(corpus))
}

// TestBench召回_hybrid business 现状基线。
func benchKBPrefixed(suffix string) string {
	prefix := os.Getenv("BENCH_KB_PREFIX")
	if prefix == "" {
		prefix = "it-bench"
	}
	return prefix + suffix
}

// TestBench召回_hybrid business 现状基线。
func (s *GraphRecallBenchSuite) TestBench召回_hybrid() {
	s.runBenchLib(benchKBPrefixed("-hybrid"), "document", "")
}

// TestBench召回_graphBeam 13.23 beam search 现状。
func (s *GraphRecallBenchSuite) TestBench召回_graphBeam() {
	s.runBenchLib(benchKBPrefixed("-graph-beam"), "graph", "beam")
}

// TestBench召回_graphOnehop LightRAG OneHop 复刻策略。
func (s *GraphRecallBenchSuite) TestBench召回_graphOnehop() {
	s.runBenchLib(benchKBPrefixed("-graph-onehop"), "graph", "one_hop")
}
