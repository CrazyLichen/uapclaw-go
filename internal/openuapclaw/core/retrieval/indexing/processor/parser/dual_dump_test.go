//go:build dualtest

package parser

// dual_dump_test.go 双引擎对拍（31.5p 临时驱动，build tag dualtest 隔离）：
// 真实文件（arXiv 论文/POI docx/xlsx/真实网页）→ 我们 parser 文本落盘。
import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func dumpDual(t *testing.T, ext, path, out string) {
	t.Helper()
	factory, ok := getParserFactory(ext)
	if !ok {
		t.Fatalf("%s 未注册", ext)
	}
	docs, err := factory().Parse(context.Background(), path)
	if err != nil {
		t.Fatalf("%s parse: %v", ext, err)
	}
	var b []byte
	for _, d := range docs {
		b = append(b, []byte(fmt.Sprintf("--- doc: %s src=%v ---\n", d.ID, d.Metadata["source_type"]))...)
		b = append(b, []byte(d.Text+"\n")...)
	}
	if err := os.WriteFile(out, b, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s -> %s (%d bytes)", ext, out, len(b))
}

func TestDualDump(t *testing.T) {
	in := "/tmp/dual-test"
	jobs := []struct{ ext, file, out string }{
		{".pdf", "attention.pdf", "go_pdf_attention.txt"},
		{".docx", "sample.docx", "go_docx_sample.txt"},
		{".xlsx", "sample.xlsx", "go_xlsx_sample.txt"},
		{".html", "apache.html", "go_html_apache.txt"},
		{".html", "mozilla.html", "go_html_mozilla.txt"},
	}
	for _, j := range jobs {
		dumpDual(t, j.ext, filepath.Join(in, j.file), filepath.Join(in, j.out))
	}
}
