package diagnosis

// ──────────────────────────── 导入 ────────────────────────────

import (
	"errors"
)

// 图状态键：runner 与节点两侧只准经 ToGraphState/FromGraphState 读写本结构体，
// 禁止在图状态 map 上散写其他魔法键（spec §3.9 决议 22①）。
const diagnosisGraphStateKey = "diagnosis_state"

// ──────────────────────────── 枚举 ────────────────────────────

// DiagnosisScope 当前库级，只进不退（history→business→agent，转移由判定纯函数产出 ⤴️31.2）。
type DiagnosisScope string

// ──────────────────────────── 常量 ────────────────────────────

const (
	// ScopeHistory 历史知识库
	ScopeHistory DiagnosisScope = "history"
	// ScopeBusiness 业务知识库
	ScopeBusiness DiagnosisScope = "business"
	// ScopeAgent 诊断 Agent
	ScopeAgent DiagnosisScope = "agent"
)

// ──────────────────────────── 结构体 ────────────────────────────

// DiagnosisFeatures 累积结构化特征（键值，非向量）。
type DiagnosisFeatures struct {
	// Symptom 表象（title+description 合成）
	Symptom string `json:"symptom"`
	// Component 组件归属
	Component string `json:"component"`
	// Extras 增强特征（频率/时间模式/报错口头描述等）
	Extras []string `json:"extras,omitempty"`
}

// DiagnosisState 五节点共享的跨轮上下文强类型载体（spec §3.9 决议 22①）。
// 图状态由 checkpointer（8.9b Persistence KV）按执行实例承载，挂起/恢复经
// checkpoint 重放（决议 23：恢复边界 = 同进程跨 Invoke）。
// 字段形态为暂定版本，后续章节实施时可按消费需要调整。
type DiagnosisState struct {
	// Scope 当前库级
	Scope DiagnosisScope `json:"scope"`
	// Features 累积结构化特征
	Features DiagnosisFeatures `json:"features"`
	// MachineFindings 附件机器提取池（IntentNode 视觉抽取产出；KBSearch/AgentNode 消费；
	// 与人工池 Features 分立——来源可信度/可复现性/生命周期不同，spec 31.3 §4）
	MachineFindings MachineFindings `json:"machine_findings,omitempty"`
	// GuidanceRounds 已引导次数（开放式卡与判别式引导合并计数；上限可配 2~3 ⤴️31.4）
	GuidanceRounds int `json:"guidance_rounds"`
	// HitDocIDs 历史命中案例 doc_id（SettleNode 零判重 hit_count+1）
	HitDocIDs []string `json:"hit_doc_ids,omitempty"`
	// QueryText IntentNode 合成的检索查询
	QueryText string `json:"query_text"`
	// Trail 各节点检索/结论摘要（YAGNI 可缓，供沉淀文档正文与最终展示拼装）
	Trail []string `json:"trail,omitempty"`
}

// MachineFindings 附件机器提取池（IntentNode 视觉抽取产出，与人工池 Extras 分立——
// 用户口头说的归 Extras，机器从截图看到的归本池；spec 31.3 §4 双池拍板）。
type MachineFindings struct {
	// ErrorCodes 错误码/错误标识
	ErrorCodes []string `json:"error_codes,omitempty"`
	// Messages 错误消息原文（弹窗/日志行，带时间戳）
	Messages []string `json:"messages,omitempty"`
	// StackSnippets 堆栈关键帧（根因信号）
	StackSnippets []string `json:"stack_snippets,omitempty"`
	// UIState 界面状态（页面/弹窗/告警标识）
	UIState string `json:"ui_state,omitempty"`
	// Sources provenance：来源附件文件名
	Sources []string `json:"sources,omitempty"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ToGraphState 把诊断状态写入图状态 map（唯一映射点：仅一个键承载本结构体）。
func ToGraphState(st *DiagnosisState) map[string]any {
	return map[string]any{diagnosisGraphStateKey: st}
}

// FromGraphState 从图状态 map 取出诊断状态（唯一映射点）。
// 缺键或键值类型不符返回错误（调用方按需新建空态）。
func FromGraphState(gs map[string]any) (*DiagnosisState, error) {
	if gs == nil {
		return nil, errors.New("diagnosis state: 图状态为 nil")
	}
	v, ok := gs[diagnosisGraphStateKey]
	if !ok {
		return nil, errors.New("diagnosis state: 图状态缺少 diagnosis_state 键")
	}
	st, ok := v.(*DiagnosisState)
	if !ok {
		return nil, errors.New("diagnosis state: diagnosis_state 键值类型不符")
	}
	return st, nil
}
