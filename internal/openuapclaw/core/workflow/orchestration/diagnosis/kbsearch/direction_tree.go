package kbsearch

// ──────────────────────────── 导入 ────────────────────────────

import (
	"fmt"
	"os"
	"sort"
)

// ──────────────────────────── 枚举 ────────────────────────────

// TreeAction 判定树出口（31.5b 决议 1：根因×表象二维判定，替代候选个数制主路径）
type TreeAction string

const (
	// TreeConfirmRoot 单根因直答（根因唯一即可确认，不管表象数）
	TreeConfirmRoot TreeAction = "confirm_root"
	// TreeProbeSteps 单表象多根因 → 排查步骤卡逐根因确认（下一个未发送根因）
	TreeProbeSteps TreeAction = "probe_steps"
	// TreeSelectSymptom 多表象多根因 → 表象选择卡（防重弹）
	TreeSelectSymptom TreeAction = "select_symptom"
	// TreeUpgrade 发完所有根因/弹完所有表象仍未收敛 → 升级下行
	TreeUpgrade TreeAction = "upgrade"
)

// ──────────────────────────── 结构体 ────────────────────────────

// TreeInput 判定树输入（roots 由调用方按候选相似度序构造——probe 验证根因优先）
type TreeInput struct {
	// Roots 根因集合（probe.RootCauses 优先 + 候选聚合回落，相似度序）
	Roots []string
	// RootSteps 根因 → 排查检查点（候选案例 metadata.discriminative 聚合）
	RootSteps map[string][]string
	// Symptoms 候选案例表象标识（metadata.title 非空集合，稳定序；空=单表象回落）
	Symptoms []string
	// SentRoots 已发过排查步骤卡的根因（防重复骚扰，loop state 承载）
	SentRoots []string
	// SentSymptoms 已弹过的表象选项（防重弹，loop state 承载）
	SentSymptoms []string
	// HasResults 检索是否命中（无命中走外层改写/升级路径，树不管）
	HasResults bool
}

// TreeOut 判定树产出。
type TreeOut struct {
	// Action 出口动作
	Action TreeAction
	// RootCause confirm/probe_steps 的目标根因
	RootCause string
	// Steps probe_steps 卡选项（该根因排查检查点）
	Steps []string
	// Symptoms select_symptom 卡选项（未弹过的表象）
	Symptoms []string
	// Exhausted 发完/弹完仍未收敛（调用方据此走升级下行）
	Exhausted bool
}

// ──────────────────────────── 导出函数 ────────────────────────────

// JudgeTree 判定树纯函数（spec 31.5b §3；确定性规则，无聚类无 LLM）。
// 根因集合按 SentRoots/SentSymptoms 过滤后判定：
//
//	单根因 → confirm（不管表象数——同表象多案例收敛即结论）
//	多根因 & 单表象（含表象标识全空的回落）→ probe_steps（下一个未发送根因）
//	多根因 & 多表象 → select_symptom（未弹表象）
//	过滤后集合空 → upgrade（发完/弹完仍未收敛）
func JudgeTree(in TreeInput) TreeOut {
	if f, ferr := os.OpenFile("/tmp/bprobe.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); ferr == nil {
		_, _ = f.WriteString(fmt.Sprintf("BPROBE judge roots=%v sentR=%v symptoms=%v sentS=%v has=%v\n", in.Roots, in.SentRoots, in.Symptoms, in.SentSymptoms, in.HasResults))
		_ = f.Close()
	}
	if !in.HasResults {
		// 无命中：Exhausted=false——调用方走改写前援（重查同结果再升级）
		return TreeOut{Action: TreeUpgrade, Exhausted: false}
	}
	// 收敛判定用全量 roots（2026-12-16 修正：SentRoots 是"发卡循环"游标——
	// 兜底引导后用户应答归并、重检索收敛为单根因时，该根因可能已被兜底
	// 标记——若参与过滤会把收敛结论误判升级扔掉；确认分支不受发卡游标约束）
	switch {
	case len(in.Roots) == 1:
		return TreeOut{Action: TreeConfirmRoot, RootCause: in.Roots[0],
			Steps: in.RootSteps[in.Roots[0]]}
	case len(in.Roots) == 0:
		// 普通文档命中（无三元组根因语义）→ top1 直答（空根因）
		return TreeOut{Action: TreeConfirmRoot}
	}
	// 多根因：SentRoots 只约束发卡循环（下一张卡发给未处理过的根因；
	// 全发完仍未收敛 → 升级）
	roots := filterUnsent(in.Roots, in.SentRoots)
	if len(roots) == 0 {
		return TreeOut{Action: TreeUpgrade, Exhausted: true}
	}
	symptoms := filterUnsent(in.Symptoms, in.SentSymptoms)
	if len(symptoms) == 0 && len(in.Symptoms) > 0 {
		// 表象全弹过仍未收敛（防重弹裁决）→ 升级
		return TreeOut{Action: TreeUpgrade, Exhausted: true}
	}
	if len(symptoms) <= 1 {
		// 单表象多根因（表象标识空视为单表象回落）：按相似度序取下一个根因
		rc := roots[0]
		return TreeOut{Action: TreeProbeSteps, RootCause: rc,
			Steps: in.RootSteps[rc]}
	}
	return TreeOut{Action: TreeSelectSymptom, Symptoms: symptoms}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// filterUnsent 过滤已发送/已弹选项（保持入参相对序）
func filterUnsent(items, sent []string) []string {
	sentSet := map[string]bool{}
	for _, s := range sent {
		sentSet[s] = true
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if !sentSet[it] {
			out = append(out, it)
		}
	}
	return out
}

// SortSymptoms 表象候选稳定排序（调用侧构造 Symptoms 用——title 首现序去重）
func SortSymptoms(titles []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(titles))
	for _, t := range titles {
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}
