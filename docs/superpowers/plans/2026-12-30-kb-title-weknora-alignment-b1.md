# KB 标题对齐 WeKnora 批 B1 实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 对齐 WeKnora——文档标题进向量索引文本与 rerank passage，答案面渲染 `<documents>`/`<context id>`（删独有 `[ref-N]`），KBDoc 补 Title 列 + URL 导入网页标题抽取，附真实服务集成测试。

**Architecture:** 三层各自独立改动：①doc 元数据（kbadmin/models.go + doc_service.go）；②索引面（embedStep 只改进向量库的 Text，台账 Content 恒纯正文——台账在 chunkStep 先落盘）；③答案面（search_answer_prompts.go 重写 contexts 装配 + search_service.go 传 DocTitle）。spec：`docs/superpowers/specs/2026-12-30-kb-title-weknora-alignment-design.md`（偏差 D-KB-T-1~6 真相源）。

**Tech Stack:** Go（gorm/SQLite + Chroma）、kbadmin itest 约定（`//go:build integration` + `suite.Run`）、fake SSE LLM 端点。

**关键事实（执行者必读）：**
- WeKnora 索引文本 = `Title + "\n" + (ContextHeader + "\n\n" + Content)` 裸文本；台账/查看面恒纯 Content。
- 本仓 embed 文本源 = `common.TextChunk.Text`（`core/retrieval/indexing/indexer/embed_chunks.go:121`）；`common.TextChunk` 无 ContextHeader 字段，面包屑在 `Metadata["context_header"]`。
- rerank passage 标题 = `metadata["file_name"]`（`knowledgebase/passage.go:76`），来源 = `kb_service.go EnrichChunks` 的 doc 表 FileName 回查。
- 答案面模板 `wkKBAnswerContextTemplate`（`search_answer_prompts.go`）逐字节不动，只换 `{{contexts}}` 内容。
- 集成测试禁真实 /tmp（t.TempDir()）；kbadmin 套件每个 `_test.go` 自带 `suite.Run`。

---

### Task 1: KBDoc 补 Title 列 + 写链

**Files:**
- Modify: `internal/swarm/server/kbadmin/models.go`（KBDoc struct，FileName 行后）
- Modify: `internal/swarm/server/kbadmin/doc_service.go:257-300`（SubmitParseTask 建 doc 处）
- Modify: `internal/swarm/server/kbadmin/doc_upload.go:58-63`（DocUploadMeta）
- Test: `internal/swarm/server/kbadmin/doc_service_test.go`

- [ ] **Step 1: 写失败测试**（doc_service_test.go 追加）

```go
// TestSubmitParseTask_Title默认与FileName同值_可被meta覆盖 file 上传 Title=FileName
// 双列同值（对齐 WeKnora knowledge_create.go:184-185）；meta.Title 显式覆盖（URL 抽取链）
func (s *DocServiceSuite) TestSubmitParseTask_Title默认与FileName同值_可被meta覆盖() {
	kb := s.mustCreateKB("t1")
	task, doc, err := s.svc.SubmitParseTask(kb.ID, "ESA9100手册.pdf", s.writeFixture("ESA9100手册.pdf"), 10, "", nil)
	s.Require().NoError(err)
	s.Require().NotNil(doc)
	s.Equal("ESA9100手册.pdf", doc.Title)
	s.Equal("ESA9100手册.pdf", doc.FileName)

	_, doc2, err := s.svc.SubmitParseTask(kb.ID, "url_abc.html", s.writeFixture("url_abc.html"), 10, "", nil,
		&DocUploadMeta{Title: "ESA9100xxx 安装指南"})
	s.Require().NoError(err)
	s.Equal("ESA9100xxx 安装指南", doc2.Title)
	s.Equal("url_abc.html", doc2.FileName)
}
```

（`s.mustCreateKB`/`s.writeFixture` 若套件内无此助手，看既有用例的建库/落盘写法照抄——套件内已有等价物。）

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/swarm/server/kbadmin/ -run TestSubmitParseTask_Title -v`
Expected: FAIL（KBDoc 无 Title 字段编译错误）

- [ ] **Step 3: 实现**（models.go，FileName 行后插入）

```go
	// Title 文档标题（对齐 WeKnora Knowledge.Title：file 上传与 FileName 同值；
	// URL 导入=网页 <title> 抽取；空回退 FileName——buildDocumentHeader/
	// 索引文本/rerank passage 消费）
	Title string `gorm:"size:512" json:"title,omitempty"`
```

doc_service.go SubmitParseTask 建 doc 处（`doc := &KBDoc{...FileName: fileName,...}`）追加：

```go
	title := fileName
	if len(meta) > 0 && meta[0].Title != "" {
		title = meta[0].Title
	}
```

并在 KBDoc 字面量中加 `Title: title,`（meta 变量若当前未解包，按既有 meta 解包模式——`docEnhanceOverride(doc)` 之前的 meta 处理段——同处取 meta[0]）。

doc_upload.go DocUploadMeta 追加字段：

```go
	// Title 文档标题覆盖（URL 导入网页标题抽取链写入；空 = 跟随 FileName，
	// 对齐 WeKnora file 上传 Title=FileName 双列同值）
	Title string `json:"title,omitempty"`
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/swarm/server/kbadmin/ -run TestSubmitParseTask_Title -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/swarm/server/kbadmin/models.go internal/swarm/server/kbadmin/doc_service.go internal/swarm/server/kbadmin/doc_upload.go internal/swarm/server/kbadmin/doc_service_test.go
git commit -m "feat(kbadmin): KBDoc 补 Title 列，上传链双列同值可覆盖（WK knowledge_create.go:184 对齐）"
```

---

### Task 2: URL 导入网页标题抽取

**Files:**
- Modify: `internal/swarm/server/kbadmin/doc_service.go:446-462`（ImportURL）
- Test: `internal/swarm/server/kbadmin/doc_service_test.go`

- [ ] **Step 1: 写失败测试**

```go
// TestImportURL_抽取网页标题写入DocTitle 对齐 WeKnora knowledge_process.go:4304-4306
// extractedTitle 语义：<title> 存在则写 KBDoc.Title；FileName 保持 URL 派生名
func (s *DocServiceSuite) TestImportURL_抽取网页标题写入DocTitle() {
	s.setURLFetcher([]byte("<html><head><title>ESA9100xxx 设备手册</title></head><body>正文</body></html>"), ".html")
	task, doc, err := s.svc.ImportURL(s.kbID, "https://example.com/esa9100", s.T().TempDir())
	s.Require().NoError(err)
	s.Require().NotNil(doc)
	s.Equal("ESA9100xxx 设备手册", doc.Title)
	s.NotEqual("ESA9100xxx 设备手册", doc.FileName) // URL 派生名

	// 无 <title>：Title 回退 FileName（WK :664-665 兜底语义）
	s.setURLFetcher([]byte("<html><body>no title</body></html>"), ".html")
	_, doc2, err := s.svc.ImportURL(s.kbID, "https://example.com/plain", s.T().TempDir())
	s.Require().NoError(err)
	s.Equal(doc2.FileName, doc2.Title)
}
```

（`s.setURLFetcher` 为新助手：`docURLFetcher = func(string)([]byte,string,error){ return body, ext, nil }`；套件 TearDown 恢复原值——先看 doc_service_test.go 既有 docURLFetcher 桩写法，通常已有等价物，有则复用。）

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/swarm/server/kbadmin/ -run TestImportURL_抽取网页标题 -v`
Expected: FAIL

- [ ] **Step 3: 实现**（doc_service.go）

ImportURL 内、`return s.SubmitParseTask(...)` 前改：

```go
	meta := &DocUploadMeta{}
	if t := extractHTMLTitle(body); t != "" {
		meta.Title = t
	}
	return s.SubmitParseTask(kbID, name, target, int64(len(body)), hash, nil, meta)
```

新增包级函数（放 docURLFetcher 附近，声明顺序：导出函数区之后的非导出区）：

```go
// htmlTitleRe 网页 <title> 抽取（大小写不敏感、容忍属性；首匹配即返回）
var htmlTitleRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

// extractHTMLTitle 抽取 html 文档 <title> 文本（对齐 WeKnora
// knowledge_process.go:4304-4306 extractedTitle——剥离标签内文本 + HTML
// 实体解码；无 <title>/空白返回空，调用方回退 FileName）
func extractHTMLTitle(body []byte) string {
	m := htmlTitleRe.FindSubmatch(body)
	if len(m) < 2 {
		return ""
	}
	t := strings.TrimSpace(html.UnescapeString(string(m[1])))
	return t
}
```

import 区补 `"html"`、`"regexp"`（若缺）。注意：`.md/.txt/.pdf/.json` 扩展名非 html，extractHTMLTitle 对无 `<title>` 文本自然返回空 → 回退 FileName，无需分支。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/swarm/server/kbadmin/ -run TestImportURL_抽取网页标题 -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/swarm/server/kbadmin/doc_service.go internal/swarm/server/kbadmin/doc_service_test.go
git commit -m "feat(kbadmin): ImportURL 抽取网页 <title> 写 DocTitle（WK knowledge_process.go:4304 对齐）"
```

---

### Task 3: buildKnowledgeIndexContent + embedStep 索引前缀

**Files:**
- Create: `internal/swarm/server/kbadmin/knowledge_index_content.go`
- Modify: `internal/swarm/server/kbadmin/pipeline.go`（embedStep，embeddable 构建之后、BuildIndex 之前）
- Modify: `internal/swarm/server/kbadmin/chunking_wire.go:103-104`（销账注释）
- Test: `internal/swarm/server/kbadmin/knowledge_index_content_test.go`

- [ ] **Step 1: 写失败测试**（knowledge_index_content_test.go）

```go
package kbadmin

import (
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// TestBuildKnowledgeIndexContent 逐条对齐 WeKnora knowledge_index_content.go：
// title 空 → 原样返回；非空 → title + "\n" + content
func TestBuildKnowledgeIndexContent(t *testing.T) {
	if got := buildKnowledgeIndexContent("", "正文"); got != "正文" {
		t.Errorf("空 title 应原样返回，got %q", got)
	}
	if got := buildKnowledgeIndexContent("ESA9100手册", "正文"); got != "ESA9100手册\n正文" {
		t.Errorf("got %q", got)
	}
}

// TestEmbedIndexText_标题与面包屑进索引文本_台账不动 对齐 WeKnora
// buildKnowledgeIndexContent(knowledge, chunk.EmbeddingContent())：
// ContextHeader 在 Metadata["context_header"]，拼接 = header + "\n\n" + body
func TestEmbedIndexText_标题与面包屑进索引文本_台账不动(t *testing.T) {
	c := common.TextChunk{Text: "正文", Metadata: map[string]any{"context_header": "## 退款政策"}}
	got := embedIndexText("ESA9100手册", c)
	want := "ESA9100手册\n## 退款政策\n\n正文"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
	c2 := common.TextChunk{Text: "正文"}
	if got := embedIndexText("", c2); got != "正文" {
		t.Errorf("无标题无面包屑应原样，got %q", got)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/swarm/server/kbadmin/ -run TestBuildKnowledgeIndexContent -v && go test ./internal/swarm/server/kbadmin/ -run TestEmbedIndexText -v`
Expected: FAIL（函数未定义）

- [ ] **Step 3: 实现**（knowledge_index_content.go，新文件）

```go
package kbadmin

// knowledge_index_content.go 索引输入文本构造（对齐 WeKnora
// internal/application/service/knowledge_index_content.go + chunker
// Chunk.EmbeddingContent()——标题最外层、面包屑次之、正文最内，裸文本拼接；
// 只进向量库 documents，台账 Content 恒纯正文保 chunkRange 定位不变量）。

import (
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// buildKnowledgeIndexContent 标题拼入可检索文本（title 空原样返回；
// WeKnora knowledge_index_content.go 一比一）
func buildKnowledgeIndexContent(title, content string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		return content
	}
	return title + "\n" + content
}

// embedIndexText 索引输入文本（标题 + 面包屑 + 正文；面包屑取
// chunk.Metadata["context_header"]——common.TextChunk 无独立 ContextHeader
// 字段，列在台账。对齐 WeKnora Chunk.EmbeddingContent() 语义：
// header + "\n\n" + TrimSpace(body)，header 空返回 body）
func embedIndexText(title string, c common.TextChunk) string {
	body := strings.TrimSpace(c.Text)
	text := body
	if hdr, _ := c.Metadata["context_header"].(string); strings.TrimSpace(hdr) != "" {
		text = strings.TrimSpace(hdr) + "\n\n" + body
	}
	return buildKnowledgeIndexContent(title, text)
}
```

pipeline.go embedStep 内（`embeddable` 构建完成、`vectorChunks` 合成之后、`idx.BuildIndex` 调用前）插入：

```go
	// 索引前缀增强（对齐 WeKnora buildKnowledgeIndexContent——标题+面包屑只进
	// 向量库 documents；台账已在 chunkStep 落盘，此处改 Text 无台账副作用）
	docTitle := ""
	if job.doc != nil {
		docTitle = job.doc.Title
	}
	for i := range embeddable {
		embeddable[i].Text = embedIndexText(docTitle, embeddable[i])
	}
```

（`job.doc` 字段若 ParseJob 上不存在，按既有 job 携带 doc 信息的字段名取——worker.go runOne 处 `job.docName = doc.FileName` 先例说明 job 携带文档信息；如需则给 ParseJob 加 `docTitle string`，在 runOne 与 docName 同处赋值，embedStep 读 job.docTitle。）

同时确认 ParseJob 有 docName（pipeline.go:43）——若走 docTitle 字段方案：worker.go:278 `job.docName = doc.FileName` 同处加 `job.docTitle = doc.Title`。

chunking_wire.go:103-104 注释改为：

```go
		// WeKnora Split：文档画像 → Tier 链（heading/heuristic/legacy）→ 校验 → 回退；
		// 面包屑 ContextHeader 只入 metadata（不拼正文——保 chunkRange 精确子串定位；
		// 标题+面包屑索引前缀增强已实施（embedStep embedIndexText）——对齐 WeKnora
		// buildKnowledgeIndexContent + EmbeddingContent 语义）
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/swarm/server/kbadmin/ -run "TestBuildKnowledgeIndexContent|TestEmbedIndexText" -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/swarm/server/kbadmin/knowledge_index_content.go internal/swarm/server/kbadmin/knowledge_index_content_test.go internal/swarm/server/kbadmin/pipeline.go internal/swarm/server/kbadmin/chunking_wire.go
git commit -m "feat(kbadmin): embedStep 索引文本拼 Title+ContextHeader（WK buildKnowledgeIndexContent 对齐），台账正文不动"
```

---

### Task 4: rerank passage 标题源切 Title

**Files:**
- Modify: `internal/swarm/server/kbadmin/kb_service.go:895-910`（EnrichChunks doc 回查与 FileName 赋值）
- Test: `internal/swarm/server/kbadmin/` 既有 enrich/rerank 相关单测改造

- [ ] **Step 1: 写失败测试**（找到 EnrichChunks 的既有单测——`grep -rn "EnrichChunks" internal/swarm/server/kbadmin/*_test.go`；在其套件内追加）

```go
// TestEnrichChunks_Title优先于FileName rerank passage 标题源对齐 WeKnora
// ModelPassage 的 KnowledgeTitle（Title 空回退 FileName）
func (s *KbServiceSuite) TestEnrichChunks_Title优先于FileName() {
	// 前置：建 doc 行 Title="ESA9100手册"、FileName="esa9100.pdf"（照既有用例建行写法）
	// out := c.EnrichChunks(ctx, []string{chunkID})
	// s.Equal("ESA9100手册", out[chunkID].FileName) —— passage 第一段=Title
}
```

（Step 3 里 FileName 赋值点即 passage 标题源——语义是「ChunkEnrich.FileName 承载的是 passage 标题」，字段名不改，赋值优先 Title。）

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/swarm/server/kbadmin/ -run TestEnrichChunks_Title -v`
Expected: FAIL（得到 FileName 值）

- [ ] **Step 3: 实现**（kb_service.go EnrichChunks）

doc 回查循环改取两列、赋值处 Title 优先：

```go
		for i := range docs {
			docTitle := docs[i].Title
			if docTitle == "" {
				docTitle = docs[i].FileName // 对齐 WK KnowledgeTitle 空回退 KnowledgeFilename
			}
			docNames[docs[i].ID] = docTitle
		}
```

（回查循环体已有 `docNames[docs[i].ID] = docs[i].FileName`——直接替换该行与上面等价；docNames 缓存键/消费点不变。）

- [ ] **Step 4: 跑测试确认通过**（同时跑既有 EnrichChunks/modelPassage 相关用例——若有用例断言 FileName=真实文件名，改为断言 Title 值）

Run: `go test ./internal/swarm/server/kbadmin/ -run "TestEnrichChunks|TestModelPassage|TestPassage" -v`
Expected: PASS（既有用例按需改造后）

- [ ] **Step 5: Commit**

```bash
git add internal/swarm/server/kbadmin/kb_service.go internal/swarm/server/kbadmin/*_test.go
git commit -m "feat(kbadmin): rerank passage 标题源切 DocTitle（空回退 FileName，WK ModelPassage KnowledgeTitle 对齐）"
```

---

### Task 5: SearchHit 透传 DocTitle

**Files:**
- Modify: `internal/swarm/server/kbadmin/search_service.go`（SearchHit struct :85+ 加字段；hit 组装 :580-600 docNames 段）
- Test: `internal/swarm/server/kbadmin/search_service_test.go`（既有套件内追加）

- [ ] **Step 1: 写失败测试**

```go
// TestSearchHit_DocTitle透传 答案面 <title> 节点数据源（Title 空回退 FileName）
func (s *SearchServiceSuite) TestSearchHit_DocTitle透传() {
	// 前置：建 doc Title="ESA9100手册" FileName="esa9100.pdf" + 命中 chunk（照既有检索用例装配）
	// hits := ...（走 s.search 或既有助手）
	// s.Equal("ESA9100手册", hits[0].DocTitle)
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/swarm/server/kbadmin/ -run TestSearchHit_DocTitle -v`
Expected: FAIL

- [ ] **Step 3: 实现**

SearchHit struct 追加（FileName 行后）：

```go
	// DocTitle 文档标题（对齐 WK KnowledgeTitle；<documents> 头 <title> 节点源；
	// 空回退 FileName——回查 doc.Title 得到）
	DocTitle string `json:"title,omitempty"`
```

hit 组装段（:592 附近 `hit.FileName = name` 处）同构改：

```go
		if sd.docID != "" {
			name, ok := docNames[sd.docID]
			if !ok {
				if doc, err := s.store.Doc().Get(sd.docID); err == nil {
					name = doc.FileName
					if doc.Title != "" {
						hit.DocTitle = doc.Title
					}
				}
				docNames[sd.docID] = name
			}
			hit.FileName = name
		}
```

（注意 docNames 缓存的是 FileName 回退值；DocTitle 直接随 Get 赋 hit，无缓存键冲突。若套件路径有多处命中组装（seed/hits 两条装配线 :507/:547），grep `hit.FileName` 全部同改。）

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/swarm/server/kbadmin/ -run TestSearchHit_DocTitle -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/swarm/server/kbadmin/search_service.go internal/swarm/server/kbadmin/search_service_test.go
git commit -m "feat(kbadmin): SearchHit 透传 DocTitle（答案面 documents 头数据源）"
```

---

### Task 6: buildDocumentHeader + `<context id>` 重写（删 `[ref-N]`）

**Files:**
- Modify: `internal/swarm/server/kbadmin/search_answer_prompts.go:59-71`（BuildSearchAnswerContext 重写；新增 buildDocumentHeader）
- Modify: `internal/swarm/server/kbadmin/search_service.go`（streamAnswer 调用点若 hits 结构变化需适配——Task 5 后 hits 已带 DocTitle，签名不变）
- Test: `internal/swarm/server/kbadmin/search_answer_prompts_test.go`（若不存在则新建；每个 _test.go 必须自带 suite.Run 或为纯单测函数文件——prompts 是纯函数，用普通 Test 函数即可，参考既有 31.5 对齐单测风格）

- [ ] **Step 1: 写失败测试**（search_answer_prompts_test.go）

```go
package kbadmin

import (
	"strings"
	"testing"
)

// TestBuildDocumentHeader 对齐 WeKnora into_chat_message.go:292-345：
// DocID 去重 / Title 空回退 FileName / 双空跳过 / html 转义 / 空集返回空串
func TestBuildDocumentHeader(t *testing.T) {
	hits := []SearchHit{
		{DocID: "d1", DocTitle: "ESA9100手册", Summary: "设备规程", Text: "a"},
		{DocID: "d1", Text: "b"},                       // 同文档第二命中 → 去重
		{DocID: "d2", FileName: "fallback.pdf", Text: "c"}, // Title 空 → FileName
		{DocID: "", Text: "d"},                          // 无 DocID → 跳过
		{DocID: "d3", Text: "e"},                        // Title/FileName 双空 → 跳过
	}
	got := buildDocumentHeader(hits)
	want := "<documents>\n" +
		"<document>\n" +
		"<title>ESA9100手册</title>\n" +
		"<description>设备规程</description>\n" +
		"</document>\n" +
		"<document>\n" +
		"<title>fallback.pdf</title>\n" +
		"</document>\n" +
		"</documents>"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if buildDocumentHeader(nil) != "" {
		t.Error("空集应返回空串")
	}
	// html 转义（对齐 WK html.EscapeString）
	esc := buildDocumentHeader([]SearchHit{{DocID: "d", DocTitle: "a<b&c"}})
	if !strings.Contains(esc, "a&lt;b&amp;c") {
		t.Errorf("title 应转义，got %s", esc)
	}
}

// TestBuildSearchAnswerContext_contextID 装配顺序对齐 into_chat_message.go:159-186
// else 分支：docHeader + "\n" 前置 + <context id="N"> 逐条 "\n" 分隔
func TestBuildSearchAnswerContext_contextID(t *testing.T) {
	hits := []SearchHit{
		{DocID: "d1", DocTitle: "ESA9100手册", Text: "正文一"},
		{DocID: "d1", Text: "正文二"},
	}
	got := BuildSearchAnswerContext(hits)
	want := "<documents>\n<document>\n<title>ESA9100手册</title>\n</document>\n</documents>\n" +
		"<context id=\"1\">正文一</context>\n" +
		"<context id=\"2\">正文二</context>"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	// 旧 [ref-N] 锚点删除断言（规则 8）
	if strings.Contains(got, "[ref-") {
		t.Error("[ref-N] 拼法应已删除")
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/swarm/server/kbadmin/ -run "TestBuildDocumentHeader|TestBuildSearchAnswerContext" -v`
Expected: FAIL

- [ ] **Step 3: 实现**（search_answer_prompts.go：删除 :59-71 旧 BuildSearchAnswerContext，替换如下；import 补 `"html"`）

```go
// buildDocumentHeader 命中文档元数据头（WeKnora into_chat_message.go:292-345
// buildDocumentHeader 一比一）：按 DocID 去重，title=DocTitle 空回退 FileName
//（KBDoc 无 CustomMetadata，<metadata> 节点缺源——偏差 D-KB-T-1；
// <description> 取 Summary 对齐 WK Description=summary）
func buildDocumentHeader(hits []SearchHit) string {
	type docMeta struct {
		title       string
		description string
	}
	seen := make(map[string]struct{})
	var docs []docMeta
	for i := range hits {
		if hits[i].DocID == "" {
			continue
		}
		if _, ok := seen[hits[i].DocID]; ok {
			continue
		}
		seen[hits[i].DocID] = struct{}{}
		title := hits[i].DocTitle
		if title == "" {
			title = hits[i].FileName
		}
		if title == "" {
			continue
		}
		docs = append(docs, docMeta{title: title, description: hits[i].Summary})
	}
	if len(docs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<documents>\n")
	for _, d := range docs {
		b.WriteString("<document>\n")
		b.WriteString(fmt.Sprintf("<title>%s</title>\n", html.EscapeString(d.title)))
		if d.description != "" {
			b.WriteString(fmt.Sprintf("<description>%s</description>\n", html.EscapeString(d.description)))
		}
		b.WriteString("</document>\n")
	}
	b.WriteString("</documents>")
	return b.String()
}

// BuildSearchAnswerContext 检索命中 → LLM 上下文（WeKnora
// into_chat_message.go:159-186 else 分支一比一：docHeader 前置 + 逐条
// <context id="N">，"\n" 分隔；N 与 SearchAnswerRef.Ref 共用 i+1——前端
// ref 徽标跳转映射不变）。FAQPriority 分支不移植（偏差 D-KB-T-2）。
func BuildSearchAnswerContext(hits []SearchHit) string {
	var b strings.Builder
	if header := buildDocumentHeader(hits); header != "" {
		b.WriteString(header)
		b.WriteString("\n")
	}
	for i := range hits {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "<context id=\"%d\">%s</context>", i+1, hits[i].Text)
	}
	return b.String()
}
```

SearchHit 需补 `Summary` 字段（Task 5 未加）——`search_service.go` SearchHit struct 追加：

```go
	// Summary 文档 AI 摘要（doc.Summary 透传；<documents> 头 <description> 源，
	// 对齐 WK Description=summary）
	Summary string `json:"summary,omitempty"`
```

并在 Task 5 的 `hit.DocTitle = doc.Title` 同处加 `hit.Summary = doc.Summary`。

- [ ] **Step 4: 跑测试确认通过 + 全仓旧锚点清零**

Run: `go test ./internal/swarm/server/kbadmin/ -run "TestBuildDocumentHeader|TestBuildSearchAnswerContext|TestRenderSearchAnswerPrompts" -v && grep -rn "\[ref-" internal/swarm/server/kbadmin/ --include="*.go" | grep -v _test.go | grep -v "ref-\${"`
Expected: PASS；grep 0 命中（源码侧 `[ref-` 消亡；断言「旧格式已删」的测试字面量与前端徽标文案除外）

旧用例改造：grep `BuildSearchAnswerContext` 与 `RenderSearchAnswerPrompts` 既有单测，凡断言 `[ref-N]\n正文` 格式的逐条改为 `<context id>` 格式断言（Task 6 Step 1 的 want 即基准）。

- [ ] **Step 5: Commit**

```bash
git add internal/swarm/server/kbadmin/search_answer_prompts.go internal/swarm/server/kbadmin/search_answer_prompts_test.go internal/swarm/server/kbadmin/search_service.go internal/swarm/server/kbadmin/search_service_test.go
git commit -m "feat(kbadmin): 答案面 <documents>+<context id> 装配（WK into_chat_message.go:159-345 对齐），删 [ref-N] 拼法"
```

---

### Task 7: 集成测试（真实服务链，IT-T1~T5）

**Files:**
- Create: `tests/integration/kbadmin/domain31_kbtitle_suite_test.go`
- Modify: 既有 `tests/integration/kbadmin/` 内断言 documents=纯 Content / `[ref-N]` 格式的用例（grep 定位逐条反转）

**约定：** 文件头 `//go:build integration`；`suite.Run`；LLM 用 fake SSE 端点（`grep -rn "fakeSSE\|httptest.NewServer" tests/integration/kbadmin/` 找既有桩照抄）；全部临时目录 `t.TempDir()`；audit 自检 `go run ./cmd/integration-audit -verify`。

- [ ] **Step 1: 套件骨架 + IT-T1 标题索引对拍**

```go
//go:build integration

package kbadmin

// domain31_kbtitle_suite_test.go KB 标题对齐集成（spec 2026-12-30
// kb-title-weknora-alignment §1.5 IT-T1~T5）：真实 kbadmin 服务链
// （SQLite 台账 + Chroma + 真实 pipeline），LLM 走 fake SSE 端点。

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type KBTitleSuite struct {
	suite.Suite
	// env 沿用 kbadmin 套件既有装配（grep 既有 domain31_*_suite_test.go
	// 的 SetupTest 照抄：NewDomain + TempDir 根 + store + DocService）
}

func TestKBTitleSuite(t *testing.T) {
	suite.Run(t, new(KBTitleSuite))
}

// IT-T1 标题进索引文本、台账不动、标题型查询真命中
func (s *KBTitleSuite) TestTitleIndexedAndRecalled() {
	// 1. 上传 fixture：文件名 ESA9100设备手册.md，正文不含 ESA9100（只含普通段落）
	//    走既有套件上传链（DocService.SubmitParseTask + 等待 completed）
	// 2. chroma 直查 documents：collection kb_<kbID>_chunks 按 doc_id get，
	//    断言 documents[0] 前缀 = "ESA9100设备手册\n" 且台账 Content 不含标题
	//    （grep 既有用例的 chroma get 断言写法——31.5b-cut 切分套件有先例）
	// 3. kb.search.test 查询 "ESA9100 有哪些要求"（走 SearchService 真链）
	//    断言 len(hits) > 0
}
```

（fixture 落盘/建库/等待 completed 全部照抄既有 domain31 套件助手；断言 chroma documents 内容用 `search_service` 同款 store 直查或 chroma client get——以既有套件内可用的最短路径为准。）

- [ ] **Step 2: 跑 IT-T1 确认失败 → 实现已由 Task 1-3 提供 → 确认通过**

Run: `CGO_ENABLED=1 go test -tags "sqlite_fts5 test integration" ./tests/integration/kbadmin/ -run TestKBTitleSuite -v`
Expected: PASS（若失败先修实现侧回归）

- [ ] **Step 3: IT-T2 with-answer prompt 对拍（fake SSE 记录请求体）**

```go
// IT-T2 答案面 prompt：user 消息含 <documents><title> 与 <context id>，无 [ref-N]
func (s *KBTitleSuite) TestAnswerPromptDocumentsHeader() {
	// 1. 上传+解析同 IT-T1
	// 2. 起 fake SSE LLM（既有桩），SearchService.streamAnswer with_answer=true
	// 3. 取 fake LLM 捕获的 user 消息体：
	//    s.Contains(user, "<documents>\n<document>\n<title>ESA9100设备手册.md</title>")
	//    s.Contains(user, "<context id=\"1\">")
	//    s.NotContains(user, "[ref-")
	// 4. answer_refs 契约：refs[0].Ref == 1 且 chunk_id 与 hits[0] 一致（IT-T4 并入）
}
```

- [ ] **Step 4: IT-T3 URL 标题抽取真链**

```go
// IT-T3 ImportURL：fetcher 注入真实 html fixture → Doc.Title=抽取标题 → 索引前缀=Title
func (s *KBTitleSuite) TestImportURLExtractsTitle() {
	// docURLFetcher 注入（Task 2 同缝）：body 含 <title>ESA9100xxx 网页手册</title>
	// ImportURL → 等 completed → doc.Title 断言；chroma documents 前缀断言同 IT-T1
}
```

- [ ] **Step 5: IT-T5 rerank passage Title 前缀**

```go
// IT-T5 rerank 打分文本第一段 = DocTitle（桩 rerank 记录 documents——
// 31.5c-rev 既有「rerank 输入断言」先例照抄）
func (s *KBTitleSuite) TestRerankPassageTitlePrefix() {
	// 配置 rerank 桩 → 检索 → 断言桩捕获的首个 passage 前缀 = "ESA9100设备手册.md\n"
}
```

- [ ] **Step 6: 旧用例改造**

Run: `grep -rn "\[ref-\|documents.*Content" tests/integration/kbadmin/ --include="*.go" | grep -v kbtitle`
Expected: 定位旧断言 → 逐条按新契约反转（prompt 格式断言换 `<context id>`；documents 断言换含前缀）。`[ref-N]` 专属断言用例删除（规则 8）。

- [ ] **Step 7: 全套件 + audit 自检**

Run: `CGO_ENABLED=1 go test -tags "sqlite_fts5 test integration" ./tests/integration/kbadmin/ && go run ./cmd/integration-audit -verify`
Expected: 全绿；audit 两层门禁通过

- [ ] **Step 8: Commit**

```bash
git add tests/integration/kbadmin/
git commit -m "test(kbadmin): KB 标题对齐集成 IT-T1~T5（真实服务链）+ 旧断言契约反转"
```

---

### Task 8: 前端确认 + 文档登记 + 全量门槛

**Files:**
- Verify: `internal/swarm/channels/web/frontend/src/features/knowledge/SearchTestPanel.tsx`（ref 徽标/跳转链不改，确认 N 映射）
- Modify: `internal/swarm/server/kbadmin/doc.go`（文件树补 knowledge_index_content.go）
- Modify: `IMPLEMENTATION_PLAN.md`（31.5 节状态行）
- Modify: `internal/swarm/server/kbadmin/AGENTS.md`（若有不变量条目——索引文本口径变更）

- [ ] **Step 1: 前端确认**（读 SearchTestPanel.tsx:126-156 + 265-266）

ref 徽标 `[ref-{r.ref}]` 与 handleRefJump 以 `SearchAnswerRef.Ref`/`chunk_id` 映射——`<context id="N">` 的 N 与 Ref 同源（i+1），**无需改动**；跑前端单测确认：

Run: `cd internal/swarm/channels/web/frontend && node --test tests/ 2>/dev/null || npm test -- --run 2>/dev/null || echo "按既有前端测试命令执行"`
Expected: 绿（无前端代码改动，回归性确认）

- [ ] **Step 2: doc.go / AGENTS.md / plan 登记**

- `doc.go` 文件树加 `knowledge_index_content.go` 行与职责
- `IMPLEMENTATION_PLAN.md` 31.5 节追加状态行（交付摘要 + spec 链接 + ⤴️ B2 遗留：D-KB-T-6 citations 协议 / D-KB-T-1 CustomMetadata / modelcontext 移植清单）
- kbadmin AGENTS.md 若记载「documents=纯 Content」不变量则更新为「documents=索引文本（Title+ContextHeader+Content），台账 Content 纯正文」

- [ ] **Step 3: 全量本地门槛**

Run: `export GOPROXY=https://goproxy.cn,direct && go build ./... && go vet ./... && CGO_ENABLED=1 go test -tags "sqlite_fts5 test" ./...`
Expected: 全绿

- [ ] **Step 4: Commit + Push**

```bash
git add -A && git commit -m "docs(kbadmin): KB 标题对齐批 B1 收尾（doc.go/plan/AGENTS 登记）" && git push
```

---

## 删除清单（规则 8 验收）

1. `BuildSearchAnswerContext` 旧 `[ref-N]` 实现（Task 6 整体替换）——grep 锚点 `[ref-` 在 `internal/` 源码 0 命中
2. 旧渲染 golden 中 `[ref-N]` 断言（Task 6 Step 4 改造）
3. 「documents=纯 Content」旧断言（Task 7 Step 6 反转）
4. `chunking_wire.go:103-104` 挂账注释（Task 3 销账）
