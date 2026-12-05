package state

// History 共享件：History ↔ BaseMessage 转换 + 真实 SessionModelContext 装配。
// 对应 Python：无（Go 侧 31.6 新增域件，spec 2026-12-05 §4.3）。
//
// 单一事实源：同一个 HistoryToMessages 转换喂两个消费方——
// AgentNode 上下文播种（DeepAgent.CreateNewContextEngine）与
// kbsearch QueryRewriter 历史源（本文件装配的真实 SessionModelContext）。

import (
	cecontext "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/context"
	ceiface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/schema"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// HistoryToMessages 按事件顺序映射为 BaseMessage 切片（时序=append 顺序）。
// user 消息经 metadata 携带 history_stage/history_ts；assistant 消息无
// metadata 注入点（AssistantMessageOption 无 metadata 形态），溯源信息
// 由文本 [stage] 前缀承载。History 为空返回 nil。
func HistoryToMessages(h []HistoryEvent) []llmschema.BaseMessage {
	if len(h) == 0 {
		return nil
	}
	msgs := make([]llmschema.BaseMessage, 0, len(h))
	for _, ev := range h {
		content := "[" + ev.Stage + "] " + ev.Text
		if ev.Role == "assistant" {
			msgs = append(msgs, llmschema.NewAssistantMessage(content))
		} else {
			meta := map[string]any{"history_stage": ev.Stage}
			if !ev.Timestamp.IsZero() {
				meta["history_ts"] = ev.Timestamp
			}
			msgs = append(msgs, llmschema.NewUserMessage(content, llmschema.WithMetadata(meta)))
		}
	}
	return msgs
}

// NewHistoryModelContext 用真实 SessionModelContext 承载诊断对话史
// （非替身——真实链测试纪律；压缩写回落临时实例不回写 state）。
// processors/sessionRef/workspace/sysOp 传 nil：QueryRewriter 只消费
// GetMessages/SetMessages（spec 31.6 §4.3）。
func NewHistoryModelContext(contextID, sessionID string, messages []llmschema.BaseMessage) (ceiface.ModelContext, error) {
	return cecontext.NewSessionModelContext(
		contextID,
		sessionID,
		ceschema.ContextEngineConfig{},
		messages,
		nil, // processors
		nil, // tokenCounter：统计/窗口构建走默认降级
		nil, // sessionRef
		nil, // workspace
		nil, // sysOperation
	), nil
}
