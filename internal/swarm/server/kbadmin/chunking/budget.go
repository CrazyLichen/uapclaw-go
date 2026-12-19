// Package chunker——budget.go 把显式配置的 token 预算强制为硬上界。
// 基于字符的估算刻意保持近似；需要精确模型分词的调用方仍须在向量化
// 边界处校验。
package chunking

// TokenBudgetLanguage 返回估算 token 预算所用语言。
// 文档检测出的语言不会覆盖配置。
func TokenBudgetLanguage(cfg SplitterConfig) string {
	if len(cfg.Languages) > 0 {
		return cfg.Languages[0]
	}
	return LangMixed
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// tokenRuneBudget 把 cfg.TokenLimit 换算为配置语言下的保守 rune 预算。
// 0 表示没有显式预算。
func tokenRuneBudget(cfg SplitterConfig) int {
	if cfg.TokenLimit <= 0 {
		return 0
	}
	return CharsForTokenLimit(cfg.TokenLimit, TokenBudgetLanguage(cfg))
}

// splitOversizeUnits 对超过 limit rune 的有源单元硬切。配置了显式 token
// 预算时使用：否则分隔符耗尽与受保护段可能留下无上界的单元。
// 偏移保持在源 rune 空间，拼接后的文本不变。
func splitOversizeUnits(units []splitUnit, limit int) []splitUnit {
	if limit <= 0 {
		return units
	}
	var out []splitUnit
	for _, u := range units {
		if runeLen(u.text) <= limit {
			out = append(out, u)
			continue
		}
		runes := []rune(u.text)
		for offset := 0; offset < len(runes); {
			end := runeSplitEnd(runes, offset, limit)
			out = append(out, splitUnit{
				text:  string(runes[offset:end]),
				start: u.start + offset,
				end:   u.start + end,
			})
			offset = end
		}
	}
	return out
}

// runeSplitEnd 返回自 offset 起至多 limit rune 的片段的结束偏移。
// 需要截断时优先选末尾 200 rune 内最近的换行或空格。
func runeSplitEnd(runes []rune, offset, limit int) int {
	end := offset + limit
	if end >= len(runes) {
		return len(runes)
	}
	for i := end - 1; i > offset && i > end-200; i-- {
		if runes[i] == '\n' || runes[i] == ' ' {
			return i + 1
		}
	}
	return end
}

// enforceChunkBudget 持续切分块，直到送入向量化模型的文本
// （ContextHeader、其 "\n\n" 分隔符、合成表头与块正文）落在预算 rune 内。
// 只有当 ContextHeader 与合成表头本身就挤得正文无处容身时才会丢弃它们。
// 返回的每个块源偏移仍然有效。
func enforceChunkBudget(chunks []Chunk, budget int) []Chunk {
	if budget <= 0 || len(chunks) == 0 {
		return chunks
	}
	out := make([]Chunk, 0, len(chunks))
	for _, c := range chunks {
		content := []rune(c.Content)
		headerLen := runeLen(c.ContextHeader)
		overhead := headerLen
		if headerLen > 0 {
			overhead += 2 // EmbeddingContent 会在表头后插入 "\n\n"。
		}
		spanLen := c.End - c.Start
		prefixLen := len(content) - spanLen
		if spanLen <= 0 {
			// 无源跨度：整个内容都是合成上下文。绝不归因到源偏移；
			// 放不进预算时直接丢弃。
			prefixLen = len(content)
		} else if prefixLen < 0 {
			prefixLen = 0
		}

		if overhead+len(content) <= budget {
			c.Seq = len(out)
			out = append(out, c)
			continue
		}

		// 上下文表头与合成表头是上下文而非源内容。丢弃它们优先于牺牲
		// 可召回正文。丢弃合成表头时切片正文也必须跳过它，
		// 否则其文本会被归因到并不占有的源偏移上。
		keepPrefix := prefixLen > 0
		if overhead+prefixLen >= budget {
			c.ContextHeader = ""
			overhead = 0
		}
		if overhead+prefixLen >= budget {
			keepPrefix = false
		}
		bodyBudget := budget - overhead
		if keepPrefix {
			bodyBudget -= prefixLen
		}
		if bodyBudget <= 0 {
			c.ContextHeader = ""
			bodyBudget = budget
			if keepPrefix {
				bodyBudget -= prefixLen
				if bodyBudget <= 0 {
					keepPrefix = false
					bodyBudget = budget
				}
			}
		}

		body := content[prefixLen:]
		prefix := ""
		if keepPrefix {
			prefix = string(content[:prefixLen])
		}
		for offset := 0; offset < len(body); {
			end := runeSplitEnd(body, offset, bodyBudget)
			piece := string(body[offset:end])
			if offset == 0 && prefix != "" {
				piece = prefix + piece
			}
			out = append(out, Chunk{
				Content:       piece,
				ContextHeader: c.ContextHeader,
				Seq:           len(out),
				Start:         c.Start + offset,
				End:           c.Start + end,
			})
			offset = end
		}
	}
	return out
}
