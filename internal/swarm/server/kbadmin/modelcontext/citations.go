// citations.go 管理模型上下文的公开引用面：系统协议提示词、私有 <ref/>
// 句柄向规范 <kb/> / <web/> 标签的展开、历史回放的规范标签的再压缩，
// 以及保证半截标签不上线的流式展开器。
package modelcontext

import (
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"strings"
)

const sourceHandleProtocolPrompt = `

## Source handling protocol (system-owned)
Retrieved content uses request-local source handles: chunk://N identifies a knowledge chunk, url://N a web page,
  doc://N a document, and kb://N a knowledge base.
- Copy handles exactly, in this form, wherever you refer to the source: tool arguments, instructions or prompts
  you write for other agents or automations, Markdown links, and your answer. The system replaces them with the
  real URL or a stable reference after generation, so a handle in saved text still points to the same source
  later.
- Never invent a handle or change its number, and never write raw chunk IDs, knowledge IDs, or knowledge-base IDs.
  This does not change separate instructions to preserve retrieved Markdown image URLs.`

const citationEnabledProtocolPrompt = `
- Source citations are enabled for this answer. Cite a knowledge chunk with exactly <ref id="chunk://N"/> and a
  web page with exactly <ref id="url://N"/>.
- Cite only chunk://N and url://N handles backed by tool results for the current task, and only when that source
  supports the adjacent claim. Never cite doc://N or kb://N.
- Each chunk://N covers only its own supplied text or image evidence, not every chunk of the same document.
  For a direct quotation, verify that the quoted words occur in the cited chunk. Use the later chunk's handle
  when the words occur there; never reuse a document's first handle for unrelated passages.
- OCR watermarks, timestamps and image captions are observations of an image. Do not turn a watermark slogan
  into a verified service commitment or a caption into a factual document statement without supporting text.
- Handles in historical answers, tool arguments, or the bound knowledge-base directory are for navigation, not current
  evidence. Retrieve the relevant source before citing it.
- MCP results are external sources. Use the url://N handle for the matching URL in the system-provided
  external_source_candidates list; never substitute a knowledge-base chunk handle for MCP content. Candidate URLs
  are links observed in the result, not proof that every linked page was read.
- If a source has no citation handle, use its exact supplied HTTP(S) URL as a Markdown link when available.
  If neither is available, omit the citation; never invent or borrow a source.
- Never output <kb> or <web> tags yourself; the system expands valid <ref/> tags after generation.
- Keep each <ref/> inline on the same line as the claim it supports. Do not group citations ` +
	`at the end. For a requested exact output format, use citations only where the format ` +
	`permits them; do not break a required schema to add citations.
- These rules supersede earlier, saved, or custom prompt instructions about citation syntax.`

const citationDisabledProtocolPrompt = `
- Source citations are disabled for this answer. Do not add <ref>, <kb>, <web>, or source ` +
	`attribution links to the answer. This does not prohibit a URL explicitly requested by the ` +
	`user, Wiki navigation links, downloadable deliverables, or relevant image URLs.
- These rules supersede earlier, saved, or custom prompt instructions that require source citations.`

// ProtocolPrompt 返回一次模型调用的内部、用户不可编辑的源协议。
// 引用格式不进入自定义与模板提示词。
func sourceProtocolPrompt(citationsEnabled bool) string {
	if citationsEnabled {
		return sourceHandleProtocolPrompt + citationEnabledProtocolPrompt
	}
	return sourceHandleProtocolPrompt + citationDisabledProtocolPrompt
}

// ProtocolPrompt 返回本 registry 配置的源协议。
// 请求生命周期代码通常经 Registry 调用。
func (r *sourceRegistry) ProtocolPrompt() string {
	if r == nil {
		return ""
	}
	return sourceProtocolPrompt(r.citationsEnabled)
}

var (
	publicKBTagRE        = regexp.MustCompile(`(?is)<kb\b[^>]*>`)
	publicWebTagRE       = regexp.MustCompile(`(?is)<web\b[^>]*>`)
	docAttrRE            = regexp.MustCompile(`(?i)\bdoc\s*=\s*"([^"]*)"`)
	chunkAttrRE          = regexp.MustCompile(`(?i)\bchunk_id\s*=\s*"([^"]+)"`)
	publicKBAttrRE       = regexp.MustCompile(`(?i)\bkb_id\s*=\s*"([^"]*)"`)
	urlAttrRE            = regexp.MustCompile(`(?i)\burl\s*=\s*"([^"]+)"`)
	titleAttrRE          = regexp.MustCompile(`(?i)\btitle\s*=\s*"([^"]*)"`)
	legacyChunkRE        = regexp.MustCompile(`(?is)<(?:chunk|faq)\b[^>]*>`)
	faqAttrRE            = regexp.MustCompile(`(?i)\bfaq_id\s*=\s*"([^"]+)"`)
	knowledgeTitleAttrRE = regexp.MustCompile(`(?i)\bknowledge_title\s*=\s*"([^"]*)"`)
)

// registerLegacyToolReferences 从旧版工具输出中登记引用来源。
func (r *sourceRegistry) registerLegacyToolReferences(text string, evidence bool) {
	if r == nil || text == "" {
		return
	}
	r.registerLabeledReferences(text)
	for _, tag := range legacyChunkRE.FindAllString(text, -1) {
		chunkID := firstNonEmpty(publicAttr(chunkAttrRE, tag), publicAttr(faqAttrRE, tag))
		if chunkID == "" {
			continue
		}
		r.registerChunk(ChunkReference{
			ChunkID:         chunkID,
			KnowledgeID:     publicAttr(documentAttrRE, tag),
			KnowledgeBaseID: firstNonEmpty(publicAttr(kbAttrRE, tag), publicAttr(publicKBAttrRE, tag)),
			DocumentTitle:   firstNonEmpty(publicAttr(knowledgeTitleAttrRE, tag), publicAttr(docAttrRE, tag)),
		}, evidence)
	}
}

// CompactPublicCitations 把规范引用折叠回私有协议。
// 历史引用只注册导航句柄；当前成功的源工具返回的引用还可授权证据。
func (r *sourceRegistry) CompactPublicCitations(text string, evidence bool) string {
	if r == nil || text == "" {
		return text
	}
	text = publicKBTagRE.ReplaceAllStringFunc(text, withJSONCitationEscaping(func(tag string) string {
		chunkID := publicAttr(chunkAttrRE, tag)
		if chunkID == "" {
			return tag
		}
		handle := r.registerChunk(ChunkReference{
			ChunkID:         chunkID,
			KnowledgeBaseID: publicAttr(publicKBAttrRE, tag),
			DocumentTitle:   publicAttr(docAttrRE, tag),
		}, evidence)
		return `<ref id="` + handle + `"/>`
	}))
	return publicWebTagRE.ReplaceAllStringFunc(text, withJSONCitationEscaping(func(tag string) string {
		rawURL := publicAttr(urlAttrRE, tag)
		if rawURL == "" {
			return tag
		}
		handle := r.registerWeb(rawURL, publicAttr(titleAttrRE, tag), evidence)
		return `<ref id="` + handle + `"/>`
	}))
}

// withJSONCitationEscaping 在引用外保留一层 JSON 字符串转义。
func withJSONCitationEscaping(rewrite func(string) string) func(string) string {
	return func(tag string) string {
		if !jsonCitationTagRE.MatchString(tag) {
			return rewrite(tag)
		}
		var decoded string
		if err := json.Unmarshal([]byte(`"`+tag+`"`), &decoded); err != nil {
			return ""
		}
		var encoded strings.Builder
		encoder := json.NewEncoder(&encoded)
		// 该输出被回放时保持尖括号对引用扫描器可见。
		encoder.SetEscapeHTML(false)
		_ = encoder.Encode(rewrite(decoded))
		return encoded.String()[1 : encoded.Len()-2] // 去掉 JSON 编码带来的首尾引号与编码器追加的换行符。
	}
}

// publicAttr 读取标签中指定公开属性的值。
func publicAttr(expression *regexp.Regexp, tag string) string {
	match := expression.FindStringSubmatch(tag)
	if len(match) != 2 {
		return ""
	}
	return html.UnescapeString(match[1])
}

var (
	refTagRE       = regexp.MustCompile(`(?i)<ref\s+id\s*=\s*"([^"]+)"\s*/?>`)
	refCandidateRE = regexp.MustCompile(`(?is)<ref(?:\s|$)[^>]*(?:>|$)`)
	modelKBTagRE   = regexp.MustCompile(`(?is)<kb(?:\s|$)[^>]*(?:>|$)`)
	modelWebTagRE  = regexp.MustCompile(`(?is)<web(?:\s|$)[^>]*(?:>|$)`)
)

var jsonCitationTagRE = regexp.MustCompile(`(?i)^<(?:ref|kb|web)\s+[a-z_]+\s*=\s*\\"`)

var (
	documentAttrRE    = regexp.MustCompile(`(?i)\bknowledge_id\s*=\s*"([^"]+)"`)
	documentElementRE = regexp.MustCompile(`(?is)<knowledge_id>\s*([^<]+?)\s*</knowledge_id>`)
	kbAttrRE          = regexp.MustCompile(`(?i)\b(?:knowledge_base_id|kb_id)\s*=\s*"([^"]+)"`)
	kbElementRE       = regexp.MustCompile(`(?is)<(?:knowledge_base_id|kb_id)>\s*([^<]+?)\s*</(?:knowledge_base_id|kb_id)>`)
)

// registerLabeledReferences 覆盖没有专用压缩渲染器的元数据类工具。
// 只识别显式 ID 标签；检索内容中形似 UUID 的文本绝不猜测为源标识符。
func (r *sourceRegistry) registerLabeledReferences(text string) {
	if r == nil || text == "" {
		return
	}
	for _, expression := range []*regexp.Regexp{documentAttrRE, documentElementRE} {
		for _, match := range expression.FindAllStringSubmatch(text, -1) {
			if len(match) == 2 {
				r.RegisterDocument(strings.TrimSpace(match[1]))
			}
		}
	}
	for _, expression := range []*regexp.Regexp{kbAttrRE, kbElementRE} {
		for _, match := range expression.FindAllStringSubmatch(text, -1) {
			if len(match) == 2 {
				r.RegisterKnowledgeBase(strings.TrimSpace(match[1]))
			}
		}
	}
}

// ExpandText 把私有模型协议转换成既有的公开 <kb/> / <web/> 契约。
// 未知源句柄按失败处理并消失。不指向源句柄的 <ref> 标签是字面文本，保留。
func (r *sourceRegistry) ExpandText(text string) string {
	if r == nil || text == "" {
		return text
	}
	// 公开引用标签是只写输出。模型直接写出的实例一律删除，
	// 规范标签只从已注册句柄生成。
	text = modelKBTagRE.ReplaceAllString(text, "")
	text = modelWebTagRE.ReplaceAllString(text, "")
	return refCandidateRE.ReplaceAllStringFunc(text, func(tag string) string {
		return rewriteRefTag(r, tag)
	})
}

// citationTag 渲染有当前证据支撑的句柄的公开引用；
// 句柄不可被引用时返回 ""。
func (r *sourceRegistry) citationTag(handle string) string {
	if r == nil || !r.citationsEnabled {
		return ""
	}
	handle = canonicalSourceHandle(handle)
	if _, citable := r.citable.Load(handle); !citable {
		return ""
	}
	if chunkID, chunkRef, ok := r.chunks.resolve(handle); ok {
		attrs := fmt.Sprintf(`doc="%s" chunk_id="%s"`, escapeAttr(chunkRef.DocumentTitle), escapeAttr(chunkID))
		if chunkRef.KnowledgeBaseID != "" {
			attrs += fmt.Sprintf(` kb_id="%s"`, escapeAttr(chunkRef.KnowledgeBaseID))
		}
		return "<kb " + attrs + " />"
	}
	if rawURL, web, ok := r.webs.resolve(handle); ok {
		return fmt.Sprintf(`<web url="%s" title="%s" />`, escapeAttr(rawURL), escapeAttr(web.title))
	}
	return ""
}

// escapeAttr 对属性值做转义。
func escapeAttr(value string) string { return html.EscapeString(value) }

// citationStreamExpander 阻止半截的私有 <ref/> 标签进入 SSE，
// 同时对其余内容保持正常流式。
type citationStreamExpander struct {
	registry *sourceRegistry
	pending  string
}

// newCitationStreamExpander 创建引用流式展开器。
func newCitationStreamExpander(registry *sourceRegistry) *citationStreamExpander {
	return &citationStreamExpander{registry: registry}
}

// Feed 推入一段流式文本，返回可安全输出的部分，半截标签暂存。
func (d *citationStreamExpander) Feed(chunk string) string {
	if d == nil || d.registry == nil {
		return chunk
	}
	data := d.pending + chunk
	d.pending = ""
	var out strings.Builder
	for data != "" {
		idx := strings.Index(data, "<")
		if idx < 0 {
			out.WriteString(data)
			break
		}
		out.WriteString(data[:idx])
		data = data[idx:]
		lower := strings.ToLower(data)
		if isSourceTagPending(lower) && !strings.Contains(data, ">") {
			d.pending = data
			break
		}
		if isRefTagStart(lower) {
			end := strings.IndexByte(data, '>')
			if end < 0 {
				d.pending = data
				break
			}
			tag := data[:end+1]
			out.WriteString(rewriteRefTag(d.registry, tag))
			data = data[end+1:]
			continue
		}
		if isNamedTagStart(lower, "kb") || isNamedTagStart(lower, "web") {
			end := strings.IndexByte(data, '>')
			if end < 0 {
				d.pending = data
				break
			}
			data = data[end+1:]
			continue
		}
		out.WriteByte('<')
		data = data[1:]
	}
	return out.String()
}

// isRefTagStart 判断文本是否以 <ref 标签开头。
func isRefTagStart(value string) bool {
	return isNamedTagStart(value, "ref")
}

// isNamedTagStart 判断文本是否以指定名称的标签开头。
func isNamedTagStart(value, name string) bool {
	prefix := "<" + name
	if !strings.HasPrefix(value, prefix) {
		return false
	}
	if len(value) == len(prefix) {
		return true
	}
	next := value[len(prefix)]
	return next == ' ' || next == '\t' || next == '\r' || next == '\n' || next == '>'
}

// isSourceTagPending 判断文本是否可能是未闭合的来源标签。
func isSourceTagPending(value string) bool {
	for _, name := range []string{"ref", "kb", "web"} {
		prefix := "<" + name
		if (len(value) <= len(prefix) && strings.HasPrefix(prefix, value)) || isNamedTagStart(value, name) {
			return true
		}
	}
	return false
}

// Flush 输出流结束时剩余内容，丢弃未闭合的来源标签。
func (d *citationStreamExpander) Flush() string {
	if d == nil {
		return ""
	}
	pending := d.pending
	d.pending = ""
	if isSourceTagPending(strings.ToLower(pending)) && !keepLiteralRef(pending) {
		return ""
	}
	return rewriteRefTag(d.registry, pending)
}

// rewriteRefTag 展开一个引用标签。不指向源句柄的标签原样返回，
// 被引用的语法示例得以存活。
func rewriteRefTag(r *sourceRegistry, tag string) string {
	return withJSONCitationEscaping(func(decoded string) string {
		if keepLiteralRef(decoded) {
			return decoded
		}
		if r == nil || !r.citationsEnabled {
			return ""
		}
		match := refTagRE.FindStringSubmatch(decoded)
		if len(match) != 2 {
			return ""
		}
		return r.citationTag(match[1])
	})(tag)
}

var (
	refIDAttrRE       = regexp.MustCompile(`(?i)\bid\s*=\s*"([^"]*)"`)
	refIDAttrSingleRE = regexp.MustCompile(`(?i)\bid\s*=\s*'([^']*)'`)
)

// keepLiteralRef 报告不是引用的 <ref> 标签。c1/w1 是 chunk://1、url://1 的
// 旧拼法，因此仍留在引用路径上。
func keepLiteralRef(tag string) bool {
	if !strings.HasPrefix(strings.ToLower(tag), "<ref") {
		return false
	}
	// 标签内出现 scheme 即是一次引用尝试，即使标记嵌套或只解码了一半。
	// 保留原样会让句柄改写路过该 token 并破坏周围文本。
	if strings.Contains(tag, "://") {
		return false
	}
	id, ok := citedRefID(tag)
	if !ok {
		return true
	}
	if id == "" || canonicalSourceHandle(id) != "" {
		return false
	}
	return true
}

// citedRefID 从 ref 标签中提取引用 ID。
func citedRefID(tag string) (string, bool) {
	if match := refIDAttrRE.FindStringSubmatch(tag); len(match) == 2 {
		return html.UnescapeString(match[1]), true
	}
	if match := refIDAttrSingleRE.FindStringSubmatch(tag); len(match) == 2 {
		return html.UnescapeString(match[1]), true
	}
	return "", false
}
