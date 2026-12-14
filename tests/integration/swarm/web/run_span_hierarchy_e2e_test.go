//go:build integration

package web_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	harnessobs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
)

// RunSpanHierarchyE2ESuite 22.3 真实服务 e2e：chat.send 产出完整 root→agent→llm/tool
// span 树（root span 由宿主接线开启，属性含 uapclaw.trace.root/turn 身份，
// 收尾盖 uapclaw.trace.complete）。
// Python 对齐：interface_deep.py:18420-18437（invoke）与 :19733（streaming）
// 的 open/close_agent_run_span 宿主接线。
type RunSpanHierarchyE2ESuite struct {
	HTTPDispatchE2ESuite
	tracesDir string
}

// TestRunSpanHierarchyE2ESuite 套件入口。
func TestRunSpanHierarchyE2ESuite(t *testing.T) {
	suite.Run(t, new(RunSpanHierarchyE2ESuite))
}

// SetupSuite 注入 file exporter 观测配置（复用 22.2 e2e 手法）。
func (s *RunSpanHierarchyE2ESuite) SetupSuite() {
	s.tracesDir = s.T().TempDir()
	cfg := obs.DefaultObservabilityConfig()
	cfg.Exporter = "file"
	cfg.TracesDir = s.tracesDir
	_, err := harnessobs.AcquireObservability(cfg)
	s.Require().NoError(err, "AcquireObservability(file) 不应失败")
	obs.ResetSpanContextState()
	s.HTTPDispatchE2ESuite.SetupSuite()
}

// readAllOTLPSpans 读取当日 JSONL 全部 span（逐行严格 OTLP 校验同 22.2 e2e）。
func (s *RunSpanHierarchyE2ESuite) readAllOTLPSpans() []map[string]any {
	s.T().Helper()
	return readOTLPTraceSpans(s.T(), filepath.Join(s.tracesDir,
		"traces-"+time.Now().Format("2006-01-02")+".jsonl"))
}

// TearDownSuite 复位观测状态。
func (s *RunSpanHierarchyE2ESuite) TearDownSuite() {
	harnessobs.ReleaseObservability()
	s.HTTPDispatchE2ESuite.TearDownSuite()
}

// otlpAttr 从 OTLP span 的 attributes 数组提取指定键值（string/bool 收敛）。
func otlpAttr(span map[string]any, key string) (string, bool) {
	attrs, _ := span["attributes"].([]any)
	for _, a := range attrs {
		m, ok := a.(map[string]any)
		if !ok || m["key"] != key {
			continue
		}
		if v, ok := m["value"].(map[string]any); ok {
			if s, ok := v["stringValue"].(string); ok {
				return s, true
			}
			if b, ok := v["boolValue"].(bool); ok {
				return fmt.Sprintf("%v", b), b
			}
			if n, ok := v["intValue"].(json.Number); ok {
				return string(n), true
			}
			if n, ok := v["intValue"].(string); ok {
				return n, true
			}
		}
	}
	return "", false
}

// Test真实链root_agent_llm_span树 chat.send → root（trace.root+turn 身份）→
// agent span（parent=root）→ llm.call（parent=agent 或 root）→ trace.complete。
func (s *RunSpanHierarchyE2ESuite) Test真实链root_agent_llm_span树() {
	base := s.baseURL()

	// ① 建会话
	status, body := s.postJSON(base+"/api/v1/sessions", []byte("{}"))
	s.Require().Equal(201, status)
	sid, _ := body["data"].(map[string]any)["session_id"].(string)
	s.Require().NotEmpty(sid)

	// ② SSE 聊天（真实网关 → AgentServer → mockllm 全链；宿主接线在此开启 root span）
	sseStatus, frames := s.postSSE(base+"/api/v1/chat/completions", []byte(
		fmt.Sprintf(`{"session_id":%q,"query":"你好","mode":"agent","enable_streaming":true}`, sid)))
	s.Require().Equal(200, sseStatus)
	s.Require().NotEmpty(frames)

	// ③ 等 BatchSpanProcessor 批量落盘后断言树形
	// ③ 等 BatchSpanProcessor 批量落盘后断言树形
	// root span 判据：uapclaw 品牌键改名前的 wire 键为 openjiuwen.trace.root。
	var rootSpanID string
	s.Require().Eventually(func() bool {
		spans := s.readAllOTLPSpans()
		for _, sp := range spans {
			if v, ok := otlpAttr(sp, "uapclaw.trace.root"); ok && v == "true" {
				if conversation, _ := otlpAttr(sp, "uapclaw.session.id"); conversation == sid ||
					func() bool { v2, _ := otlpAttr(sp, "gen_ai.conversation.id"); return v2 == sid }() {
					id, _ := sp["spanId"].(string)
					rootSpanID = id
					// turn 身份属性应由宿主接线写入
					turnID, hasTurn := otlpAttr(sp, "uapclaw.turn.id")
					s.Require().True(hasTurn && turnID != "", "root span 应带 openjiuwen.turn.id")
					_, hasTurnNumber := otlpAttr(sp, "uapclaw.turn.number")
					s.Require().True(hasTurnNumber, "root span 应带 openjiuwen.turn.number")
					return true
				}
			}
		}
		return false
	}, 30*time.Second, 1*time.Second, "真实会话轮应产出 trace.root=true 的 root span")

	// ④ 收尾标记：trace.complete=true（close_agent_run_span 落章）
	s.Require().Eventually(func() bool {
		for _, sp := range s.readAllOTLPSpans() {
			if id, _ := sp["spanId"].(string); id == rootSpanID {
				if v, ok := otlpAttr(sp, "uapclaw.trace.complete"); ok && v == "true" {
					return true
				}
			}
		}
		return false
	}, 30*time.Second, 1*time.Second, "root span 收尾应盖 openjiuwen.trace.complete=true")

	// ⑤ 树形：agent span（parent=root）与 llm span（parent 链回 root）
	// ⚠️ llm span 判据不能钉死 name=="llm.call"：route_metadata.model_name
	// 就绪时 span 会按 Python 对齐语义改名 "chat <model>"（callback_handler.go
	// SetName，对齐 callback_handler.py update_name）。权威身份=gen_ai.operation.name
	// ∈ {chat, generate_content, text_completion}（root_span.go llmOperationNames）。
	s.Require().Eventually(func() bool {
		spans := s.readAllOTLPSpans()
		agentUnderRoot, llmClosed := false, false
		for _, sp := range spans {
			parentID, _ := sp["parentSpanId"].(string)
			name, _ := sp["name"].(string)
			if parentID == rootSpanID && strings.Contains(name, "agent") {
				agentUnderRoot = true
			}
			if isLLMSpan(sp) && (parentID == rootSpanID || agentUnderRoot) {
				llmClosed = true
			}
		}
		return agentUnderRoot && llmClosed
	}, 30*time.Second, 1*time.Second, "span 树应 root→agent→llm.call 闭合")
}

// isLLMSpan 按 gen_ai.operation.name 判定 llm 发射段 span（对齐
// root_span.go llmOperationNames；改名前后均成立）。
func isLLMSpan(span map[string]any) bool {
	if name, _ := span["name"].(string); name == "llm.call" {
		return true
	}
	op, _ := otlpAttr(span, "gen_ai.operation.name")
	switch op {
	case "chat", "generate_content", "text_completion":
		return true
	}
	return false
}
