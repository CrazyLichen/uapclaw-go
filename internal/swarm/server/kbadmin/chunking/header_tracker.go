// Package chunker——header_tracker.go 实现文档切分中的上下文表头跟踪，
// 移植自 docreader/splitter/header_hook.py。
//
// 大 Markdown 表格被切到多个块时，首块之后的块会丢失表头上下文。
// headerTracker 检测表头，并通知合并逻辑把表头前置到后续块。
package chunking

import (
	"regexp"
	"sort"
	"strings"
)

// headerTrackerHook 定义检测上下文表头的模式对。
// startPattern 匹配某单元文本时，该文本成为"生效表头"；
// 直到后续某个单元匹配 endPattern 才失效。
type headerTrackerHook struct {
	startPattern *regexp.Regexp
	endPattern   *regexp.Regexp
	priority     int
}

// headerTracker 维护各切分单元之间生效表头的状态。
type headerTracker struct {
	hooks         []headerTrackerHook
	activeHeaders map[int]string // priority -> 表头文本
	endedHeaders  map[int]bool   // 已结束的优先级
	pendingExtend map[int]bool   // 列名为空、等待首个数据行的表头
	// pendingTableBreak 在表格行单元以段落分隔结束时置位
	// （表与表之间的空行已被 \n\n 切分消费）。表头保持生效直到看到下一单元，
	// 以便识别新表格。
	pendingTableBreak bool
	// headerEndedThisUnit 通知 mergeUnits：新表格开始（列数不匹配、或
	// pendingTableBreak + 表格行）时，在当前单元之前先落盘。
	headerEndedThisUnit bool
}

// ──────────────────────────── 常量 ────────────────────────────
// markdownTableHookPriority 与 DEFAULT_CONFIGS / defaultHeaderHooks 的表格钩子对应。
const markdownTableHookPriority = 15

// ──────────────────────────── 全局变量 ────────────────────────────
// defaultHeaderHooks 返回与 docreader/splitter/header_hook.py 的 Python
// 默认值一致的表头跟踪钩子。
var defaultHeaderHooks = []headerTrackerHook{
	{
		// Markdown 表格：表头行 + 分隔行（如 "| A | B |\n| --- | --- |\n"）
		startPattern: regexp.MustCompile(`(?si)^\s*(?:\|[^|\n]*)+[\r\n]+\s*(?:\|\s*:?-{3,}:?\s*)+\|?[\r\n]+$`),
		// 空行/纯空白行，或不是以 | 或空白开头的行
		endPattern: regexp.MustCompile(`(?si)^\s*$|^\s*[^|\s].*$`),
		priority:   15,
	},
}

// tableRowPattern 匹配单个 Markdown 表格行："| cell | cell | ... |\n"
var tableRowPattern = regexp.MustCompile(`(?m)^\s*(?:\|[^|\n]*)+\|\s*$`)

// ──────────────────────────── 非导出函数 ────────────────────────────
func newHeaderTracker() *headerTracker {
	return &headerTracker{
		hooks:         defaultHeaderHooks,
		activeHeaders: make(map[int]string),
		endedHeaders:  make(map[int]bool),
		pendingExtend: make(map[int]bool),
	}
}

// update 检查切分文本中的表头开始/结束标记并更新内部状态。
func (ht *headerTracker) update(split string) {
	ht.headerEndedThisUnit = false

	if ht.pendingTableBreak {
		ht.pendingTableBreak = false
		if _, active := ht.activeHeaders[markdownTableHookPriority]; active {
			if firstTableRowColumnCount(split) > 0 {
				ht.clearTableHeader()
				ht.headerEndedThisUnit = true
			} else {
				ht.clearTableHeader()
			}
		}
	}

	// 1. 检查当前生效表头的结束标记
	for _, hook := range ht.hooks {
		if _, active := ht.activeHeaders[hook.priority]; active {
			if hook.endPattern.MatchString(split) {
				ht.endedHeaders[hook.priority] = true
				delete(ht.activeHeaders, hook.priority)
				delete(ht.pendingExtend, hook.priority)
			}
		}
	}

	// 1b. 段落切分会消费表与表之间的空行。在 "| last row |\n\n" 之后标记
	// 待决断行，并在下一单元上裁决；新表格行列数与生效表头不同时同样结束。
	if _, active := ht.activeHeaders[markdownTableHookPriority]; active {
		if !ht.pendingExtend[markdownTableHookPriority] {
			if splitEndsWithParagraphBreak(split) {
				ht.pendingTableBreak = true
			} else {
				ht.endTableHeaderOnColumnMismatch(split)
			}
		}
	}

	// 2. 表头列名行为空（如 "||"）时，用首个数据行作为列名重建
	//    规范的 Markdown 表头。
	//
	//    前： "||"           + "| --- | --- |\n"
	//    后： "| col1 | col2 |\n" + "| --- | --- |\n"
	for p := range ht.pendingExtend {
		if _, active := ht.activeHeaders[p]; active && tableRowPattern.MatchString(split) {
			sep := extractSeparatorLine(ht.activeHeaders[p])
			ht.activeHeaders[p] = split + sep
		}
		delete(ht.pendingExtend, p)
	}

	// 3. 检查新的表头开始标记（只看既未生效也未结束过的钩子）
	for _, hook := range ht.hooks {
		if _, active := ht.activeHeaders[hook.priority]; active {
			continue
		}
		if ht.endedHeaders[hook.priority] {
			continue
		}
		if loc := hook.startPattern.FindString(split); loc != "" {
			ht.activeHeaders[hook.priority] = loc
			if isEmptyTableHeaderRow(loc) {
				ht.pendingExtend[hook.priority] = true
			}
		}
	}

	// 4. 所有表头都结束时清空 ended 集合，让后续表格能再次被跟踪
	if len(ht.activeHeaders) == 0 {
		for k := range ht.endedHeaders {
			delete(ht.endedHeaders, k)
		}
	}
}

// getHeaders 返回所有生效表头按优先级降序拼接的结果。
func (ht *headerTracker) getHeaders() string {
	if len(ht.activeHeaders) == 0 {
		return ""
	}

	type entry struct {
		priority int
		text     string
	}
	entries := make([]entry, 0, len(ht.activeHeaders))
	for p, t := range ht.activeHeaders {
		entries = append(entries, entry{p, t})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].priority > entries[j].priority
	})

	parts := make([]string, len(entries))
	for i, e := range entries {
		parts[i] = e.text
	}
	return strings.Join(parts, "\n")
}

// isEmptyTableHeaderRow 检查表头行（分隔行之前那行）是否只含竖线与空白——
// 即列名为空。MarkItDown 等转换器常产出如下表格：
//
//	||
//	| --- | --- |
//	| real column A | real column B |
func isEmptyTableHeaderRow(header string) bool {
	idx := strings.IndexByte(header, '\n')
	if idx < 0 {
		return false
	}
	row := strings.TrimSpace(header[:idx])
	for _, r := range row {
		if r != '|' && r != ' ' && r != '\t' {
			return false
		}
	}
	return true
}

// extractSeparatorLine 从表头字符串中返回分隔行（如 "| --- | --- |\n"），
// 即包含 "---" 的那一行。
func extractSeparatorLine(header string) string {
	for _, line := range strings.Split(header, "\n") {
		if strings.Contains(line, "---") {
			return line + "\n"
		}
	}
	return ""
}

// clearTableHeader 清除当前跟踪的表头，并标记表头已结束。
func (ht *headerTracker) clearTableHeader() {
	ht.endedHeaders[markdownTableHookPriority] = true
	delete(ht.activeHeaders, markdownTableHookPriority)
	delete(ht.pendingExtend, markdownTableHookPriority)
}

// endTableHeaderOnColumnMismatch 当新行与表头列数不一致时结束表头跟踪。
func (ht *headerTracker) endTableHeaderOnColumnMismatch(split string) {
	header, ok := ht.activeHeaders[markdownTableHookPriority]
	if !ok {
		return
	}
	rowCols := firstTableRowColumnCount(split)
	headerCols := headerTableColumnCount(header)
	if rowCols > 0 && headerCols > 0 && rowCols != headerCols {
		ht.clearTableHeader()
		ht.headerEndedThisUnit = true
	}
}

// splitEndsWithParagraphBreak 判断分块文本是否以空行（段落分隔）结尾。
func splitEndsWithParagraphBreak(split string) bool {
	trimmed := strings.TrimRight(split, " \t\r")
	return strings.HasSuffix(trimmed, "\n\n") || strings.HasSuffix(trimmed, "\r\n\r\n")
}

// tableRowColumnCount 统计表格行的列数（按未转义竖线切分）。
func tableRowColumnCount(line string) int {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "|") {
		return 0
	}
	parts := splitTableCells(line)
	if len(parts) > 0 && strings.TrimSpace(parts[0]) == "" {
		parts = parts[1:]
	}
	if len(parts) > 0 && strings.TrimSpace(parts[len(parts)-1]) == "" {
		parts = parts[:len(parts)-1]
	}
	return len(parts)
}

// splitTableCells 在单元格分隔符处切开表格行。与 GFM 一致，
// 转义的 `\|` 属于单元格内文本，因此含转义竖线的行仍能与表头对齐宽度。
func splitTableCells(line string) []string {
	var parts []string
	start, backslashes := 0, 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '\\':
			backslashes++
			continue
		case '|':
			if backslashes%2 == 0 {
				parts = append(parts, line[start:i])
				start = i + 1
			}
		}
		backslashes = 0
	}
	return append(parts, line[start:])
}

// firstTableRowColumnCount 返回文本中第一条表格行的列数。
func firstTableRowColumnCount(text string) int {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && tableRowPattern.MatchString(line) {
			return tableRowColumnCount(line)
		}
	}
	return 0
}

// headerTableColumnCount 返回表头文本中第一行有效表格行的列数。
func headerTableColumnCount(header string) int {
	for _, line := range strings.Split(header, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(line, "---") {
			continue
		}
		if n := tableRowColumnCount(line); n > 0 {
			return n
		}
	}
	return 0
}

// headerColumnMismatch 判断下一个切分单元是否开启了与生效 Markdown 表头
// 列数不同的新表格。
func headerColumnMismatch(headers, nextUnit string) bool {
	headerCols := headerTableColumnCount(headers)
	rowCols := firstTableRowColumnCount(nextUnit)
	return headerCols > 0 && rowCols > 0 && headerCols != rowCols
}
