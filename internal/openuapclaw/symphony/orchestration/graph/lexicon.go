// 图谱候选生成与索引共享的词法助手。
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/graph/lexicon.py（一比一）。
package graph

import (
	"regexp"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// ──────────────────────────── 常量 ────────────────────────────

// DefaultGraphStopTerms 图谱构建停用词（对齐 lexicon.py:10 DEFAULT_GRAPH_STOP_TERMS）
var DefaultGraphStopTerms = map[string]struct{}{
	"and":  {},
	"are":  {},
	"for":  {},
	"from": {},
	"into": {},
	"the":  {},
	"this": {},
	"that": {},
	"with": {},
}

// DefaultPlanningStopTerms 编排计划停用词（对齐 lexicon.py:24 DEFAULT_PLANNING_STOP_TERMS；
// 16.6 编排消费，本批原位落常量）
var DefaultPlanningStopTerms = map[string]struct{}{
	"a":    {},
	"an":   {},
	"and":  {},
	"are":  {},
	"for":  {},
	"from": {},
	"in":   {},
	"into": {},
	"of":   {},
	"on":   {},
	"the":  {},
	"this": {},
	"that": {},
	"to":   {},
	"with": {},
}

// asciiTokenRe 对齐 lexicon.py:44 _ASCII_TOKEN_RE
var asciiTokenRe = regexp.MustCompile(`[a-z0-9]+`)

// cjkChunkRe 对齐 lexicon.py:45 _CJK_CHUNK_RE
var cjkChunkRe = regexp.MustCompile(`[\x{3400}-\x{4dbf}\x{4e00}-\x{9fff}]+`)

// ──────────────────────────── 结构体 ────────────────────────────

// ArtifactLexicon 一个图谱词法档位的分词与泛型名规则（对齐 lexicon.py:49 ArtifactLexicon）。
type ArtifactLexicon struct {
	// stopTerms 停用词集合（已归一化）
	stopTerms map[string]struct{}
	// minTokenLength 最短 token 长度
	minTokenLength int
	// genericIONames 泛型 IO 名集合（已归一化）
	genericIONames map[string]struct{}
}

// CreateArtifactLexicon 构造词法档位（对齐 lexicon.py:57 ArtifactLexicon.create）。
func CreateArtifactLexicon(stopTerms []string, minTokenLength int, genericIONames []string) *ArtifactLexicon {
	normalizedStops := make(map[string]struct{}, len(stopTerms))
	for _, term := range stopTerms {
		normalizedStops[normalizeText(term)] = struct{}{}
	}
	generic := normalizeTerms(genericIONames)
	minLength := minTokenLength
	if minLength < 1 {
		minLength = 1
	}
	return &ArtifactLexicon{
		stopTerms:      normalizedStops,
		minTokenLength: minLength,
		genericIONames: generic,
	}
}

// Tokenize 分词（对齐 lexicon.py:70 tokenize，步骤顺序不变）。
func (l *ArtifactLexicon) Tokenize(text string) map[string]struct{} {
	normalized := normalizeText(text)
	tokens := map[string]struct{}{}

	// ASCII 词：长度与停用词过滤
	for _, token := range asciiTokenRe.FindAllString(normalized, -1) {
		if len(token) >= l.minTokenLength {
			if _, stopped := l.stopTerms[token]; !stopped {
				tokens[token] = struct{}{}
			}
		}
	}

	// CJK 块：块长 ≥2 时展开二元词
	for _, chunk := range cjkChunkRe.FindAllString(normalized, -1) {
		runes := []rune(chunk)
		if len(runes) < 2 {
			continue
		}
		for term := range cjkTerms(chunk) {
			tokens[term] = struct{}{}
		}
	}

	return tokens
}

// IsGenericIOName 判定是否泛型 IO 名（对齐 lexicon.py:85 is_generic_io_name）。
func (l *ArtifactLexicon) IsGenericIOName(name string) bool {
	_, ok := l.genericIONames[normalizeText(name)]
	return ok
}

// ──────────────────────────── 导出函数 ────────────────────────────

// normalizeText 文本归一化（对齐 lexicon.py:89 normalize_text：NFKC + 小写）。
func normalizeText(text string) string {
	return strings.ToLower(norm.NFKC.String(text))
}

// normalizeTerms 批量归一化（对齐 lexicon.py:93 normalize_terms）。
func normalizeTerms(terms []string) map[string]struct{} {
	normalized := make(map[string]struct{}, len(terms))
	for _, term := range terms {
		normalized[normalizeText(term)] = struct{}{}
	}
	return normalized
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// cjkTerms CJK 块词展开（对齐 lexicon.py:97 _cjk_terms：整块 + 所有相邻二元切片）。
func cjkTerms(chunk string) map[string]struct{} {
	terms := map[string]struct{}{chunk: {}}
	runes := []rune(chunk)
	if len(runes) == 2 {
		return terms
	}
	for index := 0; index < len(runes)-1; index++ {
		terms[string(runes[index:index+2])] = struct{}{}
	}
	return terms
}
