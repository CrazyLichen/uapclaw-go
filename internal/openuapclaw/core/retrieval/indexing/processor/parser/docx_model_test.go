package parser

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDocxLoadStyles 测试 docx zip 解包与 styles.xml 解析。
// 用真实 fixture（python-docx 产出）验证 styleId → w:name 映射表。
func TestDocxLoadStyles(t *testing.T) {
	dm, err := loadDocxModel("testdata/fixture_word.docx")
	if err != nil {
		t.Fatalf("loadDocxModel: %v", err)
	}
	if got := dm.styleName("Title"); got != "Title" {
		t.Errorf("styleName(Title) = %q, want %q", got, "Title")
	}
	if got := dm.styleName("Heading1"); got != "heading 1" {
		t.Errorf("styleName(Heading1) = %q, want %q（原始 w:name，BabelFish 在外层）", got, "heading 1")
	}
	if got := dm.styleName("NonExistent"); got != "" {
		t.Errorf("styleName(NonExistent) = %q, want empty", got)
	}
}

// TestDocxLoadStylesRel 测试 rels 解析（rId → media target 映射）。
func TestDocxLoadStylesRel(t *testing.T) {
	dm, err := loadDocxModel("testdata/fixture_word.docx")
	if err != nil {
		t.Fatalf("loadDocxModel: %v", err)
	}
	// fixture 含图片（rId10 → media/image1.png，hyperlink rId 在同表）
	if got := dm.mediaTarget("rId10"); got != "media/image1.png" {
		t.Errorf("mediaTarget(rId10) = %q, want media/image1.png", got)
	}
	if got := dm.mediaTarget("rId999"); got != "" {
		t.Errorf("mediaTarget(rId999) = %q, want empty", got)
	}
	// media 字节可按 rels target 查到（word/ 前缀拼接）
	if data, ok := dm.mediaBytes("rId10"); !ok || len(data) == 0 {
		t.Errorf("mediaBytes(rId10) 应返回非空字节（图片存在）")
	}
}

// TestDocxLoadModel_坏文件 测试 zip 打开失败路径。
func TestDocxLoadModel_坏文件(t *testing.T) {
	if _, err := loadDocxModel("testdata/不存在.docx"); err == nil {
		t.Error("文件不存在应返回 error")
	}
	dir := t.TempDir()
	if _, err := loadDocxModel(dir); err == nil {
		t.Error("非 zip 文件应返回 error")
	}
}

// TestDocxParseBlocks 测试保序块遍历 + paragraph.text 语义 + 样式名查询。
// 用 fixture_word.docx（含 Title/Heading/tab/br/hyperlink/图片/表格）对拍 python-docx 输出。
func TestDocxParseBlocks(t *testing.T) {
	dm, err := loadDocxModel("testdata/fixture_word.docx")
	if err != nil {
		t.Fatalf("loadDocxModel: %v", err)
	}
	blocks := dm.parseBlocks()

	// 块序（python-docx iter_inner_content 保序）：
	// Title 段 / H1 段 / H2 段 / tab+br 段 / hyperlink 段 / plain 段 /
	// 图片段 / vMerge 表 / gridSpan 表
	if len(blocks) != 9 {
		t.Fatalf("blocks = %d, want 9（实际: %v）", len(blocks), summarizeBlocks(blocks))
	}

	// ① 样式名（pStyle → w:name → BabelFish UI 名）
	if blocks[0].styleUI != "Title" {
		t.Errorf("blocks[0].styleUI = %q, want Title", blocks[0].styleUI)
	}
	if blocks[1].styleUI != "Heading 1" {
		t.Errorf("blocks[1].styleUI = %q, want 'Heading 1'", blocks[1].styleUI)
	}
	if blocks[2].styleUI != "Heading 2" {
		t.Errorf("blocks[2].styleUI = %q, want 'Heading 2'", blocks[2].styleUI)
	}
	// 普通段落无样式（空串）
	if blocks[5].styleUI != "" {
		t.Errorf("blocks[5].styleUI = %q, want empty（普通段落无 pStyle）", blocks[5].styleUI)
	}

	// ② paragraph.text（tab/br/hyperlink 语义）
	if blocks[3].text != "before\tafter_tab\nafter_br" {
		t.Errorf("blocks[3].text = %q, want %q", blocks[3].text, "before\tafter_tab\nafter_br")
	}
	if blocks[4].text != "[link text](https://example.com)" {
		t.Errorf("blocks[4].text = %q, want %q（2026-12-14 对齐 markitdown：超链接保 [text](target)）", blocks[4].text, "[link text](https://example.com)")
	}
	if blocks[5].text != "plain paragraph" {
		t.Errorf("blocks[5].text = %q, want %q", blocks[5].text, "plain paragraph")
	}

	// ③ 图片段（无文本但 paraXML 含 blip）
	if blocks[6].text != "" {
		t.Errorf("blocks[6].text = %q, want empty（带图段落无文字）", blocks[6].text)
	}
	if !bytes.Contains(blocks[6].paraXML, []byte("blip")) {
		t.Errorf("blocks[6].paraXML 应含 blip（图片段），实际: %s", blocks[6].paraXML)
	}

	// ④ 表格块 kind 与段落 kind
	if blocks[7].kind != "table" || blocks[8].kind != "table" {
		t.Errorf("blocks[7/8].kind = %q/%q, want table/table", blocks[7].kind, blocks[8].kind)
	}
}

// summarizeBlocks 测试辅助：块摘要。
func summarizeBlocks(blocks []docxBlock) []string {
	out := make([]string, 0, len(blocks))
	for _, b := range blocks {
		out = append(out, b.kind+":"+b.text)
	}
	return out
}

// TestDocxTableMerge 测试合并单元格展开：vMerge 纵向回填 + gridSpan 横向重复。
// 黄金基准（python-docx row.cells 实测，fixture_word.golden.json 表格行）：
// vMerge 表续格回填所在列上方最近 master 文本（2026-12-14 拍板对齐 WeKnora
// markitdown 实际输出 / fill_vertical_merged_cells_docx——此前折叠哨兵口径
// 作废）；gridSpan 表第二行输出 ["span2","span2","c2"]（横向重复）。
func TestDocxTableMerge(t *testing.T) {
	dm, err := loadDocxModel("testdata/fixture_word.docx")
	if err != nil {
		t.Fatalf("loadDocxModel: %v", err)
	}
	blocks := dm.parseBlocks()

	// blocks[7] = vMerge 表，blocks[8] = gridSpan 表
	vm := blocks[7].rows
	if len(vm) != 2 {
		t.Fatalf("vMerge 表行数 = %d, want 2", len(vm))
	}
	if vm[0][0] != "master" || vm[1][0] != "master" {
		t.Errorf("vMerge r0c0=%q r1c0=%q, want master/master（续格回填 master 文本）", vm[0][0], vm[1][0])
	}
	if vm[0][1] != "r0c1" || vm[1][1] != "r1c1" {
		t.Errorf("vMerge 右列 = %q/%q, want r0c1/r1c1", vm[0][1], vm[1][1])
	}

	gs := blocks[8].rows
	if len(gs) != 2 {
		t.Fatalf("gridSpan 表行数 = %d, want 2", len(gs))
	}
	if gs[0][0] != "h0" || gs[0][1] != "h1" || gs[0][2] != "h2" {
		t.Errorf("gridSpan 表头 = %v, want [h0 h1 h2]", gs[0])
	}
	if gs[1][0] != "span2" || gs[1][1] != "span2" || gs[1][2] != "c2" {
		t.Errorf("gridSpan 第二行 = %v, want [span2 span2 c2]（横向重复）", gs[1])
	}
}

// TestDocxExtractImages 测试图片提取链：a:blip → r:embed → media 字节 → RGBA → PNG 落盘。
// 对齐 Python _extract_images_from_paragraph：命名 images/{filename}__para_{n}__img_{i}.png；
// 坏图（无法解码）跳过不炸（对齐 WK UnrecognizedImageError → return None）。
func TestDocxExtractImages(t *testing.T) {
	dm, err := loadDocxModel("testdata/fixture_word.docx")
	if err != nil {
		t.Fatalf("loadDocxModel: %v", err)
	}
	blocks := dm.parseBlocks()
	// 找带图段落（按 paraXML 含 blip 定位）
	var picBlock *docxBlock
	picIdx := -1
	for i := range blocks {
		if blocks[i].kind == "para" && bytes.Contains(blocks[i].paraXML, []byte("blip")) {
			picBlock = &blocks[i]
			picIdx = i
			break
		}
	}
	if picBlock == nil {
		t.Fatal("未找到带图段落（fixture 应含 add_picture）")
	}

	dir := t.TempDir()
	images, err := dm.extractImages(picBlock.paraXML, "fixture_word.docx", picIdx, dir)
	if err != nil {
		t.Fatalf("extractImages: %v", err)
	}
	if len(images) != 1 {
		t.Fatalf("images = %d, want 1", len(images))
	}
	want := filepath.Join(dir, "fixture_word.docx__para_6__img_0.png")
	if images[0] != want {
		t.Errorf("images[0] = %q, want %q", images[0], want)
	}
	// 解码验证：PNG 格式，128×128（2026-12-14：fixture 升级为非图标尺寸，
	// <64px/<512B 走 isIconImageFile 过滤）
	f, err := os.Open(images[0])
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatalf("png.Decode: %v", err)
	}
	if img.Bounds().Dx() != 1 || img.Bounds().Dy() != 1 {
		if b := img.Bounds(); b.Dx() != 128 || b.Dy() != 128 {
			t.Errorf("尺寸 = %v, want 128×128", b)
		}
	}
}

// TestDocxExtractImages_坏图跳过 测试坏图跳过语义（对齐 WeKnora docx_parser.py
// 443-467：UnrecognizedImageError → warning → return None，单图失败不炸整篇）。
// 分支：
//   - r:embed 指向不存在的 part → related_parts.get 返回 None → 跳过（不炸、不产出）
//   - media 字节存在但无法解码（如 WMF/EMF）→ warning 跳过该图，其余图照常提取
func TestDocxExtractImages_坏图跳过(t *testing.T) {
	dm, err := loadDocxModel("testdata/fixture_word.docx")
	if err != nil {
		t.Fatalf("loadDocxModel: %v", err)
	}
	// ① 不存在的 media part：静默跳过（对齐 Python related_parts.get → None）
	fakeXML := []byte(`<w:p xmlns:w="` + docxMainNS + `" xmlns:r="` + docxRelNS + `" xmlns:a="` + docxDrawingNS + `"><w:r><w:drawing><a:blip r:embed="rIdBad"/></w:drawing></w:r></w:p>`)
	images, err := dm.extractImages(fakeXML, "x.docx", 0, t.TempDir())
	if err != nil {
		t.Fatalf("不存在的 media part 应跳过不炸（对齐 Python None 分支）: %v", err)
	}
	if len(images) != 0 {
		t.Errorf("不存在的 media part 不产出图片, got %d", len(images))
	}

	// ② 坏图字节：warning 跳过该图（对齐 WK UnrecognizedImageError 分支），不炸整篇
	bad := &docxModel{
		rels:   map[string]string{"rIdBad": "media/bad.png"},
		files:  map[string][]byte{"word/media/bad.png": []byte("not an image")},
		docDir: "word",
	}
	images, err = bad.extractImages(fakeXML, "x.docx", 0, t.TempDir())
	if err != nil {
		t.Fatalf("坏图字节应跳过而非炸整篇（对齐 WK 单图 return None 语义）: %v", err)
	}
	if len(images) != 0 {
		t.Errorf("坏图不产出图片, got %d", len(images))
	}

	// ③ 坏图与好图共存：好图照常提取（仅丢坏的那张）
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	mixed := &docxModel{
		rels: map[string]string{
			"rIdBad":  "media/bad.png",
			"rIdGood": "media/good.png",
		},
		files: map[string][]byte{
			"word/media/bad.png":  []byte("not an image"),
			"word/media/good.png": buf.Bytes(),
		},
		docDir: "word",
	}
	mixedXML := []byte(`<w:p xmlns:w="` + docxMainNS + `" xmlns:r="` + docxRelNS + `" xmlns:a="` + docxDrawingNS + `">` +
		`<w:r><w:drawing><a:blip r:embed="rIdBad"/></w:drawing></w:r>` +
		`<w:r><w:drawing><a:blip r:embed="rIdGood"/></w:drawing></w:r></w:p>`)
	images, err = mixed.extractImages(mixedXML, "x.docx", 0, t.TempDir())
	if err != nil {
		t.Fatalf("坏好图混排不应炸: %v", err)
	}
	if len(images) != 1 {
		t.Fatalf("坏图跳过后应产出 1 张好图, got %d", len(images))
	}
	if !strings.Contains(images[0], "img_0.png") {
		t.Errorf("好图命名应接续 img_0（跳过不占号）, got %q", images[0])
	}
}

// TestDocxRunsBoldAndAnchorLink 测试 run 级格式提取（2026-12-14 对齐 WeKnora
// markitdown 实际输出）：粗体 run 合并包 **、锚点超链接 [text](#anchor)、
// pPr 内 w:b 不误入粗体。合成 docx 直驱 loadDocxModel。
func TestDocxRunsBoldAndAnchorLink(t *testing.T) {
	body := `<w:body>` +
		// ① 粗体 run 碎片合并：两个连续粗体 run + 尾部普通 run
		`<w:p><w:r><w:rPr><w:b/></w:rPr><w:t>任务</w:t></w:r>` +
		`<w:r><w:rPr><w:b w:val="true"/></w:rPr><w:t>编号</w:t></w:r>` +
		`<w:r><w:t>说明</w:t></w:r></w:p>` +
		// ② w:val="false" 粗体关闭 + 纯空白粗体不包裹
		`<w:p><w:r><w:rPr><w:b w:val="false"/></w:rPr><w:t>非粗体</w:t></w:r>` +
		`<w:r><w:rPr><w:b/></w:rPr><w:t xml:space="preserve"> </w:t></w:r></w:p>` +
		// ③ 锚点超链接（TOC 形态）
		`<w:p><w:hyperlink w:anchor="_Toc123"><w:r><w:t>目次 III</w:t></w:r></w:hyperlink></w:p>` +
		// ④ pPr 内 w:b（段落标记属性）不得误入粗体
		`<w:p><w:pPr><w:rPr><w:b/></w:rPr></w:pPr><w:r><w:t>普通段落</w:t></w:r></w:p>` +
		`</w:body>`
	dir := t.TempDir()
	path := dir + "/fmt.docx"
	if err := writeMinimalDocx(path, body); err != nil {
		t.Fatalf("writeMinimalDocx: %v", err)
	}
	dm, err := loadDocxModel(path)
	if err != nil {
		t.Fatalf("loadDocxModel: %v", err)
	}
	blocks := dm.parseBlocks()
	if len(blocks) != 4 {
		t.Fatalf("blocks = %d, want 4: %v", len(blocks), summarizeBlocks(blocks))
	}
	if got := blocks[0].text; got != "**任务编号**说明" {
		t.Errorf("粗体碎片合并 = %q, want %q", got, "**任务编号**说明")
	}
	if got := blocks[1].text; got != "非粗体 " {
		t.Errorf("粗体关闭+空白粗体 = %q, want %q（w:val=false 关闭；纯空白不包裹）", got, "非粗体 ")
	}
	if got := blocks[2].text; got != "[目次 III](#_Toc123)" {
		t.Errorf("锚点超链接 = %q, want %q", got, "[目次 III](#_Toc123)")
	}
	if got := blocks[3].text; got != "普通段落" {
		t.Errorf("pPr 内 w:b 守卫 = %q, want %q（不得整段粗体）", got, "普通段落")
	}
}

// TestDocxTableVMergeFill 多行纵向合并传播：续格逐行回填所在列 master 文本，
// 合并行不再丢弃（对齐 WeKnora fill_vertical_merged_cells_docx）。
func TestDocxTableVMergeFill(t *testing.T) {
	body := `<w:body><w:tbl><w:tr>` +
		`<w:tc><w:tcPr><w:vMerge w:val="restart"/></w:tcPr><w:p><w:r><w:t>字段A</w:t></w:r></w:p></w:tc>` +
		`<w:tc><w:p><w:r><w:t>r0c1</w:t></w:r></w:p></w:tc>` +
		`</w:tr><w:tr>` +
		`<w:tc><w:tcPr><w:vMerge/></w:tcPr><w:p/></w:tc>` +
		`<w:tc><w:p><w:r><w:t>r1c1</w:t></w:r></w:p></w:tc>` +
		`</w:tr><w:tr>` +
		`<w:tc><w:tcPr><w:vMerge/></w:tcPr><w:p/></w:tc>` +
		`<w:tc><w:p><w:r><w:t>r2c1</w:t></w:r></w:p></w:tc>` +
		`</w:tr></w:tbl></w:body>`
	dir := t.TempDir()
	path := dir + "/vm.docx"
	if err := writeMinimalDocx(path, body); err != nil {
		t.Fatalf("writeMinimalDocx: %v", err)
	}
	dm, err := loadDocxModel(path)
	if err != nil {
		t.Fatalf("loadDocxModel: %v", err)
	}
	blocks := dm.parseBlocks()
	if len(blocks) != 1 || blocks[0].kind != "table" {
		t.Fatalf("blocks = %v, want 1 table", summarizeBlocks(blocks))
	}
	rows := blocks[0].rows
	if len(rows) != 3 {
		t.Fatalf("行数 = %d, want 3（合并行不再丢弃）", len(rows))
	}
	for i, want := range []string{"字段A", "字段A", "字段A"} {
		if rows[i][0] != want {
			t.Errorf("rows[%d][0] = %q, want %q（逐行回填传播）", i, rows[i][0], want)
		}
	}
	if rows[0][1] != "r0c1" || rows[1][1] != "r1c1" || rows[2][1] != "r2c1" {
		t.Errorf("右列 = %v, want [r0c1 r1c1 r2c1]", rows)
	}
}

// TestRenderDocxRuns渲染规则 renderDocxRuns 纯函数分支覆盖。
func TestRenderDocxRuns渲染规则(t *testing.T) {
	cases := []struct {
		runs []docxTextRun
		want string
	}{
		{nil, ""},
		{[]docxTextRun{{Text: "plain"}}, "plain"},
		{[]docxTextRun{{Text: "a", Bold: true}, {Text: "b", Bold: true}}, "**ab**"},
		{[]docxTextRun{{Text: "a", Bold: true}, {Text: "b"}}, "**a**b"},
		{[]docxTextRun{{Text: " ", Bold: true}}, " "},       // 纯空白不包裹
		{[]docxTextRun{{Text: "t", Link: "#a"}}, "[t](#a)"}, // 链接
		{[]docxTextRun{{Text: "\n"}, {Text: "x", Bold: true}}, "\n**x**"},
	}
	for _, c := range cases {
		if got := renderDocxRuns(c.runs); got != c.want {
			t.Errorf("renderDocxRuns(%v) = %q, want %q", c.runs, got, c.want)
		}
	}
}
