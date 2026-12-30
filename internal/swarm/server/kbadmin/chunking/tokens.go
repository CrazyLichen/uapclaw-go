// Package chunker——tokens.go 提供语言感知的 token 数近似。
//
// 不引入分词器依赖（如 tiktoken），改用基于常见向量化模型词表推导的
// 各语言"字符/token"比例。数值偏保守——倾向略微高估 token 数，
// 使块安全地处于模型上限之内。
package chunking

import (
	"unicode"
	"unicode/utf8"
)

// token 估算器与启发式切分器使用的语言标识。
const (
	LangEnglish = "en"
	LangGerman  = "de"
	LangChinese = "zh"
	LangMixed   = "mixed"
)

// ──────────────────────────── 全局变量 ────────────────────────────
// charsPerToken 保存各语言近似的"字符/token"比例。
// 数值取保守侧，使估算略偏高。
var charsPerToken = map[string]float64{
	LangEnglish: 4.0,
	LangGerman:  4.5,
	LangChinese: 1.7,
	LangMixed:   3.0,
}

// ──────────────────────────── 导出函数 ────────────────────────────
// ApproxTokenCount 返回 s 在给定语言下的保守 token 估算值。
// 空语言或未知语言回退到 "mixed"。
func ApproxTokenCount(s string, lang string) int {
	if s == "" {
		return 0
	}
	return ApproxTokenCountFromRuneLen(utf8.RuneCountInString(s), lang)
}

// ApproxTokenCountFromRuneLen 是 ApproxTokenCount 的零分配变体，
// 供调用方已算好 rune 长度时使用。热循环中同一内容的 rune 数本会被
// 反复重算（如预览端点逐块输出统计）时用它。
func ApproxTokenCountFromRuneLen(runeLen int, lang string) int {
	if runeLen <= 0 {
		return 0
	}
	ratio, ok := charsPerToken[lang]
	if !ok {
		ratio = charsPerToken[LangMixed]
	}
	approx := float64(runeLen) / ratio
	if approx < 1 {
		return 1
	}
	return int(approx + 0.5)
}

// DetectLanguage 通过统计 CJK rune 与拉丁 rune 的占比给出粗粒度语言标签，
// 结果为 LangChinese、LangGerman、LangEnglish 或 LangMixed 之一。
// 检测开销极小，只用于启发式分派——不是真正的语言识别替代品。
func DetectLanguage(s string) string {
	if s == "" {
		return LangMixed
	}
	var cjk, latin, umlaut int
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hangul, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
			cjk++
		case isGermanUmlaut(r):
			umlaut++
			latin++
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			latin++
		}
	}
	total := cjk + latin
	if total == 0 {
		return LangMixed
	}
	cjkRatio := float64(cjk) / float64(total)
	latinRatio := float64(latin) / float64(total)
	// 混合：两种文字都有可观占比（各 ≥15%）。
	if cjkRatio >= 0.15 && latinRatio >= 0.15 {
		return LangMixed
	}
	if cjkRatio > 0.3 {
		return LangChinese
	}
	if umlaut > 0 || hasGermanWords(s) {
		return LangGerman
	}
	return LangEnglish
}

// CharsForTokenLimit 把 token 上限换算成给定语言下的近似字符预算。
// 用于给块定尺寸，使其以小安全余量落入向量化模型的最大 token 窗口。
func CharsForTokenLimit(tokens int, lang string) int {
	if tokens <= 0 {
		return 0
	}
	ratio, ok := charsPerToken[lang]
	if !ok {
		ratio = charsPerToken[LangMixed]
	}
	// 0.9 安全系数：宁可低于模型上限也不超出。
	return int(float64(tokens) * ratio * 0.9)
}

// ──────────────────────────── 非导出函数 ────────────────────────────
func isGermanUmlaut(r rune) bool {
	switch r {
	case 'ä', 'ö', 'ü', 'Ä', 'Ö', 'Ü', 'ß':
		return true
	}
	return false
}

// hasGermanWords 做一个小型停用词检查，文本含常见德语虚词时向 "de" 倾斜。
// 廉价启发式——外来词上的误判可以接受。
func hasGermanWords(s string) bool {
	const sample = 512
	if len(s) > sample {
		s = s[:sample]
	}
	for _, w := range []string{" der ", " die ", " das ", " und ", " ist ", " nicht ", " mit ", " auf "} {
		if containsLower(s, w) {
			return true
		}
	}
	return false
}

// containsLower 判断 haystack 是否包含 needle（忽略大小写）。
func containsLower(haystack, needle string) bool {
	if len(haystack) < len(needle) {
		return false
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		match := true
		for j := 0; j < len(needle); j++ {
			h := haystack[i+j]
			if h >= 'A' && h <= 'Z' {
				h += 'a' - 'A'
			}
			if h != needle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
