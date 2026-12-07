package kbadmin

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/sourceloc"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
)

// ──────────────────────────── 30.3 Task7：locators 落库链测试 ────────────────────────────

// TestChunkStep_locators落库 pdf 文档走 parseStep→chunkStep 真链，
// kb_chunk_meta.locators_json 非空且结构合法（真实文件禁替身）。
func TestChunkStep_locators落库(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "kbadmin.db")
	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	env := &pipelineEnv{store: st}
	job := &ParseJob{
		TaskID:   "task-loc-1",
		DocID:    "doc-loc-1",
		KBID:     "kb-loc-1",
		KBType:   "document",
		FilePath: "../../../openuapclaw/core/retrieval/indexing/processor/parser/testdata/fixture_pdf_multipage.pdf",
		Config:   KBConfig{Chunker: ChunkerConfig{ChunkSize: 20, ChunkOverlap: 0}},
	}

	// 本测试只验证 parse→chunk 两步的 locators 落库；embedding 需 kbFactory
	// 装配（向量库 provider 依赖），属 Task8 集成测试全链覆盖范围
	steps := pipelinePlans["document"][:2]
	if err := runPipeline(context.Background(), job, steps, env); err != nil {
		t.Fatalf("pipeline 不应失败: %v", err)
	}

	metas, err := st.Chunk().ListByDoc("doc-loc-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(metas) == 0 {
		t.Fatal("应产出 chunk 台账行")
	}
	var withLocators int
	for _, m := range metas {
		if m.LocatorsJSON == "" {
			continue
		}
		withLocators++
		var locs []sourceloc.SourceLocator
		if err := json.Unmarshal([]byte(m.LocatorsJSON), &locs); err != nil {
			t.Fatalf("locators_json 反序列化失败: %v", err)
		}
		var hasText bool
		for _, l := range locs {
			if l.Type == sourceloc.LocatorTypeText && l.PageNo >= 1 && len(l.LineBBoxes) > 0 {
				hasText = true
				for _, b := range l.LineBBoxes {
					if b[2] <= b[0] || b[3] <= b[1] {
						t.Fatalf("bbox 非法: %v", b)
					}
				}
			}
		}
		if !hasText {
			t.Fatalf("chunk %s 应含 text 锚: %s", m.ID, m.LocatorsJSON)
		}
	}
	if withLocators == 0 {
		t.Fatal("应有 chunk 携带 locators_json")
	}
}

// TestChunkStep_locators落库_父子模式 父子分块开启时子块 locators_json 不为空
// 且结构合法（真实 pdf 文件禁替身——父子路径 locator 断链回归测试）。
func TestChunkStep_locators落库_父子模式(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "kbadmin.db")
	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	env := &pipelineEnv{store: st}
	job := &ParseJob{
		TaskID:   "task-loc-pc",
		DocID:    "doc-loc-pc",
		KBID:     "kb-loc-pc",
		KBType:   "document",
		FilePath: "../../../openuapclaw/core/retrieval/indexing/processor/parser/testdata/fixture_pdf_multipage.pdf",
		Config: KBConfig{Chunker: ChunkerConfig{
			ChunkSize: 120, ChunkOverlap: 0,
			EnableParentChild: true, ParentChunkSize: 500,
		}},
	}

	steps := pipelinePlans["document"][:2]
	if err := runPipeline(context.Background(), job, steps, env); err != nil {
		t.Fatalf("pipeline 不应失败: %v", err)
	}

	metas, err := st.Chunk().ListByDoc("doc-loc-pc")
	if err != nil {
		t.Fatal(err)
	}
	var parents, childsWithText int
	for _, m := range metas {
		if m.ChunkType == "parent_text" {
			parents++
			continue
		}
		if m.LocatorsJSON == "" {
			t.Fatalf("父子模式子块 locators_json 不应为空: %s", m.ID)
		}
		var locs []sourceloc.SourceLocator
		if err := json.Unmarshal([]byte(m.LocatorsJSON), &locs); err != nil {
			t.Fatalf("locators_json 反序列化失败: %v", err)
		}
		var hasText bool
		for _, l := range locs {
			if l.Type == sourceloc.LocatorTypeText && l.PageNo >= 1 && len(l.LineBBoxes) > 0 {
				hasText = true
			}
		}
		if !hasText {
			t.Fatalf("父子模式子块应含 text 锚: %s", m.LocatorsJSON)
		}
		childsWithText++
	}
	if childsWithText == 0 {
		t.Fatalf("父子模式应产子块，实际 parents=%d children=%d", parents, childsWithText)
	}
}

// TestSplitDocParentChild_多父块子块页锚正确 多父块场景子块 locator 页锚落在
// 自身区间所在页（合成的 PageMap 单测覆盖两段游标定位路径）。
func TestSplitDocParentChild_多父块子块页锚正确(t *testing.T) {
	// 全文 3 页：每页 10 行 "pageN lineM lorem..."，每行约 40 字符
	var text string
	words := make([]sourceloc.PageWord, 0, 30)
	pages := make([]sourceloc.PageMap, 0, 3)
	pos := 0
	for page := 1; page <= 3; page++ {
		wStart := len(words)
		for line := 1; line <= 10; line++ {
			w := fmt.Sprintf("page%dline%d lorem ipsum dolor sit amet", page, line)
			words = append(words, sourceloc.PageWord{
				BBox:      sourceloc.BBox{0, float64(line * 12), 200, float64(line*12 + 10)},
				ByteStart: pos,
				ByteEnd:   pos + len(w),
			})
			text += w + "\n"
			pos += len(w) + 1
		}
		pages = append(pages, sourceloc.PageMap{PageNo: page, Words: words[wStart:]})
	}
	doc := reranker.Document{
		Text:       text,
		SourceMaps: &sourceloc.SourceMaps{Pages: pages},
		Metadata:   map[string]any{"doc_id": "doc-m"},
	}
	// 故意让第 2 页内容成为第 2 个父块：parentSize 取 ~1.4 页
	parents, children := SplitDocParentChild([]reranker.Document{doc},
		ChunkerConfig{EnableParentChild: true, ParentChunkSize: 560, ChunkSize: 120})
	if len(parents) < 2 {
		t.Fatalf("应产 ≥2 父块，实际 %d", len(parents))
	}
	if len(children) < len(parents) {
		t.Fatalf("子块数应 ≥ 父块数，实际 %d/%d", len(children), len(parents))
	}
	for i, cc := range children {
		if len(cc.SourceLocators) == 0 {
			t.Fatalf("子块 %d 无 locator", i)
		}
		// 子块页锚应全部落在自身文本所在页（跨界子块允许相邻页）
		hitPages := map[int]bool{}
		for _, l := range cc.SourceLocators {
			if l.Type == sourceloc.LocatorTypeText {
				hitPages[l.PageNo] = true
				if len(l.LineBBoxes) == 0 {
					t.Fatalf("子块 %d text 锚缺 bbox", i)
				}
			}
		}
		// 子块文本自证页号
		want := 0
		for p := 1; p <= 3; p++ {
			if strings.Contains(cc.Text, fmt.Sprintf("page%dline", p)) {
				want = p
			}
		}
		if want > 0 && !hitPages[want] {
			t.Fatalf("子块 %d 文本属第 %d 页，页锚却是 %v", i, want, hitPages)
		}
		for p := range hitPages {
			if p < want-1 || p > want+1 {
				t.Fatalf("子块 %d 页锚越界: %v", i, hitPages)
			}
		}
	}
}

// TestSplitDocParentChild_excel行列sheet锚 Excel 行块走父子路径时 sheet 锚
// 不丢（对齐非父子路径 SynthesizeSheetLocator 口径）。
func TestSplitDocParentChild_excel行列sheet锚(t *testing.T) {
	doc := reranker.Document{
		Text: "姓名: 张三, 部门: 研发",
		Metadata: map[string]any{
			"doc_id":      "doc-x",
			"source_type": "row",
			"sheet_name":  "Sheet1",
			"row_index":   3,
		},
	}
	parents, children := SplitDocParentChild([]reranker.Document{doc},
		KBConfig{Chunker: ChunkerConfig{EnableParentChild: true}}.Chunker)
	if len(parents) != 1 || len(children) != 1 {
		t.Fatalf("Excel 行块应一父一子，实际 %d/%d", len(parents), len(children))
	}
	var sheetOK bool
	for _, l := range children[0].SourceLocators {
		if l.Type == sourceloc.LocatorTypeSheet && l.Sheet == "Sheet1" && l.RowStart == 3 && l.RowEnd == 3 {
			sheetOK = true
		}
	}
	if !sheetOK {
		t.Fatalf("子块应含 sheet 锚，实际 %+v", children[0].SourceLocators)
	}
	if children[0].Metadata["_parent_index"].(int) != 0 {
		t.Fatalf("单父块场景 _parent_index 应为 0")
	}
}

// TestResolveVisionLLM_无配置软失败 默认模型未配置时返回 nil 不报错
// （captioner 禁用态，spec §6）。
func TestResolveVisionLLM_无配置软失败(t *testing.T) {
	m := resolveVisionLLM(nil)
	// 环境无默认模型配置时为 nil；有配置时非 nil 且可直接调用装配面
	if m == nil {
		t.Log("环境无默认模型配置，caption 禁用态（符合软失败语义）")
	}
}

// TestMarshalLocators 空/非空两态。
func TestMarshalLocators(t *testing.T) {
	if got := marshalLocators(nil); got != "" {
		t.Fatalf("空 locators 应空串，实际 %q", got)
	}
	got := marshalLocators([]sourceloc.SourceLocator{
		{Type: sourceloc.LocatorTypeParagraph, Paragraph: 3, Quote: "q"},
	})
	if got == "" {
		t.Fatal("非空 locators 应序列化")
	}
}
