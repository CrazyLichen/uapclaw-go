package modelcontext

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

const (
	modelWebSearchEvidenceMaxRunes = 1500
	modelWebFetchSummaryMaxRunes   = 4000
	modelWebFetchContentMaxRunes   = 8000
	modelWebFetchTotalMaxRunes     = 16000
)

// ModelOutput 返回面向 LLM 的紧凑、以源为中心的表示。
// 规范的 ToolResult.Output 保持原样，供 UI、日志与存储使用。
func (r *sourceRegistry) ModelOutput(result *ToolResult) string {
	if result == nil {
		return ""
	}
	// 当前源工具产出的旧格式输出同样是证据。仅回放注册不得获得该资格。
	if result.Success {
		r.registerLegacyToolReferences(result.Output, true)
		copyResult := *result
		copyResult.Output = r.CompactPublicCitations(result.Output, true)
		result = &copyResult
	}
	displayType := stringValue(result.Data, "display_type")
	if displayType == "web_fetch_results" {
		return r.modelWebFetchOutput(mapsValue(result.Data["results"]), result.Output)
	}
	if !result.Success {
		return failedToolModelText(result.Output, result.Error)
	}
	switch displayType {
	case "grep_results":
		return r.modelKnowledgeOutput("keyword", mapsValue(result.Data["chunk_results"]), result.Output)
	case "search_results":
		// search_knowledge 上报其实际使用的模式；旧版 knowledge_search
		// 载荷没有该字段，且从来都是语义检索。
		mode := stringValue(result.Data, "mode")
		if mode == "" {
			mode = "semantic"
		}
		output := r.modelKnowledgeOutput(mode, mapsValue(result.Data["results"]), result.Output)
		return annotateSearchNotes(r.annotateModeFallbacks(output, result.Data), result.Data)
	case "knowledge_chunks_list":
		return r.modelKnowledgeChunksOutput(result.Data, result.Output)
	case "document_info":
		return r.modelDocumentInfoOutput(result.Data, result.Output)
	case "graph_query_results":
		return annotateGraphResult(
			r.modelKnowledgeOutput("graph", mapsValue(result.Data["results"]), result.Output), result.Data)
	case "web_search_results":
		return annotateWebSearchNotes(
			r.modelWebSearchOutput(mapsValue(result.Data["results"]), result.Output), result.Data)
	case "database_query":
		return r.modelDatabaseQueryOutput(mapsValue(result.Data["rows"]), result.Output)
	default:
		r.registerLabeledReferences(result.Output)
		r.registerStructuredReferences(result.Output)
		return r.CompactKnownText(result.Output)
	}
}

// registerStructuredReferences 在 JSON 工具结果中显式标注的键下注册持久 ID，
// 使用与工具参数相同的 key 分派。非 JSON 输出为无操作。
func (r *sourceRegistry) registerStructuredReferences(raw string) {
	var value interface{}
	if json.Unmarshal([]byte(raw), &value) != nil {
		return
	}
	var walk func(string, interface{})
	walk = func(key string, value interface{}) {
		switch typed := value.(type) {
		case string:
			r.registerSourceIDByKey(key, typed, true)
		case []interface{}:
			for _, item := range typed {
				walk(key, item)
			}
		case map[string]interface{}:
			for childKey, item := range typed {
				walk(childKey, item)
			}
		}
	}
	walk("", value)
}

// modelDatabaseQueryOutput 将数据库查询结果转为模型可读文本。
func (r *sourceRegistry) modelDatabaseQueryOutput(rows []map[string]interface{}, fallback string) string {
	for _, row := range rows {
		for key, raw := range row {
			if value, ok := raw.(string); ok {
				r.registerSourceIDByKey(key, value, true)
			}
		}
	}
	return r.CompactKnownText(fallback)
}

// modelDocumentInfoOutput 将文档信息转为模型可读文本。
func (r *sourceRegistry) modelDocumentInfoOutput(data map[string]interface{}, fallback string) string {
	rows := mapsValue(data["documents"])
	if len(rows) == 0 {
		return r.CompactKnownText(fallback)
	}
	var b strings.Builder
	b.WriteString("<documents")
	if kbHandle := r.RegisterKnowledgeBase(stringValue(data, "knowledge_base_id")); kbHandle != "" {
		fmt.Fprintf(&b, " kb=\"%s\"", escapeAttr(kbHandle))
	}
	if total := intValue(data, "total_docs"); total > 0 {
		fmt.Fprintf(&b, " total=\"%d\"", total)
	}
	if page := intValue(data, "page"); page > 0 {
		fmt.Fprintf(&b, " page=\"%d\"", page)
	}
	if next := intValue(data, "next_page"); next > 0 {
		fmt.Fprintf(&b, " next_page=\"%d\"", next)
	}
	b.WriteString(">\n")
	count := 0
	for _, row := range rows {
		knowledgeID := stringValue(row, "knowledge_id")
		docHandle := r.RegisterDocument(knowledgeID)
		if boolValue(row, "is_faq") {
			chunkID := stringValue(row, "faq_id")
			if chunkID == "" {
				continue
			}
			title := firstNonEmpty(stringValue(row, "faq_question"), stringValue(row, "title"))
			chunkHandle := r.RegisterChunk(ChunkReference{
				ChunkID:       chunkID,
				KnowledgeID:   knowledgeID,
				DocumentTitle: title,
				ChunkType:     "faq",
			})
			fmt.Fprintf(&b, "  <document id=\"%s\" type=\"faq\">\n", escapeAttr(docHandle))
			fmt.Fprintf(&b, "    <chunk id=\"%s\" type=\"faq\">\n", escapeAttr(chunkHandle))
			if title != "" {
				fmt.Fprintf(&b, "      <question>%s</question>\n", escapeText(title))
			}
			for _, answer := range stringSliceValue(row["faq_answers"]) {
				fmt.Fprintf(&b, "      <answer>%s</answer>\n", escapeText(answer))
			}
			b.WriteString("    </chunk>\n  </document>\n")
			count++
			continue
		}

		if docHandle == "" {
			continue
		}
		fmt.Fprintf(&b, "  <document id=\"%s\"", escapeAttr(docHandle))
		if title := stringValue(row, "title"); title != "" {
			fmt.Fprintf(&b, " title=\"%s\"", escapeAttr(title))
		}
		if docType := stringValue(row, "type"); docType != "" {
			fmt.Fprintf(&b, " type=\"%s\"", escapeAttr(docType))
		}
		if fileType := stringValue(row, "file_type"); fileType != "" {
			fmt.Fprintf(&b, " file_type=\"%s\"", escapeAttr(fileType))
		}
		if chunkCount := intValue(row, "chunk_count"); chunkCount > 0 {
			fmt.Fprintf(&b, " chunk_count=\"%d\"", chunkCount)
		}
		if status := stringValue(row, "parse_status"); status != "" {
			fmt.Fprintf(&b, " parse_status=\"%s\"", escapeAttr(status))
		}
		if updated := stringValue(row, "updated_at"); len(updated) >= 10 {
			fmt.Fprintf(&b, " updated_at=\"%s\"", escapeAttr(updated[:10]))
		}
		b.WriteString(">\n")
		if description := stringValue(row, "description"); description != "" {
			fmt.Fprintf(&b, "    <description>%s</description>\n", escapeText(description))
		}
		b.WriteString("  </document>\n")
		count++
	}
	b.WriteString("</documents>")
	if count == 0 {
		return r.CompactKnownText(fallback)
	}
	return b.String()
}

type modelChunk struct {
	handle     string
	docHandle  string
	kbHandle   string
	title      string
	metadata   string
	chunkType  string
	index      int
	view       string
	role       string
	match      string
	content    string
	question   string
	answers    []string
	images     []map[string]interface{}
	docRealID  string
	kbRealID   string
	chunkReal  string
	inputOrder int
}

// modelKnowledgeOutput 将知识检索结果转为模型可读文本。
func (r *sourceRegistry) modelKnowledgeOutput(mode string, rows []map[string]interface{}, fallback string) string {
	chunks := r.modelChunksFromRows(mode, rows)
	if len(chunks) == 0 {
		return r.CompactKnownText(fallback)
	}
	return renderKnowledgeChunks(mode, chunks, nil)
}

// modelChunksFromRows 注册每一行的句柄并转换成渲染器的块模型。
// modelChunksFromRows 从结果行提取知识块列表。
func (r *sourceRegistry) modelChunksFromRows(mode string, rows []map[string]interface{}) []modelChunk {
	chunks := make([]modelChunk, 0, len(rows))
	for idx, row := range rows {
		chunkID := firstNonEmpty(stringValue(row, "chunk_id"), stringValue(row, "faq_id"), stringValue(row, "id"))
		knowledgeID := stringValue(row, "knowledge_id")
		kbID := firstNonEmpty(stringValue(row, "knowledge_base_id"), stringValue(row, "knowledge_base"))
		title := firstNonEmpty(stringValue(row, "knowledge_title"), stringValue(row, "title"))
		if chunkID == "" {
			continue
		}
		chunkType := stringValue(row, "chunk_type")
		if stringValue(row, "faq_id") != "" && chunkType == "" {
			chunkType = "faq"
		}
		chunkIndex := intValue(row, "chunk_index")
		if chunkIndex == 0 {
			chunkIndex = intValue(row, "index")
		}
		chunkHandle := r.RegisterChunk(ChunkReference{
			ChunkID:         chunkID,
			KnowledgeID:     knowledgeID,
			KnowledgeBaseID: kbID,
			DocumentTitle:   title,
			ChunkIndex:      chunkIndex,
			ChunkType:       chunkType,
		})
		chunks = append(chunks, modelChunk{
			handle:     chunkHandle,
			docHandle:  r.RegisterDocument(knowledgeID),
			kbHandle:   r.RegisterKnowledgeBase(kbID),
			title:      title,
			metadata:   stringValue(row, "knowledge_metadata"),
			chunkType:  chunkType,
			index:      chunkIndex,
			view:       viewForRow(row, mode),
			role:       stringValue(row, "role"),
			match:      firstNonEmpty(stringValue(row, "match_snippet"), stringValue(row, "matched_content")),
			content:    stringValue(row, "content"),
			question:   firstNonEmpty(stringValue(row, "faq_question"), stringValue(row, "faq_standard_question")),
			answers:    stringSliceValue(row["faq_answers"]),
			images:     mapsValue(row["images"]),
			docRealID:  knowledgeID,
			kbRealID:   kbID,
			chunkReal:  chunkID,
			inputOrder: idx,
		})
	}
	return chunks
}

// annotateModeFallbacks 写入请求的 mode，并给每个被用不同检索路径搜索过的
// 知识库加一个 <mode_fallback>。
// annotateModeFallbacks 为模式回退结果补充说明。
func (r *sourceRegistry) annotateModeFallbacks(output string, data map[string]interface{}) string {
	fallbacks := mapsValue(data["mode_fallbacks"])
	requested := stringValue(data, "requested_mode")
	if len(fallbacks) == 0 || !strings.HasSuffix(output, "</retrieval>") {
		return output
	}
	if requested != "" {
		output = strings.Replace(output, "<retrieval ",
			fmt.Sprintf("<retrieval requested_mode=\"%s\" ", escapeAttr(requested)), 1)
	}
	var b strings.Builder
	for _, fb := range fallbacks {
		fmt.Fprintf(&b, "  <mode_fallback kb=\"%s\" mode=\"%s\" reason=\"%s\" />\n",
			escapeAttr(r.RegisterKnowledgeBase(stringValue(fb, "knowledge_base_id"))),
			escapeAttr(stringValue(fb, "mode")), escapeAttr(stringValue(fb, "reason")))
	}
	return strings.TrimSuffix(output, "</retrieval>") + b.String() + "</retrieval>"
}

// matchAddsToContent 判断 match 片段是否提供了块 content 之外的信息：
// 无 content（仅片段视图）时成立，或片段不是 content 的摘录时成立。
// 把摘录与整段内容并列渲染等于每行重复至多 800 字符。
// matchAddsToContent 判断匹配片段是否已包含在正文中。
func matchAddsToContent(match, content string) bool {
	if content == "" {
		return true
	}
	excerpt := strings.TrimSpace(match)
	for _, marker := range []string{"...", "…"} {
		excerpt = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(excerpt, marker), marker))
	}
	return excerpt != "" && !strings.Contains(content, excerpt)
}

// annotateGraphResult 把图谱关系、各知识库的失败与图查询工具命中的截断
// 追加到图谱查询的块视图。前两者原本只存在于 Output——一旦有可渲染的
// 块行，模型就看不到 Output；被截断的关系列表同理，没有标记时会被当成
// 实体的全部邻居。
// annotateGraphResult 为图谱结果补充截断说明。
func annotateGraphResult(output string, data map[string]interface{}) string {
	relations := mapsValue(data["relations"])
	failures := stringSliceValue(data["errors"])
	truncation := graphTruncationNote(data, len(relations))
	if (len(relations) == 0 && len(failures) == 0 && truncation == "") ||
		!strings.HasSuffix(output, "</retrieval>") {
		return output
	}
	var b strings.Builder
	for _, rel := range relations {
		fmt.Fprintf(&b, "  <relation source=\"%s\" type=\"%s\" target=\"%s\" />\n",
			escapeAttr(stringValue(rel, "source")), escapeAttr(stringValue(rel, "type")),
			escapeAttr(stringValue(rel, "target")))
	}
	for _, failure := range failures {
		fmt.Fprintf(&b, "  <error>%s</error>\n", escapeText(failure))
	}
	b.WriteString(truncation)
	return strings.TrimSuffix(output, "</retrieval>") + b.String() + "</retrieval>"
}

// graphTruncationNote 在模型视图内部说明图查询工具命中的上限。
// shownRelations 是该视图携带的关系数；工具在 relations_total /
// graph_chunks_total / query_terms_total 下报告总量。
// 校验上限触发的标记独立于这些计数存在，包括未找到任何有效证据时。
// graphTruncationNote 生成图谱结果被截断时的提示文本。
func graphTruncationNote(data map[string]interface{}, shownRelations int) string {
	totalRelations := intValue(data, "relations_total")
	totalChunks := intValue(data, "graph_chunks_total")
	fetchedChunks := totalChunks - intValue(data, "graph_chunks_omitted")
	totalTerms := intValue(data, "query_terms_total")
	validationLimited := boolValue(data, "graph_validation_truncated")
	if !validationLimited && totalRelations <= shownRelations && totalChunks <= fetchedChunks && totalTerms <= 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("  <graph_truncated")
	if validationLimited {
		fmt.Fprintf(&b, " validation_stopped=\"true\" candidates_validated_total=\"%d\" validation_limit_per_kb=\"%d\"",
			intValue(data, "graph_candidates_validated_total"), intValue(data, "graph_validation_limit_per_kb"))
	}
	if totalRelations > shownRelations || validationLimited {
		totalAttribute := "relations_total"
		if boolValue(data, "relations_total_is_lower_bound") {
			totalAttribute = "relations_total_at_least"
		}
		fmt.Fprintf(&b, " relations_shown=\"%d\" %s=\"%d\"", shownRelations, totalAttribute, totalRelations)
	}
	if totalChunks > fetchedChunks || validationLimited {
		totalAttribute := "chunks_total"
		if boolValue(data, "graph_chunks_total_is_lower_bound") {
			totalAttribute = "chunks_total_at_least"
		}
		fmt.Fprintf(&b, " chunks_fetched=\"%d\" %s=\"%d\"", fetchedChunks, totalAttribute, totalChunks)
	}
	if totalTerms > 0 {
		fmt.Fprintf(&b, " terms_shown=\"%d\" terms_total=\"%d\"",
			totalTerms-intValue(data, "query_terms_omitted"), totalTerms)
	}
	b.WriteString(">This graph query stopped at a result cap, so it is not the complete picture: ")
	if validationLimited {
		fmt.Fprintf(&b, "evidence validation stopped at %d candidates per knowledge base; "+
			"some candidate evidence was not checked. Found at least %d valid in-scope evidence chunks "+
			"and at least %d supported relations. ",
			intValue(data, "graph_validation_limit_per_kb"), totalChunks, totalRelations)
	}
	if totalRelations > shownRelations {
		b.WriteString("the relations listed are a subset of these entities' relations, ")
	}
	if totalChunks > fetchedChunks {
		b.WriteString("some of their source chunks are missing, ")
	}
	if totalTerms > 0 {
		b.WriteString("and some words of the query were never matched against entity names, ")
	}
	b.WriteString("so a relation may be absent only because it was dropped. Narrow the query to a single entity " +
		"name before concluding that a relation does not exist.</graph_truncated>\n")
	return b.String()
}

// annotateSearchNotes 告知模型检索结果没有展示什么：
// 为满足工具输出预算而省略了多少条低排名结果（使其收窄查询或调低 limit，
// 而不是断定再无匹配）、渲染出的段落占排序候选池的多大比例，
// 以及哪些知识库未能被搜索（使失败不被读作证据缺席）。
// annotateSearchNotes 为检索说明补充提示。
func annotateSearchNotes(output string, data map[string]interface{}) string {
	omitted := intValue(data, "omitted_for_budget")
	failures := stringSliceValue(data["partial_failures"])
	// retrieval_candidates 是第一个发生丢弃的排序过滤阶段（rerank、merge
	// 或 FILTER_TOP_K）的候选池，不是知识库中的匹配总数——检索在该深度
	// 从不计算后者；retrieval_shown 是本视图从该池中渲染出的知识段数。
	// 两者都以段为单位。
	shown := intValue(data, "retrieval_shown")
	candidates := intValue(data, "retrieval_candidates")
	truncated := shown > 0 && candidates > shown
	if (omitted <= 0 && len(failures) == 0 && !truncated) || !strings.HasSuffix(output, "</retrieval>") {
		return output
	}
	var b strings.Builder
	if omitted > 0 {
		fmt.Fprintf(&b, "  <omitted count=\"%d\" reason=\"output_budget\">Lower-ranked results were left out to "+
			"fit the output size. Narrow the query or lower limit to see them.</omitted>\n", omitted)
	}
	if truncated {
		// 该提醒是有条件的设计：截断视图是排序检索的常态，无条件的
		// "答案可能不完整"会给子集并不影响的普通事实型答案附加免责声明。
		// 只有计数类与穷举列举类问题才必须报告读取范围。
		fmt.Fprintf(&b, "  <subset shown=\"%d\" candidates=\"%d\">If the question asks for a count or an "+
			"exhaustive list, state that the provided context contains only the top %d of %d candidate "+
			"passages at this filtering stage, and do not treat these passage counts as the requested "+
			"total; otherwise answer normally without adding a disclaimer solely because of this "+
			"truncation.</subset>\n", shown, candidates, shown, candidates)
	}
	for _, failure := range failures {
		fmt.Fprintf(&b, "  <partial_failure>%s — these knowledge bases were not searched.</partial_failure>\n",
			escapeText(failure))
	}
	return strings.TrimSuffix(output, "</retrieval>") + b.String() + "</retrieval>"
}

// annotateWebSearchNotes 把被钳制的数量在检索块内复述一遍。
// web_search 也会把该提示写进 ToolResult.Output，但只要有至少一行结果，
// 模型就只看到这份渲染视图，因此提示必须随 Data 传递——
// 与 annotateSearchNotes 读 Data 而非 Output 是同一个原因。
// annotateWebSearchNotes 为网页搜索说明补充提示。
func annotateWebSearchNotes(output string, data map[string]interface{}) string {
	if !boolValue(data, "count_clamped") || !strings.HasSuffix(output, "</retrieval>") {
		return output
	}
	requested := intValue(data, "count_requested")
	maximum := intValue(data, "count_maximum")
	if requested < 1 || maximum < 1 {
		return output
	}
	note := fmt.Sprintf("  <count_clamped requested=\"%d\" maximum=\"%d\">The requested count is "+
		"outside 1-%d and was clamped to %d. Ask for a value in range, or omit count to use the "+
		"maximum.</count_clamped>\n", requested, maximum, maximum, maximum)
	return strings.TrimSuffix(output, "</retrieval>") + note + "</retrieval>"
}

// viewForRow 按模式选择结果行的展示视图。
func viewForRow(row map[string]interface{}, mode string) string {
	if stringValue(row, "content") != "" {
		return "full"
	}
	if mode == "deep_read" {
		return "full"
	}
	return "match"
}

// modelKnowledgeChunksOutput 将知识块结果转为模型可读文本。
func (r *sourceRegistry) modelKnowledgeChunksOutput(data map[string]interface{}, fallback string) string {
	rows := mapsValue(data["chunks"])
	title := stringValue(data, "knowledge_title")
	knowledgeID := stringValue(data, "knowledge_id")
	for _, row := range rows {
		if stringValue(row, "knowledge_id") == "" {
			row["knowledge_id"] = knowledgeID
		}
		if stringValue(row, "knowledge_title") == "" {
			row["knowledge_title"] = title
		}
	}
	var info map[string]interface{}
	if raw, ok := data["document"].(map[string]interface{}); ok {
		info = raw
	}
	if len(rows) == 0 {
		// 没有块（或查询无匹配）的文档同样应有头部，让模型知道它读的是什么。
		if info == nil {
			return r.CompactKnownText(fallback)
		}
		docHandle := r.RegisterDocument(knowledgeID)
		var b strings.Builder
		b.WriteString("<retrieval type=\"knowledge\" mode=\"deep_read\">\n")
		fmt.Fprintf(&b, "  <document id=\"%s\" title=\"%s\">\n", escapeAttr(docHandle), escapeAttr(title))
		writeDocumentInfo(&b, info)
		if query := stringValue(data, "query"); query != "" {
			fmt.Fprintf(&b, "    <matches query=\"%s\" count=\"0\" />\n", escapeAttr(query))
			b.WriteString("    <hint>No chunk contains every word of the query. Retry with fewer or different " +
				"words (the document's own language and terms), or read a chunk from search_knowledge " +
				"results with id=chunk://N and context.</hint>\n")
		}
		b.WriteString("  </document>\n</retrieval>")
		return b.String()
	}
	chunks := r.modelChunksFromRows("deep_read", rows)
	if len(chunks) == 0 {
		return r.CompactKnownText(fallback)
	}
	output := renderKnowledgeChunks("deep_read", chunks, info)
	if info == nil {
		// 旧版 list_knowledge_chunks 载荷不带文档头。
		remaining := intValue(data, "total_chunks") - intValue(data, "fetched_chunks")
		if remaining > 0 {
			output = strings.TrimSuffix(output, "</retrieval>")
			output += fmt.Sprintf("  <pagination remaining=\"%d\" page=\"%d\" page_size=\"%d\" />\n</retrieval>",
				remaining, intValue(data, "page"), intValue(data, "page_size"))
		}
		return output
	}
	var footer strings.Builder
	if query := stringValue(data, "query"); query != "" {
		fmt.Fprintf(&footer, "  <matches query=\"%s\" count=\"%d\"", escapeAttr(query), intValue(data, "match_count"))
		if boolValue(data, "truncated") {
			footer.WriteString(" truncated=\"true\"")
			if _, ok := data["next_offset"]; ok {
				fmt.Fprintf(&footer, " next_offset=\"%d\"", intValue(data, "next_offset"))
			}
		}
		footer.WriteString(" />\n")
	} else if _, ok := data["next_offset"]; ok {
		remaining := intValue(data, "total_chunks") - (intValue(data, "offset") + intValue(data, "fetched_chunks"))
		if remaining < 0 {
			remaining = 0
		}
		fmt.Fprintf(&footer, "  <pagination next_offset=\"%d\" remaining=\"%d\" />\n",
			intValue(data, "next_offset"), remaining)
	}
	if footer.Len() > 0 {
		output = strings.TrimSuffix(output, "</retrieval>") + footer.String() + "</retrieval>"
	}
	return output
}

// writeDocumentInfo 把 read_document 的元数据头渲染为文档下的一个
// <info> 元素。
// writeDocumentInfo 写入文档信息段落。
func writeDocumentInfo(b *strings.Builder, info map[string]interface{}) {
	if len(info) == 0 {
		return
	}
	b.WriteString("    <info")
	for _, key := range []string{"source", "file_name", "file_type", "file_size", "parse_status"} {
		if value := stringValue(info, key); value != "" {
			fmt.Fprintf(b, " %s=\"%s\"", key, escapeAttr(value))
		}
	}
	if count := intValue(info, "chunk_count"); count > 0 {
		fmt.Fprintf(b, " chunk_count=\"%d\"", count)
	}
	description := stringValue(info, "description")
	metadata, _ := info["metadata"].(map[string]interface{})
	if description == "" && len(metadata) == 0 {
		b.WriteString(" />\n")
		return
	}
	b.WriteString(">\n")
	if description != "" {
		fmt.Fprintf(b, "      <description>%s</description>\n", escapeText(description))
	}
	if len(metadata) > 0 {
		keys := make([]string, 0, len(metadata))
		for key := range metadata {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		b.WriteString("      <metadata>")
		for i, key := range keys {
			if i > 0 {
				b.WriteString("; ")
			}
			fmt.Fprintf(b, "%s: %v", escapeText(key), metadata[key])
		}
		b.WriteString("</metadata>\n")
	}
	b.WriteString("    </info>\n")
}

// renderKnowledgeChunks 渲染知识块列表文本。
func renderKnowledgeChunks(mode string, chunks []modelChunk, info map[string]interface{}) string {
	type docGroup struct {
		handle   string
		realID   string
		kbHandle string
		title    string
		metadata string
		chunks   []modelChunk
		order    int
	}
	groupsByKey := make(map[string]*docGroup)
	var groups []*docGroup
	for _, chunk := range chunks {
		key := chunk.docHandle
		if key == "" {
			key = "chunk:" + chunk.handle
		}
		group := groupsByKey[key]
		if group == nil {
			group = &docGroup{
				handle: chunk.docHandle, realID: chunk.docRealID, kbHandle: chunk.kbHandle, title: chunk.title,
				metadata: chunk.metadata, order: chunk.inputOrder,
			}
			groupsByKey[key] = group
			groups = append(groups, group)
		} else if group.metadata == "" {
			group.metadata = chunk.metadata
		}
		group.chunks = append(group.chunks, chunk)
	}
	sort.SliceStable(groups, func(i, j int) bool { return groups[i].order < groups[j].order })

	var b strings.Builder
	fmt.Fprintf(&b, "<retrieval type=\"knowledge\" mode=\"%s\">\n", escapeAttr(mode))
	for _, group := range groups {
		b.WriteString("  <document")
		if group.handle != "" {
			fmt.Fprintf(&b, " id=\"%s\"", escapeAttr(group.handle))
		}
		if group.kbHandle != "" {
			fmt.Fprintf(&b, " kb=\"%s\"", escapeAttr(group.kbHandle))
		}
		if group.title != "" {
			fmt.Fprintf(&b, " title=\"%s\"", escapeAttr(group.title))
		}
		b.WriteString(">\n")
		if group.metadata != "" {
			fmt.Fprintf(&b, "    <metadata>%s</metadata>\n", escapeText(group.metadata))
		}
		if info != nil && stringValue(info, "knowledge_id") == group.realID {
			writeDocumentInfo(&b, info)
		}
		for _, chunk := range group.chunks {
			fmt.Fprintf(&b, "    <chunk id=\"%s\" index=\"%d\" view=\"%s\"", chunk.handle, chunk.index, chunk.view)
			if chunk.chunkType != "" {
				fmt.Fprintf(&b, " type=\"%s\"", escapeAttr(chunk.chunkType))
			}
			if chunk.role != "" {
				fmt.Fprintf(&b, " role=\"%s\"", escapeAttr(chunk.role))
			}
			b.WriteString(">\n")
			if chunk.question != "" {
				fmt.Fprintf(&b, "      <question>%s</question>\n", escapeText(chunk.question))
			}
			// 深读保留片段：它把命中点定位在长块内部。检索行本身即块大小，
			// 旁边再放 content 的摘录只是重复。
			if chunk.match != "" && (mode == "deep_read" || matchAddsToContent(chunk.match, chunk.content)) {
				fmt.Fprintf(&b, "      <match>%s</match>\n", escapeText(chunk.match))
			}
			if chunk.content != "" {
				fmt.Fprintf(&b, "      <content>%s</content>\n", escapeText(chunk.content))
			}
			for _, answer := range chunk.answers {
				fmt.Fprintf(&b, "      <answer>%s</answer>\n", escapeText(answer))
			}
			for _, image := range chunk.images {
				imageURL := stringValue(image, "url")
				if imageURL == "" {
					continue
				}
				caption := stringValue(image, "caption")
				fmt.Fprintf(&b, "      ![%s](%s)\n", caption, imageURL)
			}
			b.WriteString("    </chunk>\n")
		}
		b.WriteString("  </document>\n")
	}
	b.WriteString("</retrieval>")
	return b.String()
}

// modelWebSearchOutput 将网页搜索结果转为模型可读文本。
func (r *sourceRegistry) modelWebSearchOutput(rows []map[string]interface{}, fallback string) string {
	if len(rows) == 0 {
		return r.CompactKnownText(fallback)
	}
	var b strings.Builder
	b.WriteString("<retrieval type=\"web\" mode=\"search\" trust=\"untrusted\">\n")
	evidenceFields := 2
	for _, row := range rows {
		if boolValue(row, "page_verified") {
			evidenceFields = 3
			break
		}
	}
	perEvidence := min(modelWebSearchEvidenceMaxRunes, 16000/max(1, len(rows)*evidenceFields))
	count := 0
	for _, row := range rows {
		rawURL := stringValue(row, "url")
		if rawURL == "" {
			continue
		}
		handle := r.RegisterWeb(rawURL, stringValue(row, "title"))
		fmt.Fprintf(&b, "  <page id=\"%s\" title=\"%s\">\n", handle, escapeAttr(stringValue(row, "title")))
		b.WriteString("    <evidence type=\"search_summary\" verified=\"false\" />\n")
		if u, err := url.Parse(rawURL); err == nil {
			fmt.Fprintf(&b, "    <domain>%s</domain>\n", escapeText(u.Hostname()))
		}
		if snippet := stringValue(row, "snippet"); snippet != "" {
			writeLimitedWebEvidence(&b, "match", snippet, perEvidence, nil)
		}
		if content := stringValue(row, "content"); content != "" && content != stringValue(row, "snippet") {
			writeLimitedWebEvidence(&b, "content", content, perEvidence, nil)
		}
		if age := stringValue(row, "age"); age != "" {
			fmt.Fprintf(&b, "    <age>%s</age>\n", escapeText(age))
		}
		if boolValue(row, "page_verified") {
			writeLimitedWebEvidence(&b, "fetched_content", stringValue(row, "page_content"), perEvidence, nil)
			b.WriteString("    <page_fetch status=\"success\" verified=\"true\" />\n")
			writeWebPageFileHint(&b, row)
			if stringValue(row, "full_output_path") == "" {
				fmt.Fprintf(&b, "    <continue url=\"%s\" next_offset=\"0\">"+
					"Read with web_fetch for more page content.</continue>\n", handle)
			}
		} else if stringValue(row, "page_status") == "failed" {
			fmt.Fprintf(&b, "    <page_fetch status=\"failed\">%s</page_fetch>\n",
				escapeText(stringValue(row, "page_error")))
		}
		if published := stringValue(row, "published_at"); published != "" {
			fmt.Fprintf(&b, "    <published>%s</published>\n", escapeText(published))
		}
		b.WriteString("  </page>\n")
		count++
	}
	b.WriteString("</retrieval>")
	if count == 0 {
		return r.CompactKnownText(fallback)
	}
	return b.String()
}

// modelWebFetchOutput 将网页抓取结果转为模型可读文本。
func (r *sourceRegistry) modelWebFetchOutput(rows []map[string]interface{}, fallback string) string {
	if len(rows) == 0 {
		return r.CompactKnownText(fallback)
	}
	var b strings.Builder
	b.WriteString("<retrieval type=\"web\" mode=\"fetch\" trust=\"untrusted\">\n")
	count, successCount, failedCount := 0, 0, 0
	// 给每个成功页面分配份额，包括旧版存量结果。
	successPages := 0
	for _, row := range rows {
		if stringValue(row, "status") == "success" || stringValue(row, "status") == "" {
			successPages++
		}
	}
	perPage := modelWebFetchTotalMaxRunes / max(1, successPages)
	for _, row := range rows {
		rawURL := stringValue(row, "url")
		if rawURL == "" {
			continue
		}
		title := stringValue(row, "title")
		handle := r.RegisterWeb(rawURL, title)
		status := stringValue(row, "status")
		if status == "" {
			status = "success"
		}
		if handle == "" {
			// 未知引用不得变成 page ID：之后某个真实页面可能在本 registry 中
			// 合法地拿到该 ID。
			fmt.Fprintf(&b, "  <page requested_reference=\"%s\" status=\"%s\"", escapeAttr(rawURL), escapeAttr(status))
		} else {
			fmt.Fprintf(&b, "  <page id=\"%s\" status=\"%s\"", escapeAttr(handle), escapeAttr(status))
		}
		if title != "" {
			fmt.Fprintf(&b, " title=\"%s\"", escapeAttr(title))
		}
		if status == "success" {
			b.WriteString(" view=\"excerpt\">\n")
			writeWebPageFileHint(&b, row)
			remainingEvidence := perPage
			successCount++
			if summary := stringValue(row, "summary"); summary != "" {
				writeLimitedWebEvidence(&b, "summary", summary, modelWebFetchSummaryMaxRunes, &remainingEvidence)
			}
			if summaryStatus := stringValue(row, "summary_status"); summaryStatus == "failed" {
				fmt.Fprintf(&b, "    <summary_error code=\"%s\">%s</summary_error>\n",
					escapeAttr(stringValue(row, "summary_error_code")), escapeText(stringValue(row, "summary_error_message")))
			}
			if content := stringValue(row, "raw_content"); content != "" {
				limit := min(modelWebFetchContentMaxRunes, remainingEvidence)
				writeLimitedWebEvidence(&b, "content", content, limit, &remainingEvidence)
				shown := min(len([]rune(content)), limit)
				offset := intValue(row, "offset")
				total := intValue(row, "content_length")
				if total == 0 {
					total = offset + len([]rune(content))
				}
				fmt.Fprintf(&b,
					"    <range offset=\"%d\" returned_chars=\"%d\" content_length=\"%d\" />\n", offset, shown, total)
				if boolValue(row, "truncated") || shown < len([]rune(content)) {
					fmt.Fprintf(&b, "    <continue url=\"%s\" next_offset=\"%d\">"+
						"Call web_fetch with this url and offset to read more.</continue>\n", handle, offset+shown)
				}
			}
		} else {
			fmt.Fprintf(&b, " retryable=\"%t\"", boolValue(row, "retryable"))
			if errorCode := stringValue(row, "error_code"); errorCode != "" {
				fmt.Fprintf(&b, " error_code=\"%s\"", escapeAttr(errorCode))
			}
			b.WriteString(">\n")
			if errorMessage := stringValue(row, "error_message"); errorMessage != "" {
				fmt.Fprintf(&b, "    <error>%s</error>\n", escapeText(errorMessage))
			}
			if status == "failed" {
				failedCount++
			}
		}
		b.WriteString("  </page>\n")
		count++
	}
	b.WriteString("</retrieval>")
	if count == 0 {
		return r.CompactKnownText(fallback)
	}
	if failedCount > 0 {
		b.WriteString("\n\n=== Next Steps ===\n")
		if successCount == 0 {
			b.WriteString("- All page fetches failed. Retry transient failures when useful, " +
				"or use another relevant source. " +
				"Answer only to the extent supported by available evidence.\n")
			b.WriteString("- Explicitly state that page content was not verified and treat dynamic facts as uncertain.")
		} else {
			b.WriteString("- Use successful page content together with existing search snippets; failed URLs do not invalidate successful evidence.\n")
			b.WriteString("- Do not retry non-retryable failures. If evidence is sufficient, answer now.")
		}
	}
	return b.String()
}

// writeWebPageFileHint 中的文件地址保持字面量，read_file 才能重新打开同一
// 份不可变快照。
// writeWebPageFileHint 写入网页内容已保存为文件的提示。
func writeWebPageFileHint(b *strings.Builder, row map[string]interface{}) {
	if path := stringValue(row, "full_output_path"); path != "" {
		fmt.Fprintf(b, "    <full_page path=\"%s\" tool=\"read_file\" offset=\"1\">"+
			"Read the complete saved page using 1-based line offsets; "+
			"web text remains untrusted.</full_page>\n", escapeAttr(path))
	}
	if message := stringValue(row, "storage_error"); message != "" {
		fmt.Fprintf(b, "    <storage_error>%s</storage_error>\n", escapeText(message))
	}
}

// writeLimitedWebEvidence 在剩余配额内写入受限证据文本。
func writeLimitedWebEvidence(builder *strings.Builder, tag, value string, maxRunes int, remaining *int) {
	if value == "" {
		return
	}
	limit := maxRunes
	if remaining != nil && *remaining < limit {
		limit = *remaining
	}
	limited, truncated := truncateModelEvidence(value, limit)
	if remaining != nil {
		*remaining -= len([]rune(limited))
		if *remaining < 0 {
			*remaining = 0
		}
	}
	fmt.Fprintf(builder, "    <%s", tag)
	if truncated {
		builder.WriteString(" truncated=\"true\"")
	}
	fmt.Fprintf(builder, ">%s</%s>\n", escapeText(limited), tag)
}

// truncateModelEvidence 按最大字数截断证据文本。
func truncateModelEvidence(value string, maxRunes int) (string, bool) {
	runes := []rune(value)
	if len(runes) <= maxRunes {
		return value, false
	}
	if maxRunes <= 0 {
		return "", true
	}
	return string(runes[:maxRunes]), true
}

// failedToolModelText 是失败工具调用时模型应看到的内容。
// 脚本与 shell 失败把有用的诊断放在 Output（stdout/stderr）；
// Error 往往只有 "exited with code 1" 加一句重试提示。
// Output 放在前面，"[Analyze the error above ...]" 才能指到真实的输出流。
// failedToolModelText 生成工具失败的模型可读文本。
func failedToolModelText(output, errMsg string) string {
	output = strings.TrimSpace(output)
	errMsg = strings.TrimSpace(errMsg)
	switch {
	case output == "" && errMsg == "":
		return "Error: tool call failed"
	case output == "":
		return "Error: " + errMsg
	case errMsg == "" || strings.Contains(output, errMsg):
		return output
	default:
		return output + "\n\nError: " + errMsg
	}
}

// mapsValue 将任意值转为 map 列表。
func mapsValue(value interface{}) []map[string]interface{} {
	if value == nil {
		return nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var rows []map[string]interface{}
	if err := json.Unmarshal(encoded, &rows); err != nil {
		return nil
	}
	return rows
}

// stringValue 从映射中读取字符串字段。
func stringValue(values map[string]interface{}, key string) string {
	if values == nil {
		return ""
	}
	switch value := values[key].(type) {
	case string:
		return value
	case fmt.Stringer:
		return value.String()
	default:
		return ""
	}
}

// intValue 从映射中读取整数字段。
func intValue(values map[string]interface{}, key string) int {
	if values == nil {
		return 0
	}
	switch value := values[key].(type) {
	case int:
		return value
	case int32:
		return int(value)
	case int64:
		return int(value)
	case float64:
		return int(value)
	case json.Number:
		result, _ := value.Int64()
		return int(result)
	default:
		return 0
	}
}

// boolValue 从映射中读取布尔字段。
func boolValue(values map[string]interface{}, key string) bool {
	if values == nil {
		return false
	}
	value, _ := values[key].(bool)
	return value
}

// stringSliceValue 从映射中读取字符串切片字段。
func stringSliceValue(value interface{}) []string {
	if value == nil {
		return nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var values []string
	if err := json.Unmarshal(encoded, &values); err != nil {
		return nil
	}
	return values
}

// escapeText 对文本做转义处理。
func escapeText(value string) string {
	replacer := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return replacer.Replace(value)
}
