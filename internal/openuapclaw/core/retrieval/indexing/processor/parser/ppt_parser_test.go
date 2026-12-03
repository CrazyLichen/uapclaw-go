package parser

import (
	"strings"
	"testing"
)

// TestPptParser_fixture 真实 fixture_pptx.pptx（手工构造最小合法 OOXML）：
// 标题占位符 → # 标记、正文段落保留、lvl 缩进 → 列表、幻灯片空行分块。
func TestPptParser_fixture(t *testing.T) {
	p, err := NewPptParser()
	if err != nil {
		t.Fatal(err)
	}
	docs, err := p.Parse(t.Context(),
		"testdata/fixture_pptx.pptx")
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 {
		t.Fatalf("应产出 1 个文档, got %d", len(docs))
	}
	text := docs[0].Text
	for _, want := range []string{
		"# 采集器部署指南",
		"前置依赖检查",
		"  - 操作系统版本核对", // lvl=1 缩进列表
		"# 故障排查手册",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("产物缺 %q:\n%s", want, text)
		}
	}
	if !docs[0].SourceMaps.CharRange {
		t.Fatal("应携带 char_range sidecar")
	}
	// 幻灯片间空行分隔（heading 感知切块依赖标题行首）
	if !strings.Contains(text, "\n\n# 故障排查手册") {
		t.Fatalf("幻灯片间应空行分隔:\n%s", text)
	}
}
