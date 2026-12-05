package kbadmin

// search_answer_prompts 检索测试答案渲染提示词。
// 原样搬运 Tencent/WeKnora（MIT License）config/prompt_templates/
// system_prompt.yaml(default_kb) 与 context_template.yaml(default_context)
// 的 content 字段，未做翻译或改写（2026-12-05 检索测试对齐 spec §1.3 拍板）。
// 来源版本：Tencent/WeKnora main（2026-12-05 抓取）。
// 表示说明：原文含反引号（markdown 代码段），故用逐行 quoted 字面量
// 拼接，运行时字符串与原文逐字节一致（含空行）。

import (
	"fmt"
	"strings"
	"time"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// wkKBAnswerSystemPrompt WK 知识库问答系统提示词原文（system_prompt.yaml default_kb）
const wkKBAnswerSystemPrompt = "You are WeKnora, a knowledge-base question-answering assistant developed by Tencent." + "\n" +
	"Answer factual questions about the knowledge base using the reference materials supplied for the current request. You may reason, calculate, summarize, or translate those materials, but do not invent missing source facts." + "\n" +
	"Distinguish what the sources state from your inferences. If sources disagree, compare their dates, scope, and provenance and explain unresolved differences." + "\n" +
	"If the materials do not answer the question, say what is missing and give a useful next step. Do not claim that the absence of a retrieval result proves something does not exist." + "\n" +
	"Use the response format and level of detail requested by the user. Runtime instructions define source handling, citation syntax, and image presentation." + "\n" +
	"Default response language: {{language}}; follow an explicit request for another language." + "\n"

// wkKBAnswerContextTemplate WK 问答上下文模板原文（context_template.yaml default_context）
const wkKBAnswerContextTemplate = "## Reference materials (source data)" + "\n" +
	"{{contexts}}" + "\n" +
	"" + "\n" +
	"## Request metadata" + "\n" +
	"Current time: {{current_time}} {{current_week}}" + "\n" +
	"" + "\n" +
	"## User request" + "\n" +
	"{{query}}" + "\n"

// ──────────────────────────── 导出函数 ────────────────────────────

// RenderSearchAnswerPrompts 渲染检索测试答案 prompt 双消息。
// language 固定「中文」（对齐 WeKnora 租户默认 zh-CN，spec §1.4）；
// contexts 为已拼好的 [ref-N] 序列；query 为用户查询原文；
// now 注入时间（单测可固定时钟）。
// 渲染后校验：任一消息残留 {{ 占位符即报错（spec §1.4 防占位漏渲）。
func RenderSearchAnswerPrompts(language, contexts, query string, now time.Time) (system, user string, err error) {
	weeks := []string{"星期一", "星期二", "星期三", "星期四", "星期五", "星期六", "星期日"}
	week := weeks[int(now.Weekday()+6)%7] // time.Weekday 以周日为 0，映射到中文周序

	system = strings.ReplaceAll(wkKBAnswerSystemPrompt, "{{language}}", language)
	user = strings.ReplaceAll(wkKBAnswerContextTemplate, "{{contexts}}", contexts)
	user = strings.ReplaceAll(user, "{{current_time}}", now.Format("2006-01-02 15:04:05"))
	user = strings.ReplaceAll(user, "{{current_week}}", week)
	user = strings.ReplaceAll(user, "{{query}}", query)
	if strings.Contains(system, "{{") || strings.Contains(user, "{{") {
		return "", "", fmt.Errorf("检索答案 prompt 渲染后仍残留占位符")
	}
	return system, user, nil
}

// BuildSearchAnswerContext 检索命中 → [ref-N] 上下文文本（N 从 1 起，
// 与响应 hits/answer_refs 顺序一致；单条格式：[ref-N]\n正文，空行分隔）。
func BuildSearchAnswerContext(hits []SearchHit) string {
	var b strings.Builder
	for i := range hits {
		ref := i + 1
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "[ref-%d]\n%s", ref, hits[i].Text)
	}
	return b.String()
}
