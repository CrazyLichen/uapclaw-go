package treetext

import (
	"fmt"
	"strings"
	"unicode"
)

// tree_text.go 对齐 tree_text.py（Go 侧拆叶子子包 treetext 承载——
// tree/one_shot 与 workflows/artifacts 双向消费，包粒度破环，偏差 D-L8）：树文本/条目 cid 纯函数族（one_shot 与
// builder 侧复用；Task10 前移落地）。

// ──────────────────────────── 导出函数 ────────────────────────────

// TextTokens 文本词元集（对齐 text_tokens：分隔符归空格→逐词取字母数字）。
func TextTokens(values ...string) map[string]bool {
	tokens := map[string]bool{}
	for _, value := range values {
		normalized := strings.ReplaceAll(strOrEmpty(value), "-", " ")
		normalized = strings.ReplaceAll(normalized, "_", " ")
		normalized = strings.ReplaceAll(normalized, ".", " ")
		for _, token := range strings.Fields(normalized) {
			var cleaned strings.Builder
			for _, ch := range strings.TrimSpace(strings.ToLower(token)) {
				if isAlnum(ch) {
					cleaned.WriteRune(ch)
				}
			}
			if cleaned.Len() > 0 {
				tokens[cleaned.String()] = true
			}
		}
	}
	return tokens
}

// SlugTerm slug 化（对齐 slug_term：非字母数字转连字符 → 连字符分段拼回）。
func SlugTerm(value, fallback string) string {
	var raw strings.Builder
	for _, ch := range strOrEmpty(value) {
		if isAlnum(ch) {
			raw.WriteRune(unicode.ToLower(ch))
		} else {
			raw.WriteRune('-')
		}
	}
	var parts []string
	for _, part := range strings.Split(raw.String(), "-") {
		if part != "" {
			parts = append(parts, part)
		}
	}
	compact := strings.Join(parts, "-")
	if compact == "" {
		return fallback
	}
	return compact
}

// JoinCid cid 拼接（对齐 join_cid）。
func JoinCid(parent, child string) string {
	if parent != "" {
		return parent + "." + child
	}
	return child
}

// ParentCid 父 cid（对齐 parent_cid：末段剥除）。
func ParentCid(cid string) string {
	if strings.Contains(cid, ".") {
		return cid[:strings.LastIndex(cid, ".")]
	}
	return ""
}

// UniqueChildCID 唯一子 cid（对齐 unique_child_cid：冲突时 -2 起 suffix）。
func UniqueChildCID(parent, segment string, used map[string]bool) string {
	candidate := JoinCid(parent, segment)
	if !used[candidate] {
		return candidate
	}
	index := 2
	for {
		candidate = JoinCid(parent, fmt.Sprintf("%s-%d", segment, index))
		if !used[candidate] {
			return candidate
		}
		index++
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// strOrEmpty nil 安全字符串。
func strOrEmpty(v string) string { return v }

// isAlnum 字母数字判定。
func isAlnum(ch rune) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') ||
		unicode.IsLetter(ch) || unicode.IsDigit(ch)
}
