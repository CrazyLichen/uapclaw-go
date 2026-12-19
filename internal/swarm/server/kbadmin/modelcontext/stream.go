// stream.go owns streaming-safe handle decoding: the shared suffix-hold
// primitive, the per-space decoders built on it, and the composed public
// StreamDecoder that applies every stage in the only safe order.
package modelcontext

import "strings"

// streamHold is the shared primitive for decoders that must never emit a
// partial model handle: each Feed withholds a trailing byte run that could
// still grow into a handle in the next provider chunk, and applies the
// space-specific decode to everything released. flush decides what happens to
// a suffix still held when the stream closes.
type streamHold struct {
	pending string
	holdLen func(combined string) int    // trailing bytes to withhold
	emit    func(released string) string // decode applied to released text
	flush   func(pending string) string  // end-of-stream disposition
}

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

func (h *streamHold) Flush() string {
	pending := h.pending
	h.pending = ""
	return h.flush(pending)
}

// HandleStreamDecoder restores HandleTable values without leaking a handle
// split across provider chunks.
type HandleStreamDecoder struct {
	table *HandleTable
	hold  streamHold
}

func NewHandleStreamDecoder(table *HandleTable) *HandleStreamDecoder {
	return &HandleStreamDecoder{table: table, hold: streamHold{
		holdLen: func(combined string) int {
			start := len(combined)
			for start > 0 && isHandleTokenByte(combined[start-1]) {
				start--
			}
			tail := combined[start:]
			// The prefix is immutable after construction, so no lock is needed.
			if couldBeNumericHandle(tail, table.table.prefix) {
				return len(tail)
			}
			return 0
		},
		emit:  table.DecodeKnownText,
		flush: table.DecodeKnownText,
	}}
}

func (d *HandleStreamDecoder) Feed(chunk string) string {
	if d == nil || d.table == nil {
		return chunk
	}
	return d.hold.Feed(chunk)
}

func (d *HandleStreamDecoder) Flush() string {
	if d == nil || d.table == nil {
		return ""
	}
	return d.hold.Flush()
}

func isHandleTokenByte(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z' ||
		value >= '0' && value <= '9' || value == '-' || value == '_'
}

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

// StreamDecoder composes resource restoration, source-citation expansion,
// source-handle expansion, issue-handle decoding and orphan filtering so callers cannot split handle
// processing or apply stages in the wrong order.
type StreamDecoder struct {
	sources *citationStreamExpander
	handles *sourceHandleStreamDecoder
	// 适配偏差 D-KB-T-7：resources/issues/mcpServers/mcpTools/orphans 五路
	// 属 resources/MCP/agent 工具循环面，不移植（WK stream.go StreamDecoder
	// 七路级联的精简版）。
}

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

func (d *StreamDecoder) Flush() string {
	if d == nil {
		return ""
	}
	// Each stage's tail must be fed THROUGH the later stages before those
	// stages flush their own pending suffix, otherwise a handle completed by
	// an earlier stage's tail would bypass later decoding.
	var tail string
	if d.sources != nil {
		tail = d.sources.Feed(tail) + d.sources.Flush()
	}
	if d.handles != nil {
		tail = d.handles.Feed(tail) + d.handles.Flush()
	}
	return tail
}
