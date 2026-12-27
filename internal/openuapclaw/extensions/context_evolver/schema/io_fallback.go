package schema

import (
	"encoding/json"
	"strings"

	coreschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/schema"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// InferStoredMemoryAlgorithm 根据 node.id 前缀推断写入算法。
// Python: io_fallback.py:20 infer_stored_memory_algorithm
// InferStoredMemoryAlgorithm 推断节点已存储的记忆算法。
func InferStoredMemoryAlgorithm(node *coreschema.VectorNode) *string {
	if node == nil {
		return nil
	}
	nid := strings.ToLower(node.ID)
	switch {
	case strings.HasPrefix(nid, "reasoning_bank_"):
		return strPtr("ReasoningBank")
	case strings.HasPrefix(nid, "cognition_"):
		return strPtr("Cognition")
	case strings.HasPrefix(nid, "reme_"):
		return strPtr("ReMe")
	case strings.HasPrefix(nid, "ace_"):
		return strPtr("ACE")
	default:
		return nil
	}
}

// DeserializationTargetAlgorithm 返回 memory 类型对应的目标算法名。
// Python: io_fallback.py:38 deserialization_target_algorithm
// DeserializationTargetAlgorithm 返回反序列化目标算法。
func DeserializationTargetAlgorithm(memoryClass string) string {
	switch memoryClass {
	case "ReMeMemory", "OursMemory":
		return "ReMe"
	case "ACEMemory":
		return "ACE"
	case "ReasoningBankMemory":
		return "ReasoningBank"
	case "CognitionMemory":
		return "Cognition"
	default:
		return memoryClass
	}
}

// UseCrossAlgorithmFallback 判断是否需要跨算法字段映射回退。
// Python: io_fallback.py:52 use_cross_algorithm_fallback
// UseCrossAlgorithmFallback 判断是否需要走跨算法回退。
func UseCrossAlgorithmFallback(node *coreschema.VectorNode, targetAlgorithm string) bool {
	stored := InferStoredMemoryAlgorithm(node)
	if stored == nil {
		return true
	}
	return *stored != targetAlgorithm
}

// ReasoningBankItemDictsFromMetadata 从元数据构建 ReasoningBank 条目字典。
// Python: io_fallback.py:166 reasoning_bank_item_dicts_from_metadata
// ReasoningBankItemDictsFromMetadata 从元数据还原 ReasoningBank 条目。
func ReasoningBankItemDictsFromMetadata(metadata map[string]any, node *coreschema.VectorNode) []map[string]string {
	md := metadata
	native := memoryItemDicts(md)
	hasUseful := false
	for _, item := range native {
		if strings.TrimSpace(item["title"]) != "" || strings.TrimSpace(item["description"]) != "" || strings.TrimSpace(item["content"]) != "" {
			hasUseful = true
			break
		}
	}
	if len(native) > 0 && hasUseful {
		return native
	}
	if looksLikeReMe(md) {
		wt := strings.TrimSpace(asString(md["when_to_use"]))
		body := asString(md["content"])
		title := wt
		if runes := []rune(title); len(runes) > 200 {
			title = string(runes[:200])
		}
		return []map[string]string{{"title": title, "description": "", "content": body}}
	}
	expList := parseExperienceList(md)
	expText := expJSONToText(md["experience_json"])
	if len(expList) > 0 || expText != "" || cognitionHasShape(md) {
		q := strings.TrimSpace(asString(md["query"]))
		d := strings.TrimSpace(asString(md["description"]))
		blob := expText
		if blob == "" {
			blob = asString(md["memory_text"])
		}
		if blob == "" {
			blob = asString(md["content"])
		}
		if blob == "" && node != nil {
			blob = node.Content
		}
		blob = strings.TrimSpace(blob)
		if blob == "" && len(expList) > 0 {
			blob = strings.Join(expList, "\n")
		}
		if blob != "" || q != "" || d != "" {
			title := "Memory"
			if q != "" {
				title = truncateRunes(q, 200)
			}
			content := blob
			if content == "" {
				content = q
			}
			if content == "" {
				content = d
			}
			return []map[string]string{{"title": title, "description": d, "content": content}}
		}
	}
	if looksLikeACE(md) {
		aceContent := strings.TrimSpace(asString(md["content"]))
		if aceContent != "" {
			return []map[string]string{{"title": "", "description": "", "content": aceContent}}
		}
	}
	content := md["content"]
	if content == nil || content == "" {
		content = md["memory_text"]
	}
	if content == nil || content == "" {
		content = expJSONToText(md["experience_json"])
	}
	if content == nil || content == "" {
		if node != nil {
			content = node.Content
		}
	}
	text := strings.TrimSpace(asString(content))
	if text == "" {
		return []map[string]string{}
	}
	titleVal := md["when_to_use"]
	if titleVal == nil || titleVal == "" {
		titleVal = md["section"]
	}
	if titleVal == nil || titleVal == "" {
		titleVal = md["description"]
	}
	if titleVal == nil || titleVal == "" {
		titleVal = md["query"]
	}
	if titleVal == nil || titleVal == "" {
		titleVal = attrsDomain(md["attributes_json"])
	}
	if titleVal == nil || titleVal == "" {
		titleVal = "Memory"
	}
	return []map[string]string{{
		"title":       truncateRunes(asString(titleVal), 200),
		"description": asString(md["description"]),
		"content":     text,
	}}
}

// ReasoningBankQueryFromMetadata 返回 ReasoningBank 的 embedding/主查询串。
// Python: io_fallback.py:232 reasoning_bank_query_from_metadata
// ReasoningBankQueryFromMetadata 从元数据还原 ReasoningBank 查询文本。
func ReasoningBankQueryFromMetadata(metadata map[string]any, node *coreschema.VectorNode, items []map[string]string) string {
	md := metadata
	if looksLikeReMe(md) && strings.TrimSpace(asString(md["when_to_use"])) != "" {
		return strings.TrimSpace(asString(md["when_to_use"]))
	}
	if cognitionHasShape(md) && strings.TrimSpace(asString(md["query"])) != "" {
		return strings.TrimSpace(asString(md["query"]))
	}
	if looksLikeACE(md) && strings.TrimSpace(asString(md["content"])) != "" {
		return strings.TrimSpace(asString(md["content"]))
	}
	q := md["query"]
	if q == nil || q == "" {
		q = md["when_to_use"]
	}
	if q == nil || q == "" {
		q = md["description"]
	}
	if (q == nil || q == "") && len(items) > 0 {
		q = items[0]["title"]
	}
	if q == nil || q == "" {
		if node != nil {
			q = node.Content
		}
	}
	return strings.TrimSpace(asString(q))
}

// ACESectionAndContentFromMetadata 从任意算法元数据映射出 ACE section/content。
// Python: io_fallback.py:262 ace_section_and_content_from_metadata
// ACESectionAndContentFromMetadata 从元数据还原 ACE 分节与正文。
func ACESectionAndContentFromMetadata(metadata map[string]any, node *coreschema.VectorNode) (string, string) {
	md := metadata
	memItems := memoryItemDicts(md)
	if len(memItems) > 0 {
		lines := []string{}
		for _, item := range memItems {
			joined := joinRBParts(item["title"], item["description"], item["content"])
			if joined != "" {
				lines = append(lines, joined)
			}
		}
		return "general", strings.Join(lines, "\n\n")
	}
	if looksLikeReMe(md) {
		wt := strings.TrimSpace(asString(md["when_to_use"]))
		c := strings.TrimSpace(asString(md["content"]))
		body := c
		if wt != "" && c != "" {
			body = wt + "\n" + c
		} else if c == "" {
			body = wt
		}
		return "general", strings.TrimSpace(body)
	}
	expText := expJSONToText(md["experience_json"])
	if strings.TrimSpace(expText) != "" {
		sec := attrsDomain(md["attributes_json"])
		if sec == "" {
			sec = "general"
		}
		return sec, expText
	}
	section := asString(md["section"])
	if section == "" {
		section = attrsDomain(md["attributes_json"])
	}
	if section == "" {
		section = "general"
	}
	content := md["content"]
	if content == nil || content == "" {
		content = md["memory_text"]
	}
	if content == nil || content == "" {
		content = expJSONToText(md["experience_json"])
	}
	if content == nil || content == "" {
		if node != nil {
			content = node.Content
		}
	}
	return section, asString(content)
}

// ReMeWhenAndContentFromMetadata 从任意算法元数据映射出 ReMe when_to_use/content。
// Python: io_fallback.py:298 reme_when_and_content_from_metadata
// ReMeWhenAndContentFromMetadata 从元数据还原 ReMe 的适用场景与正文。
func ReMeWhenAndContentFromMetadata(metadata map[string]any, node *coreschema.VectorNode) (string, string) {
	md := metadata
	memItems := memoryItemDicts(md)
	if len(memItems) > 0 {
		when := strings.TrimSpace(memItems[0]["title"])
		bodies := []string{}
		for _, item := range memItems {
			line := joinRBParts("", item["description"], item["content"])
			if line != "" {
				bodies = append(bodies, line)
			}
		}
		body := strings.Join(bodies, "\n\n")
		if body == "" {
			body = when
		}
		return when, body
	}
	if looksLikeACE(md) {
		c := strings.TrimSpace(asString(md["content"]))
		if c == "" && node != nil {
			c = strings.TrimSpace(node.Content)
		}
		return c, c
	}
	expText := expJSONToText(md["experience_json"])
	if strings.TrimSpace(expText) != "" {
		desc := strings.TrimSpace(asString(md["description"]))
		if desc == "" {
			desc = strings.TrimSpace(asString(md["query"]))
		}
		if desc == "" {
			desc = truncateRunes(expText, 200)
		}
		return desc, expText
	}
	wt := asString(md["when_to_use"])
	if wt == "" {
		wt = asString(md["content"])
	}
	if wt == "" && node != nil {
		wt = node.Content
	}
	wt = strings.TrimSpace(wt)
	content := asString(md["content"])
	if content == "" && node != nil {
		content = node.Content
	}
	content = strings.TrimSpace(content)
	if content == "" {
		content = wt
	}
	return wt, content
}

// CognitionFieldsFromMetadata 从任意算法元数据映射出 Cognition 四字段。
// Python: io_fallback.py:331 cognition_fields_from_metadata
// CognitionFieldsFromMetadata 从元数据还原认知记忆字段。
func CognitionFieldsFromMetadata(metadata map[string]any, node *coreschema.VectorNode) (string, string, []string, map[string]any) {
	md := metadata
	attributes := map[string]any{}
	if raw, ok := md["attributes_json"]; ok && raw != nil {
		if parsed, ok := parseJSONObjectOrValue(raw); ok {
			if m, ok := parsed.(map[string]any); ok {
				attributes = m
			}
		}
	}
	experience := parseExperienceList(md)
	query := strings.TrimSpace(asString(md["query"]))
	description := strings.TrimSpace(asString(md["description"]))

	if len(experience) == 0 {
		memItems := memoryItemDicts(md)
		if len(memItems) > 0 {
			for _, item := range memItems {
				line := joinRBParts(item["title"], item["description"], item["content"])
				if line != "" {
					experience = append(experience, line)
				}
			}
			if query == "" {
				query = strings.TrimSpace(memItems[0]["title"])
			}
			if description == "" {
				description = strings.TrimSpace(memItems[0]["description"])
			}
		} else if looksLikeACE(md) {
			c := strings.TrimSpace(asString(md["content"]))
			if c == "" && node != nil {
				c = strings.TrimSpace(node.Content)
			}
			if c != "" {
				experience = []string{c}
			}
			if query == "" {
				query = c
			}
		} else if looksLikeReMe(md) {
			wt := strings.TrimSpace(asString(md["when_to_use"]))
			c := strings.TrimSpace(asString(md["content"]))
			if c != "" {
				experience = []string{c}
			}
			if query == "" {
				query = wt
			}
			if description == "" {
				description = wt
			}
		} else {
			fb := md["memory_text"]
			if fb == nil || fb == "" {
				fb = md["content"]
			}
			if (fb == nil || fb == "") && node != nil {
				fb = node.Content
			}
			if fb != nil && asString(fb) != "" {
				experience = []string{asString(fb)}
			}
		}
	}
	if query == "" {
		q := asString(md["when_to_use"])
		if q == "" && node != nil {
			q = node.Content
		}
		query = strings.TrimSpace(q)
	}
	if description == "" {
		description = query
	}
	return query, description, experience, attributes
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// strPtr 返回字符串指针。
func strPtr(s string) *string { return &s }

// asString 将任意值转为字符串。
func asString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	if b, err := json.Marshal(v); err == nil {
		return string(b)
	}
	return ""
}

// parseJSONObjectOrValue 解析 JSON 对象或原始值。
func parseJSONObjectOrValue(raw any) (any, bool) {
	if s, ok := raw.(string); ok {
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			return nil, false
		}
		return v, true
	}
	return raw, true
}

// expJSONToText 将经验 JSON 转为文本。
func expJSONToText(experienceJSON any) string {
	if experienceJSON == nil || experienceJSON == "" {
		return ""
	}
	parsed, ok := parseJSONObjectOrValue(experienceJSON)
	if !ok {
		return ""
	}
	if items, ok := parsed.([]any); ok {
		parts := make([]string, 0, len(items))
		for _, item := range items {
			if item != nil && asString(item) != "" {
				parts = append(parts, asString(item))
			}
		}
		return strings.Join(parts, "\n")
	}
	return asString(parsed)
}

// attrsDomain 读取属性中的域信息。
func attrsDomain(attributesJSON any) string {
	if attributesJSON == nil || attributesJSON == "" {
		return ""
	}
	parsed, ok := parseJSONObjectOrValue(attributesJSON)
	if !ok {
		return ""
	}
	m, ok := parsed.(map[string]any)
	if !ok {
		return ""
	}
	return asString(m["domain"])
}

// parseExperienceList 解析经验列表。
func parseExperienceList(metadata map[string]any) []string {
	raw, exists := metadata["experience_json"]
	if !exists || raw == nil {
		return []string{}
	}
	parsed, ok := parseJSONObjectOrValue(raw)
	if !ok {
		return []string{}
	}
	items, ok := parsed.([]any)
	if !ok {
		if s := asString(parsed); s != "" {
			return []string{s}
		}
		return []string{}
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		s := asString(item)
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

// memoryItemDicts 从元数据还原记忆条目。
func memoryItemDicts(metadata map[string]any) []map[string]string {
	raw, exists := metadata["memory"]
	if !exists || raw == nil {
		return nil
	}
	if s, ok := raw.(string); ok {
		var parsed any
		if err := json.Unmarshal([]byte(s), &parsed); err != nil {
			return nil
		}
		raw = parsed
	}
	items, ok := raw.([]any)
	if !ok {
		// 也接受 []map[string]any
		if maps, ok := raw.([]map[string]any); ok {
			out := make([]map[string]string, 0, len(maps))
			for _, item := range maps {
				out = append(out, map[string]string{
					"title":       asString(item["title"]),
					"description": asString(item["description"]),
					"content":     asString(item["content"]),
				})
			}
			return out
		}
		return nil
	}
	out := make([]map[string]string, 0, len(items))
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, map[string]string{
			"title":       asString(item["title"]),
			"description": asString(item["description"]),
			"content":     asString(item["content"]),
		})
	}
	return out
}

// joinRBParts 拼接 ReasoningBank 的标题、描述与正文。
func joinRBParts(title, description, content string) string {
	parts := []string{}
	for _, p := range []string{title, description, content} {
		if strings.TrimSpace(p) != "" {
			parts = append(parts, strings.TrimSpace(p))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return strings.Join(parts, "\n")
}

func looksLikeReMe(metadata map[string]any) bool {
	wt := metadata["when_to_use"]
	c := metadata["content"]
	return wt != nil && strings.TrimSpace(asString(wt)) != "" && c != nil && strings.TrimSpace(asString(c)) != ""
}

func looksLikeACE(metadata map[string]any) bool {
	wt := metadata["when_to_use"]
	if wt != nil && asString(wt) != "" {
		return false
	}
	return metadata["section"] != nil && metadata["content"] != nil
}

func cognitionHasShape(metadata map[string]any) bool {
	if len(parseExperienceList(metadata)) > 0 {
		return true
	}
	ic := metadata["is_correct"]
	hasValidIC := ic != nil && asString(ic) != "none"
	if hasValidIC && metadata["query"] != nil && asString(metadata["query"]) != "" &&
		metadata["description"] != nil && asString(metadata["description"]) != "" {
		return true
	}
	return false
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
