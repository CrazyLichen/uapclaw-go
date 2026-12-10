package state

// ──────────────────────────── 导入 ────────────────────────────

import (
	"encoding/json"
	"strings"
	"time"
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
	ConfirmSupplementOnly ConfirmAnswerKind = "supplement_only"
)

// ──────────────────────────── 结构体 ────────────────────────────

// DiagnosisFeatures 累积结构化特征（键值，非向量）。
// 2026-12-06 用户拍板：Component 字段退役（intent 组件判定整体收窄）——组件
// 概念在链上只剩 settle 的 LLM 抽取（settle_extract，归档 metadata component 键）。
type DiagnosisFeatures struct {
	// Symptom 表象（title+description 合成）
	Symptom string `json:"symptom"`
	// Extras 增强特征（频率/时间模式/报错口头描述等）
	Extras []string `json:"extras,omitempty"`
}

// DiagnosisState 五节点共享的跨轮上下文强类型载体（spec §3.9 决议 22①）。
// 图状态由 checkpointer（8.9b Persistence KV）按执行实例承载，挂起/恢复经
// checkpoint 重放（决议 23：恢复边界 = 同进程跨 Invoke）。
// 字段形态为暂定版本，后续章节实施时可按消费需要调整。
type DiagnosisState struct {
	// Features 累积结构化特征
	Features DiagnosisFeatures `json:"features"`
	// MachineFindings 附件机器提取池（IntentNode 视觉抽取产出；KBSearch/AgentNode 消费；
	// 与人工池 Features 分立——来源可信度/可复现性/生命周期不同，spec 31.3 §4）
	MachineFindings MachineFindings `json:"machine_findings,omitempty"`
	// GuidanceRounds 已引导次数（开放式卡与判别式引导合并计数；上限可配 2~3 ⤴️31.4）
	GuidanceRounds int `json:"guidance_rounds"`
	// History 各节点按处理时序追加的对话事件（user/assistant 交替）。
	// 31.6 新增：AgentNode 上下文播种、kbsearch QueryRewriter 历史源、
	// 前端过程展示的单一事实源（替代只写不读的 Trail，spec 31.6 §4）。
	// 暴露面=忠实重放：用户看到过什么、说过什么；检索内部结论不进。
	History []HistoryEvent `json:"history,omitempty"`
	// Conclusion 结构化定位结论（31.8 决议 14：单一载体永远最新覆盖——
	// 吸收原 Proposal/ProposalSource/HitDocIDs；kbsearch/agent 写，
	// confirm 序列化消费、settle 归档消费、未解决按 SourceScope 回退）
	Conclusion DiagnosisConclusion `json:"conclusion,omitempty"`
	// Input 原始问题输入（值类型携带——ProblemInput 首跑归一后随状态链流转；
	// settle 归档 metadata.problem_id/title 消费，spec 31.8 §3.1 实施期增补）
	Input ProblemInput `json:"input,omitempty"`
	// Phase 诊断阶段枚举（2026-12-16 用户拍板：状态机显式化——kbsearch 发卡
	// 时置 CardPending 并缓存卡快照；恢复重放按 Phase 跳过检索/LLM 幂等重挂；
	// 消费成功清回 Retrieved）
	Phase DiagnosisPhase `json:"phase,omitempty"`
}

// DiagnosisPhase 阶段枚举类型与取值
type DiagnosisPhase string

const (
	// PhaseRetrieved 检索/判定完成，无挂起（默认值）
	PhaseRetrieved DiagnosisPhase = ""
	// PhaseCardPending 排查/引导卡挂起中（用户未应答——重放跳过检索/LLM）
	PhaseCardPending DiagnosisPhase = "card_pending"
	// PhaseBackKb confirm 未解决退回 kbsearch 重入中（spec 31.7b 决议 4：
	// 重入标记——kbsearch 按此分流缓存快道/重检索，消费后清回 PhaseRetrieved；
	// 兼具清 card_pending 防快道劫持语义）
	PhaseBackKb DiagnosisPhase = "back_kb"
)

// DiagnosisConclusion 结构化定位结论（spec 31.8 §3.1：kbsearch history/business
// 命中与 agent 结论统一载体；confirm 序列化消费、settle 归档消费、未解决按
// SourceScope 回退）。
type DiagnosisConclusion struct {
	// RootCause 推测的问题根因（摘要）
	RootCause string `json:"root_cause,omitempty"`
	// Troubleshooting 排查方法（kbsearch=案例排查段；agent=排查叙述）
	Troubleshooting string `json:"troubleshooting,omitempty"`
	// Solution 解决步骤
	Solution string `json:"solution,omitempty"`
	// Citations 来源引用（知识库 doc_id+标题 / agent 工具溯源）
	Citations []string `json:"citations,omitempty"`
	// CitationsText 参考来源渲染文本（RenderCitations 产出——文档名/工单号+标题
	// 形态；confirm 外发 answer 帧时拼接到 Solution 尾部，工单系统溯源展示）
	CitationsText string `json:"citations_text,omitempty"`
	// SourceScope 产出来源 scope（回退路由键；settle 表驱动查表键之一）
	SourceScope DiagnosisScope `json:"source_scope,omitempty"`
}

// HistoryEvent 各节点处理时序对话事件（31.6 共享件，spec 31.6 §4.1）。
type HistoryEvent struct {
	// Role 消息角色："user"（用户输入/应答，存归一 label 不存裸 option value）
	// | "assistant"（卡文案/呈现方案/结论）
	Role string `json:"role"`
	// Stage 事件来源节点："intent"|"kb_history"|"kb_business"|"guidance"|"confirm"|"agent"
	Stage string `json:"stage"`
	// Text 事件文本
	Text string `json:"text"`
	// Timestamp 事件时刻（AppendHistory 缺省补 time.Now）
	Timestamp time.Time `json:"timestamp"`
}

// AppendHistory 追加一条对话事件（Text 空白不产出；时间戳缺省补当前时刻）。
// copy-on-write 纪律（31.6 KReal4 实证）：不原地扩旧底层数组——checkpointer
// 异步 json.Marshal 读 History 快照与节点 append 并发构成 data race（Marshal
// 读到撕裂的 slice header → 序列化异常态，graph suite 挂死实证）。COW 使
// 持旧引用的 Marshal 看到不可变快照，新事件写进新数组。
func (s *DiagnosisState) AppendHistory(ev HistoryEvent) {
	if strings.TrimSpace(ev.Text) == "" {
		return
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now()
	}
	next := make([]HistoryEvent, 0, len(s.History)+1)
	next = append(next, s.History...)
	next = append(next, ev)
	s.History = next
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
