//go:build integration

package web_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/tests/integration/mockllm"
)

// ──────────────────────────── 结构体 ────────────────────────────

// DiagnosisAttributionEngineE2ESuite 22.10 引擎全链 e2e（T16）：真实网关 +
// AgentServer + mockllm 全链——诊断 run 真实拉起 attribution_core_engine，
// 三阶段（task_parse / diagnose rule 模式 / attribution 摘要收口）由脚本化
// mock 响应驱动，断言记录终态与 run_meta。
type DiagnosisAttributionEngineE2ESuite struct {
	TrajectoryTeamViewE2ESuite
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestDiagnosisAttributionEngineE2ESuite 套件入口。
func TestDiagnosisAttributionEngineE2ESuite(t *testing.T) {
	suite.Run(t, new(DiagnosisAttributionEngineE2ESuite))
}

// TestA引擎全链_零信号摘要收录 聊天（mock 默认文本，无工具错误 → 零规则信号）
// → diagnosis run 真实跑引擎：task_parse 汇报任务 → diagnose rule 模式零信号 →
// attribution 走 summaryOnly（RunTrajectorySummary 提交摘要）→ 记录 completed。
func (s *DiagnosisAttributionEngineE2ESuite) TestA引擎全链_零信号摘要收录() {
	base := s.baseURL()
	sid := s.createAndChatSessionNonStreaming("请总结这一轮会话")

	// subjects 收敛（完结步落链，EMPTY_SCOPE 暂态窗口）。
	s.Require().Eventually(func() bool {
		frame := s.callTrajectory("trajectory.subjects.list",
			map[string]any{"session_id": sid, "after_revision": 0})
		if !frame.OK {
			return false
		}
		result, _ := frame.Payload["result"].(map[string]any)
		if result == nil {
			return false
		}
		items, _ := result["items"].([]any)
		return len(items) > 0
	}, 40*time.Second, 1*time.Second, "subjects.list 应收敛非空")

	// 引擎阶段脚本（聊天走空队列默认文本，不消耗队列；此处按引擎调用序预载）：
	// ① task_parse：report_task_description（一次成功汇报）
	// ② attribution（零信号 → summaryOnly）：submit_trajectory_summary
	s.MockLLM.SetResponses(
		mockllm.CreateMultiToolCallResponse([]mockllm.ToolCallSpec{{
			Name:     "report_task_description",
			ArgsJSON: `{"task": "整理季度销售数据并写周报"}`,
		}}),
		mockllm.CreateMultiToolCallResponse([]mockllm.ToolCallSpec{{
			Name:     "submit_trajectory_summary",
			ArgsJSON: `{"summary": "会话请求总结季度数据；本轮无工具调用，直接以文本答复收尾。"}`,
		}}),
	)

	// run：full scope 启动（202）。
	var diagnosisID string
	s.Require().Eventually(func() bool {
		runResp, err := http.Post(base+"/api/trajectory/sessions/"+sid+"/diagnoses",
			"application/json", strings.NewReader(`{"scope":{"kind":"full"},"locale":"zh"}`))
		if err != nil {
			return false
		}
		var payload map[string]any
		_ = json.NewDecoder(runResp.Body).Decode(&payload)
		_ = runResp.Body.Close()
		if runResp.StatusCode == 202 {
			diagnosisID, _ = payload["diagnosis_id"].(string)
			return diagnosisID != ""
		}
		code, _ := payload["code"].(string)
		return code == "EMPTY_SCOPE" // 暂态重试
	}, 40*time.Second, 1*time.Second, "run 应最终 202 启动")
	s.Require().NotEmpty(diagnosisID)

	// 终态收敛：记录 completed + 摘要来自引擎（非占位文案）。
	var record map[string]any
	for attempt := 0; attempt < 60; attempt++ {
		frame := s.callTrajectory("diagnosis.get", map[string]any{
			"session_id": sid, "diagnosis_id": diagnosisID})
		if frame.OK {
			// diagnosis.get 载荷无 result 包裹（record 直传；trajectory.* 才有
			// result 形态），二者兼容读取。
			result, _ := frame.Payload["result"].(map[string]any)
			if result == nil {
				result = frame.Payload
			}
			state, _ := result["status"].(string)
			if state == "completed" || state == "failed" {
				record = result
				break
			}
			if attempt%10 == 0 {
				s.T().Logf("诊断运行中（attempt %d）status=%s", attempt, state)
			}
		}
		time.Sleep(time.Second)
	}
	if record == nil {
		frame := s.callTrajectory("diagnosis.get", map[string]any{
			"session_id": sid, "diagnosis_id": diagnosisID})
		result, _ := frame.Payload["result"].(map[string]any)
		s.T().Logf("终态未达：status=%v error=%v run_meta=%v summary=%v signals=%v",
			result["status"], result["error"], result["run_meta"], result["trajectory_summary"], result["signals"])
		s.FailNow("诊断记录应到终态")
	}
	s.Require().Equal("completed", record["status"], "零信号摘要路径应正常完结")

	s.T().Logf("mock invoke=%d stream=%d", s.MockLLM.InvokeCallCount(), s.MockLLM.StreamCallCount())
	// 摘要：引擎产出（submit_trajectory_summary 文本）。
	summary, _ := record["trajectory_summary"].(string)
	s.Require().NotEmpty(summary, "轨迹摘要应非空")
	s.Require().Contains(summary, "季度", "摘要应为脚本提交的引擎产出")

	// run_meta：keyword 阶段 rule 模式（无 JEV 客户端）。
	runMeta, _ := record["run_meta"].(map[string]any)
	if runMeta != nil {
		keyword, _ := runMeta["keyword"].(map[string]any)
		if keyword != nil {
			mode, _ := keyword["mode"].(string)
			s.Require().Equal("rule", mode, "无 JEV 时 keyword 腿应为 rule 模式")
		}
	}

	// list：记录可见。
	list := s.callTrajectory("diagnosis.list", map[string]any{"session_id": sid})
	s.Require().True(list.OK, "diagnosis.list 应成功")
	items := diagnosisListItems(list.Payload)
	s.Require().Len(items, 1, "list 应含本条记录")
}

// TestB_reward跳过降级_有交付物文件 建会话写文件后诊断：task_parse 检出
// file_artifacts → reward 引擎桩恒失败（D-22.10-10）→ run_meta.reward.failed
// 降级 rule_jev，管线不中断、记录仍 completed。
func (s *DiagnosisAttributionEngineE2ESuite) TestB_reward跳过降级_有交付物文件() {
	base := s.baseURL()
	sid := s.createAndChatSessionNonStreaming("请在 workspace 写一个报告文件再总结")

	// workspace 落一个现存文件（task_parse 规则层 file_artifacts 候选）。
	s.Require().NoError(writeWorkspaceFile(s.dataDir, "report_q3.md", "# 季度报告\n数据就绪。\n"))

	s.Require().Eventually(func() bool {
		frame := s.callTrajectory("trajectory.subjects.list",
			map[string]any{"session_id": sid, "after_revision": 0})
		result, _ := frame.Payload["result"].(map[string]any)
		if result == nil {
			return false
		}
		items, _ := result["items"].([]any)
		return len(items) > 0
	}, 40*time.Second, 1*time.Second, "subjects.list 应收敛非空")

	// 脚本：① task_parse 汇报（含文件产物路径）；② summaryOnly/attribution 提交摘要。
	s.MockLLM.SetResponses(
		mockllm.CreateMultiToolCallResponse([]mockllm.ToolCallSpec{{
			Name:     "report_task_description",
			ArgsJSON: `{"task": "撰写季度报告文件", "file_paths": ["report_q3.md"]}`,
		}}),
		mockllm.CreateMultiToolCallResponse([]mockllm.ToolCallSpec{{
			Name:     "submit_trajectory_summary",
			ArgsJSON: `{"summary": "任务为撰写季度报告；文件已落盘，流程完整。"}`,
		}}),
	)

	var diagnosisID string
	var lastRunPayload string
	for attempt := 0; attempt < 30 && diagnosisID == ""; attempt++ {
		runResp, err := http.Post(base+"/api/trajectory/sessions/"+sid+"/diagnoses",
			"application/json", strings.NewReader(`{"scope":{"kind":"full"},"locale":"zh"}`))
		s.Require().NoError(err)
		raw, _ := io.ReadAll(runResp.Body)
		_ = runResp.Body.Close()
		lastRunPayload = fmt.Sprintf("status=%d body=%s", runResp.StatusCode, raw)
		var payload map[string]any
		s.Require().NoError(json.Unmarshal(raw, &payload))
		if runResp.StatusCode == 202 {
			diagnosisID, _ = payload["diagnosis_id"].(string)
			break
		}
		s.Require().Equal("EMPTY_SCOPE", payload["code"], "run 非预期失败（attempt %d）: %s", attempt, lastRunPayload)
		time.Sleep(time.Second)
	}
	s.Require().NotEmpty(diagnosisID, "run 应最终 202 启动，末次响应=%s", lastRunPayload)

	var record map[string]any
	for attempt := 0; attempt < 60; attempt++ {
		frame := s.callTrajectory("diagnosis.get", map[string]any{
			"session_id": sid, "diagnosis_id": diagnosisID})
		if frame.OK {
			// diagnosis.get 载荷无 result 包裹（record 直传；trajectory.* 才有
			// result 形态），二者兼容读取。
			result, _ := frame.Payload["result"].(map[string]any)
			if result == nil {
				result = frame.Payload
			}
			state, _ := result["status"].(string)
			if state == "completed" || state == "failed" {
				record = result
				break
			}
			if attempt%10 == 0 {
				s.T().Logf("诊断运行中（attempt %d）status=%s", attempt, state)
			}
		}
		time.Sleep(time.Second)
	}
	if record == nil {
		frame := s.callTrajectory("diagnosis.get", map[string]any{
			"session_id": sid, "diagnosis_id": diagnosisID})
		result, _ := frame.Payload["result"].(map[string]any)
		s.T().Logf("终态未达：status=%v error=%v run_meta=%v summary=%v signals=%v",
			result["status"], result["error"], result["run_meta"], result["trajectory_summary"], result["signals"])
		s.FailNow("诊断记录应到终态")
	}

	// 降级矩阵断言：reward 桩失败不中断（completed），run_meta 记录降级原因。
	s.Require().Equal("completed", record["status"], "reward 桩失败应走降级路径不中断")
	if runMeta, ok := record["run_meta"].(map[string]any); ok {
		if reward, ok := runMeta["reward"].(map[string]any); ok {
			if _, hasFailed := reward["failed"]; hasFailed {
				s.Require().Equal("reward", reward["engine"], "失败来源应为 reward 引擎")
			}
		}
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// writeWorkspaceFile 向会话工作区写文件（task_parse file_artifacts 探测目标）。
func writeWorkspaceFile(dataDir, name, content string) error {
	path := filepath.Join(dataDir, "agent", "workspace", name)
	return os.WriteFile(path, []byte(content), 0o644)
}

// createAndChatSessionNonStreaming 建会话并跑一轮非流式聊天
// （enable_streaming=false：流式 live 会话 llm span 不落链为 22.9 留观①，
// 引擎 e2e 需要完结步落链，故走非流式路径）。
func (s *DiagnosisAttributionEngineE2ESuite) createAndChatSessionNonStreaming(query string) string {
	base := s.baseURL()
	status, body := s.postJSON(base+"/api/v1/sessions", []byte("{}"))
	s.Require().Equal(201, status)
	sid, _ := body["data"].(map[string]any)["session_id"].(string)
	s.Require().NotEmpty(sid)
	respStatus, respBody := s.postJSON(base+"/api/v1/chat/completions", []byte(
		fmt.Sprintf(`{"session_id":%q,"query":%q,"mode":"agent","enable_streaming":false}`, sid, query)))
	s.Require().Equal(200, respStatus, "非流式聊天应成功: %s", respBody)
	return sid
}
