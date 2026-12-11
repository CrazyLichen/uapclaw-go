package parser

import (
	"archive/zip"
	"bytes"
	"fmt"
	"image"
	"image/png"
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

// TestPptParser_表格与图片占位 31.5h：graphicFrame→md 表（2026-12-12 对齐
// python-pptx/Office 真实嵌套：a:tbl 在 graphic>graphicData 三层之下）、图片占位行（无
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
  <p:graphicFrame><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/table"><a:tbl>
   <a:tr><a:tc><a:txBody><a:p><a:r><a:t>项目</a:t></a:r></a:p></a:txBody></a:tc>
        <a:tc><a:txBody><a:p><a:r><a:t>金额</a:t></a:r></a:p></a:txBody></a:tc></a:tr>
   <a:tr><a:tc><a:txBody><a:p><a:r><a:t>差旅</a:t></a:r></a:p></a:txBody></a:tc>
        <a:tc><a:txBody><a:p><a:r><a:t>1,000</a:t></a:r></a:p></a:txBody></a:tc></a:tr>
  </a:tbl></a:graphicData></a:graphic></p:graphicFrame>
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

// makeTestPNG 生成 w×h 的真实 PNG 字节（装饰图过滤按真实像素头判定）
func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestPptParser_装饰图过滤 2026-12-10：WeKnora EMBED_* 启发式对齐——
// ①小面积图标（面积比 <0.01）丢弃；②跨页复用媒体（≥ceil(0.5×页数) 页）
// 视为背景/logo 丢弃；③唯一内容图（像素 ≥80 且面积充足）保留归档。
func TestPptParser_装饰图过滤(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "deco.pptx")
	pngContent := makeTestPNG(t, 200, 200)
	pngBg := makeTestPNG(t, 100, 100)
	slideTpl := `<?xml version="1.0"?>
<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"
       xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"
       xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
 <p:cSld><p:spTree>
  <p:sp><p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr>
   <p:txBody><a:p><a:r><a:t>%s</a:t></a:r></a:p></p:txBody></p:sp>
  %s
 </p:spTree></p:cSld></p:sld>`
	picTpl := `<p:pic><p:blipFill><a:blip r:embed="%s"/></p:blipFill>` +
		`<p:spPr><a:xfrm><a:ext cx="%d" cy="%d"/></a:xfrm></p:spPr></p:pic>`
	// slide1：标题 + 小图标（0.5in² EMU → 面积比 0.005 < 0.01）+ 背景（跨页复用）
	slide1 := fmt.Sprintf(slideTpl, "封面",
		fmt.Sprintf(picTpl, "rId1", 304800, 304800)+fmt.Sprintf(picTpl, "rId2", 4572000, 3429000))
	// slide2：标题 + 背景（复用，hash 相同→被封禁）+ 唯一内容图（200×200px，面积比 0.28）
	slide2 := fmt.Sprintf(slideTpl, "结论",
		fmt.Sprintf(picTpl, "rId2", 4572000, 3429000)+fmt.Sprintf(picTpl, "rId3", 4572000, 3429000))
	rels1 := `<?xml version="1.0"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
 <Relationship Id="rId1" Target="../media/icon.png"/>
 <Relationship Id="rId2" Target="../media/bg.png"/>
</Relationships>`
	rels2 := `<?xml version="1.0"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
 <Relationship Id="rId2" Target="../media/bg.png"/>
 <Relationship Id="rId3" Target="../media/chart.png"/>
</Relationships>`
	pres := `<?xml version="1.0"?>
<p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main">
 <p:sldSz cx="9144000" cy="6858000"/>
</p:presentation>`
	zf, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	entries := []struct {
		name string
		body []byte
	}{
		{"ppt/presentation.xml", []byte(pres)},
		{"ppt/slides/slide1.xml", []byte(slide1)},
		{"ppt/slides/slide2.xml", []byte(slide2)},
		{"ppt/slides/_rels/slide1.xml.rels", []byte(rels1)},
		{"ppt/slides/_rels/slide2.xml.rels", []byte(rels2)},
		{"ppt/media/icon.png", makeTestPNG(t, 32, 32)},
		{"ppt/media/bg.png", pngBg},
		{"ppt/media/chart.png", pngContent},
	}
	for _, e := range entries {
		w, _ := zw.Create(e.name)
		_, _ = w.Write(e.body)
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
	if len(docs) != 1 {
		t.Fatalf("无 captioner 时应只剩主文档, got %d", len(docs))
	}
	// images/ 目录：仅内容图归档（图标被面积闸丢弃、背景被复用闸丢弃）
	imgDir := filepath.Join(dir, "images")
	files, _ := os.ReadDir(imgDir)
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, f.Name())
	}
	if len(names) != 1 || !strings.HasPrefix(names[0], "deco.pptx__slide_2") {
		t.Fatalf("仅内容图应归档, got %v", names)
	}
}

// TestSelectPptImages_阈值边界 selectPptImages 纯函数单测：像素/面积/复用/
// 同页同图/上限逐闸验证（WeKnora _select_embedded_images 对齐）。
func TestSelectPptImages_阈值边界(t *testing.T) {
	mk := func(slide int, hash string, pixelW, pixelH int, area float64) picPlacement {
		return picPlacement{slideN: slide, hash: hash, pixelW: pixelW, pixelH: pixelH, areaRatio: area}
	}
	// 像素不足（任一维 <80）
	got := selectPptImages([]picPlacement{mk(1, "a", 100, 79, 0.5)}, 1)
	if len(got) != 0 {
		t.Fatalf("像素 79 高应丢弃, got %v", got)
	}
	// 面积比不足
	got = selectPptImages([]picPlacement{mk(1, "a", 200, 200, 0.009)}, 1)
	if len(got) != 0 {
		t.Fatalf("面积比 0.009 应丢弃, got %v", got)
	}
	// 信息缺失（0 值）不误杀
	got = selectPptImages([]picPlacement{mk(1, "a", 0, 0, 0)}, 1)
	if len(got) != 1 {
		t.Fatalf("信息缺失应保留, got %v", got)
	}
	// 跨页复用：2 页文档出现在 2 页（ceil(0.5×2)=2）→ 封禁
	got = selectPptImages([]picPlacement{mk(1, "bg", 200, 200, 0.5), mk(2, "bg", 200, 200, 0.5)}, 2)
	if len(got) != 0 {
		t.Fatalf("跨页复用应封禁, got %v", got)
	}
	// 未达复用阈值：5 页文档中出现 2 页（阈值 ceil(0.5×5)=3）→ 保留
	got = selectPptImages([]picPlacement{mk(1, "bg", 200, 200, 0.5), mk(2, "bg", 200, 200, 0.5)}, 5)
	if len(got) != 2 {
		t.Fatalf("5 页中出现 2 页不足阈值 3 应保留, got %v", got)
	}
	// 同页同图去重 + 数量上限
	many := make([]picPlacement, 0, pptEmbedMaxImages+2)
	for i := 0; i < pptEmbedMaxImages+1; i++ {
		many = append(many, mk(1, fmt.Sprintf("h%d", i), 200, 200, 0.5))
	}
	many = append(many, mk(1, "h0", 200, 200, 0.5)) // 同页同 hash 重复
	got = selectPptImages(many, 1)
	if len(got) != pptEmbedMaxImages {
		t.Fatalf("应受上限 %d 截断, got %d", pptEmbedMaxImages, len(got))
	}
}
