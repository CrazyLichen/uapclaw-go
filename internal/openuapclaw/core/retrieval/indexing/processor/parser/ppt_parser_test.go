package parser

import (
	"archive/zip"
	"os"
	"path/filepath"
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

// TestPptParser_表格与图片占位 31.5h：graphicFrame→md 表、图片占位行（无
// 视觉模型时占位行移除；有 captioner 时 <image_caption> 标签内联）。
// 最小 OOXML zip 构造（31.5d 建立的手工 fixture 套路）。
func TestPptParser_表格与图片占位(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tbl.pptx")
	slide := `<?xml version="1.0"?>
<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"
       xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">
 <p:cSld><p:spTree>
  <p:sp><p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr>
   <p:txBody><a:p><a:r><a:t>季度汇总</a:t></a:r></a:p></p:txBody></p:sp>
  <p:graphicFrame><a:tbl>
   <a:tr><a:tc><a:txBody><a:p><a:r><a:t>项目</a:t></a:r></a:p></a:txBody></a:tc>
        <a:tc><a:txBody><a:p><a:r><a:t>金额</a:t></a:r></a:p></a:txBody></a:tc></a:tr>
   <a:tr><a:tc><a:txBody><a:p><a:r><a:t>差旅</a:t></a:r></a:p></a:txBody></a:tc>
        <a:tc><a:txBody><a:p><a:r><a:t>1,000</a:t></a:r></a:p></a:txBody></a:tc></a:tr>
  </a:tbl></p:graphicFrame>
  <p:pic><p:blipFill><a:blip r:embed="rId2"
    xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"/></p:blipFill></p:pic>
 </p:spTree></p:cSld></p:sld>`
	rels := `<?xml version="1.0"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
 <Relationship Id="rId2" Target="../media/chart1.png"/>
</Relationships>`
	zf, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	for _, e := range []struct{ name, body string }{
		{"ppt/slides/slide1.xml", slide},
		{"ppt/slides/_rels/slide1.xml.rels", rels},
	} {
		w, _ := zw.Create(e.name)
		_, _ = w.Write([]byte(e.body))
	}
	if iw, err := zw.Create("ppt/media/chart1.png"); err != nil {
		t.Fatal(err)
	} else if _, err := iw.Write([]byte("fake-png")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zf.Close(); err != nil {
		t.Fatal(err)
	}

	p, err := NewPptParser()
	if err != nil {
		t.Fatal(err)
	}
	docs, err := p.Parse(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	text := docs[0].Text
	// 表格转 md（表头 + 分隔行）
	if !strings.Contains(text, "| 项目 | 金额 |") || !strings.Contains(text, "| 差旅 | 1,000 |") {
		t.Fatalf("表格应转 md:\n%s", text)
	}
	// 无视觉模型：占位行清空（不残留占位符）
	if strings.Contains(text, "image_caption_slot") {
		t.Fatalf("无 captioner 时占位行应移除:\n%s", text)
	}
	// 图片归档仍发生（文件存在——归档布局=源文件同级 images/ 子目录，
	// captioner.go imageSubDir 纪律；非 CWD 相对路径）
	if _, err := os.Stat(filepath.Join(dir, "images", "tbl.pptx__slide_1__img_0.png")); err != nil {
		t.Fatalf("媒体应归档: %v", err)
	}
}
