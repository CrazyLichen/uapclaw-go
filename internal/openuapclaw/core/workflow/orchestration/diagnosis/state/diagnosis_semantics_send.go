package state

import (
	"strings"
)

// ──────────────────────────── 枚举 ────────────────────────────

// SendInputKind chat.send 输入形态（诊断 runner 恢复寻址前置判定；判定规则化，
// 生成 LLM 化——本判定为确定性规则，spec §2.8）。
type SendInputKind int

const (
	// SendKindEmpty 载荷为空（无法识别意图）
	SendKindEmpty SendInputKind = iota
	// SendKindFirstSubmit 首提（title 非空：问题标题 + 描述）
	SendKindFirstSubmit
	// SendKindAnswers 点卡恢复（answers 键非空：结构化应答）
	SendKindAnswers
	// SendKindFreeText 裸文本（query 非空：补充特征/自由文本）
	SendKindFreeText
)

// ──────────────────────────── 导出函数 ────────────────────────────

// ClassifySendInput send 输入形态判定（纯函数，零副作用）：
//
//	①answers 键存在且非空 → 点卡恢复（优先级最高——answers 与 title/query 互斥，
//	  同现时按恢复语义优先，与 ask_user 契约"应答优先"一致）；
//	②title 非空 → 首提；
//	③query 非空 → 裸文本；
//	④其余 → 空。
func ClassifySendInput(params map[string]any) SendInputKind {
	if params == nil {
		return SendKindEmpty
	}
	if answers, ok := params["answers"]; ok && !isEmptyValue(answers) {
		return SendKindAnswers
	}
	if strings.TrimSpace(strVal(params["title"])) != "" {
		return SendKindFirstSubmit
	}
	if strings.TrimSpace(strVal(params["query"])) != "" {
		return SendKindFreeText
	}
	return SendKindEmpty
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// strVal any → string 安全提取（叶子包无 fmt 依赖面，保持零依赖）。
func strVal(v any) string {
	s, _ := v.(string)
	return s
}

// isEmptyValue answers 空形态判定（nil / 空 map / 空切片 / 空串均视为未提供）。
func isEmptyValue(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(t) == ""
	case map[string]any:
		return len(t) == 0
	case []any:
		return len(t) == 0
	default:
		return false
	}
}
