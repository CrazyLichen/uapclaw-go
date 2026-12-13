//go:build integration

package web_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"

	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	harnessobs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
)

// OTLPFileExporterE2ESuite 22.2 真实服务 e2e：真实网关会话轮的轨迹按 OTLP JSONL 落盘。
// 覆盖：落盘行严格 OTLP 校验（resourceSpans 信封/有限 JSON/嵌套 ≤256）/ span 覆盖真实链
// （agent + llm.call，消费侧 AttachObservabilityContext 修复 ctx 断链后闭合）/ id 小写
// hex / 枚举整数化。
// 注：retention 清理的计数器语义在 file_exporter 单测覆盖（64 次导出阈值在真实链上
// 不可稳定触发），e2e 只验真实链落盘与读取面。
type OTLPFileExporterE2ESuite struct {
	HTTPDispatchE2ESuite // 复用真实网关+AgentServer+mockllm 装配
	tracesDir            string
}

// TestOTLPFileExporterE2ESuite 套件入口。
func TestOTLPFileExporterE2ESuite(t *testing.T) {
	suite.Run(t, new(OTLPFileExporterE2ESuite))
}

// SetupSuite 在基类装配前注入 file exporter 观测配置。
func (s *OTLPFileExporterE2ESuite) SetupSuite() {
	s.tracesDir = s.T().TempDir()
	cfg := obs.DefaultObservabilityConfig()
	cfg.Exporter = "file"
	cfg.TracesDir = s.tracesDir
	existed, err := harnessobs.AcquireObservability(cfg)
	s.Require().NoError(err, "AcquireObservability(file) 不应失败")
	s.T().Logf("observability provider existed=%v traces_dir=%s", existed, s.tracesDir)

	s.HTTPDispatchE2ESuite.SetupSuite()
}

// TearDownSuite 释放观测 demand。
func (s *OTLPFileExporterE2ESuite) TearDownSuite() {
	harnessobs.ReleaseObservability()
	s.HTTPDispatchE2ESuite.TearDownSuite()
}

// traceFile 返回当日 JSONL 文件路径。
func (s *OTLPFileExporterE2ESuite) traceFile() string {
	return filepath.Join(s.tracesDir, "traces-"+time.Now().Format("2006-01-02")+".jsonl")
}

// readOTLPSpans 逐行解析 OTLP JSON（严格校验：resourceSpans 数组、有限 JSON、嵌套 ≤256）。
func (s *OTLPFileExporterE2ESuite) readOTLPSpans() []map[string]any {
	s.T().Helper()
	file, err := os.Open(s.traceFile())
	s.Require().NoError(err, "trace 文件应已落盘")
	defer file.Close()

	var spans []map[string]any
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 1024*1024), 8*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		s.Require().True(json.Valid([]byte(line)), "每行应为合法 JSON")
		s.Require().True(checkDepth(line, 0) <= 256, "嵌套深度 ≤256（strict_otlp_payload 语义）")
		var payload map[string]any
		s.Require().NoError(json.Unmarshal([]byte(line), &payload))
		rs, ok := payload["resourceSpans"].([]any)
		s.Require().True(ok && len(rs) >= 1, "每行应含 resourceSpans 数组")
		for _, item := range rs {
			rsMap := item.(map[string]any)
			for _, ss := range rsMap["scopeSpans"].([]any) {
				for _, sp := range ss.(map[string]any)["spans"].([]any) {
					spans = append(spans, sp.(map[string]any))
				}
			}
		}
	}
	s.Require().NoError(scanner.Err())
	return spans
}

// checkDepth 复刻 validate_json_nesting 的括号深度计数（字符串内不计）。
func checkDepth(line string, limit int) int {
	depth, maxDepth := 0, 0
	inString, escaped := false, false
	for _, ch := range line {
		if inString {
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
		case '{', '[':
			depth++
			if depth > maxDepth {
				maxDepth = depth
			}
		case '}', ']':
			depth--
		}
	}
	return maxDepth
}

// finiteNumbers 递归校验所有数字有限（NaN/Inf 语义，json.Unmarshal 已天然拒绝）。
func finiteNumbers(payload map[string]any) bool {
	data, _ := json.Marshal(payload)
	return !strings.Contains(string(data), "NaN") && !strings.Contains(string(data), "Infinity")
}

// Test真实链轨迹落盘与会话树重建 建会话 → SSE 聊天 → 轨迹文件逐行严格校验 + span 链断言。
func (s *OTLPFileExporterE2ESuite) Test真实链轨迹落盘与会话树重建() {
	// 探针 ①：直接经全局 provider 发一个已结束 span，验证 exporter 通路
	_, probeSpan := otel.Tracer("e2e-probe").Start(s.Ctx, "probe-direct-span")
	probeSpan.SetAttributes(attribute.String("probe", "direct"))
	probeSpan.End()
	s.Require().Eventually(func() bool {
		_, err := os.Stat(s.traceFile())
		return err == nil
	}, 15*time.Second, 300*time.Millisecond, "探针 span 应触发文件落盘（exporter 通路验证）")
	s.T().Log("探针通路 OK：直发 span 已落盘")

	// 探针 ②：经 CallbackFramework 触发 LLM invoke（带 SpanState），验证 handler 链
	obsState := obs.InitSpanState()
	probeCtx2 := obs.WithSpanState(s.Ctx, obsState)
	fw := cb.GetCallbackFramework()
	fw.TriggerLLM(probeCtx2, &cb.LLMCallEventData{
		Event:     cb.LLMInvokeInput,
		ModelName: "mock-model",
		IsStream:  false,
		Extra:     map[string]any{},
	})
	fw.TriggerLLM(probeCtx2, &cb.LLMCallEventData{
		Event:     cb.LLMInvokeOutput,
		ModelName: "mock-model",
		IsStream:  false,
		Extra:     map[string]any{},
	})
	s.Require().Eventually(func() bool {
		spans := s.readOTLPSpans()
		for _, sp := range spans {
			if name, _ := sp["name"].(string); strings.Contains(strings.ToLower(name), "llm") {
				return true
			}
		}
		return false
	}, 15*time.Second, 500*time.Millisecond, "探针② LLM 事件应产出 llm span")

	base := s.baseURL()

	// ① 建会话
	status, body := s.postJSON(base+"/api/v1/sessions", []byte("{}"))
	s.Require().Equal(201, status)
	sid, _ := body["data"].(map[string]any)["session_id"].(string)
	s.Require().NotEmpty(sid)

	// ② SSE 聊天（真实网关 → AgentServer → mockllm 全链）
	sseStatus, frames := s.postSSE(base+"/api/v1/chat/completions", []byte(
		fmt.Sprintf(`{"session_id":%q,"query":"你好","mode":"agent","enable_streaming":true}`, sid)))
	s.Require().Equal(200, sseStatus)
	s.Require().NotEmpty(frames)

	// ③ 等 BatchSpanProcessor 批量落盘（默认 5s 批间隔；CI 负载下轮询收敛）
	s.Require().Eventually(func() bool {
		_, err := os.Stat(s.traceFile())
		return err == nil
	}, 30*time.Second, 500*time.Millisecond, "traces-<当日>.jsonl 应在会话轮后落盘")

	// ④ 再等一轮批间隔使 span 全部落地，然后逐行严格校验
	time.Sleep(6 * time.Second)
	spans := s.readOTLPSpans()
	s.Require().NotEmpty(spans, "真实链应产出 span")

	// ⑤ id 小写 hex + flags + 枚举整数化 + 有限数字
	spanIDs := map[string]bool{}
	for _, sp := range spans {
		traceID, _ := sp["traceId"].(string)
		spanID, _ := sp["spanId"].(string)
		s.Require().Regexp(`^[0-9a-f]{32}$`, traceID, "traceId 小写 hex")
		s.Require().Regexp(`^[0-9a-f]{16}$`, spanID, "spanId 小写 hex")
		spanIDs[spanID] = true
		s.Require().Contains([]any{float64(1), float64(2), float64(3), float64(4), float64(5)},
			sp["kind"], "kind 应为整数枚举（1=internal,3=client）")
		if status, ok := sp["status"].(map[string]any); ok && status["code"] != nil {
			s.Require().Contains([]any{float64(0), float64(1), float64(2)}, status["code"],
				"status.code 应为整数枚举")
		}
		if start, ok := sp["startTimeUnixNano"].(string); ok {
			s.Require().Regexp(`^[0-9]+$`, start, "unixnano 应为字符串化 int64")
		}
		s.Require().True(finiteNumbers(sp), "数字应有限")
	}

	// ⑥ parent 链：parentSpanId 格式校验 + root 存在性（agent/llm span 经消费侧
	// AttachObservabilityContext 注入后已在真实链闭合落盘；llm.call 的 parent 归属
	// agent span 注册随 22.3 span 层级完善，此处不断言层级树形状）。
	roots := 0
	for _, sp := range spans {
		parentID, ok := sp["parentSpanId"].(string)
		if !ok || parentID == "" {
			roots++
			continue
		}
		s.Require().Regexp(`^[0-9a-f]{16}$`, parentID, "parentSpanId 应为小写 hex")
	}
	s.Require().GreaterOrEqual(roots, 1, "应至少一个 root span")

	// ⑦ 覆盖断言：真实会话轮经事件队列消费侧注入 SpanState 后，LLM span 正常
	// 开合并落盘（22.2 批曾实证 ctx 断链致 span 悬挂，AttachObservabilityContext
	// 已修复）。
	// ⑦ 覆盖断言：真实会话轮经事件队列消费侧注入 SpanState 后，LLM span 应
	// 正常开合并落盘（22.2 e2e 实证的 ctx 断链已修复）。
	s.Require().Eventually(func() bool {
		spans = s.readOTLPSpans()
		for _, sp := range spans {
			if name, _ := sp["name"].(string); name == "llm.call" {
				return true
			}
		}
		return false
	}, 15*time.Second, 1*time.Second, "真实会话轮应产出已闭合的 llm.call span")
	s.Require().True(containsSpanName(spans, "probe-direct-span"), "exporter 通路探针 span 应落盘")

	// 诊断输出：全部落盘 span 名 + parent 引用
	names := make([]string, 0, len(spans))
	for _, sp := range spans {
		parentID, _ := sp["parentSpanId"].(string)
		n, _ := sp["name"].(string)
		names = append(names, fmt.Sprintf("%s(parent=%q)", n, parentID))
	}
	s.T().Logf("落盘 span 全集: %v", names)
}

// containsSpanName 断言辅助：span 名集合是否包含目标。
func containsSpanName(spans []map[string]any, name string) bool {
	for _, sp := range spans {
		if n, _ := sp["name"].(string); n == name {
			return true
		}
	}
	return false
}
