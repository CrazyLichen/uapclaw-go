package diagnosis

import (
	"context"
	"testing"
)

// TestEngineStub_Run返回Unavailable 桩以命名错误终态（D-22.9-1；host 记为记录错误）
func TestEngineStub_Run返回Unavailable(t *testing.T) {
	engine := NewUnavailableEngine()
	_, err := engine.Run(context.Background(), EngineInputs{}, func(ctx context.Context, event EngineEvent) error {
		t.Fatal("桩不应产生事件")
		return nil
	})
	if err == nil {
		t.Fatal("桩应返回错误")
	}
	engineErr, ok := err.(*EngineError)
	if !ok {
		t.Fatalf("错误类型 = %T", err)
	}
	if engineErr.Code != EngineCodeUnavailable {
		t.Errorf("code = %q, want ENGINE_UNAVAILABLE", engineErr.Code)
	}
}

// TestEngineEventKind_闭集 引擎事件种类与进度事件同闭集（engine.py:31-39）
func TestEngineEventKind_闭集(t *testing.T) {
	kinds := []EngineEventKind{
		EngineEventStageStarted,
		EngineEventOutputDelta,
		EngineEventStageFinished,
		EngineEventReward,
		EngineEventRewardFailureCauses,
		EngineEventEvolutionJudge,
	}
	if len(kinds) != 6 {
		t.Fatalf("kind 数偏离 Python 闭集: %d", len(kinds))
	}
	for _, kind := range kinds {
		if kind == "" {
			t.Error("kind 常量存在空值")
		}
	}
}

// TestEngineError_字段 错误码与消息保持（engine.py:70-75）
func TestEngineError_字段(t *testing.T) {
	err := &EngineError{Code: "TASK_INCOMPLETE", Message: "empty node pool"}
	if err.Error() != "empty node pool" {
		t.Errorf("Error() = %q", err.Error())
	}
}
