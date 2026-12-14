// heading_hierarchy.go 维护 Markdown 标题的嵌套层级，供标题感知的分块器
// （heading_splitter.go）给每个块前置面包屑，例如
// "# Top > ## Section > ### Subsection"。
//
// 思路上与 header_tracker.go（用 start/end 钩子跟踪表头）类似，但 Markdown
// 标题没有显式的结束标记——它由下一个同级或更浅的标题结束。header_tracker.go
// 的钩子抽象不适合这种模式，因此这里用显式的层级栈来建模。
package chunking

import "strings"

// HeadingHierarchy 按层级（1..6）维护当前生效的 Markdown 标题栈。压入一个
// N 级标题时会弹出所有层级 >= N 的条目，因为旧的兄弟/后代标题已不在生效范围。
type HeadingHierarchy struct {
	// stack[i] 保存第 i+1 级的标题文本（stack[0] 即 H1）。
	// 超过当前最深生效层级的条目为空字符串。
	stack [6]string
	depth int // 当前最深生效层级（无生效标题时为 0）
}

// NewHeadingHierarchy 创建一个空的层级栈。
func NewHeadingHierarchy() *HeadingHierarchy {
	return &HeadingHierarchy{}
}

// Observe 解析 line：若是 Markdown 标题则更新层级栈。识别到标题时返回
// (级别, 标题文本)，否则返回 (0, "")。围栏代码块内形似标题的行不会在这里
// 被识别——调用方必须避免把代码块内容喂给 Observe（标题分块器已做此处理）。
func (h *HeadingHierarchy) Observe(line string) (int, string) {
	m := MarkdownHeadingPattern.FindStringSubmatch(line)
	if m == nil {
		return 0, ""
	}
	level := len(m[1])
	if level < 1 || level > 6 {
		return 0, ""
	}
	heading := strings.TrimSpace(m[2])
	// 覆盖本层级并清空更深的条目——旧同级/后代标题已不在生效范围。
	h.stack[level-1] = heading
	for i := level; i < 6; i++ {
		h.stack[i] = ""
	}
	if level > h.depth {
		h.depth = level
	} else {
		// 重新计算深度：刚压入更浅的标题时深度可能变小。
		h.depth = 0
		for i := 0; i < 6; i++ {
			if h.stack[i] != "" {
				h.depth = i + 1
			}
		}
	}
	return level, heading
}

// Breadcrumb 返回当前标题路径，用 " > " 连接，例如
// "Chapter 1 > Section 2 > Subsection a"。无生效标题时返回 ""。
func (h *HeadingHierarchy) Breadcrumb() string {
	if h.depth == 0 {
		return ""
	}
	parts := make([]string, 0, h.depth)
	for i := 0; i < h.depth; i++ {
		if h.stack[i] != "" {
			parts = append(parts, h.stack[i])
		}
	}
	return strings.Join(parts, " > ")
}

// BreadcrumbWithHashes 返回带原始 `#` 前缀的路径，可作为上下文头嵌回块
// 内容。示例："# Chapter 1\n## Section 2\n### Subsection a"
func (h *HeadingHierarchy) BreadcrumbWithHashes() string {
	if h.depth == 0 {
		return ""
	}
	var sb strings.Builder
	for i := 0; i < h.depth; i++ {
		if h.stack[i] == "" {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(strings.Repeat("#", i+1))
		sb.WriteByte(' ')
		sb.WriteString(h.stack[i])
	}
	return sb.String()
}

// Depth 返回当前最深生效的标题层级。
func (h *HeadingHierarchy) Depth() int { return h.depth }

// Reset 清空全部状态。
func (h *HeadingHierarchy) Reset() {
	for i := range h.stack {
		h.stack[i] = ""
	}
	h.depth = 0
}
