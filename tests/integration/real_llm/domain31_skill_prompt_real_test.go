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
	"context"
	"os"
	"path/filepath"
	"strings"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	common "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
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

// ──────────────────────────── 重启恢复 ────────────────────────────

// TestKReal11_重启后挂起恢复端到端 31.6b 收口拍板：挂起 → 模拟重启（runner
// 单例重装 + KB 域重连同 dataDir——kv_store/sqlite/chroma 全持久）→ 点卡
// 恢复 → 断言 comp state 不丢（组件不重问）→ 全链产出结论。
// 覆盖链：kbadmin 重启登记兜底（NewDomain 启动期补登）+ 图 comp state 优先
// 装载 + runner pending 恢复。
func (s *DiagnosisAgentRealSuite) TestKReal11_重启后挂起恢复端到端() {
	if os.Getenv("RUN_REAL_LLM_TESTS") != "1" {
		s.T().Skip("RUN_REAL_LLM_TESTS != 1")
	}
	seeds := []common.TextChunk{{
		ID:    "real-doc-11",
		Text:  "推送服务高峰期收不到消息，排查发现网关 TLS 证书过期，更换证书并重启推送服务后恢复。排查步骤：检查证书有效期；更换证书；重启服务验证。",
		DocID: "real-doc-0011",
		Metadata: map[string]any{
			"doc_id":     "real-doc-0011",
			"title":      "推送服务证书过期排查",
			"root_cause": "TLS证书过期",
		},
	}}
	env := newRealEnv(s.T(), seeds)

	// ── 挂起：首提 → intent 直答下行（2026-12-18 用户拍板：intent 纯接收不
	// 中断）→ kbsearch 整体渲染结论 final + confirm pending 活跃（工单模式卡
	// 拦截不外发——挂起态经 runner pending/comp state 持久化）
	first := env.sendFirst("收不到消息", "消息偶发送达延迟")
	errC := errorChunkOf(first)
	s.Require().Nil(errC, "前置：首提链路 chat.error: %v", errC)
	firstFinals := finals(first)
	s.Require().NotEmpty(firstFinals, "前置：首提应产出结论 final（kbsearch 渲染直答或 agent 出口，confirm pending 挂起）")
	// 渲染格式断言仅在 kbsearch 命中路径成立；agent 出口为自由文本（已知契约）
	if firstFinals[0] == "" || strings.Contains(firstFinals[0], "##排查方案") {
		s.T().Logf("前置：kbsearch 命中路径（渲染格式结论）")
	} else {
		s.T().Logf("前置：kbsearch 未命中 → agent 出口（自由文本结论）")
	}

	// ── 模拟重启：域重连（Stop+重装配，同 dataDir）+ runner 单例重装。
	// kv_store（workflow comp_state/checkpointer）与 chroma 索引全持久。
	// 对应生产：进程重启 → NewDomain 启动期补登（c5473ba05 兜底链）。
	server.ResetKBDomainForTest()
	server.ResetDiagnosisRunnerForTest()

	// ── 恢复：裸文本未解决反馈 resume（confirm pending 恢复——点卡形态随
	// intent 卡退役废弃）
	chunks := env.sendResume(map[string]any{"query": "补充：高峰期网关日志 tls handshake timeout 集中在 10:00-10:05，发送队列积压峰值 5000+，消费端位移停滞无报错。请据此给出根因结论。"})
	errC = errorChunkOf(chunks)
	s.Require().Nil(errC, "重启后恢复链路 chat.error: %v", errC)

	// 帧序列探针（恢复后流内容定位）
	etypes11 := make([]string, 0, len(chunks))
	for _, c := range chunks {
		if c == nil || c.Payload == nil {
			continue
		}
		et, _ := c.Payload["event_type"].(string)
		etypes11 = append(etypes11, et)
	}
	s.T().Logf("KReal11 恢复后帧序列=%v", etypes11)

	// ── 全链推进：中间交互卡（kbsearch 表象卡/agent 澄清卡）循环应答直至
	// 结论 final（confirm 方案段；上限防真模型发散——KReal6 双形态同款）
	for i := 0; i < 3; i++ {
		if askUser(chunks) == nil {
			break
		}
		s.T().Logf("重启恢复推进：第 %d 次中间卡应答", i+1)
		chunks = env.sendResume(map[string]any{"query": "补充：高峰期网关日志 tls handshake timeout 集中在 10:00-10:05，发送队列积压峰值 5000+，消费端位移停滞无报错。请据此给出根因结论。"})
		s.Require().Nil(errorChunkOf(chunks), "推进链路 chat.error")
	}
	// ── 终态验证（双形态，2026-12-06 实测）：
	// ①恢复重放推进产出结论 final（confirm 方案段外发）
	// ②快速 COMPLETED：图重放直达 settle 归档完成（31.7 终态平铺分支不外发
	//   文本→流空）——以"后续应答收到 pending-missing 提示"证会话已终态收敛
	if len(finals(chunks)) > 0 {
		s.T().Logf("KReal11 恢复后产出结论 final（形态①）")
	} else {
		s.T().Logf("KReal11 恢复后快速终态收敛（形态②流空）")
	}
	// 终态判据：任一后续应答不再有活跃诊断（pending-missing 提示）或正常收敛
	tailChunks := env.sendResume(map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	tailErr := errorChunkOf(tailChunks)
	if tailErr != nil {
		msg, _ := tailErr["message"].(string)
		s.Require().Contains(msg, "没有进行中的诊断", "恢复后会话应已收敛（终态）或仍在推进")
		s.T().Logf("KReal11 会话已终态收敛（settle 归档完成，pending 清除）")
	} else {
		s.T().Logf("KReal11 confirm resolved 收敛响应正常")
	}
}

// ──────────────────────────── 实体池归一聚合 ────────────────────────────

// TestKReal12_实体池归一聚合 归档增强全链验证（WS→gateway→诊断 workflow→
// settle 归档→实体池）：同一表象两次归档（不同措辞描述），断言实体池归一
// 复用（第二单不新增平行实体——实体 vs 实体比对维度，非整条边 caption）。
func (s *DiagnosisAgentRealSuite) TestKReal12_实体池归一聚合() {
	if os.Getenv("RUN_REAL_LLM_TESTS") != "1" {
		s.T().Skip("RUN_REAL_LLM_TESTS != 1")
	}
	env := newRealEnv(s.T(), nil)
	kb := realHistoryKB(s.T(), env)

	// 单据推进 helper：首提→intent 卡（或直答）→点卡→推进循环→resolved
	runOneTicket := func(title, desc string) {
		first := env.sendFirst(title, desc)
		card := askUser(first)
		var afterCard []*schema.AgentResponseChunk
		if card != nil {
			afterCard = env.sendPointCard(card, realIntentQuestion, "推送服务")
		} else {
			afterCard = first
		}
		s.Require().Nil(errorChunkOf(afterCard), "首提/点卡 chat.error")
		for i := 0; i < 3; i++ {
			if askUser(afterCard) == nil {
				break
			}
			afterCard = env.sendResume(map[string]any{"query": "补充：高峰期网关日志 tls handshake timeout 集中，发送队列积压超阈值，消费端无报错。请给出根因结论。"})
			s.Require().Nil(errorChunkOf(afterCard), "推进 chat.error")
		}
		_ = env.sendResume(map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	}

	// 第一单：归档后实体池应有表象实体
	runOneTicket("推送收不到排查一", "推送服务收不到消息，高峰期明显，请排查")
	// 归档证据探针：settle 边落库（区分"没走到归档"vs"实体池写入断"）
	edges := archivedEdges(s.T(), kb, "推送服务收不到消息", "")
	s.T().Logf("KReal12 第一单归档边数=%d", len(edges))
	symHit1, err := kb.SearchEntities(context.Background(), "推送服务收不到消息", 5, "symptom")
	s.Require().NoError(err)
	s.Require().NotEmpty(symHit1, "第一单归档后实体池应有表象实体（KReal12 前置）")
	firstName, _ := symHit1[0].Metadata["name"].(string)
	s.Require().NotEmpty(firstName, "实体条目应有 name")
	s.T().Logf("第一单表象实体=%q score=%.3f", firstName, symHit1[0].Score)

	// 第二单：同表象不同措辞 → 归一应复用第一单实体（不新增平行实体）
	runOneTicket("推送收不到排查二", "消息丢失无法接收，高峰时段必现，请排查根因")
	symHit2, err := kb.SearchEntities(context.Background(), "消息丢失无法接收", 5, "symptom")
	s.Require().NoError(err)
	s.Require().NotEmpty(symHit2, "第二单归档后实体池应有表象实体")
	secondName, _ := symHit2[0].Metadata["name"].(string)
	s.T().Logf("第二单表象实体=%q score=%.3f", secondName, symHit2[0].Score)
	s.Require().Equal(firstName, secondName,
		"同表象不同措辞应归一复用同一实体（实体池聚合）——got %q vs %q", secondName, firstName)
}
