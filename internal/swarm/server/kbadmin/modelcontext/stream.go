// stream.go 管理流式安全的句柄解码：共享的后缀扣留原语、构建其上的
// 各空间解码器，以及以唯一安全顺序应用全部阶段的组合公开 StreamDecoder。
package modelcontext

import "strings"

// streamHold 是"绝不吐出半截模型句柄"的解码器共享原语：
// 每次 Feed 扣留一段仍可能在下一个 provider 分块中长成句柄的尾部字节，
// 并对已释放的部分应用该空间专属的解码。flush 决定流关闭时仍被扣留的
// 后缀如何处置。
type streamHold struct {
	pending string
	holdLen func(combined string) int    // 需扣留的尾部字节数
	emit    func(released string) string // 应用于已释放文本的解码
	flush   func(pending string) string  // 流结束时的处置
}

// Feed 推入一段流式文本，扣留可能是半截句柄的尾部并解码已释放部分。
func (h *streamHold) Feed(chunk string) string {
	combined := h.pending + chunk
	h.pending = ""
	if combined == "" {
		return ""
	}
	if hold := h.holdLen(combined); hold > 0 && hold <= len(combined) {
		h.pending = combined[len(combined)-hold:]
		combined = combined[:len(combined)-hold]
	}
	return h.emit(combined)
}

// Flush 流结束时输出扣留的尾部内容。
func (h *streamHold) Flush() string {
	pending := h.pending
	h.pending = ""
	return h.flush(pending)
}

// HandleStreamDecoder 还原 HandleTable 值，且不泄漏被 provider 分块切断的
// 句柄。
type HandleStreamDecoder struct {
	table *HandleTable
	hold  streamHold
}

// NewHandleStreamDecoder 创建句柄流式解码器。
func NewHandleStreamDecoder(table *HandleTable) *HandleStreamDecoder {
	return &HandleStreamDecoder{table: table, hold: streamHold{
		holdLen: func(combined string) int {
			start := len(combined)
			for start > 0 && isHandleTokenByte(combined[start-1]) {
				start--
			}
			tail := combined[start:]
			// 前缀构造后不可变，无需加锁。
			if couldBeNumericHandle(tail, table.table.prefix) {
				return len(tail)
			}
			return 0
		},
		emit:  table.DecodeKnownText,
		flush: table.DecodeKnownText,
	}}
}

// Feed 推入一段流式文本并返回已释放部分。
func (d *HandleStreamDecoder) Feed(chunk string) string {
	if d == nil || d.table == nil {
		return chunk
	}
	return d.hold.Feed(chunk)
}

// Flush 流结束时输出剩余扣留内容。
func (d *HandleStreamDecoder) Flush() string {
	if d == nil || d.table == nil {
		return ""
	}
	return d.hold.Flush()
}

// isHandleTokenByte 判断字节是否为句柄可用字符。
func isHandleTokenByte(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z' ||
		value >= '0' && value <= '9' || value == '-' || value == '_'
}

// couldBeNumericHandle 判断文本是否可能是以指定前缀开头的数字句柄。
func couldBeNumericHandle(value, prefix string) bool {
	if value == "" || prefix == "" {
		return false
	}
	if strings.HasPrefix(prefix, value) {
		return true
	}
	if !strings.HasPrefix(value, prefix) || len(value) == len(prefix) {
		return false
	}
	for _, char := range value[len(prefix):] {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

// allDigits 判断文本是否全部由数字组成。
func allDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

// StreamDecoder 组合资源还原、源引用展开、源句柄展开、issue 句柄解码与
// 孤儿过滤，使调用方无法拆散句柄处理或以错误的顺序应用各阶段。
type StreamDecoder struct {
	sources *citationStreamExpander
	handles *sourceHandleStreamDecoder
	// 适配偏差 D-KB-T-7：resources/issues/mcpServers/mcpTools/orphans 五路
	// 属 resources/MCP/agent 工具循环面，不移植（WK stream.go StreamDecoder
	// 七路级联的精简版）。
}

// Feed 依次通过各处理阶段后返回可安全输出的文本。
func (d *StreamDecoder) Feed(chunk string) string {
	if d == nil {
		return chunk
	}
	if d.sources != nil {
		chunk = d.sources.Feed(chunk)
	}
	if d.handles != nil {
		chunk = d.handles.Feed(chunk)
	}
	return chunk
}

// Flush 依次冲洗各阶段剩余内容并保持阶段顺序。
func (d *StreamDecoder) Flush() string {
	if d == nil {
		return ""
	}
	// 每个阶段的尾部必须先穿过后续阶段，再让那些阶段 flush 自己的 pending
	// 后缀；否则被前一阶段尾部补全的句柄会绕过后续解码。
	var tail string
	if d.sources != nil {
		tail = d.sources.Feed(tail) + d.sources.Flush()
	}
	if d.handles != nil {
		tail = d.handles.Feed(tail) + d.handles.Flush()
	}
	return tail
}
