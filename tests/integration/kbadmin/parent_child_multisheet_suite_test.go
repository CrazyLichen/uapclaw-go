//go:build integration

package kbadmin

// parent_child_multisheet_suite_test.go 2026-12-21 修复回归（真实服务链）：
// 多 sheet xlsx 父子分块关联。此前 SplitDocParentChild 的 _parent_index 是
// 单文档（单 sheet）内下标，chunkStep 却用跨文档全局父块数组装配
// ParentChunkID——多 sheet 文档所有后继 sheet 的子块全部错挂到首个 sheet
// 的父块（真机 VS-ESA9100 七 sheet 388 子块 202 错挂实证，检索回捞给 LLM
// 的父块正文属于别的 sheet）。本用例经 kb.kb.create（enable_parent_child）
// → kb.doc.upload → upload_complete → 轮询解析完成 → kb.chunk.list 真链，
// 断言每个子块的父块正文必含子块所属 sheet 的标题锚（零跨 sheet 错挂），
// 防止该装配缺陷回归。
import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
	"github.com/xuri/excelize/v2"
)

// ──────────────────────────── 结构体 ────────────────────────────

// KBParentChildMultiSheetSuite 多 sheet xlsx 父子关联真链套件（复用 chunking harness
// ——uploadAndAwaitBytes/awaitDocCompleted/listChunks 挂在 KBChunkingSuite）。
type KBParentChildMultiSheetSuite struct {
	KBChunkingSuite
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestKBParentChildMultiSheetSuite 套件入口。
func TestKBParentChildMultiSheetSuite(t *testing.T) {
	suite.Run(t, new(KBParentChildMultiSheetSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// TestChunking_父子分块多sheet关联 真实服务全链：多 sheet xlsx → 父子分块 →
// 每个子块 parent_chunk_id 指向的父块正文必含同 sheet 标题锚。
func (s *KBParentChildMultiSheetSuite) TestChunking_父子分块多sheet关联() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	resp := s.wsRequest(conn, "pc-ms-create", "kb.kb.create", map[string]any{
		"id": "it-pc-multisheet", "name": "多sheet父子关联验证库", "type": "document",
		"config_json": fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"},"chunker":{"type":"auto","chunk_size":200,"enable_parent_child":true,"parent_chunk_size":1200}}`, s.embedURL),
	})
	s.Require().True(resp.OK, "create 应成功: %v", resp.Payload)

	data := s.buildMultiSheetXLSX()
	docID := s.uploadAndAwaitBytes(conn, "pc-ms", "it-pc-multisheet", "multisheet_parent_child.xlsx", data, nil)
	chunks := s.listChunks(conn, "pc-ms-list", "it-pc-multisheet", docID)
	s.Require().NotEmpty(chunks)

	// 父块台账 id → 正文；子块 = 带 parent_chunk_id 的 text 块
	// （summary 等衍生块挂宿主 text chunk 本体，非父块台账，不参与判定）
	parents := map[string]string{}
	children := 0
	misattached := 0
	for _, c := range chunks {
		id, _ := c["id"].(string)
		ct, _ := c["chunk_type"].(string)
		if ct == "parent_text" {
			content, _ := c["content"].(string)
			s.Require().NotEmpty(content, "父块正文应落台账 Content")
			parents[id] = content
			continue
		}
		pid, _ := c["parent_chunk_id"].(string)
		if pid == "" || ct != "text" {
			continue
		}
		children++
		parentContent, ok := parents[pid]
		if !ok {
			misattached++
			s.T().Logf("[断链] 子块 %s 的 parent_chunk_id %s 不在父块台账", id, pid)
			continue
		}
		sheet := s.childSheetName(c)
		// 判定：父块正文必含子块所属 sheet 的独有标记（"## sheet" 标题锚只在
		// 首父块；同 sheet 后续父块的表体行含 "{sheet}独有数据行"——两形态任一
		// 命中即同源，跨 sheet 父块两者皆不含）
		if sheet != "" && !strings.Contains(parentContent, "## "+sheet) &&
			!strings.Contains(parentContent, sheet+"独有数据行") {
			misattached++
			s.T().Logf("[错挂] 子块 sheet=%q → 父块正文 head=%q", sheet, headRunes(parentContent, 40))
		}
	}
	s.Require().Greater(len(parents), 1, "多 sheet 文档应产出多个父块（每 sheet 至少一父块）: %d", len(parents))
	s.Require().Greater(children, 0, "应存在装配了父块的子块")
	s.Require().Equal(0, misattached, "跨 sheet 错挂/父块断链子块数必须为 0")
}

// buildMultiSheetXLSX 生成双 sheet xlsx（每 sheet 40 行规格数据，行内容
// 带填充使 sheet 文本超过父块窗口 1200 → 每 sheet 多父块、每父块多子块）。
func (s *KBParentChildMultiSheetSuite) buildMultiSheetXLSX() []byte {
	s.T().Helper()
	f := excelize.NewFile()
	const (
		baseSheet = "Sheet1"
		rowCnt    = 40
		filler    = "说明文字填充使每行足够长以产生多父块与多子块切分效果补充内容"
	)
	sheets := []string{"甲表", "乙表"}
	for si, sheet := range sheets {
		if si == 0 {
			s.Require().NoError(f.SetSheetName(baseSheet, sheet))
		} else {
			_, _ = f.NewSheet(sheet)
		}
		s.Require().NoError(f.SetCellValue(sheet, "A1", "编号"))
		s.Require().NoError(f.SetCellValue(sheet, "B1", "说明"))
		for i := 1; i <= rowCnt; i++ {
			s.Require().NoError(f.SetCellValue(sheet, fmt.Sprintf("A%d", i+1), fmt.Sprintf("%s独有数据行%d", sheet, i)))
			s.Require().NoError(f.SetCellValue(sheet, fmt.Sprintf("B%d", i+1), filler))
		}
	}
	buf, err := f.WriteToBuffer()
	s.Require().NoError(err, "xlsx 生成失败")
	return buf.Bytes()
}

// childSheetName 从 chunk 的 metadata_json 解析 sheet_name（sheet 文档每块
// metadata 携带 sheet_name；无该键返回空串跳过判定）。
func (s *KBParentChildMultiSheetSuite) childSheetName(c map[string]any) string {
	s.T().Helper()
	raw, _ := c["metadata_json"].(string)
	if raw == "" {
		return ""
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		return ""
	}
	name, _ := meta["sheet_name"].(string)
	return name
}

// headRunes 首段截断（日志用）。
func headRunes(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return string(r)
}
