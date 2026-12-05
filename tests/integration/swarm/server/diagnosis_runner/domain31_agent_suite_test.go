//go:build integration

// 领域 31 · 31.6 AgentNode 接回集成套件（K 系）。
//
// 复用本包 diagnosisEnv 基建（协议边界替身：embedding/rerank/guidance LLM
// httptest 端点；检索/存储/图执行/分流/runner 全真实）。AgentNode 经真实
// harness 工厂装配（models.defaults guidance 条目端点作为 LLM 替身——响应
// content 固定 guidanceJSON），走完整 DeepAgent 单轮流式 → answer 帧 →
// runner 全协议映射（delta/final）→ confirm → settle 全链。
//
// 跨子系统（双层审计）：swarm/server（runner 全协议映射）+ openuapclaw/harness
// （DeepAgent 装配/Stream）+ openuapclaw/core/workflow（图引擎+AgentNode）
// + kbadmin（真实检索入库/沉淀）。
//
// 对应 spec：docs/superpowers/specs/2026-12-05-domain31-31.6-agent-node-design.md §7.2
package diagnosis_runner

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/session"
)

// ──────────────────────────── 结构体 ────────────────────────────

// AgentNodeSuite 31.6 AgentNode 接回全链套件。
type AgentNodeSuite struct {
	isuite.BaseIntegrationSuite
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestAgentNodeSuite 套件入口。
func TestAgentNodeSuite(t *testing.T) {
	suite.Run(t, new(AgentNodeSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// deltaTexts 提取 chat.delta 段文本（31.6 全协议映射外发断言）。
func deltaTexts(chunks []*schema.AgentResponseChunk) []string {
	var out []string
	for _, c := range chunks {
		if c == nil || c.Payload == nil {
			continue
		}
		if et, _ := c.Payload["event_type"].(string); et == "chat.delta" {
			if text, ok := c.Payload["content"].(string); ok {
				out = append(out, text)
			}
		}
	}
	return out
}

// runToAgentConfirm 双库零种子（检索恒无命中 → scope 升级 → agent 兜底），
// 推进至 agent 结论出 final、confirm 挂起。注：固定向量 + rerank 桩下
// "无关种子"也恒命中，构造无命中唯一手段 = 不灌种子。agent LLM = guidance
// httptest 端点（content 固定 guidanceJSON）。
func (s *AgentNodeSuite) runToAgentConfirm(title, desc string) (*diagnosisEnv, []*schema.AgentResponseChunk) {
	var historySeeds, businessSeeds []common.TextChunk
	d := newDiagnosisEnv(s.T(), historySeeds, businessSeeds)
	first := d.sendFirst(title, desc)
	s.Require().NotNil(askUserChunk(first), "前置：intent 卡挂起")
	chunks := d.sendPointCard(askUserChunk(first), intentCardQuestion, "推送服务")
	s.Require().NotEmpty(chunkTexts(chunks), "双库无果 → agent 兜底结论应经 answer 帧出 final")
	return d, chunks
}

// ──────────────────────────── 用例 ────────────────────────────

// TestK1_Agent兜底全链 双库无果 → AgentNode 真实 DeepAgent 流式结论
//（delta+final，content=LLM 响应原文）→ confirm 挂起（卡拦截）→ 保留字终态。
func (s *AgentNodeSuite) TestK1_Agent兜底全链() {
	d, chunks := s.runToAgentConfirm("收不到消息", "发送消息后无任何响应")

	// 31.6 全协议映射：agent 流式过程 delta 外发（普通聊天同构）
	deltas := deltaTexts(chunks)
	s.NotEmpty(deltas, "agent LLM 流式 delta 应外发（EndNodeStream 吞帧时代已废止）")

	// final = answer 帧 content（stub LLM 响应原文——guidanceJSON）
	joined := strings.Join(chunkTexts(chunks), "\n")
	s.Contains(joined, "questions", "final 应含 stub LLM 响应原文（guidanceJSON content）")

	// confirm 卡不推送工单（31.7 拦截语义不变）
	s.Nil(askUserChunk(chunks), "confirm 卡拦截")

	// 保留字终态：settle agent 路径（agent+演进信号表项）零重复 final
	final := d.sendResume(map[string]any{"answers": map[string]any{"confirm": "resolved"}})
	s.Require().NotNil(final)
	s.Empty(chunkTexts(final), "终态零重复 final")
	errC := errorChunk(d.sendFirst("另一个问题", "另一单描述"))
	s.Nil(errC, "终态后 pending 应已清除（settle agent 路径落库不挂起）")
}

// TestK2_Agent退回重入 confirm 未解决裸文本 → 按 SourceScope=agent 退回
// AgentNode 二轮 → 新结论段再次出 final（环境历史重放后 agent 重新执行）。
func (s *AgentNodeSuite) TestK2_Agent退回重入() {
	d, firstChunks := s.runToAgentConfirm("收不到消息", "发送消息后无任何响应")
	s.Require().NotEmpty(chunkTexts(firstChunks))

	second := d.sendResume(map[string]any{"query": "问题还在，高峰期必现"})
	s.Require().NotNil(second)
	texts := chunkTexts(second)
	if len(texts) == 0 {
		for i, c := range second {
			if c != nil && c.Payload != nil {
				s.T().Logf("K2 chunk[%d]: %v", i, c.Payload)
			}
		}
	}
	s.NotEmpty(texts, "退回 agent 二轮应有新结论 final 段")
	s.Contains(strings.Join(texts, "\n"), "questions", "二轮结论同样来自 stub LLM 响应")
}

// TestK3_Agent结论历史重放 delta 不落历史（断线重放只见 final；31.6 全协议
// 映射下 delta 外发但白名单落历史不变）。
func (s *AgentNodeSuite) TestK3_Agent结论历史重放() {
	d, _ := s.runToAgentConfirm("收不到消息", "发送消息后无任何响应")
	records, err := session.ReadHistoryRecords(d.sess)
	s.Require().NoError(err)
	finalCount, deltaCount := 0, 0
	for _, rec := range records {
		switch et, _ := rec["event_type"].(string); et {
		case "chat.final":
			finalCount++
		case "chat.delta":
			deltaCount++
		}
	}
	s.Greater(finalCount, 0, "final 段落历史")
	s.Equal(0, deltaCount, "delta 不落历史（emit 白名单纪律不变）")
}

var _ = strings.Contains // 断言助手引用保持
