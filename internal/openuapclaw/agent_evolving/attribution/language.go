package attribution

import "strings"

// OutputLanguageDirective 返回显式输出语言指令（language.py:14）。
// prompt 文件已选定语言，但中文轨迹仍可能让模型在英文 prompt 下用中文作答
// （反之亦然）；该指令独立于输入语言，显式约束面向用户的输出语言。
func OutputLanguageDirective(language string) string {
	normalized := strings.ToLower(strings.TrimSpace(language))
	if normalized == "zh" || normalized == "cn" {
		return "输出语言：中文。无论输入消息或轨迹使用什么语言，所有面向用户的输出" +
			"（任务描述、要求、反馈、评语、建议、轨迹摘要等）必须使用中文。"
	}
	return "Output language: English. Regardless of the language of the input messages " +
		"or trajectory, all user-facing output (task description, requirements, " +
		"feedback, comments, suggestions, trajectory summary, etc.) must be written " +
		"in English."
}
