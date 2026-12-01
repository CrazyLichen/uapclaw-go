package state

// ──────────────────────────── 导入 ────────────────────────────

import (
	"encoding/json"
)

// 节点状态统一键（决议 22 修订 2026-11-30：跨轮上下文载体改为 comp state
// （挂起存续，CommitCmp 提交）+ io_state（跨节点流转，引擎 postInvoke/preInvoke
// 自动承载），global 撤销——机制核对见 31.3 会话记录）。本键为节点状态与节点
// 产出 map 的统一键。
const diagnosisStateKey = "diagnosis_state"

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

// ConfirmAnswerKind confirm 恢复应答判定枚举（31.7 三层判定产出）。
type ConfirmAnswerKind string

const (
	// ConfirmAnswered 确认解决（保留字直判或 LLM classified=confirmed）→ settle
	ConfirmAnswered ConfirmAnswerKind = "confirmed"
	// ConfirmUnresolvedSupplement 未解决且带补充 → 退回源节点重检索
	ConfirmUnresolvedSupplement ConfirmAnswerKind = "unresolved_supplement"
	// ConfirmSupplementOnly 纯补充（无未解决语义）→ 路由同 unresolved_supplement，
	// Trail 区分供沉淀审计
	ConfirmSupplementOnly ConfirmAnswerKind = "supplement_only"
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
	// Trail 各节点检索/结论摘要（31.4 启用：各节点追加决策凭据，SettleNode 沉淀
	// 文档正文与最终展示拼装——原"YAGNI 可缓"，spec 31.4 §5 决议 G-31-4-6）
	Trail []string `json:"trail,omitempty"`
	// RecallCandidates 本轮召回候选（KBSearchNode 写；跨挂起周期可见——checkpointer
	// 只落图状态，直传消息有丢失风险，spec 31.4 §2.1 决议方案A）
	RecallCandidates []RootCauseCandidate `json:"recall_candidates,omitempty"`
	// RewriteLatched 查询改写闩锁（触发一次后本会话持续走改写路径直到终态，
	// 防"改写→单向→再评估→再改写"抖动，spec 31.4 §4.2）
	RewriteLatched bool `json:"rewrite_latched,omitempty"`
	// Proposal 本轮方案全文（kbsearch top1 / agent 结论；31.7 起随状态链式携带，
	// confirm 经 transformer 统一取数消费）
	Proposal string `json:"proposal,omitempty"`
	// ProposalSource 当前 Proposal 的产出节点 scope（"从哪来的退回哪里"寻址键，
	// 31.7 confirm 未解决退回路由；scope 只进不退）
	ProposalSource DiagnosisScope `json:"proposal_source,omitempty"`
	// ConfirmAnswer confirm 恢复应答判定结果（三层判定产出；NewConfirmRouter 消费）
	ConfirmAnswer ConfirmAnswerKind `json:"confirm_answer,omitempty"`
	// ProposalPresented 结论段已流式呈现标记（31.7：挂起恢复重放防重播——
	// resume 时同 proposal 已呈现则跳过 WriteStream，产出与确认分离）
	ProposalPresented bool `json:"proposal_presented,omitempty"`
	// ProposedDocIDs 本会话已提出过方案的 doc_id 集合（**按 scope 分桶**——两库
	// doc_id 不同维度且三元组异源，跨库不比对，spec 31.7 §5.2 用户裁决）
	ProposedDocIDs map[DiagnosisScope][]string `json:"proposed_doc_ids,omitempty"`
}

// RootCauseCandidate 召回候选（KBSearchNode 每轮检索写入，31.4 引导/改写/重检索
// 消费；分组=检索侧按三元组链"表象→根因类别"字段确定性聚合，无聚类算法——spec 31.4 §2.1）。
type RootCauseCandidate struct {
	// RootCause 根因类别（三元组链节点）
	RootCause string `json:"root_cause"`
	// HitCount 历史命中次数（判别问题文案的"命中次数提示"输入）
	HitCount int `json:"hit_count"`
	// Discriminative 区分性特征（历史四元组沉淀）
	Discriminative []string `json:"discriminative,omitempty"`
	// CaseSummary 案例摘要（供渲染，不进判别）
	CaseSummary string `json:"case_summary,omitempty"`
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

// StateKey 节点状态/节点产出 map 的统一键（comp state 与 io_state 共用）。
func StateKey() string {
	return diagnosisStateKey
}

// Serialize 序列化为纯数据 map（questioner Serialize 同款惯例：comp state 经
// checkpointer JSON 往返后强类型指针退化为 map，存指针会在持久化恢复后类型
// 断言失败；JSON 往返指针字段安全解引用）。
func (s *DiagnosisState) Serialize() map[string]any {
	data, err := json.Marshal(s)
	if err != nil {
		return nil
	}
	m := map[string]any{}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil
	}
	return m
}

// FromMap 从节点状态 map 还原（checkpoint 恢复路径：GetState 返回的字段 map 经
// JSON 往返成 map[string]any，直接反序列化；questioner Deserialize 同款）。
// 形态不符返回 nil（调用方按新态处理）。
func FromMap(m map[string]any) *DiagnosisState {
	if m == nil {
		return nil
	}
	if _, hasKey := m[diagnosisStateKey]; hasKey {
		// 兼容键包裹形态（存的是 {key: fields}）
		if inner, ok := m[diagnosisStateKey].(map[string]any); ok {
			m = inner
		}
	}
	data, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	var st DiagnosisState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil
	}
	return &st
}
