package parser

// csv_markdown_parser_test.go 31.5m 批 1：WeKnora csv_converter.py 一比一复刻。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeCsv 写 CSV 文件（utf-8，无 BOM）。
func writeCsv(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestCsvMarkdown_基本转换 表头 + 分隔 + 数据行（对齐 csv_converter.py convert）。
func TestCsvMarkdown_基本转换(t *testing.T) {
	p, err := NewCsvMarkdownParser()
	if err != nil {
		t.Fatal(err)
	}
	path := writeCsv(t, "a.csv", "名称,数量,备注\n差旅,1000,报销\n礼品,200")
	docs, err := p.Parse(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 {
		t.Fatalf("应产出 1 个 md 表格 Document，实际 %d", len(docs))
	}
	want := "| 名称 | 数量 | 备注 |\n| --- | --- | --- |\n| 差旅 | 1000 | 报销 |\n| 礼品 | 200 |  |"
	if docs[0].Text != want {
		t.Fatalf("md 表不符:\ngot:  %q\nwant: %q", docs[0].Text, want)
	}
}

// TestCsvMarkdown_转义 `\` 与 `|` 与换行（_escape_cell 三规则）。
func TestCsvMarkdown_转义(t *testing.T) {
	p, _ := NewCsvMarkdownParser()
	path := writeCsv(t, "b.csv", "a|b,c\\d\nx,y\n")
	docs, err := p.Parse(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(docs[0].Text, `a\|b`) || !strings.Contains(docs[0].Text, `c\\d`) {
		t.Fatalf("转义不符:\n%s", docs[0].Text)
	}
}

// TestCsvMarkdown_换行br 单元格内换行 → <br />（_escape_cell 规则三）。
func TestCsvMarkdown_换行br(t *testing.T) {
	p, _ := NewCsvMarkdownParser()
	path := writeCsv(t, "c.csv", "k,v\n\"多行\n内容\",1")
	docs, err := p.Parse(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(docs[0].Text, "多行<br />内容") {
		t.Fatalf("换行应转 <br />:\n%s", docs[0].Text)
	}
}

// TestCsvMarkdown_空文件 空输入 → 空 md Document（对齐 markdown=""）。
func TestCsvMarkdown_空文件(t *testing.T) {
	p, _ := NewCsvMarkdownParser()
	path := writeCsv(t, "d.csv", "")
	docs, err := p.Parse(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 || docs[0].Text != "" {
		t.Fatalf("空文件应产空 md Document: %+v", docs)
	}
}

// TestCsvMarkdown_注册 .csv 归属新 parser（first-wins 抢在 ExcelParser 之前）；
// .tsv 维持 ExcelParser 行/列模型（WeKnora 无 tsv 口径）。
func TestCsvMarkdown_注册(t *testing.T) {
	factory, ok := getParserFactory(".csv")
	if !ok {
		t.Fatal(".csv 应已注册")
	}
	if _, ok := factory().(*CsvMarkdownParser); !ok {
		t.Fatal(".csv 应路由到 CsvMarkdownParser")
	}
	factory2, ok2 := getParserFactory(".tsv")
	if !ok2 {
		t.Fatal(".tsv 应已注册")
	}
	if _, ok := factory2().(*ExcelParser); !ok {
		t.Fatal(".tsv 应维持 ExcelParser 行/列模型")
	}
}
