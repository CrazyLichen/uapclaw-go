package settle

import (
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 枚举 ────────────────────────────

// settleEntry 表项（新增路径=加表项，节点零改动）
type settleEntry struct {
	// action 落库动作
	action settleAction
	// extract 摘要五项抽取（SymptomBrief/RootCauseBrief/Component/Steps/Triples）
	extract bool
	// evolution 演进信号注入（handleEvolutionFromSignals 随表项触发，不散写节点体）
	evolution bool
}

// ──────────────────────────── 枚举 ────────────────────────────
// settleAction 落库动作表项枚举（spec 31.8 §5.2；节点体零 if/else——查表执行）
type settleAction string

// ──────────────────────────── 常量 ────────────────────────────
const (
	// actHitCount 历史库命中：案例与三元组边 hit_count 同步 +1（零重抽，检索已保证命中）
	actHitCount settleAction = "hit_count"
	// actNewCase business 命中：新案例 + 抽取（产出边由内容决定——业务文档讲得清
	// "为什么坏"产归类边，讲不清自然只产方案/影响边，决议 3）
	actNewCase settleAction = "new_case"
	// actNewCaseEvolve agent 路径：全量新案例 + 抽取 + 演进信号注入
	actNewCaseEvolve settleAction = "new_case_evolve"
)

// ──────────────────────────── 导出函数 ────────────────────────────
// LookupAction 表驱动查表（key = (scope, conclusion.Citations 非空)，spec 31.8 §5.2）。
// abandon 不进本节点（router 层职责）——表无该项。
func LookupAction(scope diagstate.DiagnosisScope, cited bool) settleAction {
	switch {
	case scope == diagstate.ScopeHistory && cited:
		return actHitCount
	case scope == diagstate.ScopeAgent:
		return actNewCaseEvolve
	default:
		return actNewCase
	}
}

// EntryOf 表项查询（动作→执行属性）。
func EntryOf(a settleAction) settleEntry {
	switch a {
	case actHitCount:
		return settleEntry{action: a}
	case actNewCaseEvolve:
		return settleEntry{action: a, extract: true, evolution: true}
	default:
		return settleEntry{action: a, extract: true}
	}
}
