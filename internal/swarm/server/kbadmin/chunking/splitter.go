// Package chunker 提供文档切分（chunking）所需的文本切分实现。
//
// 移植自 Python docreader/splitter/splitter.py 的递归文本切分器。
package chunking

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Chunk 表示切分后的一段文本，并携带原文位置信息。
//
// Content 保存的正是原文档中 Start 到 End（rune 偏移）之间的文本，
// 因此恒有 End-Start == utf8.RuneCountInString(Content)。
// 文档重建相关代码路径都依赖这一不变量
// （knowledge.go:2278+ 的摘要生成、UI 高亮等）。
//
// ContextHeader 是单独跟踪的上下文字符串（如 Markdown 标题面包屑），
// 应在向量化/检索时前置拼接，但不算在 Content 内。
// 把两者分开既保住了位置不变量，又让向量化管线能看到所属章节上下文。
type Chunk struct {
	Content       string
	ContextHeader string
	Seq           int
	Start         int
	End           int
}

// EmbeddingContent 返回应送入向量化模型的文本——
// 即 ContextHeader（若非空）前置拼接上块内容。
// 当仅用 Content 会丢失语义上下文时（Tier-1 块）使用本方法。
//
// Content 原样来自源文档（End-Start 的 rune 计数不变量要求如此），
// 但向量化时会去掉首尾空白，避免边界切片带来的前后换行稀释向量或浪费 token；
// 内部空白保持不变。
func (c Chunk) EmbeddingContent() string {
	body := strings.TrimSpace(c.Content)
	if c.ContextHeader == "" {
		return body
	}
	return c.ContextHeader + "\n\n" + body
}

// ImageRef 表示块内容中出现的一处图片引用。
type ImageRef struct {
	OriginalRef string
	AltText     string
	Start       int // 在块内容内的偏移
	End         int
}

// SplitterConfig 配置文本切分器。Strategy 与 TokenLimit 由 strategy.go 的
// 策略入口处理；旧版 SplitText 路径只用 ChunkSize/Overlap/Separators。
type SplitterConfig struct {
	ChunkSize    int
	ChunkOverlap int
	Separators   []string

	// Strategy 选择自适应档位。空 = 旧版行为（向后兼容）。
	// 合法取值见 strategy.go。
	Strategy string
	// TokenLimit 以近似 token 数限制块大小。0 = 按 ChunkSize 字符数。
	TokenLimit int
	// Languages 提示多语言启发式模式。空 = 自动检测。
	Languages []string
}

// span 原文中的一段区间（起止偏移）。
type span struct {
	start, end int
}

// splitUnit 是一段携带原文位置的文本片段。
type splitUnit struct {
	text       string
	start, end int
}

// semanticOverlapBoundary 语义重叠边界候选（区间与优先级）。
type semanticOverlapBoundary struct {
	start    int
	end      int
	priority int
}

// ParentChildResult 承载两级切分的输出。
// 父块提供上下文（大窗口），子块用于向量化/检索（小窗口）。
// 每个子块携带 ParentIndex，调用方在入库后据此回填 ParentChunkID。
type ParentChildResult struct {
	Parents  []Chunk
	Children []ChildChunk
}

// ChildChunk 在 Chunk 基础上增加对父块的引用。
type ChildChunk struct {
	Chunk
	ParentIndex int // 指向 ParentChildResult.Parents 的下标
}

// ──────────────────────────── 常量 ────────────────────────────
// 默认块大小常量。整个 chunker 包与 knowledge 服务（经 NormalizeSplitterConfig）
// 的唯一事实源。前端 KnowledgeBaseEditorModal 的表单初始值镜像了这两个数字——
// 任何一侧改动都要保持同步。
//
// DefaultChunkSize = 512 字符：约 100–130 个英文 token / 约 300 个中文 token。
// Vecta 2026 年 2 月基准（50 篇学术论文）验证其为强基线。
// FAQ 式原子内容建议 200–400；叙事/论证型文档建议 1000–2000。
//
// DefaultChunkOverlap = 80 字符（≈ DefaultChunkSize 的 15%）：
// 社区推荐的最佳平衡点，兼顾召回率（答案被切到边界两侧时需要重叠才能召回）
// 与存储成本。严格原子数据（FAQ、JSON 记录）用 0；
// 推理跨块的长叙事用 150–200。
//
// 迁移说明：早前版本有三个不同的 overlap 默认值（Go DefaultConfig: 64、
// knowledge.go buildSplitterConfig: 50、Python docreader: 100），此处统一为 80。
//
// 空 SplitterConfig / ChunkingConfig（size 与 overlap 都未设置）在归一化时
// 仍会得到 DefaultChunkOverlap。配置了 ChunkSize 且显式 ChunkOverlap=0 的
// 组合会被保留——纯 wiki 库与原子 FAQ 内容依赖真正的零重叠。
// 之前依赖"存量 0 被改写为 80"的库，重建索引前应把 ChunkOverlap 显式设为
// 80（或其他正值）。
const (
	DefaultChunkSize    = 512
	DefaultChunkOverlap = 80
)

// computeOverlap 返回为重叠保留的语义后缀及其总 rune 长度。
//
// 配置的 overlap 是硬上界，而不是直接按字符切片。边界检测会再向前
// 多看至多 4 个 rune，避免恰好被窗口边界截断的分隔符漏检。
// 候选边界只有当其最后一个 rune 位于相对原窗口 -1 或之后时才有效，
// 因此保留内容绝不会超出 overlap 上限。有效边界按以下优先级：
//
//  1. 段落分隔（\n\n / \r\n\r\n）
//  2. 换行（\n / \r\n）
//  3. 句末（。？！，". ", "? ", "! "）
//
// 优先级优先；同优先级时取窗口内最早出现的，使有效重叠尽量大。
// 下一块从选中的分隔符之后立即开始。窗口内没有有效语义边界时不保留重叠。
// 这样重叠既确定又有界，同时允许边界落在大切分单元内部
// （旧实现只能保留完整单元，普通段落常常退化为零重叠）。
const semanticOverlapLookbehind = 4 // 最长分隔符的 rune 长度：\r\n\r\n

// ──────────────────────────── 全局变量 ────────────────────────────
// protectedPatterns 是"不允许被切开"的内容的 正则模式集合。
//
// Markdown 链接/图片模式刻意排除 '\n' 并限制链接文本/目标长度：
// CommonMark 禁止它们跨空行；此前无界的 [^\]]* / [^)]+ 会让 OCR 残留的
// 孤立 '[' 把整段吞成一个"受保护"原子段，使切分完全失效。
var protectedPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?s)\$\$.*?\$\$`), // LaTeX 块级公式
	// Markdown 图片/链接：单行、有界，防止 OCR 残留的孤立 '['
	// 吞掉整段（CommonMark 禁止跨空行的跨度）。
	regexp.MustCompile(`!\[[^\]\n]{0,200}\]\([^)\n]{1,500}\)`),
	regexp.MustCompile(`\[[^\]\n]{1,200}\]\([^)\n]{1,500}\)`),
	regexp.MustCompile(`(?m)[ ]*(?:\|[^|\n]*)+\|[\r\n]+\s*(?:\|\s*:?-{3,}:?\s*)+\|[\r\n]+`), // 表头+分隔行
	regexp.MustCompile(`(?m)[ ]*(?:\|[^|\n]*)+\|[\r\n]+`),                                   // 表格行
	regexp.MustCompile("(?s)```(?:\\w+)?[\\r\\n].*?```"),                                    // 围栏代码块
	regexp.MustCompile("`[^`\\r\\n]+`"),                                                     // Markdown 行内代码
}

// ExtractImageRefs 从文本中提取 markdown 图片引用。
// URL 分组支持一层配对括号，因此 https://example.com/item_(abc)/123
// 这类 URL 能被完整捕获。
var imageRefPattern = regexp.MustCompile(`!\[([^\]]*)\]\(([^()\s]*(?:\([^)]*\)[^()\s]*)*)\)`)

// ──────────────────────────── 导出函数 ────────────────────────────
// DefaultConfig 返回合理的默认配置。
func DefaultConfig() SplitterConfig {
	return SplitterConfig{
		ChunkSize:    DefaultChunkSize,
		ChunkOverlap: DefaultChunkOverlap,
		Separators:   []string{"\n\n", "\n", "。"},
	}
}

// SplitText 按受保护模式切分文本为带重叠的块。
func SplitText(text string, cfg SplitterConfig) []Chunk {
	if text == "" {
		return nil
	}

	chunkSize := cfg.ChunkSize
	chunkOverlap := cfg.ChunkOverlap
	separators := cfg.Separators

	if chunkSize <= 0 {
		chunkSize = 512
	}
	if chunkOverlap < 0 {
		chunkOverlap = 0
	}

	// 显式 token 上界对每条切分路径都是硬约束，包括分隔符耗尽与受保护段。
	// ChunkSize 可能大于 token 预算，因此要钳制合并窗口，并对本会绕过
	// 预算的单元强制再切。
	tokenBudget := tokenRuneBudget(cfg)
	if tokenBudget > 0 && tokenBudget < chunkSize {
		chunkSize = tokenBudget
	}

	// 第 1 步：找受保护段；相邻表格行合并为整表原子段（≤chunkSize）
	protected := mergeFittingTableSpans(text, protectedSpans(text), chunkSize)

	// 第 2 步：非保护区按分隔符切分，受保护段保持原子。
	// 传入 chunkSize，让 splitBySeparators 能对超长片段递归应用更低优先级
	// 的分隔符（与 Python 对齐的递归切分）。
	units := buildUnitsWithProtection(text, protected, separators, chunkSize)
	if tokenBudget > 0 {
		units = splitOversizeUnits(units, tokenBudget)
	}

	// 第 3 步：带重叠地合并单元为块
	return mergeUnits(units, chunkSize, chunkOverlap)
}

// SplitTextParentChild 执行两级切分：
//  1. 先按 parentCfg 切出较大的父块。
//  2. 再把每个父块按 childCfg 切成较小的子块用于向量化。
//
// 子块 Seq 在整个文档范围内全局唯一。
func SplitTextParentChild(text string, parentCfg, childCfg SplitterConfig) ParentChildResult {
	parents := SplitText(text, parentCfg)
	if len(parents) == 0 {
		return ParentChildResult{}
	}

	var newParents []Chunk
	var children []ChildChunk
	childSeq := 0
	budget := tokenRuneBudget(childCfg)
	for _, parent := range parents {
		subs := mapChildrenToSource(parent, SplitText(parent.Content, childCfg))
		if budget > 0 {
			subs = enforceChunkBudget(subs, budget)
		}

		parentIndex := -1
		if len(subs) > 1 || (len(subs) == 1 && subs[0].Content != parent.Content) {
			parentIndex = len(newParents)
			newParents = append(newParents, parent)
		}

		for _, sub := range subs {
			sub.Seq = childSeq
			children = append(children, ChildChunk{
				Chunk:       sub,
				ParentIndex: parentIndex,
			})
			childSeq++
		}
	}
	return ParentChildResult{Parents: newParents, Children: children}
}

// ExtractImageRefs 从文本中提取图片引用（含 markdown 链接式图片），
// 返回解析出的图片引用列表。
func ExtractImageRefs(text string) []ImageRef {
	text = UnwrapLinkedImages(text)
	matches := imageRefPattern.FindAllStringSubmatchIndex(text, -1)
	var refs []ImageRef
	for _, m := range matches {
		refs = append(refs, ImageRef{
			OriginalRef: text[m[4]:m[5]], // group 2: URL
			AltText:     text[m[2]:m[3]], // group 1: alt text
			Start:       m[0],
			End:         m[1],
		})
	}
	return refs
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// protectedSpansRune 把字节偏移的受保护段一次性正向扫描转换为 rune 偏移。
// 供在 rune 空间工作的调用方使用（如启发式切分器），避免把块边界选在
// 受保护内容中间。byteSpans 必须按 start 有序（protectedSpans 保证）。
func protectedSpansRune(text string, byteSpans []span) []span {
	if len(byteSpans) == 0 {
		return nil
	}
	out := make([]span, 0, len(byteSpans))
	runeIdx := 0
	byteIdx := 0
	for _, s := range byteSpans {
		for byteIdx < s.start && byteIdx < len(text) {
			_, size := utf8.DecodeRuneInString(text[byteIdx:])
			byteIdx += size
			runeIdx++
		}
		startRune := runeIdx
		for byteIdx < s.end && byteIdx < len(text) {
			_, size := utf8.DecodeRuneInString(text[byteIdx:])
			byteIdx += size
			runeIdx++
		}
		out = append(out, span{start: startRune, end: runeIdx})
	}
	return out
}

// protectedSpans 找出文本中所有互不重叠的受保护区域。
func protectedSpans(text string) []span {
	type match struct {
		start, end int
	}
	var all []match
	for _, pat := range protectedPatterns {
		locs := pat.FindAllStringIndex(text, -1)
		for _, loc := range locs {
			if loc[1]-loc[0] > 0 {
				all = append(all, match{loc[0], loc[1]})
			}
		}
	}
	if len(all) == 0 {
		return nil
	}

	// 匹配结果是按模式分组而非按文档位置排序的。长文档中不同模式交错出现时，
	// 避免二次复杂度的插入排序。
	slices.SortFunc(all, func(a, b match) int {
		if a.start != b.start {
			return cmp.Compare(a.start, b.start)
		}
		return cmp.Compare(b.end, a.end)
	})

	// 去除重叠
	var result []span
	lastEnd := 0
	for _, m := range all {
		if m.start >= lastEnd {
			result = append(result, span(m))
			lastEnd = m.end
		}
	}
	return result
}

// splitBySeparators 按优先级顺序用分隔符切分文本，对仍超过 chunkSize 的
// 片段递归应用下一个分隔符。对齐 Python 参考切分器的递归优先级语义
// （docreader/splitter/splitter.py:_split）：若 `\n\n` 切出的片段仍过大，
// 则在该片段内部继续用 `\n`（及后续分隔符）切，而不是对全文重切。
//
// chunkSize == 0 关闭递归保护；不关心大小预算的调用方
// （如最终的 mergeUnits 式处理）传 0。
func splitBySeparators(text string, separators []string, chunkSize int) []string {
	if text == "" || len(separators) == 0 {
		return []string{text}
	}
	if chunkSize > 0 && runeLen(text) <= chunkSize {
		return []string{text}
	}

	for i, sep := range separators {
		if sep == "" {
			continue
		}
		re := regexp.MustCompile("(" + regexp.QuoteMeta(sep) + ")")
		splits := re.Split(text, -1)
		matches := re.FindAllString(text, -1)
		if len(matches) == 0 {
			continue
		}

		var pieces []string
		for j, s := range splits {
			if s != "" {
				pieces = append(pieces, s)
			}
			if j < len(matches) && matches[j] != "" {
				pieces = append(pieces, matches[j])
			}
		}
		if len(pieces) <= 1 {
			continue
		}

		// 对仍超大的片段用剩余（更低优先级的）分隔符递归再切。
		var out []string
		remaining := separators[i+1:]
		for _, p := range pieces {
			if chunkSize > 0 && runeLen(p) > chunkSize && len(remaining) > 0 {
				out = append(out, splitBySeparators(p, remaining, chunkSize)...)
			} else {
				out = append(out, p)
			}
		}
		return out
	}
	return []string{text}
}

// runeLen 返回 s 的 rune 数。
func runeLen(s string) int {
	return utf8.RuneCountInString(s)
}

// buildUnitsWithProtection 把文本切成单元，受保护段保持原子。
// 返回单元中的 Start/End 是 rune 偏移（非字节偏移），
// 因为下游合并逻辑用 []rune 切片索引内容。
// 受保护段超过 maxProtectedSize 时会被强制再切，
// 防止产生下游（如向量化 API）无法处理的过大块。
// chunkSize 透传给 splitBySeparators，使单一分隔符切完仍超预算的片段
// 能继续递归切小。
func buildUnitsWithProtection(text string, protected []span, separators []string, chunkSize int) []splitUnit {
	const maxProtectedSize = 7500 // 受保护单元的最大尺寸（留余量给标题等）

	var units []splitUnit
	bytePos := 0
	runePos := 0

	for _, p := range protected {
		if p.start > bytePos {
			pre := text[bytePos:p.start]
			parts := splitBySeparators(pre, separators, chunkSize)
			runeOffset := runePos
			for _, part := range parts {
				partRuneLen := runeLen(part)
				units = append(units, splitUnit{
					text:  part,
					start: runeOffset,
					end:   runeOffset + partRuneLen,
				})
				runeOffset += partRuneLen
			}
			runePos += runeLen(pre)
		}

		protText := text[p.start:p.end]
		protRuneLen := runeLen(protText)

		// 受保护内容过大时强制再切
		if protRuneLen > maxProtectedSize {
			// 在换行或空格处切成更小的块
			runes := []rune(protText)
			offset := 0
			for offset < len(runes) {
				chunkEnd := offset + maxProtectedSize
				if chunkEnd > len(runes) {
					chunkEnd = len(runes)
				} else {
					// 尝试在换行或空格处断开
					for i := chunkEnd - 1; i > offset && i > chunkEnd-200; i-- {
						if runes[i] == '\n' || runes[i] == ' ' {
							chunkEnd = i + 1
							break
						}
					}
				}

				chunkText := string(runes[offset:chunkEnd])
				chunkLen := chunkEnd - offset
				units = append(units, splitUnit{
					text:  chunkText,
					start: runePos + offset,
					end:   runePos + offset + chunkLen,
				})
				offset = chunkEnd
			}
		} else {
			// 常规情况：受保护内容保持单一单元
			units = append(units, splitUnit{
				text:  protText,
				start: runePos,
				end:   runePos + protRuneLen,
			})
		}
		runePos += protRuneLen
		bytePos = p.end
	}

	if bytePos < len(text) {
		remaining := text[bytePos:]
		parts := splitBySeparators(remaining, separators, chunkSize)
		runeOffset := runePos
		for _, part := range parts {
			partRuneLen := runeLen(part)
			units = append(units, splitUnit{
				text:  part,
				start: runeOffset,
				end:   runeOffset + partRuneLen,
			})
			runeOffset += partRuneLen
		}
	}

	return units
}

// mergeUnits 把切分单元合并为带重叠信息的块。
// 强制绝对最大块尺寸，防止超出下游限制（如向量化 API）。
// 仍生效的上下文表头（如 Markdown 表头）会前置到新块，
// 使每个块都自带表头上下文。
func mergeUnits(units []splitUnit, chunkSize, chunkOverlap int) []Chunk {
	if len(units) == 0 {
		return nil
	}

	const absoluteMaxSize = 7500

	ht := newHeaderTracker()

	var chunks []Chunk
	var current []splitUnit
	curLen := 0

	for _, u := range units {
		uLen := runeLen(u.text)

		// 单个单元超过绝对上限时再强制切小
		if uLen > absoluteMaxSize {
			// 先落盘当前累积的块
			if len(current) > 0 {
				chunks = append(chunks, buildChunk(current, len(chunks)))
				current = nil
				curLen = 0
			}

			// 超大单元也要更新表头状态
			ht.update(u.text)

			// 把超大单元切成更小的块
			runes := []rune(u.text)
			offset := 0
			for offset < len(runes) {
				chunkEnd := offset + absoluteMaxSize
				if chunkEnd > len(runes) {
					chunkEnd = len(runes)
				} else {
					for i := chunkEnd - 1; i > offset && i > chunkEnd-200; i-- {
						if runes[i] == '\n' || runes[i] == ' ' {
							chunkEnd = i + 1
							break
						}
					}
				}

				chunkText := string(runes[offset:chunkEnd])
				chunks = append(chunks, Chunk{
					Content: chunkText,
					Seq:     len(chunks),
					Start:   u.start + offset,
					End:     u.start + chunkEnd,
				})
				offset = chunkEnd
			}
			continue
		}

		// 更新表头跟踪
		ht.update(u.text)
		// 表格边界处先落盘，避免下一张表被合并进仍携带上一张表表头上下文的块
		if ht.headerEndedThisUnit && len(current) > 0 {
			chunks = append(chunks, buildChunk(current, len(chunks)))
			current = nil
			curLen = 0
		}
		headers := ht.getHeaders()
		headersLen := runeLen(headers)
		if headersLen > chunkSize {
			headers = ""
			headersLen = 0
		}

		// 加入本单元（并为下一块可能的表头预留空间）会超块大小时，先落盘当前块。
		if curLen+uLen+headersLen > chunkSize && len(current) > 0 {
			chunks = append(chunks, buildChunk(current, len(chunks)))

			// 从当前块尾部保留重叠
			current, curLen = computeOverlap(current, chunkOverlap, chunkSize, uLen)

			// 放不下"表头+下一单元"时进一步收缩重叠
			if headers != "" && headersLen+uLen <= chunkSize {
				for len(current) > 0 && curLen+uLen+headersLen > chunkSize {
					curLen -= runeLen(current[0].text)
					current = current[1:]
				}

				// 列名上下文尚未出现在重叠或下一单元中时，前置表头。
				overlapText := unitsText(current)
				if !headerAlreadyPresent(headers, overlapText, u.text) &&
					!headerColumnMismatch(headers, u.text) {
					startPos := u.start
					if len(current) > 0 {
						startPos = current[0].start
					}
					hUnit := splitUnit{text: headers, start: startPos, end: startPos}
					current = append([]splitUnit{hUnit}, current...)
					curLen += headersLen
				}
			}
		}

		// 加入本单元是否会超过绝对上限
		if curLen+uLen > absoluteMaxSize {
			if len(current) > 0 {
				chunks = append(chunks, buildChunk(current, len(chunks)))
				current = nil
				curLen = 0
			}
		}

		current = append(current, u)
		curLen += uLen
	}

	// 落盘剩余
	if len(current) > 0 {
		chunks = append(chunks, buildChunk(current, len(chunks)))
	}

	return chunks
}

// unitsText 把所有单元的文本拼接起来。
func unitsText(units []splitUnit) string {
	var sb strings.Builder
	for _, u := range units {
		sb.WriteString(u.text)
	}
	return sb.String()
}

// headerAlreadyPresent 判断表头的列名行是否已出现在重叠或下一单元中，
// 出现即返回 true，避免重复。
func headerAlreadyPresent(headers, overlapText, unitText string) bool {
	// 快路径：完整表头已在重叠或单元中
	if strings.Contains(overlapText, headers) || strings.Contains(unitText, headers) {
		return true
	}

	// 提取列名行（第一行有意义的非分隔行）。
	// 对改写过的表头 "| col1 | col2 |\n| --- | --- |\n"，第一行就是列名。
	colRow := headerColumnRow(headers)
	if colRow == "" {
		return false
	}

	return strings.Contains(overlapText, colRow) || strings.Contains(unitText, colRow)
}

// headerColumnRow 从表头字符串中提取列名行。
// 表头没有有意义的列名时返回空串。
func headerColumnRow(header string) string {
	for _, line := range strings.Split(header, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(line, "---") {
			continue
		}
		// 跳过只含竖线/空白的行（空表头行）
		onlyPipes := true
		for _, r := range line {
			if r != '|' && r != ' ' && r != '\t' {
				onlyPipes = false
				break
			}
		}
		if !onlyPipes {
			return line
		}
	}
	return ""
}

// buildChunk 把一组切分单元拼接成带序号与起止偏移的块。
func buildChunk(units []splitUnit, seq int) Chunk {
	var sb strings.Builder
	for _, u := range units {
		sb.WriteString(u.text)
	}
	return Chunk{
		Content: sb.String(),
		Seq:     seq,
		Start:   units[0].start,
		End:     units[len(units)-1].end,
	}
}

// computeOverlap 按块重叠配置从当前块尾部选出要带入下一块的单元及其长度。
func computeOverlap(current []splitUnit, chunkOverlap, chunkSize, nextLen int) ([]splitUnit, int) {
	if chunkOverlap <= 0 {
		return nil, 0
	}

	// 重叠计入下一块的总大小。当 incoming 单元已接近块预算时，
	// 收缩搜索窗口而不是生成超大的块。
	maxOverlap := chunkOverlap
	if remaining := chunkSize - nextLen; remaining < maxOverlap {
		maxOverlap = remaining
	}
	if maxOverlap <= 0 {
		return nil, 0
	}

	window := semanticOverlapWindow(current, maxOverlap+semanticOverlapLookbehind)
	if len(window) == 0 {
		return nil, 0
	}

	windowText := unitsText(window)
	// originalWindowStart 之前的坐标属于回看区。在"end 不含端点"的偏移约定下，
	// 要求 boundaryEnd >= originalWindowStart 等价于要求分隔符的最后一个
	// rune 位于 -1 或之后。
	originalWindowStart := runeLen(windowText) - maxOverlap
	if originalWindowStart < 0 {
		originalWindowStart = 0
	}
	boundaryEnd, ok := findSemanticOverlapBoundaryEndingAtOrAfter(windowText, originalWindowStart)
	if !ok {
		return nil, 0
	}

	overlap := trimUnitsPrefix(window, boundaryEnd)
	overlapLen := 0
	for _, u := range overlap {
		overlapLen += runeLen(u.text)
	}
	if overlapLen <= 0 || overlapLen > maxOverlap || strings.TrimSpace(unitsText(overlap)) == "" {
		return nil, 0
	}
	return overlap, overlapLen
}

// semanticOverlapWindow 从 current 尾部取至多 maxLen 个有源（source-backed）
// 的 rune。允许在第一个保留的 splitUnit 内部切片，使大段落内部的语义边界
// 仍可被发现。合成的零宽单元（例如重复表头）是硬屏障：跨过它们会破坏
// Start/End 与 Content 的源文本不变量。
func semanticOverlapWindow(current []splitUnit, maxLen int) []splitUnit {
	if maxLen <= 0 || len(current) == 0 {
		return nil
	}

	remaining := maxLen
	reversed := make([]splitUnit, 0, len(current))
	for i := len(current) - 1; i >= 0 && remaining > 0; i-- {
		u := current[i]
		uLen := runeLen(u.text)
		if uLen == 0 {
			continue
		}
		// 表头标记含生成文本但不占源文本区间。
		// 推导重叠后缀时不包含也不跨过它们。
		if u.start == u.end || u.end-u.start != uLen {
			break
		}

		if uLen <= remaining {
			reversed = append(reversed, u)
			remaining -= uLen
			continue
		}

		runes := []rune(u.text)
		start := uLen - remaining
		reversed = append(reversed, splitUnit{
			text:  string(runes[start:]),
			start: u.start + start,
			end:   u.end,
		})
		remaining = 0
	}

	if len(reversed) == 0 {
		return nil
	}
	window := make([]splitUnit, len(reversed))
	for i := range reversed {
		window[len(reversed)-1-i] = reversed[i]
	}
	return window
}

// findSemanticOverlapBoundary 返回选中分隔符之后的 rune 偏移。
// 受保护的 Markdown/代码/数学区域内的边界会被忽略；
// 边界之后只剩空白时同样无效。
func findSemanticOverlapBoundary(text string) (int, bool) {
	return findSemanticOverlapBoundaryEndingAtOrAfter(text, 0)
}

// findSemanticOverlapBoundaryEndingAtOrAfter 只对"end 不含端点偏移 ≥ minEnd"
// 的候选应用常规的优先级与最早位置规则。先过滤再比较，
// 防止更早但不合格的回看区分隔符掩盖更晚的合格边界。
func findSemanticOverlapBoundaryEndingAtOrAfter(text string, minEnd int) (int, bool) {
	runes := []rune(text)
	if len(runes) == 0 {
		return 0, false
	}
	if minEnd < 0 {
		minEnd = 0
	}
	if minEnd > len(runes) {
		return 0, false
	}

	protected := protectedSpansRune(text, protectedSpans(text))
	insideProtected := func(pos int) bool {
		for _, p := range protected {
			if pos < p.start {
				return false
			}
			if pos >= p.start && pos < p.end {
				return true
			}
		}
		return false
	}
	hasMeaningfulTail := func(end int) bool {
		return end >= 0 && end < len(runes) && strings.TrimSpace(string(runes[end:])) != ""
	}

	var best semanticOverlapBoundary
	found := false
	consider := func(start, end, priority int) {
		if start < 0 || end <= start || end < minEnd || end > len(runes) ||
			insideProtected(start) || !hasMeaningfulTail(end) {
			return
		}
		candidate := semanticOverlapBoundary{start: start, end: end, priority: priority}
		if !found || candidate.priority < best.priority ||
			(candidate.priority == best.priority && candidate.start < best.start) {
			best = candidate
			found = true
		}
	}

	// 标记段落分隔的 rune，使其中的换行不再被重复识别为更低优先级的换行候选。
	paragraphRune := make([]bool, len(runes))
	for i := 0; i < len(runes); i++ {
		switch {
		case i+3 < len(runes) && runes[i] == '\r' && runes[i+1] == '\n' &&
			runes[i+2] == '\r' && runes[i+3] == '\n':
			consider(i, i+4, 1)
			for j := i; j < i+4; j++ {
				paragraphRune[j] = true
			}
			i += 3
		case i+1 < len(runes) && runes[i] == '\n' && runes[i+1] == '\n':
			consider(i, i+2, 1)
			paragraphRune[i], paragraphRune[i+1] = true, true
			i++
		}
	}

	for i := 0; i < len(runes); i++ {
		if paragraphRune[i] {
			continue
		}
		if runes[i] == '\r' && i+1 < len(runes) && runes[i+1] == '\n' && !paragraphRune[i+1] {
			consider(i, i+2, 2)
			i++
			continue
		}
		if runes[i] == '\n' {
			consider(i, i+1, 2)
		}
	}

	for i := 0; i < len(runes); i++ {
		switch runes[i] {
		case '。', '？', '！':
			consider(i, i+1, 3)
		case '.', '?', '!':
			if i+1 < len(runes) && runes[i+1] == ' ' {
				consider(i, i+2, 3)
			}
		}
	}

	if !found {
		return 0, false
	}
	return best.end, true
}

// trimUnitsPrefix 移除前 prefixLen 个源 rune，同时保留剩余单元的原始位置。
// prefixLen 相对 unitsText 而言。
func trimUnitsPrefix(units []splitUnit, prefixLen int) []splitUnit {
	if prefixLen <= 0 {
		out := make([]splitUnit, len(units))
		copy(out, units)
		return out
	}

	remaining := prefixLen
	out := make([]splitUnit, 0, len(units))
	for _, u := range units {
		uLen := runeLen(u.text)
		if remaining >= uLen {
			remaining -= uLen
			continue
		}
		if remaining > 0 {
			runes := []rune(u.text)
			u.text = string(runes[remaining:])
			u.start += remaining
			remaining = 0
		}
		out = append(out, u)
	}
	return out
}

// mapChildrenToSource 把 parent.Content 内的偏移换算成文档偏移。
// 父块可能以不占源文本位置的合成表头开头。该上下文保留在 Content 中，
// 但不参与跨度换算；只含合成前缀的子块直接丢弃。
func mapChildrenToSource(parent Chunk, children []Chunk) []Chunk {
	offset := parent.End - runeLen(parent.Content)
	out := children[:0]
	for _, child := range children {
		child.Start = max(parent.Start, offset+child.Start)
		child.End += offset
		if child.End <= child.Start {
			continue
		}
		out = append(out, child)
	}
	return out
}

// mergeFittingTableSpans 把相邻表格行保护段合并为整表原子段（2026-12-12）。
// 背景：表格逐行保护下，pack 在块大小上限处可落在行间隙——「表头留在上一
// 块、表体进下一块」的半张表（真实接口规范文档召回对拍实证：接口示例表的
// URI/表头行与请求/返回示例行分属两块，召回只有半张）。WeKnora 服务端的
// 等效行为由 anydoc 输出形态保证（每张小表整体单行，节边界即断点）；合并
// ≤chunkSize 的连续表格行为原子段后，切分边界只能落在表格之外，召回形态
// 对齐。仅合并以 "|" 开头、换行分隔的连续行段且整表 ≤maxLen；超限大表保持
// 逐行保护（行级切分 + 表头前置），不做部分合并、不产生超限原子段。
func mergeFittingTableSpans(text string, spans []span, maxLen int) []span {
	if len(spans) < 2 || maxLen <= 0 {
		return spans
	}
	var out []span
	i := 0
	for i < len(spans) {
		cur := spans[i]
		if text[cur.start] != '|' {
			out = append(out, cur)
			i++
			continue
		}
		j := i
		for j+1 < len(spans) &&
			text[spans[j+1].start] == '|' &&
			spans[j+1].start-spans[j].end <= 1 { // 仅换行分隔的连续行
			j++
		}
		// 整段连续表格行（从行首起）≤maxLen → 合并为一个原子段；
		// 超限 → 整段保持逐行（防止后缀子段被合并改变既有切分边界）
		if j > i && spans[j].end-cur.start <= maxLen {
			cur.end = spans[j].end
			out = append(out, cur)
			i = j + 1
			continue
		}
		for k := i; k <= j; k++ {
			out = append(out, spans[k])
		}
		i = j + 1
	}
	return out
}
