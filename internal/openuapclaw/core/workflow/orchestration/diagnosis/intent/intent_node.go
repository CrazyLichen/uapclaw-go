package intent

// ──────────────────────────── 导入 ────────────────────────────

import (
	"context"
	"encoding/json"
	"fmt"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	iface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/components"
)

// ──────────────────────────── 结构体 ────────────────────────────

// IntentNode 意图识别节点（spec 31.3 §1-6；决议 16/17/18 职责收窄：
// 只做图片识别 + 查询文本合成 + 就绪判定，不碰日志原文——日志分析归 AgentNode）。
// 2026-12-06 用户拍板：组件归属三级漏斗/组件卡整体退役——节点不做组件判定，
// 只负责接收数据（Symptom 合成 + 附件视觉抽取），首跑即就绪流向 kbsearch；
// 组件概念在链上只剩 settle 的 LLM 抽取（case metadata component 键）。
type IntentNode struct {
	// WorkflowComponent 8.17 组件基座（槽位模式，勿 override 基座两方法——8.20 拍板⚠️）
	components.WorkflowComponent
	// cfg 诊断工作流自有配置（diagstate.LoadWorkflowConfig 产物）
	cfg *diagstate.WorkflowConfig
	// vision 视觉抽取器（nil 时图片附件降级跳过）
	vision *VisionExtractor
}

// IntentNodeResult 就绪路径返回（跨节点提交前 KBSearchNode 消费）
type IntentNodeResult struct {
	// State 最新诊断状态（含 Features/Conclusion 等）
	State *diagstate.DiagnosisState `json:"diagnosis_state"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewIntentNodeComponent 构造 IntentNode 组件（vision 允许 nil——降级路径）。
// InvokeFn 槽承载 execute（8.17 组件基座批入批出钩子，modelContext 诊断链不消费
// 直传弃用；GraphInterrupt panic 经引擎 vertex.Call recover 转中断 error，
// questioner 同链）。
func NewIntentNodeComponent(cfg *diagstate.WorkflowConfig, vision *VisionExtractor) *IntentNode {
	if cfg == nil {
		cfg = diagstate.LoadWorkflowConfig("")
	}
	n := &IntentNode{cfg: cfg, vision: vision}
	n.InvokeFn = func(ctx context.Context, inputs map[string]any, sess *session.NodeSessionFacade,
		_ iface.ModelContext) (map[string]any, error) {
		return n.Execute(ctx, inputs, sess)
	}
	return n
}

// Execute 节点执行体（2026-12-06 收窄后无挂起：首跑即就绪）。步骤：
// ①入口归一化 ②状态装载 ③特征归集（Symptom 合成 + 附件视觉抽取）④saveState。
// 查询文本合成已迁 kbsearch 现拼（31.8 决议 12）。
func (n *IntentNode) Execute(ctx context.Context, inputs map[string]any, sess *session.NodeSessionFacade) (map[string]any, error) {
	pi, err := parseProblemInput(inputs)
	if err != nil {
		return nil, err
	}
	st, fresh, err := n.loadOrCreateState(sess, pi)
	if err != nil {
		return nil, err
	}
	logger.Info(logComponent).
		Str("session_id", sess.GetSessionID()).
		Str("node_id", sess.GetComponentID()).
		Bool("fresh", fresh).
		Str("problem_id", pi.ProblemID).
		Msg("intent node entered")
	// 特征归集（首跑一次）：Symptom 已在装载时合成；本步做附件预处理
	// （仅图片；document 只取元信息进查询合成，不解析）
	if fresh {
		n.collectFeatures(ctx, st, pi)
	}
	n.saveState(sess, st)
	logger.Info(logComponent).
		Str("session_id", sess.GetSessionID()).
		Str("symptom", st.Features.Symptom).
		Int("extras", len(st.Features.Extras)).
		Msg("intent node finished: state ready for kbsearch")
	// ready 键删除（31.5b 决议 6：kbsearch 经 state 自判 IsReady——跨节点
	// 映射面收敛，31.8 §3 同方向）
	return map[string]any{"diagnosis_state": st}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// parseProblemInput 节点输入契约解析（用户拍板 2026-11-30 终版：**inputs 整体即
// diagstate.ProblemInput 形态**——title/description/attachments/problem_id 顶层平铺，无包裹
// 键；diagnose_problem 工具参数/工单 send params/图编排 io_state 透传同形态，联调
// 接入时运维工具运行可直接输入）。JSON 往返承载（JSON 友好载体往返安全），多余
// 键（引擎注入等）由 Unmarshal 忽略，必填校验走 diagstate.ProblemInput.Validate。
func parseProblemInput(inputs map[string]any) (*diagstate.ProblemInput, error) {
	data, err := json.Marshal(inputs)
	if err != nil {
		return nil, fmt.Errorf("intent node: inputs 序列化失败: %w", err)
	}
	pi := &diagstate.ProblemInput{}
	if err := json.Unmarshal(data, pi); err != nil {
		return nil, fmt.Errorf("intent node: inputs 形态不符（应为 diagstate.ProblemInput JSON 形态）: %w", err)
	}
	if err := pi.Validate(); err != nil {
		return nil, fmt.Errorf("intent node: %w", err)
	}
	return pi, nil
}

// loadOrCreateState 状态装载：comp state（挂起恢复可见，CommitCmp 保证）。
// 值形态两收：内存路径为 *diagstate.DiagnosisState；checkpoint 恢复路径经 JSON 往返为
// map（diagstate.FromMap 还原）——questioner Serialize 同款持久化纪律。皆缺 → 从
// diagstate.ProblemInput 新建（首跑，Validate 已在 parseProblemInput 完成）。
// 决议 22 修订（2026-11-30）：不再双写 global——跨节点流转走节点返回值 →
// 引擎 postInvoke 自动写 io_state（vertex.go:1374-1375），下游经
// GetOutputs/inputsSchema 消费；global 更新不被 CommitCmp/Dump 提交链覆盖。
func (n *IntentNode) loadOrCreateState(sess *session.NodeSessionFacade, pi *diagstate.ProblemInput) (*diagstate.DiagnosisState, bool, error) {
	if v, err := sess.GetState(state.StringKey(diagstate.StateKey())); err == nil && v != nil {
		if m, ok := v.(map[string]any); ok {
			if st := diagstate.FromMap(m); st != nil {
				return st, false, nil
			}
		}
		if st, ok := v.(*diagstate.DiagnosisState); ok {
			return st, false, nil
		}
	}
	// 特征归集·人工池：Symptom = title+description 归一化原貌（零提取，spec §3 第 2 条）
	st := &diagstate.DiagnosisState{
		Features: diagstate.DiagnosisFeatures{
			Symptom: diagstate.NormalizeText(pi.Title) + " " + diagstate.NormalizeText(pi.Description),
		},
		// 31.8：原始输入随状态链携带（settle 归档 metadata 消费）
		Input: *pi,
	}
	// 31.6：首问与附件引用入 History（忠实重放——AgentNode/改写器的对话史
	// 必须携带首问原文与附件路径，KReal4 真模型实证缺失导致模型"看不到
	// 首问/日志路径"）
	st.AppendHistory(diagstate.HistoryEvent{Role: "user", Stage: "intent",
		Text: st.Features.Symptom})
	for _, a := range pi.Attachments {
		st.AppendHistory(diagstate.HistoryEvent{Role: "user", Stage: "intent",
			Text: fmt.Sprintf("附件[%s] %s：%s", a.Kind, a.Filename, a.Path)})
	}
	return st, true, nil
}

// collectFeatures 特征归集（首跑）：Symptom 已在 loadOrCreateState 合成；
// 本步做附件预处理（仅 Kind=image → 视觉抽取；document 只取元信息进查询合成，
// 不解析——日志分析归 AgentNode）。
func (n *IntentNode) collectFeatures(ctx context.Context, st *diagstate.DiagnosisState, pi *diagstate.ProblemInput) {
	atts := pi.Attachments
	if n.vision == nil || len(atts) == 0 {
		return
	}
	var images []diagstate.ProblemAttachment
	for _, a := range atts {
		if a.Kind == "image" {
			images = append(images, a)
		}
	}
	if len(images) == 0 {
		return
	}
	mf, err := n.vision.ExtractImages(ctx, images)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("vision extraction failed, skipping")
		return
	}
	st.MachineFindings = mf
}

// saveState 写 comp state（下游节点经状态链可见，CommitCmp 在节点提交时落本体）。
// 存 Serialize() 纯数据字段 map（checkpointer JSON 往返安全，questioner 同款：
// UpdateState(map{key: 字段map})，GetState 直得字段 map）。
func (n *IntentNode) saveState(sess *session.NodeSessionFacade, st *diagstate.DiagnosisState) {
	sess.UpdateState(map[string]any{diagstate.StateKey(): st.Serialize()})
}
