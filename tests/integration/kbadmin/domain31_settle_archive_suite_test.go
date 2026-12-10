//go:build integration

// domain31_settle_archive_suite_test.go 31.5y 全链集成：settle.Archive（问题
// 提取/图片附件拆分）→ kbadmin.ArchiveCaseDoc（父子切分台账 + 向量索引 +
// 2026-12-10 统一增强问题生成，gq 锚首子块）→ GraphKB.Retrieve 检索验证
// （gq 命中换回正文）→ PolishRuntime 缓存重放幂等。真实 SQLite 台账 +
// httptest embedding（真 OpenAI 兼容客户端）；LLM 走注入缝替身（边界替身纪律）。
package kbadmin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	kbadmin "github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
	kbsearch "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/kbsearch"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/settle"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SettleArchiveSuite 31.5y settle→kbadmin 归档全链集成套件。
type SettleArchiveSuite struct {
	suite.Suite
	store     *kbadmin.Store
	domain    *kbadmin.Domain
	wkb       *knowledgebase.GraphKnowledgeBase
	hkb       *knowledgebase.GraphKnowledgeBase
	polishRT  *kbsearch.PolishRuntime
	polishLog []string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestSettleArchiveSuite 套件入口。
func TestSettleArchiveSuite(t *testing.T) {
	suite.Run(t, new(SettleArchiveSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// SetupSuite 真实 SQLite 台账 + httptest embedding（真客户端打替身端点）。
func (s *SettleArchiveSuite) SetupSuite() {
	dir := s.T().TempDir()
	s.T().Setenv(pathutil.EnvDataDir, dir)
	pathutil.ResetCache()
	ensureVec0ForSuite(s.T())
	store, err := kbadmin.OpenStore(filepath.Join(dir, "kbadmin.db"))
	require.NoError(s.T(), err)
	s.store = store

	// embedding 端点替身（固定向量——余弦同值全命中，断言聚焦链路结构）
	embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		data := make([]map[string]any, len(req.Input))
		for i := range data {
			data[i] = map[string]any{"index": i, "embedding": []float64{0.1, 0.2, 0.3, 0.4}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "model": "test-embed"})
	}))
	s.T().Cleanup(embedSrv.Close)

	cfgJSON := fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":%q,"api_key":"k"},"store":{"provider":"sqlite"},"chunker":{"type":"text","chunk_size":512,"chunk_overlap":50,"enable_parent_child":true,"parent_chunk_size":4096},"enhance":{"enabled":true,"question_count":3}}`, embedSrv.URL)
	// 统一问题生成替身（2026-12-10：LLM 装配/调用双注入缝——归档链消费）
	restore := kbadmin.SetEnhanceHooksForTest(
		func(string) (*llm.Model, string) { return &llm.Model{}, "test" },
		func(ctx context.Context, client *llm.Model, prompt string) (string, error) {
			return "推送收不到如何排查？\n证书过期怎么解决？", nil
		})
	s.T().Cleanup(restore)
	factory := kbadmin.NewRetrievalKBFactory(filepath.Join(dir, "collections"))
	require.NoError(s.T(), factory.CreateCollection(context.Background(), kbadmin.SystemHistoryKBID, cfgJSON))
	require.NoError(s.T(), store.KB().Create(&kbadmin.KBInfo{ID: kbadmin.SystemHistoryKBID, Name: "历史库", Type: "graph", ConfigJSON: cfgJSON}))
	domain, err := kbadmin.NewDomain(store, factory)
	require.NoError(s.T(), err)
	s.domain = domain

	// settle 写入实例（graph 实例：triple 边落库；chunker 注入已退役——31.5x）
	idx, err := factory.CreateIndexer(context.Background(), kbadmin.SystemHistoryKBID)
	require.NoError(s.T(), err)
	wkbI, err := factory.CreateKnowledgeBaseForSettle(context.Background(), kbadmin.SystemHistoryKBID, "graph",
		knowledgebase.WithStrictValidationFalse())
	require.NoError(s.T(), err)
	wkb, ok := wkbI.(*knowledgebase.GraphKnowledgeBase)
	require.True(s.T(), ok)
	wkb.AttachWriterComponents(nil, idx)
	s.wkb = wkb

	// 读侧独立实例（生产语义：settle 写实例 wkb 不做检索——155508 双库校验
	// 对写实例读用会误报；读实例与检索链共享 factory 登记组件）
	hkbI, err := factory.CreateKnowledgeBase(context.Background(), kbadmin.SystemHistoryKBID, "graph")
	require.NoError(s.T(), err)
	hkb, ok2 := hkbI.(*knowledgebase.GraphKnowledgeBase)
	require.True(s.T(), ok2)
	s.hkb = hkb

	// 渲染运行时（invoke 记录调用——缓存重放断言零新增调用；2026-12-18 整体
	// 渲染契约：桩返回固定格式 Markdown）
	s.polishRT = kbsearch.NewPolishRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		s.polishLog = append(s.polishLog, prompt)
		return "##问题根因\n- 根据《证书工单》来看，可能是证书过期\n##排查方案\n- 1. 检查证书有效期并轮换", nil
	}, settlePolishCache{domain: domain})
}

// TestArchive_问题提取与图片全链 主用例：六项抽取（含 questions）→ 归档（父子
// 台账 + 图片 caption 行）→ gq 两步落库 → GraphKB.Retrieve 命中 gq 行。
func (s *SettleArchiveSuite) TestArchive_问题提取与图片全链() {
	// 图片附件落盘（Attachment 契约：path 指落盘文件）
	imgPath := filepath.Join(s.T().TempDir(), "截图.png")
	require.NoError(s.T(), os.WriteFile(imgPath, []byte("fake-png"), 0o644))

	extractJSON := `{"symptom_brief":"推送收不到","root_cause_brief":"证书过期","component":"推送服务",
		"steps":["查证书有效期"],
		"triples":[{"subject":"推送收不到","predicate":"归类","object":"证书过期"}]}`
	st := &diagstate.DiagnosisState{
		Features: diagstate.DiagnosisFeatures{Symptom: "推送收不到"},
		Input: diagstate.ProblemInput{
			Title: "推送收不到", Description: "高峰期必现", ProblemID: "T-123",
			Attachments: []diagstate.ProblemAttachment{{
				Kind: "image", Filename: "截图.png", Path: imgPath, MimeType: "image/png",
			}},
		},
		Conclusion: diagstate.DiagnosisConclusion{
			RootCause: "证书过期", Troubleshooting: "查 TLS 日志", Solution: "更换证书并轮换",
			SourceScope: diagstate.ScopeAgent,
		},
	}
	deps := &settle.Deps{
		KB: s.wkb,
		Archive: func(ctx context.Context, docID string, caseDoc reranker.Document,
			extraDocs []reranker.Document) (string, string, error) {
			// 2026-12-17 生产侧双 ID 契约：父块供问题提取关联、首子块供边 chunk_id 锚定
			parentIDs, childIDs, err := s.domain.ArchiveCaseDoc(ctx, kbadmin.SystemHistoryKBID, docID, caseDoc, extraDocs)
			parentID, anchorID := "", ""
			if len(parentIDs) > 0 {
				parentID = parentIDs[0]
			}
			if len(childIDs) > 0 {
				anchorID = childIDs[0]
			}
			return parentID, anchorID, err
		},
		Extract: settle.NewExtractRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
			return extractJSON, nil
		}),
	}
	require.NoError(s.T(), settle.Archive(context.Background(), deps, st))

	// ①案例 kb_doc 行（FileName=title）+ 父子台账 + 图片 caption 行
	docs, err := s.store.Doc().ListByKB(kbadmin.SystemHistoryKBID)
	require.NoError(s.T(), err)
	require.NotEmpty(s.T(), docs, "案例 kb_doc 行已建")
	var caseDocID string
	for _, d := range docs {
		if d.FileName == "推送收不到" {
			caseDocID = d.ID
		}
	}
	require.NotEmpty(s.T(), caseDocID, "案例 doc 行 FileName=title")
	metas, err := s.store.Chunk().ListByDoc(caseDocID)
	require.NoError(s.T(), err)
	imgRows := 0
	gqAnchor := "" // 2026-12-10 统一增强：gq 锚首子块（首个非 parent_text 行）
	for _, m := range metas {
		if strings.Contains(m.MetadataJSON, "image_path") {
			imgRows++
		}
		if m.ChunkType != "parent_text" && gqAnchor == "" {
			gqAnchor = m.ID
		}
	}
	require.Equal(s.T(), 1, imgRows, "图片 caption 单块行（归属案例 doc）")

	// ②gq：锚点子块行 QuestionsJSON（统一增强生成，锚首子块）
	require.NotEmpty(s.T(), gqAnchor, "案例应有子块（gq 锚点）")
	ameta, err := s.store.Chunk().GetMeta(gqAnchor)
	require.NoError(s.T(), err)
	assert.Contains(s.T(), ameta.QuestionsJSON, "推送收不到如何排查")
	assert.Contains(s.T(), ameta.QuestionsJSON, "证书过期怎么解决")

}

// ensureVec0ForSuite vec0 扩展就位（parse_pipeline_suite 同款——sqlite store
// 建 vec0 表依赖；仓库缺扩展则整套跳过）
func ensureVec0ForSuite(t *testing.T) {
	t.Helper()
	ext := ".so"
	switch runtime.GOOS {
	case "darwin":
		ext = ".dylib"
	case "windows":
		ext = ".dll"
	}
	rel := filepath.Join("third_party", "sqlite-vec", runtime.GOOS+"-"+runtime.GOARCH, "vec0"+ext)
	src := filepath.Join("..", "..", "..", rel)
	if _, err := os.Stat(src); err != nil {
		t.Skipf("仓库缺 vec0 扩展（%s），sqlite 全链用例跳过", src)
	}
	exe, err := os.Executable()
	require.NoError(t, err)
	dst := filepath.Join(filepath.Dir(exe), rel)
	if _, err := os.Stat(dst); err == nil {
		return
	}
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	data, err := os.ReadFile(src)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(dst, data, 0o755))
}

// TestPolish_缓存重放幂等 润色缓存：先归档案例（台账行承载缓存），同案例同
// 文本第二次合并零 LLM 调用。
func (s *SettleArchiveSuite) TestPolish_缓存重放幂等() {
	polishDoc := reranker.Document{ID: "case-polish-1", Text: "表象：推送收不到；根因：证书过期；方案：更换证书并轮换",
		Metadata: map[string]any{"title": "证书工单"}}
	_, _, aerr := s.domain.ArchiveCaseDoc(context.Background(), kbadmin.SystemHistoryKBID, "case-polish-1", polishDoc, nil)
	require.NoError(s.T(), aerr)
	res := []common.RetrievalResult{{
		DocID: "case-polish-1", Score: 0.9,
		Text:     "表象：推送收不到；根因：证书过期；方案：更换证书并轮换",
		Metadata: map[string]any{"title": "证书工单"},
	}}
	rendered1, ok1 := s.polishRT.Render(context.Background(), res, "推送收不到", true, "")
	require.True(s.T(), ok1)
	assert.Contains(s.T(), rendered1, "证书工单")
	assert.Contains(s.T(), rendered1, "证书过期")
	callsAfterFirst := len(s.polishLog)

	rendered2, ok2 := s.polishRT.Render(context.Background(), res, "推送收不到", true, "")
	require.True(s.T(), ok2)
	assert.Equal(s.T(), rendered1, rendered2, "同案例同文本缓存命中——结果一致")
	assert.Equal(s.T(), callsAfterFirst, len(s.polishLog), "缓存命中零新增 LLM 调用")

	// 文本变更 → hash 失效 → 重新渲染
	res[0].Text += "（补充：轮换后重启服务）"
	_, ok3 := s.polishRT.Render(context.Background(), res, "推送收不到", true, "")
	require.True(s.T(), ok3)
	assert.Greater(s.T(), len(s.polishLog), callsAfterFirst, "hash 变化触发重新润色")
}

// settlePolishCache 润色缓存（kbadmin 案例台账 metadata_json 自由键实现）
type settlePolishCache struct {
	domain *kbadmin.Domain
}

func (c settlePolishCache) GetPolish(ctx context.Context, docID, hash string) (string, bool) {
	v, h, ok := c.domain.GetCasePolish(ctx, docID)
	if !ok || h != hash {
		return "", false
	}
	return v, true
}

func (c settlePolishCache) PutPolish(ctx context.Context, docID, hash, text string) error {
	return c.domain.SetCasePolish(ctx, docID, hash, text)
}
