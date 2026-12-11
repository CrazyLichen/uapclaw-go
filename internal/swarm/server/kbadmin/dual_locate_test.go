//go:build dualtest

package kbadmin

// dual_locate_test.go 真实文档父子分块定位验证（build tag dualtest 隔离，
// 对齐 parser/dual_dump_test.go 先例）：
// 历史下载的真实文件（/tmp/dual-test：POI bigdocx/bigxlsx、arXiv attention/big PDF）
// → parseStep 真链 → SplitDocParentChild → 断言每个子块 locator 非空且锚可回原位。
import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/sourceloc"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
)

func runDualParse(t *testing.T, path string, parentSize, childSize int) ([]childLocStat, int) {
	t.Helper()
	job := &ParseJob{
		TaskID: "dual-loc", DocID: "dual-doc", KBID: "dual-kb", KBType: "document",
		FilePath: path,
		Config:   KBConfig{Chunker: ChunkerConfig{EnableParentChild: true, ParentChunkSize: parentSize, ChunkSize: childSize}},
	}
	if err := parseStep(t.Context(), job, &pipelineEnv{}); err != nil {
		t.Fatalf("parseStep %s: %v", path, err)
	}
	// 镜像 chunkStep 路由：image 子 doc 不进父子切分（31.5l）
	var mainDocs, imageDocs []reranker.Document
	for _, d := range job.docs {
		if isImageSourceDoc(d) {
			imageDocs = append(imageDocs, d)
		} else {
			mainDocs = append(mainDocs, d)
		}
	}
	parents, children := SplitDocParentChild(mainDocs, job.Config.Chunker)
	children = append(children, SplitDocText(imageDocs, job.Config.Chunker)...)
	docText := ""
	for _, d := range mainDocs {
		docText = d.Text
		break
	}
	stats := make([]childLocStat, 0)
	for i := range children {
		text := children[i].Text
		if strings.TrimSpace(text) == "" {
			continue // 纯空白退化块（无词可锚）不参与统计
		}
		stats = append(stats, childLocStat{
			index: i, text: text, locs: children[i].SourceLocators, docText: docText,
		})
	}
	return stats, len(parents)
}

type childLocStat struct {
	index   int
	text    string
	locs    []sourceloc.SourceLocator
	docText string
}

func (s childLocStat) verify(t *testing.T, kind string) {
	t.Helper()
	if len(s.locs) == 0 {
		t.Fatalf("[%s] 子块 %d 无 locator（text 前 60 字：%q）", kind, s.index, truncStr(s.text, 60))
	}
	for _, l := range s.locs {
		switch l.Type {
		case sourceloc.LocatorTypeDocx:
			if l.Block < 1 {
				t.Fatalf("[%s] 子块 %d docx 块锚非法: %+v", kind, s.index, l)
			}
			if l.Mapping != "exact" {
				t.Fatalf("[%s] 子块 %d docx 锚 mapping 应为 exact: %+v", kind, s.index, l)
			}
			if l.Quote == "" || !strings.Contains(s.docText, l.Quote) {
				t.Fatalf("[%s] 子块 %d docx 锚 quote 不在全文中: %q", kind, s.index, truncStr(l.Quote, 60))
			}
		case sourceloc.LocatorTypeText:
			if l.PageNo < 1 || len(l.LineBBoxes) == 0 {
				t.Fatalf("[%s] 子块 %d text 锚缺页/bbox: %+v", kind, s.index, l)
			}
			for _, b := range l.LineBBoxes {
				if b[2] <= b[0] || b[3] <= b[1] || b[0] < 0 || b[1] < 0 {
					t.Fatalf("[%s] 子块 %d bbox 非法: %v", kind, s.index, b)
				}
			}
			if l.Quote != "" && !strings.Contains(s.docText, l.Quote) {
				t.Fatalf("[%s] 子块 %d text quote 不在全文中", kind, s.index)
			}
		case sourceloc.LocatorTypeSheet:
			if l.Sheet == "" || l.RowStart < 1 || l.RowEnd < l.RowStart {
				t.Fatalf("[%s] 子块 %d sheet 锚非法: %+v", kind, s.index, l)
			}
		case sourceloc.LocatorTypeImage:
			// 图片子块宿主锚（SynthesizeImageLocator：页锚或宿主图 bbox）
			if l.PageNo < 1 && len(l.LineBBoxes) == 0 {
				t.Fatalf("[%s] 子块 %d image 锚缺页/bbox: %+v", kind, s.index, l)
			}
		default:
			t.Fatalf("[%s] 子块 %d 意外 locator 类型 %s", kind, s.index, l.Type)
		}
	}
}

func truncStr(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func TestDualLocate_ParentChild真实文档(t *testing.T) {
	const dir = "/tmp/dual-test"
	cases := []struct {
		name         string
		file         string
		parentSize   int
		childSize    int
		expectAnchor string // docx | text | sheet
	}{
		// bigdocx.docx 为空文样本（31.5p 实证两侧皆空），不参与验证
		{"docx_真实富文imgtest", dir + "/imgtest.docx", 4096, 384, "docx"},
		{"docx_真实富文sample", dir + "/sample.docx", 4096, 384, "docx"},
		{"xlsx_POI真实表格", dir + "/bigxlsx.xlsx", 4096, 384, "sheet"},
		{"pdf_arXiv_attention", dir + "/attention.pdf", 4096, 384, "text"},
		{"pdf_GPT3大文档", dir + "/big.pdf", 4096, 384, "text"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stats, nParents := runDualParse(t, tc.file, tc.parentSize, tc.childSize)
			if len(stats) == 0 {
				t.Fatal("无子块")
			}
			t.Logf("parents=%d children(非空白)=%d", nParents, len(stats))
			anchorCount := 0
			for _, s := range stats {
				s.verify(t, tc.name)
				for _, l := range s.locs {
					if l.Type == tc.expectAnchor {
						anchorCount++
						break
					}
				}
			}
			if anchorCount == 0 {
				t.Fatalf("无任何子块携带 %s 锚", tc.expectAnchor)
			}
			// 抽样打印首块锚供人工核对（前端字段契约）
			s := stats[len(stats)/2]
			t.Logf("样本子块 %d locators_json=%s", s.index, marshalLocators(s.locs))
			fmt.Printf("[%s] anchor=%s 覆盖 %d/%d 子块\n", tc.name, tc.expectAnchor, anchorCount, len(stats))
		})
	}
}

// TestDualLocate_前端联动样本落盘 为前端真渲染测试产出真实 docx 定位样本
// （imgtest.docx 首个 docx 块锚子块的 locators_json → /tmp/dual-test/）。
func TestDualLocate_前端联动样本落盘(t *testing.T) {
	job := &ParseJob{
		TaskID: "dual-ui", DocID: "dual-ui", KBID: "dual-kb", KBType: "document",
		FilePath: "/tmp/dual-test/imgtest.docx",
		Config:   KBConfig{Chunker: ChunkerConfig{EnableParentChild: true, ParentChunkSize: 4096, ChunkSize: 384}},
	}
	if err := parseStep(t.Context(), job, &pipelineEnv{}); err != nil {
		t.Fatal(err)
	}
	var mainDocs []reranker.Document
	for _, d := range job.docs {
		if !isImageSourceDoc(d) {
			mainDocs = append(mainDocs, d)
		}
	}
	_, children := SplitDocParentChild(mainDocs, job.Config.Chunker)
	for _, c := range children {
		hasPara := false
		for _, l := range c.SourceLocators {
			if l.Type == sourceloc.LocatorTypeDocx {
				hasPara = true
			}
		}
		if hasPara && strings.TrimSpace(c.Text) != "" {
			payload := map[string]any{"locators": c.SourceLocators, "text": c.Text}
			b, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile("/tmp/dual-test/go_loc_imgtest.json", b, 0o644); err != nil {
				t.Fatal(err)
			}
			t.Logf("样本子块: %d 锚, text %d 字", len(c.SourceLocators), len(c.Text))
			return
		}
	}
	t.Fatal("无 paragraph 子块")
}
