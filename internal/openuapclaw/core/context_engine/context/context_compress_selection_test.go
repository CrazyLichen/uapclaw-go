package context

import (
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
)

// TestIsOffloadProcessor 验证 offload 判定（对齐 Python is_offload_processor 类型名含 offload）。
func TestIsOffloadProcessor(t *testing.T) {
	if !IsOffloadProcessor(&mockProcessor{processorType: "MessageSummaryOffloader"}) {
		t.Fatal("MessageSummaryOffloader 应判定为 offload 处理器")
	}
	if IsOffloadProcessor(&mockProcessor{processorType: "RoundLevelCompressor"}) {
		t.Fatal("RoundLevelCompressor 不应判定为 offload 处理器")
	}
}

// TestCompressContextSelection_TwoPassOrder 验证压缩两趟选择顺序与白名单过滤。
// Python: context.py:449-458 先 offload_only 再 compression_only，合并 [offload..., compression...]。
func TestCompressContextSelection_TwoPassOrder(t *testing.T) {
	offloader := &mockProcessor{processorType: "MessageSummaryOffloader"}
	roundLevel := &mockProcessor{processorType: "RoundLevelCompressor"}
	dialogue := &mockProcessor{processorType: "DialogueCompressor"}
	// 挂载顺序故意把 compressor 放在 offloader 前面，验证合并后 offload 仍先执行
	mc := newTestSessionModelContext(func(o *testContextOpts) {
		o.processors = []iface.ContextProcessor{roundLevel, offloader, dialogue}
	})

	whitelist := []string{"MessageSummaryOffloader", "RoundLevelCompressor"}
	offload := mc.selectProcessors(whitelist, false, true)
	compression := mc.selectProcessors(whitelist, true, false)
	processors := append(offload, compression...)
	if len(processors) != 2 {
		t.Fatalf("期望 2 个处理器，实际 %d", len(processors))
	}
	if processors[0].ProcessorType() != "MessageSummaryOffloader" {
		t.Errorf("offload 应先执行，实际首个=%s", processors[0].ProcessorType())
	}
	if processors[1].ProcessorType() != "RoundLevelCompressor" {
		t.Errorf("第二应为 RoundLevelCompressor，实际=%s", processors[1].ProcessorType())
	}
}

// TestCompressContextSelection_WhitelistNilVsEmpty 验证 nil 不筛、显式空列表返回空集合。
// Python: processor_types is not None 才做白名单过滤。
func TestCompressContextSelection_WhitelistNilVsEmpty(t *testing.T) {
	offloader := &mockProcessor{processorType: "MessageSummaryOffloader"}
	roundLevel := &mockProcessor{processorType: "RoundLevelCompressor"}
	plain := &mockProcessor{processorType: "PlainProcessor"}
	mc := newTestSessionModelContext(func(o *testContextOpts) {
		o.processors = []iface.ContextProcessor{offloader, roundLevel, plain}
	})

	all := append(
		mc.selectProcessors(nil, false, true),
		mc.selectProcessors(nil, true, false)...,
	)
	if len(all) != 2 {
		t.Fatalf("nil 白名单应选出 offload+compression 共 2 个，实际 %d", len(all))
	}
	if got := append(
		mc.selectProcessors([]string{}, false, true),
		mc.selectProcessors([]string{}, true, false)...,
	); len(got) != 0 {
		t.Fatalf("显式空白名单应返回空集合，实际 %d", len(got))
	}
}
