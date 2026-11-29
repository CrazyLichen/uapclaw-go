// Package diagnosis 诊断工作流编排域（领域三十一 ProblemDiagnosisWorkflow）。
// 根包 core/workflow 为引擎；本子包承载诊断工作流的输入/状态定义、判定纯函数
// 与节点/图装配（⤴️ 31.2-31.9）。runner（swarm/server/runtime）为本包消费方。
package diagnosis

// ──────────────────────────── 导入 ────────────────────────────

import (
	"errors"
	"strings"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ProblemAttachment 附件引用（两阶段契约：先经 media.persist/document.persist 落盘，
// chat.send 只引用落盘记录 path；base64 不进 chat.send）。
// spec: docs/superpowers/specs/2026-11-26-ticket-workflow-design.md §4.2② 决议 19。
type ProblemAttachment struct {
	// Kind 附件族（单一 Kind 字段，归一化后节点侧统一消费：IntentNode 读元信息、AgentNode 按 path 读原文）
	Kind string `json:"kind"` // "image" / "document"
	// Filename 文件名
	Filename string `json:"filename"`
	// Path 落盘路径
	Path string `json:"path"`
	// MimeType MIME 类型
	MimeType string `json:"mime_type"`
	// SizeBytes 字节数
	SizeBytes int64 `json:"size_bytes"`
}

// ProblemInput runner 从既有 chat.send params / diagnose_problem 工具参数拼装的
// 内部归一化结构（spec §4.3 决议 19/21；非 HTTP 请求体 schema）。
// 字段形态为暂定版本，后续章节（31.2-31.10）实施时可按消费需要调整。
type ProblemInput struct {
	// Title 问题标题（必填；params["title"] / 工具参数 title）
	Title string `json:"title"`
	// Description 问题描述（必填；params["query"] / 工具参数 description）
	Description string `json:"description"`
	// Attachments 附件引用（可选）
	Attachments []ProblemAttachment `json:"attachments,omitempty"`
	// ProblemID 工单回关联单号（HTTP 侧必填，wf 工具选填）
	ProblemID string `json:"problem_id,omitempty"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// Validate 校验：title 与 description TrimSpace 后非空（工具/HTTP 同一套）。
// 复现步骤不作为独立输入字段（决议 21，并入 description 或经澄清卡收集）。
func (p *ProblemInput) Validate() error {
	if strings.TrimSpace(p.Title) == "" {
		return errors.New("problem input: title 不能为空")
	}
	if strings.TrimSpace(p.Description) == "" {
		return errors.New("problem input: description 不能为空")
	}
	return nil
}
