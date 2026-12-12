package parser

// pdf_quality_test.go 31.5m 批 3：WeKnora pdf_parser.py 质量管线复刻测试。

import (
	"strings"
	"testing"

	"github.com/srijanmukherjee/gomupdf"

	"github.com/uapclaw/uapclaw-go/internal/common/sourceloc"
)

// span 便捷构造（gomupdf.Rect = X,Y,W,H）
func qspan(x, y, size float64, text string) gomupdf.Span {
	return gomupdf.Span{
		Text:     text,
		BBox:     gomupdf.Rect{X: x, Y: y, W: float64(len([]rune(text))) * size * 0.6, H: size},
		FontSize: size,
	}
}

// TestQualityHeadings_三档提升 字号 24/20/17 vs 中位 12 → 仅 24pt 提 H1
// （2026-12-12 对齐 WeKnora anydoc PDF 形态：H2/H3 不再提升——真实论文
// 实测 WK pdf 672 块仅 3 标题行、heading_tail=0，我们 64 标题行曾致切分
// 层误启+块尾标题切断）。H2/H3 提升分支偏差登记见 promoteHeadings。
func TestQualityHeadings_三档提升(t *testing.T) {
	spans := []gomupdf.Span{
		qspan(0, 0, 24, "第一章 总体说明"),
		qspan(0, 40, 20, "背景介绍与目标综述"),
		qspan(0, 80, 17, "小节标题甲乙丙丁"),
	}
	for i := 0; i < 6; i++ {
		spans = append(spans, qspan(0, float64(120+i*30), 12,
			strings.Repeat("正文段落内容，用于填充中位行高的普通文本行。", 2)))
	}
	lines := qualityLinesFromSpans(spans, 595)
	promoteHeadings(lines)
	got := ""
	for _, l := range lines {
		if l.heading > 0 {
			got += strings.Repeat("#", l.heading) + " " + l.text + "\n"
		}
	}
	for _, want := range []string{"# 第一章 总体说明"} {
		// 20/17pt 行不再提级（正文形态保留，对齐 anydoc PDF 口径）
		if !strings.Contains(got, want) {
			t.Fatalf("缺 %q；提级结果:\n%s", want, got)
		}
	}
}

// TestQualityHeadings_句末拒绝 句末标点结尾行即使大字号也不提级（:1179-1180）。
func TestQualityHeadings_句末拒绝(t *testing.T) {
	spans := []gomupdf.Span{
		qspan(0, 0, 24, "这是一个以句号结尾的超大字号陈述句。"),
		qspan(0, 60, 12, strings.Repeat("普通正文文本行用于提高中位数字号的基准。", 3)),
		qspan(0, 120, 12, strings.Repeat("第二段普通正文文本行同样用于基准填充内容。", 3)),
	}
	lines := qualityLinesFromSpans(spans, 595)
	promoteHeadings(lines)
	for _, l := range lines {
		if l.heading > 0 {
			t.Fatalf("句末标点行不应提级: %+v", l)
		}
	}
}

// TestQualityHeadings_噪音重置 >40% 行获级 → 全部重置（:1190-1193）。
func TestQualityHeadings_噪音重置(t *testing.T) {
	spans := []gomupdf.Span{
		qspan(0, 0, 24, "标题甲乙丙"),
		qspan(0, 40, 24, "标题丁戊己"),
		qspan(0, 80, 24, "标题庚辛壬"),
		qspan(0, 120, 12, "一行正文小字"),
	}
	lines := qualityLinesFromSpans(spans, 595)
	promoteHeadings(lines)
	for _, l := range lines {
		if l.heading != 0 {
			t.Fatal(">40% 行获级应全部重置")
		}
	}
}

// TestXyCut_双栏左右序 左右两栏 InsertText → 左栏行先于右栏行（XY-cut）。
func TestXyCut_双栏左右序(t *testing.T) {
	spans := []gomupdf.Span{
		// 左栏 3 行
		qspan(50, 100, 12, "左栏第一行内容甲"),
		qspan(50, 130, 12, "左栏第二行内容乙"),
		qspan(50, 160, 12, "左栏第三行内容丙"),
		// 右栏 3 行（x 间隔 > min_gap=12*2.5=30？列间隙取 60）
		qspan(330, 100, 12, "右栏第一行内容丁"),
		qspan(330, 130, 12, "右栏第二行内容戊"),
		qspan(330, 160, 12, "右栏第三行内容己"),
	}
	lines := qualityLinesFromSpans(spans, 595)
	if len(lines) != 6 {
		t.Fatalf("应 6 行，实际 %d", len(lines))
	}
	if !strings.Contains(lines[0].text, "左栏第一") || !strings.Contains(lines[3].text, "右栏第一") {
		t.Fatalf("应左栏行先于右栏行:\n%s", qlineDump(lines))
	}
}

// TestCleanup_arxiv页码 arXiv 行删 + 边缘页码带语境删（:329-343）。
func TestCleanup_arxiv页码(t *testing.T) {
	in := []string{
		"arXiv:2401.12345v1 [cs.CL]",
		"正文首行内容正常叙述这里不删除任何东西。",
		"1",
		"Page 2 of 10",
		"正文尾行同样正常叙述这里也不删除任何内容。",
	}
	got := stripNoisePageLines(in)
	for _, l := range got {
		if strings.Contains(l, "arXiv:") {
			t.Fatalf("arXiv 行应删:\n%s", strings.Join(got, "\n"))
		}
	}
	for _, l := range got {
		if l == "1" {
			t.Fatalf("边缘页码行应删:\n%s", strings.Join(got, "\n"))
		}
	}
}

// TestCleanup_图表碎屑 连续碎屑行（≥3 + Figure 语境 + 非数字表）→ 整段删。
func TestCleanup_图表碎屑(t *testing.T) {
	in := []string{
		"正文引入段落，说明实验设置与对比结果如下图表所示内容。",
		"0.0 0.2 0.4 0.6 0.8",
		"1e4 2e4 3e4 4e4",
		"10 20 30 40 50",
		"Figure 1: training error (%) 曲线对比",
		"结论段落正文行，长度足够不会被当作图注内部的短行剔除。",
	}
	got := stripNoisePageLines(in)
	for _, l := range got {
		if strings.Contains(l, "0.2 0.4") || strings.Contains(l, "2e4") {
			t.Fatalf("图表碎屑应删:\n%s", strings.Join(got, "\n"))
		}
	}
	if !strings.Contains(got[len(got)-1], "结论段落") {
		t.Fatalf("正文应保留:\n%s", strings.Join(got, "\n"))
	}
}

// TestCleanup_软连字符 软连字符/U+FFFE 清洗与接合（_sanitize_pdf_text）。
func TestCleanup_软连字符(t *testing.T) {
	in := []string{"semi\u00adauto\ufffefematic"}
	got := sanitizePageLines(in)
	if got[0] != "semiautofematic" {
		t.Fatalf("软连字符应接合/清除: %q", got[0])
	}
}

// TestReorderWords 词重排与 offset 重算（保词文本 ⊆ 页文本不变式）。
func TestReorderWords(t *testing.T) {
	lines := []qline{
		{text: "第一行甲乙", x0: 0, x1: 120, y0: 0, y1: 14},
		{text: "第二行丙丁", x0: 0, x1: 120, y0: 20, y1: 34},
	}
	words := []sourceloc.PageWord{
		{Text: "第二行丙丁", BBox: sourceloc.BBox{0, 20, 120, 34}},
		{Text: "第一行甲乙", BBox: sourceloc.BBox{0, 0, 120, 14}},
	}
	got := reorderWords(append([]sourceloc.PageWord{}, words...), lines)
	if len(got) != 2 || got[0].Text != "第一行甲乙" {
		t.Fatalf("词应随行序重排: %+v", got)
	}
	got = recomputeWordOffsets(got, "第一行甲乙\n第二行丙丁")
	if got[0].ByteStart != 0 || got[1].ByteStart != len("第一行甲乙")+1 {
		t.Fatalf("offset 重算不符: %+v", got)
	}
}

// qlineDump 行调试串
func qlineDump(lines []qline) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.text + "\n")
	}
	return b.String()
}
