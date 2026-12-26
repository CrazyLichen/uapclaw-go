package compressor

import (
	"context"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
)

// TestRoundLevelCompressor_TriggerAddMessages禁用开关 验证临时禁用/恢复语义。
func TestRoundLevelCompressor_TriggerAddMessages禁用开关(t *testing.T) {
	cfg := NewRoundLevelCompressorConfig()
	cfg.TriggerContextRatio = 0.01
	rlc, err := NewRoundLevelCompressor(cfg, WithRoundLevelModel(&llm.Model{}))
	if err != nil {
		t.Fatalf("NewRoundLevelCompressor: %v", err)
	}
	if rlc.TriggerAddMessagesDisabled() {
		t.Fatal("默认不得禁用")
	}
	rlc.SetTriggerAddMessagesDisabled(true)
	if !rlc.TriggerAddMessagesDisabled() {
		t.Fatal("设置禁用失败")
	}
	triggered, err := rlc.TriggerAddMessages(context.Background(), nil, nil)
	if err != nil || triggered {
		t.Fatalf("禁用时 TriggerAddMessages 必须返回 (false,nil), got (%v,%v)", triggered, err)
	}
	rlc.SetTriggerAddMessagesDisabled(false)
	if rlc.TriggerAddMessagesDisabled() {
		t.Fatal("恢复失败")
	}
}
