//go:build integration

// Package kbadmin 31.5b WeKnora 切分器对齐——真实文档切分效果验证集成测试。
//
// 跨子系统：kbadmin 解析管线（parseStep→chunkStep→embedding 真链）+ chunking 包
// （WeKnora internal/infrastructure/chunker 1:1 迁移：文档画像→Tier 链→校验→回退）
// + 台账/向量库落库。真实 md 文档（多级标题）验证：
//  1. strategy=auto 命中 heading Tier——块边界落在标题处（标题+正文不拆散）
//  2. 面包屑 ContextHeader 落 chunk metadata
//  3. 文档级切分器覆盖（upload_complete.chunker）——同库两文档不同切分结果
//  4. kb.chunker.preview 三策略试切输出差异（dry-run 不落库）
package kbadmin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"
)

// KBChunkingSuite WeKnora 切分效果集成（复用 chunk_mgmt harness）
type KBChunkingSuite struct {
	KBChunkMgmtSuite
}

// TestKBChunkingSuite 套件入口。
func TestKBChunkingSuite(t *testing.T) {
	suite.Run(t, new(KBChunkingSuite))
}

// testDataDir 解析器 testdata 绝对路径（suite 运行 cwd 可能被 harness 改写）。
func testDataDir() string {
	_, thisFile, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(thisFile),
		"../../../internal/openuapclaw/core/retrieval/indexing/processor/parser/testdata")
}

// uploadAndAwait 分帧上传内容并等待解析完成，返回 docID。
// chunker 非 nil 时随 upload_complete 下发文档级切分器覆盖（31.5b 反馈②）。
func (s *KBChunkingSuite) uploadAndAwait(conn *websocket.Conn, reqPrefix, kbID, fileName, content string, chunker map[string]any) string {
	return s.uploadAndAwaitBytes(conn, reqPrefix, kbID, fileName, []byte(content), chunker)
}

// uploadAndAwaitBytes 二进制文档（docx/pdf/xlsx）上传-解析等待版。
func (s *KBChunkingSuite) uploadAndAwaitBytes(conn *websocket.Conn, reqPrefix, kbID, fileName string, data []byte, chunker map[string]any) string {
	up := s.wsRequest(conn, reqPrefix+"-upload", "kb.doc.upload", map[string]any{
		"kb_id": kbID, "file_name": fileName,
		"size": len(data), "file_hash": kbSha256Hex(data),
	})
	s.Require().True(up.OK, "kb.doc.upload 应成功: %v", up.Payload)
	upload := up.Payload["upload"].(map[string]any)
	uploadID := upload["upload_id"].(string)
	resolved := upload["resolved_path"].(string)

	const frameSize = 256
	for off := 0; off < len(data); off += frameSize {
		end := off + frameSize
		if end > len(data) {
			end = len(data)
		}
		fr := s.wsRequest(conn, fmt.Sprintf("%s-chunk-%d", reqPrefix, off), "kb.file.upload_chunk", map[string]any{
			"upload_id": uploadID, "resolved_path": resolved,
			"target_rel_path": "kb_chunking_tmp/" + fileName,
			"data":            kbB64(data[off:end]), "final": end >= len(data),
		})
		s.Require().True(fr.OK, "分帧 %d 落盘失败: %v", off, fr.Payload)
	}
	completeParams := map[string]any{"upload_id": uploadID}
	if chunker != nil {
		completeParams["chunker"] = chunker
	}
	done := s.wsRequest(conn, reqPrefix+"-complete", "kb.file.upload_complete", completeParams)
	s.Require().True(done.OK, "upload_complete 应成功: %v", done.Payload)
	return s.awaitDocCompleted(conn, kbID, fileName, itDeadline(60*time.Second))
}

// awaitDocCompleted 轮询 fileName 对应文档至 parse_status=completed
// （按 fileName 匹配：同 KB 多文档 + 同内容去重场景下，"首个 completed 任务"
// 会拿到别的文档——31.5b 修复；suite 级已返回表防重复返回）。
var awaitedDocIDs = map[string]bool{}

func (s *KBChunkingSuite) awaitDocCompleted(conn *websocket.Conn, kbID, fileName string, timeout time.Duration) string {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if resp := s.wsRequest(conn, fmt.Sprintf("poll-%d", time.Now().UnixNano()), "kb.doc.list", map[string]any{"kb_id": kbID}); resp.OK {
			if docs, ok := resp.Payload["docs"].([]any); ok {
				for _, d := range docs {
					dd, _ := d.(map[string]any)
					id, _ := dd["id"].(string)
					fn, _ := dd["file_name"].(string)
					st, _ := dd["parse_status"].(string)
					if fn == fileName && st == "completed" && !awaitedDocIDs[id] {
						awaitedDocIDs[id] = true
						return id
					}
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	diag := s.wsRequest(conn, fmt.Sprintf("diag-%d", time.Now().UnixNano()), "kb.doc.list", map[string]any{"kb_id": kbID})
	s.T().Logf("轮询超时文档诊断 %s: %v", kbID, diag.Payload)
	s.FailNow("轮询超时：" + fileName + " 未完成")
	return ""
}

// previewChunks kb.chunker.preview helper。
func (s *KBChunkingSuite) previewChunks(conn *websocket.Conn, reqID, text, strategy string) []map[string]any {
	resp := s.wsRequest(conn, reqID, "kb.chunker.preview", map[string]any{
		"text": text, "chunker_type": strategy, "chunk_size": 500, "chunk_overlap": 50,
	})
	s.Require().True(resp.OK, "chunker.preview 应成功: %v", resp.Payload)
	raw, _ := resp.Payload["chunks"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, c := range raw {
		out = append(out, c.(map[string]any))
	}
	return out
}

// TestChunking_标题感知切分 真实 md（多级标题+长段落）走 auto 策略：
// heading Tier 命中（块边界=标题、面包屑入 metadata）。
func (s *KBChunkingSuite) TestChunking_标题感知切分() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	resp := s.wsRequest(conn, "ck-create", "kb.kb.create", map[string]any{
		"id": "it-ck-auto", "name": "切分效果验证库", "type": "document",
		"config_json": fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"}}`, s.embedURL),
	})
	s.Require().True(resp.OK, "create 应成功: %v", resp.Payload)

	// 真实 md：多级标题 + 每节长正文（块数>标题数可判定 heading 感知）
	var b strings.Builder
	for i := 1; i <= 6; i++ {
		fmt.Fprintf(&b, "## 切分验证章节%d 采集器配置\n", i)
		body := "本节阐述第" + fmt.Sprint(i) + "号采集器的配置要点。"
		for rep := 0; rep < 40; rep++ {
			fmt.Fprint(&b, body)
		}
		fmt.Fprint(&b, "\n")
	}
	docID := s.uploadAndAwait(conn, "ck-a", "it-ck-auto", "headings.md", b.String(), nil)
	chunks := s.listChunks(conn, "ck-list", "it-ck-auto", docID)
	s.Require().NotEmpty(chunks)

	withHeading := 0
	withBreadcrumb := 0
	for _, c := range chunks {
		text, _ := c["text"].(string)
		if strings.Contains(text, "## 切分验证章节") {
			withHeading++
		}
		if meta, ok := c["metadata"].(map[string]any); ok {
			if _, has := meta["context_header"]; has {
				withBreadcrumb++
			}
		}
	}
	s.Require().Greater(withHeading, 0, "应存在标题起始块（heading Tier 命中）")
	s.Require().Greater(withBreadcrumb, 0, "应存在面包屑 context_header metadata")
}

// TestChunking_文档级切分覆盖 同库两文档：文档级 chunker 覆盖生效——
// legacy + 小 chunk_size 产块数显著多于默认 auto。
func (s *KBChunkingSuite) TestChunking_文档级切分覆盖() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	resp := s.wsRequest(conn, "ck-ovr-create", "kb.kb.create", map[string]any{
		"id": "it-ck-ovr", "name": "切分覆盖验证库", "type": "document",
		"config_json": fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"}}`, s.embedURL),
	})
	s.Require().True(resp.OK, "create 应成功: %v", resp.Payload)

	// 同 KB 上传两份内容相同文档会触发 hash 去重（30.x 判据）——第二份加后缀
	content := "共享文本内容用于对比不同切分策略的产物差异。" + strings.Repeat("补充段落内容使文档足够长以产生多块切分。", 8)
	docDefault := s.uploadAndAwait(conn, "ck-d1", "it-ck-ovr", "default.md", content, nil)
	docOverride := s.uploadAndAwait(conn, "ck-d2", "it-ck-ovr", "override.md", content+"（覆盖测试版）",
		map[string]any{"type": "legacy", "chunk_size": 60, "chunk_overlap": 0})

	def := s.listChunks(conn, "ck-l1", "it-ck-ovr", docDefault)
	ovr := s.listChunks(conn, "ck-l2", "it-ck-ovr", docOverride)
	s.Require().NotEmpty(def)
	s.Require().NotEmpty(ovr)
	s.Require().Greater(len(ovr), len(def), "覆盖（legacy+60字）应产块多于默认（auto）: %d vs %d", len(ovr), len(def))
}

// TestChunking_预览三策略差异 kb.chunker.preview dry-run：heading vs legacy
// 产块不同（标题文档），预览不落库。
func (s *KBChunkingSuite) TestChunking_预览三策略差异() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	text := "## 第一章 架构\n架构章节正文内容若干，覆盖分层与模块边界说明。\n\n## 第二章 实现\n实现章节正文内容若干，覆盖关键路径与错误处理约定。\n"
	heads := map[string][]map[string]any{
		"auto":    s.previewChunks(conn, "ck-p1", text, "auto"),
		"heading": s.previewChunks(conn, "ck-p2", text, "heading"),
		"legacy":  s.previewChunks(conn, "ck-p3", text, "legacy"),
	}
	countWithHeading := func(blocks []map[string]any) int {
		n := 0
		for _, blk := range blocks {
			if strings.Contains(fmt.Sprint(blk["text"]), "## ") {
				n++
			}
		}
		return n
	}
	s.Require().Greater(countWithHeading(heads["heading"]), 0, "heading 策略应产出含标题块")
	s.Require().NotEqual(len(heads["heading"]), len(heads["legacy"]), "heading 与 legacy 产块数应不同")
}

// listChunks 拉全量块（id/text/metadata）。
func (s *KBChunkingSuite) listChunks(conn *websocket.Conn, reqID, kbID, docID string) []map[string]any {
	resp := s.wsRequest(conn, reqID, "kb.chunk.list", map[string]any{
		"kb_id": kbID, "doc_id": docID, "offset": 0, "limit": 200,
	})
	s.Require().True(resp.OK, "chunk.list 应成功: %v", resp.Payload)
	raw := resp.Payload["chunks"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, c := range raw {
		out = append(out, c.(map[string]any))
	}
	return out
}

// TestChunking_真实docx标题感知 真实 fixture_word.docx（Title/Heading 1-3 真链
// 解析产出 markdown 标记）→ auto 策略 heading Tier 命中：块边界=标题行、面包屑
// metadata（31.5b 反馈：真实带标题文档验证，替代纯文本构造）。
func (s *KBChunkingSuite) TestChunking_真实docx标题感知() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	resp := s.wsRequest(conn, "ck-docx-create", "kb.kb.create", map[string]any{
		"id": "it-ck-docx", "name": "docx切分验证库", "type": "document",
		"config_json": fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"}}`, s.embedURL),
	})
	s.Require().True(resp.OK, "create 应成功: %v", resp.Payload)

	data, err := os.ReadFile(filepath.Join(testDataDir(), "fixture_word.docx"))
	s.Require().NoError(err, "fixture_word.docx 读取失败")
	docID := s.uploadAndAwaitBytes(conn, "ck-docx", "it-ck-docx", "fixture_word.docx", data, nil)
	chunks := s.listChunks(conn, "ck-docx-list", "it-ck-docx", docID)
	s.Require().NotEmpty(chunks)

	withHeading := 0
	withBreadcrumb := 0
	for _, c := range chunks {
		text, _ := c["text"].(string)
		if strings.HasPrefix(text, "#") {
			withHeading++
		}
		if meta, ok := c["metadata"].(map[string]any); ok {
			if _, has := meta["context_header"]; has {
				withBreadcrumb++
			}
		}
	}
	s.Require().Greater(withHeading, 0, "docx 标题段应成块起始（heading Tier 命中）")
	s.Require().Greater(withBreadcrumb, 0, "docx 标题段应携带面包屑")
}

// TestChunking_真实pdf无结构回落 真实 fixture_pdf_multipage.pdf（纯文本无标题/
// 编号结构）→ auto 画像无结构信号回落 legacy：解析完成 + 每块带 pdf 页锚 locator
// （text 锚 page_no≥1）。
func (s *KBChunkingSuite) TestChunking_真实pdf无结构回落() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	resp := s.wsRequest(conn, "ck-pdf-create", "kb.kb.create", map[string]any{
		"id": "it-ck-pdf", "name": "pdf切分验证库", "type": "document",
		"config_json": fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"}}`, s.embedURL),
	})
	s.Require().True(resp.OK, "create 应成功: %v", resp.Payload)

	data, err := os.ReadFile(filepath.Join(testDataDir(), "fixture_pdf_multipage.pdf"))
	s.Require().NoError(err, "fixture_pdf_multipage.pdf 读取失败")
	docID := s.uploadAndAwaitBytes(conn, "ck-pdf", "it-ck-pdf", "fixture_pdf_multipage.pdf", data, nil)
	chunks := s.listChunks(conn, "ck-pdf-list", "it-ck-pdf", docID)
	s.Require().NotEmpty(chunks)

	withPDFAnchor := 0
	for _, c := range chunks {
		locsJSON, _ := c["locators_json"].(string)
		if locsJSON == "" {
			continue
		}
		var locs []map[string]any
		if jsonErr := json.Unmarshal([]byte(locsJSON), &locs); jsonErr != nil {
			continue
		}
		for _, l := range locs {
			if t, _ := l["type"].(string); t == "text" { // pdf 页锚也走 text 类型（LocatorTypeText）
				if page, _ := l["page_no"].(float64); page >= 1 {
					withPDFAnchor++
					break
				}
			}
		}
	}
	s.Require().Greater(withPDFAnchor, 0, "pdf 块应携带页锚 locator")
}

// TestChunking_父子分块回捞 真实链：enable_parent_child KB 上传长 md →
// chunk.list 父块（chunk_type=parent、content 落台账）+ 子块（parent_chunk_id
// 装配、数量>父块）→ kb.search.test 命中子块后正文回捞父块（大窗口回答）。
func (s *KBChunkingSuite) TestChunking_父子分块回捞() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	resp := s.wsRequest(conn, "ck-pc-create", "kb.kb.create", map[string]any{
		"id": "it-ck-pc", "name": "父子分块验证库", "type": "document",
		"config_json": fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"},"chunker":{"type":"auto","chunk_size":200,"enable_parent_child":true,"parent_chunk_size":1200},"retrieval":{"index_type":"hybrid"},"rerank":{"base_url":"%s","model":"m","api_key":"k"}}`, s.embedURL, s.rerankURL),
	})
	s.Require().True(resp.OK, "create 应成功: %v", resp.Payload)

	var b strings.Builder
	for i := 1; i <= 4; i++ {
		fmt.Fprintf(&b, "## 父子分块章节%d 运维要点\n", i)
		body := "本节说明第" + fmt.Sprint(i) + "号采集器在运维场景的定位要点。"
		for rep := 0; rep < 30; rep++ {
			fmt.Fprint(&b, body)
		}
		fmt.Fprint(&b, "\n")
	}
	docID := s.uploadAndAwait(conn, "ck-pc", "it-ck-pc", "parent_child.md", b.String(), nil)
	chunks := s.listChunks(conn, "ck-pc-list", "it-ck-pc", docID)
	s.Require().NotEmpty(chunks)

	parents := 0
	children := 0
	for _, c := range chunks {
		ct, _ := c["chunk_type"].(string)
		if ct == "parent_text" {
			parents++
			content, _ := c["content"].(string)
			s.Require().NotEmpty(content, "父块正文应落台账 Content")
			pid, _ := c["parent_chunk_id"].(string)
			s.Require().Empty(pid, "父块不应携带 parent_chunk_id")
			continue
		}
		children++
		pid, _ := c["parent_chunk_id"].(string)
		s.Require().NotEmpty(pid, "子块应装配 parent_chunk_id")
	}
	s.Require().Greater(parents, 0, "应存在父块")
	s.Require().Greater(children, parents, "子块数应多于父块数: %d/%d", children, parents)

	// 检索回捞（2026-12-18 用户定稿二改）：rerank 后一律回父块正文——检索
	// 测试面同样有 WithAnswer LLM 渲染（渲染上下文=父块）；界面呈现子块走
	// metadata child_text（呈现层特殊处理）
	search := kbSearchStreamConn(s.Require(), conn, "ck-pc-search", map[string]any{
		"kb_id": "it-ck-pc", "query": "采集器 运维要点", "top_k": 5,
	})
	s.Require().True(search.OK, "检索应成功: %v", search.Payload)
	hits, _ := search.Payload["hits"].([]any)
	s.Require().NotEmpty(hits)
	first := hits[0].(map[string]any)
	text, _ := first["text"].(string)
	s.Require().Greater(len([]rune(text)), 200, "命中正文应为父块内容（>子块窗口 200，LLM 渲染上下文）: len=%d", len([]rune(text)))
	meta, _ := first["metadata"].(map[string]any)
	s.Require().NotNil(meta)
	pid, hasParent := meta["parent_chunk_id"]
	s.Require().True(hasParent, "命中 metadata 应携带 parent_chunk_id: %v", meta)
	s.Require().NotEqual(pid, meta["chunk_id"], "parent_chunk_id 应指回父块而非命中子块")
	childText, hasChild := meta["child_text"].(string)
	s.Require().True(hasChild && childText != "", "界面呈现子块：metadata 应携带原子块正文 child_text")
	// 子块窗口上限=child_chunk_size 默认回落 384（b167f34b6 对齐 WeKnora
	// chunkingConfig.childChunkSize；此前误传 ChunkSize(500)，断言曾按旧
	// 200 窗口写 ≤240）
	s.Require().LessOrEqual(len([]rune(childText)), 384, "child_text 应为子块窗口（界面呈现）: len=%d", len([]rune(childText)))

	// rerank 输入=父文本（31.5c：回捞下沉检索接口，rerank 移至回捞之后——
	// WeKnora qa 链语义；rerank 桩记录 documents 文本长度）。存在父块输入即
	// 31.5o/31.5r 口径：rerank 打分对象=chunk 本体 passage（WeKnora
	// knowledgebase_search_rerank.go 同序——父块扩展在 rerank 之后），rerank
	// 输入应为子块窗口级（≤chunk_size 200 上限附近），不再断言含父块长文本
	withChildOnly := true
	for _, l := range s.rerankTextLens {
		if l > 600 {
			withChildOnly = false
		}
	}
	s.Require().True(withChildOnly, "rerank 输入应为 chunk 本体（父块扩展在 rerank 之后）: %v", s.rerankTextLens)
}

// TestChunking_真实pptx标题感知 真实 fixture_pptx.pptx（最小合法 OOXML：两页
// 标题占位符+正文+缩进列表）→ 标题转 markdown 标记 → heading Tier 命中。
func (s *KBChunkingSuite) TestChunking_真实pptx标题感知() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	resp := s.wsRequest(conn, "ck-pptx-create", "kb.kb.create", map[string]any{
		"id": "it-ck-pptx", "name": "pptx切分验证库", "type": "document",
		"config_json": fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"}}`, s.embedURL),
	})
	s.Require().True(resp.OK, "create 应成功: %v", resp.Payload)

	data, err := os.ReadFile(filepath.Join(testDataDir(), "fixture_pptx.pptx"))
	s.Require().NoError(err, "fixture_pptx.pptx 读取失败")
	docID := s.uploadAndAwaitBytes(conn, "ck-pptx", "it-ck-pptx", "fixture_pptx.pptx", data, nil)
	chunks := s.listChunks(conn, "ck-pptx-list", "it-ck-pptx", docID)
	s.Require().NotEmpty(chunks)

	withHeading := 0
	for _, c := range chunks {
		text, _ := c["text"].(string)
		if strings.HasPrefix(text, "# ") {
			withHeading++
		}
	}
	s.Require().Greater(withHeading, 0, "pptx 标题段应成块起始（heading Tier 命中）")
}
