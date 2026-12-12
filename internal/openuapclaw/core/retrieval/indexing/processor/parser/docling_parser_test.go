package parser

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLegacyParserParse_doc 解析真实 .doc fixture（soffice 生成 OLE 复合文档）
// → docling ParseDOC → markdown 含标题/正文/表格。
func TestLegacyParserParse_doc(t *testing.T) {
	p, err := NewLegacyParser()
	if err != nil {
		t.Fatalf("NewLegacyParser: %v", err)
	}
	docs, err := p.Parse(context.Background(), filepath.Join("testdata", "sample.doc"))
	if err != nil {
		t.Fatalf("Parse err = %v, want nil", err)
	}
	if len(docs) != 1 {
		t.Fatalf("len(docs) = %d, want 1", len(docs))
	}
	d := docs[0]
	if !strings.Contains(d.Text, "## 简介") {
		t.Errorf("doc text 缺标题：%.100q", d.Text)
	}
	if !strings.Contains(d.Text, "| alpha | 1 |") {
		t.Errorf("doc text 缺表格行：%.200q", d.Text)
	}
	if d.Metadata["origin_ext"] != ".doc" {
		t.Errorf("metadata origin_ext = %v, want .doc", d.Metadata["origin_ext"])
	}
}

// TestLegacyParserParse_xls 解析真实 .xls fixture（xlwt 生成 BIFF8）
// → docling ParseXLS → 每 sheet 产出 "## {sheet}" 标题 + GFM 表。
func TestLegacyParserParse_xls(t *testing.T) {
	p, err := NewLegacyParser()
	if err != nil {
		t.Fatalf("NewLegacyParser: %v", err)
	}
	docs, err := p.Parse(context.Background(), filepath.Join("testdata", "sample.xls"))
	if err != nil {
		t.Fatalf("Parse err = %v, want nil", err)
	}
	if len(docs) != 1 {
		t.Fatalf("len(docs) = %d, want 1", len(docs))
	}
	d := docs[0]
	if !strings.Contains(d.Text, "## 设备清单") {
		t.Errorf("xls text 缺 sheet 标题：%.100q", d.Text)
	}
	if !strings.Contains(d.Text, "| alpha | 1 |") {
		t.Errorf("xls text 缺表格行：%.200q", d.Text)
	}
	if d.Metadata["origin_ext"] != ".xls" {
		t.Errorf("metadata origin_ext = %v, want .xls", d.Metadata["origin_ext"])
	}
}

// TestLegacyParserParse_不存在文件 错误上抛（不走空切片软失败）。
func TestLegacyParserParse_不存在文件(t *testing.T) {
	p, err := NewLegacyParser()
	if err != nil {
		t.Fatalf("NewLegacyParser: %v", err)
	}
	docs, err := p.Parse(context.Background(), filepath.Join("testdata", "不存在.doc"))
	if err == nil {
		t.Fatalf("err = nil, want error")
	}
	if docs != nil {
		t.Errorf("docs = %v, want nil", docs)
	}
}

// TestLegacyParserParse_损坏文件 非 OLE/BIFF8 字节 → docling 报错上抛。
func TestLegacyParserParse_损坏文件(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.doc")
	if err := os.WriteFile(path, []byte("这不是 OLE 复合文档"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	p, err := NewLegacyParser()
	if err != nil {
		t.Fatalf("NewLegacyParser: %v", err)
	}
	if _, err := p.Parse(context.Background(), path); err == nil {
		t.Fatalf("err = nil, want error")
	}
}

// TestLegacyParserParseContent_doc 入口级覆盖：ParseContent 直接产出 markdown 文本。
func TestLegacyParserParseContent_doc(t *testing.T) {
	p, err := NewLegacyParser()
	if err != nil {
		t.Fatalf("NewLegacyParser: %v", err)
	}
	content, err := p.ParseContent(context.Background(), filepath.Join("testdata", "sample.doc"), nil)
	if err != nil {
		t.Fatalf("ParseContent err = %v, want nil", err)
	}
	if content == "" || !strings.Contains(content, "KB 测试文档") {
		t.Errorf("content 空或缺正文：%.100q", content)
	}
}

// TestLegacyParserRegistry_init 验证 init 已注册 .doc/.xls 及大小写变体。
func TestLegacyParserRegistry_init(t *testing.T) {
	// registry 键小写归一（RegisterParser ToLower），路由侧 AutoFileParser
	// 同样先归一再查表——只需覆盖小写键（对齐 word_parser 注册风格）
	for _, ext := range []string{".doc", ".xls"} {
		factory, ok := getParserFactory(ext)
		if !ok {
			t.Fatalf("扩展名 %s 未注册", ext)
		}
		if _, ok := factory().(*LegacyParser); !ok {
			t.Errorf("扩展名 %s 工厂产物类型 = %T, want *LegacyParser", ext, factory())
		}
	}
}

// TestLegacyHeadingLevel 编号/罗马数字/法律关键词/全大写/Title Case 五类信号
// 与反例（表格行/冒号字段行/句读结尾/列表行/纯虚词行）。
func TestLegacyHeadingLevel(t *testing.T) {
	cases := []struct {
		line string
		lvl  int
		ok   bool
	}{
		{"1. Scope of Agreement", 2, true},
		{"3.2 Buy Back Provisions", 3, true},
		{"12) Nominations", 2, true},
		{"IV. Delivery Terms", 2, true},
		{"Section 4.1 Payment", 2, true},
		{"Article VII Termination", 2, true},
		{"DRAFT", 2, true},
		{"Nominating and Scheduling Service", 2, true},
		{"Take and Delivery Obligations", 2, true},
		{"Buyer: Lakeland Electric", 0, false}, // 冒号字段行
		{"This is a sentence.", 0, false},      // 句读结尾
		{"| cell | table |", 0, false},         // 表格行
		{"- list item", 0, false},              // 列表行
		{"already ## heading", 0, false},       // 既有标题
		{"and of the", 0, false},               // 纯虚词 Title Case 排除
		{"a very long line that just runs on and on without any heading signal at all here so it should be rejected by the length gate for sure", 0, false}, // >80 rune
	}
	for _, c := range cases {
		lvl, ok := legacyHeadingLevel(c.line)
		if ok != c.ok || (ok && lvl != c.lvl) {
			t.Errorf("legacyHeadingLevel(%q) = (%d,%v), want (%d,%v)", c.line, lvl, ok, c.lvl, c.ok)
		}
	}
}

// TestPromoteLegacyHeadings 整体提升：标题行加 #，其余原样保留。
func TestPromoteLegacyHeadings(t *testing.T) {
	in := "DRAFT\n\nProposal\n\nBuyer: Lakeland Electric\n\n1. Scope of Agreement\n\n| a | b |\n"
	out := promoteLegacyHeadings(in)
	if !strings.Contains(out, "## DRAFT") {
		t.Errorf("缺提升标题: %q", out)
	}
	if !strings.Contains(out, "## 1. Scope of Agreement") {
		t.Errorf("缺编号提升: %q", out)
	}
	if !strings.Contains(out, "\nBuyer: Lakeland Electric\n") {
		t.Errorf("字段行不应被改: %q", out)
	}
	if !strings.Contains(out, "| a | b |") {
		t.Errorf("表格行不应被改: %q", out)
	}
}
