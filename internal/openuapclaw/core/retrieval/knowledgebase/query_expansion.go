package knowledgebase

// query_expansion.go 查询扩展兜底（31.5z 对齐 WeKnora
// chat_pipeline/query_expansion.go 一比一；31.5w 从 kbadmin 迁入检索编排层
// ——编排下沉后 SimpleKB/GraphKB 共用）。首轮召回不足时生成查询变体
// （本地无 LLM——停用词剔除/引号短语/分隔符切分/疑问词剔除，≤5 个），
// 变体仅走关键词路检索（向量腿关闭——变体嵌入与原 query 几乎相同无增益），
// 阈值放宽 ×0.8，结果并入主检索统一去重。

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ──────────────────────────── 常量 ────────────────────────────

// queryExpansionLimit 变体数上限（WeKnora 同款 5）
const queryExpansionLimit = 5

// 中文与英文通用停用词表（WeKnora stopwords 一比一）
var expansionStopwords = map[string]struct{}{
	"的": {}, "是": {}, "在": {}, "了": {}, "和": {}, "与": {}, "或": {},
	"a": {}, "an": {}, "the": {}, "is": {}, "are": {}, "was": {}, "were": {},
	"be": {}, "been": {}, "being": {}, "have": {}, "has": {}, "had": {},
	"do": {}, "does": {}, "did": {}, "will": {}, "would": {}, "could": {},
	"should": {}, "may": {}, "might": {}, "must": {}, "can": {},
	"to": {}, "of": {}, "in": {}, "for": {}, "on": {}, "with": {}, "at": {},
	"by": {}, "from": {}, "as": {}, "into": {}, "through": {}, "about": {},
	"what": {}, "how": {}, "why": {}, "when": {}, "where": {}, "which": {},
	"who": {}, "whom": {}, "whose": {},
}

// expansionQuestionWordsRe 疑问词前缀（WeKnora questionWords 一比一）
var expansionQuestionWordsRe = regexp.MustCompile(`^(什么是|什么|如何|怎么|怎样|为什么|为何|哪个|哪些|谁|何时|何地|请问|请告诉我|帮我|我想知道|我想了解)`)

// expansionQuotedPhraseRe 引号短语（中英引号全集，WeKnora quotedPhrasePattern 一比一）
var expansionQuotedPhraseRe = regexp.MustCompile(`[“”„"‚'‘’「」『』]([^“”„"‚'‘’「」『』]+)[“”„"‚'‘’「」『』]`)

// expansionDelimiterRe 常见分隔符（WeKnora delimiterPattern 一比一）
var expansionDelimiterRe = regexp.MustCompile(`[,，;；、。！？!?\s]+`)

// ──────────────────────────── 导出函数 ────────────────────────────

// ExpandQueries 生成查询变体（WeKnora expandQueries 一比一——本地无 LLM）。
// jieba.CutForSearch 以单字粒度近似（本仓无 jieba 依赖；去重集合语义等价，
// 粒度偏差登记 spec §32）。
func ExpandQueries(query string) []string {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil
	}
	expansions := make([]string, 0, 5)
	seen := make(map[string]struct{})
	seen[strings.ToLower(query)] = struct{}{}
	addIfNew := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || len(s) < 3 {
			return
		}
		key := strings.ToLower(s)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		expansions = append(expansions, s)
	}
	// ① 停用词剔除 → 纯关键词变体
	keywords := expansionExtractKeywords(query)
	if len(keywords) >= 2 {
		addIfNew(strings.Join(keywords, " "))
	}
	// ② 引号短语
	for _, phrase := range expansionExtractPhrases(query) {
		addIfNew(phrase)
	}
	// ③ 分隔符切分长段
	for _, seg := range expansionSplitByDelimiters(query) {
		if len(seg) > 5 {
			addIfNew(seg)
		}
	}
	// ④ 疑问词剔除
	if cleaned := expansionRemoveQuestionWords(query); cleaned != query {
		addIfNew(cleaned)
	}
	if len(expansions) > queryExpansionLimit {
		expansions = expansions[:queryExpansionLimit]
	}
	return expansions
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// expansionExtractKeywords 停用词剔除关键词（WeKnora extractKeywords 一比一）
func expansionExtractKeywords(text string) []string {
	words := expansionTokenize(text)
	keywords := make([]string, 0, len(words))
	for _, w := range words {
		lower := strings.ToLower(w)
		if _, isStop := expansionStopwords[lower]; !isStop && utf8.RuneCountInString(w) > 1 {
			keywords = append(keywords, w)
		}
	}
	return keywords
}

// expansionExtractPhrases 引号短语提取（WeKnora extractPhrases 一比一）
func expansionExtractPhrases(text string) []string {
	var phrases []string
	for _, m := range expansionQuotedPhraseRe.FindAllStringSubmatch(text, -1) {
		if len(m) > 1 && len(m[1]) > 2 {
			phrases = append(phrases, m[1])
		}
	}
	return phrases
}

// expansionSplitByDelimiters 分隔符切分（WeKnora splitByDelimiters 一比一）
func expansionSplitByDelimiters(text string) []string {
	var result []string
	for _, p := range expansionDelimiterRe.Split(text, -1) {
		p = strings.TrimSpace(p)
		if p != "" {
			result = append(result, p)
		}
	}
	return result
}

// expansionRemoveQuestionWords 疑问词剔除（WeKnora removeQuestionWords 一比一）
func expansionRemoveQuestionWords(text string) string {
	return strings.TrimSpace(expansionQuestionWordsRe.ReplaceAllString(text, ""))
}

// expansionTokenize 中英混合分词（WeKnora tokenize 一比一结构；jieba.CutForSearch
// 以连续汉字串整体近似——单字粒度偏差登记 spec §32）
func expansionTokenize(text string) []string {
	var tokens []string
	var current strings.Builder
	currentIsHan := false
	flush := func() {
		if current.Len() == 0 {
			return
		}
		if currentIsHan {
			// 连续汉字串切单字（jieba search 模式近似——登记偏差）
			for _, r := range current.String() {
				tokens = append(tokens, string(r))
			}
		} else {
			tokens = append(tokens, current.String())
		}
		current.Reset()
		currentIsHan = false
	}
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			if current.Len() > 0 && !currentIsHan {
				flush()
			}
			currentIsHan = true
			current.WriteRune(r)
		} else if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if current.Len() > 0 && currentIsHan {
				flush()
			}
			currentIsHan = false
			current.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return tokens
}
