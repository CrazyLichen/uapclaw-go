//go:build integration

// Package symphonyevaluation 16.9 评估包集成套件。
//
// 真实跨子系统链路：shared/fingerprint（真 FingerprintService + 默认套件注入）
// → evaluation（真 EvaluationSuite / 9 内置评估器 / 聚合）
// → models（指纹/用例/质量契约 JSON 校验）。
// fake 仅限协议边界：能力提供方清单与 LLM 客户端响应。
//
// 对应 Python 代码：openjiuwen/symphony/evaluation/
package symphonyevaluation
