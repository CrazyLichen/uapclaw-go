package iface

import (
	llm_schema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// ContextUsageStaleKey 消息 metadata 上的"用量记录已过期"标记键
	ContextUsageStaleKey = "context_usage_stale"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// InvalidateUsageMetadata 给保留消息里带用量的 assistant 打"过期"标记。
// provider 上报的 usage 是"那条 assistant 之前全部输入"的累计基线；
// 一旦上下文被改写（替换/弹出/压缩/换模型/恢复快照），旧基线不再描述当前前缀，
// 必须作废，否则统计会一直沿用压缩前的数字。
// Python: ContextUtils.invalidate_usage_metadata()
func InvalidateUsageMetadata(messages []llm_schema.BaseMessage) {
	for _, message := range messages {
		assistant, ok := message.(*llm_schema.AssistantMessage)
		if !ok || assistant.UsageMetadata == nil {
			continue
		}
		metadata := assistant.GetMetadata()
		if metadata == nil {
			metadata = map[string]any{}
		}
		metadata[ContextUsageStaleKey] = true
		assistant.SetMetadata(metadata)
	}
}

// HasValidUsageMetadata 判断某条消息的用量记录是否仍描述其前缀。
// 三个条件同时满足才算有效：是 assistant、有用量、总量为正、且未被打过期标记。
// Python: ContextUtils.has_valid_usage_metadata()
func HasValidUsageMetadata(message llm_schema.BaseMessage) bool {
	assistant, ok := message.(*llm_schema.AssistantMessage)
	if !ok || assistant.UsageMetadata == nil || assistant.UsageMetadata.TotalTokens <= 0 {
		return false
	}
	metadata := assistant.GetMetadata()
	if metadata == nil {
		return true
	}
	stale, _ := metadata[ContextUsageStaleKey].(bool)
	return !stale
}

