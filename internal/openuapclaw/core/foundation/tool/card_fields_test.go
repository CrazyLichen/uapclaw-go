package tool

import "testing"

// TestToolCard_幂等与并行默认语义 验证新增字段的 Python 默认语义。
func TestToolCard_幂等与并行默认语义(t *testing.T) {
	card := NewToolCard("demo", "demo tool", nil, nil)
	if card.IsIdempotent() {
		t.Fatal("idempotent 安全默认必须为 false（Py ToolCard.idempotent default False）")
	}
	if !card.IsParallelSafe() {
		t.Fatal("parallel_safe 未设置时默认 true（Py default True）")
	}
	f := false
	card.Idempotent = true
	card.ParallelSafe = &f
	if !card.IsIdempotent() || card.IsParallelSafe() {
		t.Fatal("显式字段应生效")
	}
	var nilCard *ToolCard
	if nilCard.IsIdempotent() || !nilCard.IsParallelSafe() {
		t.Fatal("nil 卡片应按 Python 默认语义处理")
	}
}
