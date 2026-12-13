package tree

import "encoding/json"

// ──────────────────────────── 导出函数 ────────────────────────────

// ParseJSONFromResponse 从 LLM 响应文本中提取 JSON（dict 或 list）。
//
// 对齐 json_parser.py:7-22（parse_json_from_response）：候选序列解析，
// 全部失败返回 fallback。default 为 nil 时 fallback 为空 dict。
func ParseJSONFromResponse(response string, def any) any {
	fallback := def
	if fallback == nil {
		fallback = map[string]any{}
	}
	// Python 非 str 输入直接返回 fallback；Go 侧调用方恒传 string，
	// 空串由候选序列为空自然落到 fallback。
	for _, candidate := range jsonCandidates(response) {
		var decoded any
		if err := json.Unmarshal([]byte(candidate), &decoded); err != nil {
			continue
		}
		switch decoded.(type) {
		case map[string]any, []any:
			return decoded
		}
	}
	return fallback
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// jsonCandidates 生成候选 JSON 片段序列。
// 对齐 json_parser.py:25-42（_json_candidates）：原文 → 剥 fence → 平衡片段，
// 去重去空保序。
func jsonCandidates(response string) []string {
	raw := trimSpacePy(response)
	var candidates []string
	if raw != "" {
		candidates = append(candidates, raw)
	}
	fenced := stripWrappingFence(raw)
	if fenced != "" && fenced != raw {
		// Python insert(0, ...)：fenced 排在原文之前
		candidates = append([]string{fenced}, candidates...)
	}
	candidates = append(candidates, extractBalancedFragments(response)...)
	seen := map[string]bool{}
	var unique []string
	for _, item := range candidates {
		cleaned := trimSpacePy(item)
		if cleaned == "" || seen[cleaned] {
			continue
		}
		seen[cleaned] = true
		unique = append(unique, cleaned)
	}
	return unique
}

// stripWrappingFence 剥离首尾 ``` 围栏。
// 对齐 json_parser.py:45-53（_strip_wrapping_fence）。
func stripWrappingFence(text string) string {
	if !hasPrefixPy(text, "```") {
		return text
	}
	body := splitLinesPy(text)
	if len(body) > 0 && hasPrefixPy(body[0], "```") {
		body = body[1:]
	}
	if len(body) > 0 && trimSpacePy(body[len(body)-1]) == "```" {
		body = body[:len(body)-1]
	}
	return trimSpacePy(joinLinesPy(body))
}

// extractBalancedFragments 提取首个平衡花括号/方括号片段。
// 对齐 json_parser.py:56-66（_extract_balanced_fragments）：每对分隔符取
// 首个成功片段即止（break）。
func extractBalancedFragments(text string) []string {
	var fragments []string
	// 统一 rune 索引（Python str 切片为字符语义；字节偏移在多字节文本上错位）
	runes := []rune(text)
	for _, pair := range [2][2]string{{"{", "}"}, {"[", "]"}} {
		opening, closing := pair[0], pair[1]
		index := indexOfRune(runes, opening)
		for index >= 0 {
			fragment := sliceBalanced(runes, index, opening, closing)
			if fragment != "" {
				fragments = append(fragments, fragment)
				break
			}
			index = indexOfRuneFrom(runes, opening, index+1)
		}
	}
	return fragments
}

// indexOfRune rune 序列定位。
func indexOfRune(runes []rune, sub string) int {
	for i, r := range runes {
		if string(r) == sub {
			return i
		}
	}
	return -1
}

// indexOfRuneFrom rune 序列定位（自 start 起）。
func indexOfRuneFrom(runes []rune, sub string, start int) int {
	for i := start; i < len(runes); i++ {
		if string(runes[i]) == sub {
			return i
		}
	}
	return -1
}

// sliceBalanced 从 start 起截取首个平衡片段（引号感知）。
// 对齐 json_parser.py:69-92（_slice_balanced）：转义/字符串内部状态机，
// level 归零即返回切片，未归零返回空串。
func sliceBalanced(runes []rune, start int, opening, closing string) string {
	level := 0
	insideString := false
	escaped := false
	for cursor := start; cursor < len(runes); cursor++ {
		char := runes[cursor]
		if escaped {
			escaped = false
			continue
		}
		if string(char) == "\\" && insideString {
			escaped = true
			continue
		}
		if string(char) == "\"" {
			insideString = !insideString
			continue
		}
		if insideString {
			continue
		}
		if string(char) == opening {
			level++
		} else if string(char) == closing {
			level--
			if level == 0 {
				return string(runes[start : cursor+1])
			}
		}
	}
	return ""
}
