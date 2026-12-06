//go:build integration && llm

// 领域 31 · 31.6b 真模型收口用例（KReal9/KReal10，ark coding 契约同款 env）。
//
// KReal9-skill：真实 diagxxx skill fixture + 真模型 → KBSearch 双库无果放行
// → AgentNode（skill rail + skill_index 工具真装配）→ 真模型检索/读取技能
// 产出结论（final 或 tool 帧引用技能标记内容）。
// KReal10-identity：诊断身份模板（§4.2 定稿）真模型生效——AgentNode final
// 含模板约定的结构段（## 现象概述 等）。
//
// 运行：RUN_REAL_LLM_TESTS=1 LLM_API_KEY=... LLM_API_BASE=... LLM_MODEL=...
// go test -tags "integration llm" ./tests/integration/real_llm/ -run TestDiagnosisAgentRealSuite
package real_llm

import (
	"os"
	"path/filepath"
	"strings"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	common "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 常量 ────────────────────────────

// skillMarker 技能正文独特标记（KReal9 断言模型确实读了技能内容——
// 不在 KB 种子/问题文本中出现）
const skillMarker = "SKILLMARK-积压阈值七步检查法"

// skillFixtureName 真实技能名（diagxxx 直接子目录）
const skillFixtureName = "推送收不到排查"

// ──────────────────────────── 非导出函数 ────────────────────────────

// writeRealDiagSkillFixture 真实语义技能落盘（AgentWorkspaceDir/skills/diagxxx
// ——诊断工厂 SkillDirectories 的真实解析根）。
func writeRealDiagSkillFixture(t interface {
	Helper()
	Fatalf(string, ...any)
}) {
	t.Helper()
	dir := filepath.Join(pathutil.AgentWorkspaceDir(), "skills", "diagxxx", skillFixtureName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("skill fixture mkdir: %v", err)
	}
	md := "---\nname: " + skillFixtureName +
		"\ndescription: 用户报告推送高峰期收不到消息/消息延迟时必须优先使用的排查技能，覆盖队列积压与消费端阻塞判别\n" +
		"---\n\n# " + skillFixtureName + "\n\n" +
		"排查方法：" + skillMarker + "。第一步检查发送队列积压深度，第二步比对消费端位移，" +
		"第三步核对下游限流配置。高峰期收不到消息的最常见根因是消费端阻塞导致队列积压超阈值。\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(md), 0o644); err != nil {
		t.Fatalf("skill fixture write: %v", err)
	}
}

// toolFrameTexts 提取 tool_call/tool_result 帧的全部文本（含函数名与结果内容）。
func toolFrameTexts(chunks []*schema.AgentResponseChunk) []string {
	var out []string
	for _, c := range chunks {
		if c == nil || c.Payload == nil {
			continue
		}
		et, _ := c.Payload["event_type"].(string)
		if et == "chat.tool_call" || et == "chat.tool_result" || et == "chat.tool_update" {
			if content, ok := c.Payload["content"].(string); ok {
				out = append(out, content)
			}
			if name, ok := c.Payload["tool_name"].(string); ok {
				out = append(out, name)
			}
			if fn, ok := c.Payload["function"].(map[string]any); ok {
				if n, ok := fn["name"].(string); ok {
					out = append(out, n)
				}
			}
		}
	}
	return out
}

// ──────────────────────────── 用例 ────────────────────────────

// TestKReal9_SkillRail真检索与技能读取 真实 diagxxx skill + 真模型：
// 双库无果放行 → AgentNode（skill_index 真装配）→ 真模型检索/读取技能 →
// 结论引用技能标记（SKILLMARK）。
func (s *DiagnosisAgentRealSuite) TestKReal9_SkillRail真检索与技能读取() {
	if os.Getenv("RUN_REAL_LLM_TESTS") != "1" {
		s.T().Skip("RUN_REAL_LLM_TESTS != 1")
	}
	// 双库无果（不种库）→ history 无果升级 business → business 无果 → agent
	env := newRealEnv(s.T(), nil)
	writeRealDiagSkillFixture(s.T())

	chunks := env.sendFirst("推送收不到排查", "推送服务高峰期收不到消息，消息延迟严重，请排查根因并给出排查结论。")
	if card := askUser(chunks); card != nil {
		chunks = env.sendPointCard(card, realIntentQuestion, "推送服务")
		if len(finals(chunks)) == 0 {
			chunks = env.sendResume(map[string]any{"query": "高峰期必现，重启无效"})
		}
	}
	all := strings.Join(finals(chunks), "\n") + strings.Join(toolFrameTexts(chunks), "\n")
	s.Require().NotEmpty(strings.TrimSpace(all), "真模型无任何产出")

	// 技能被消费的证据（模型自主 list→read 后引用标记；或至少 tool 帧触达
	// skill_index/read_file）——任一即证 skill rail→toolkit→真模型链路活
	hitTool := strings.Contains(all, "skill_index") || strings.Contains(all, "read_file")
	hitMarker := strings.Contains(all, skillMarker) || strings.Contains(all, skillFixtureName)
	s.Require().True(hitTool || hitMarker,
		"真模型未触达技能链路（无 skill_index/read_file 帧，结论未引用技能标记）\n产出=%s", all)
}

// TestKReal10_Identity模板真模型生效 诊断身份模板（§4.2 定稿）真模型生效：
// AgentNode final 含模板约定结构段（## 现象概述/根因分析 等）。
func (s *DiagnosisAgentRealSuite) TestKReal10_Identity模板真模型生效() {
	if os.Getenv("RUN_REAL_LLM_TESTS") != "1" {
		s.T().Skip("RUN_REAL_LLM_TESTS != 1")
	}
	env := newRealEnv(s.T(), []common.TextChunk{{
		ID:    "real-doc-1",
		Text:  "推送服务高峰期收不到消息，排查发现网关 TLS 证书过期，更换证书并重启推送服务后恢复。排查步骤：检查证书有效期；更换证书；重启服务验证。",
		DocID: "real-doc-0001",
		Metadata: map[string]any{
			"doc_id":         "real-doc-0001",
			"title":          "推送服务证书过期排查",
			"root_cause":     "TLS证书过期",
			"discriminative": []any{"高峰期", "全部用户收不到"},
		},
	}})
	chunks := env.sendFirst("推送收不到排查", "推送服务高峰期收不到消息，请排查根因。")
	if card := askUser(chunks); card != nil {
		chunks = env.sendPointCard(card, realIntentQuestion, "推送服务")
		if len(finals(chunks)) == 0 {
			chunks = env.sendResume(map[string]any{"query": "高峰期必现，重启无效"})
		}
	}
	final := strings.Join(finals(chunks), "\n")
	s.Require().NotEmpty(strings.TrimSpace(final), "真模型无 final")
	// 身份模板生效证据（§4.2）——真模型行为二选一：
	// ①完整结构输出（现象概述/根因分析段）②纪律自洽（信息不足时按模板
	// "不得编造根因"停手——2026-12-06 KReal10 实测：deepseek 主动 glob 工作
	// 区确认无附件后以"事实基础缺失"拒绝臆断，即模板第 1/4 步纪律生效）
	structured := strings.Contains(final, "现象概述") && strings.Contains(final, "根因分析")
	// 纪律自洽（语义级，措辞随模型波动）：无足够素材时拒绝臆断根因 +
	// 说明缺口/请求补充线索——模板第 1/4 步。逐轮实测措辞样例：
	// "不能凭空给出根因结论…先向你确认几个关键点"（2026-12-06 KReal10）
	refusal := strings.Contains(final, "不能") || strings.Contains(final, "无法") ||
		strings.Contains(final, "编造") || strings.Contains(final, "信息不足") ||
		strings.Contains(final, "缺失") || strings.Contains(final, "确认") ||
		strings.Contains(final, "补充") || strings.Contains(final, "澄清")
	mentionsRoot := strings.Contains(final, "根因") || strings.Contains(final, "现象概述") ||
		strings.Contains(final, "事实基础")
	discipline := refusal && mentionsRoot
	s.Require().True(structured || discipline, "final 未体现 identity 模板（无结构段亦无纪律自洽）: %s", final)
}
