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
