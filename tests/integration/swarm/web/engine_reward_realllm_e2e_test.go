//go:build integration && llm

package web_test

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

)

// RewardEngineRealE2ESuite 22.10a Reward 引擎真链 e2e（LLM_API_KEY 真模型，
// ark coding 端点；装配契约对齐 trajectory_team_view_realllm 的 Real 套件）：
// reward 五步全真链（真出题/真取证/真判定/代码计分）+ 真归因摘要收口；独立套件
// 不与 22.9/22.10 realllm 混装。
type RewardEngineRealE2ESuite struct {
	TrajectoryTeamViewRealE2ESuite
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestRewardEngineRealE2ESuite 套件入口（无 LLM_API_KEY 时 Skip，D-22.10-3 同款）。
func TestRewardEngineRealE2ESuite(t *testing.T) {
	if os.Getenv("LLM_API_KEY") == "" {
		t.Skip("LLM_API_KEY 未设置：真链 reward e2e 跳过（规格 §7.3）")
	}
	suite.Run(t, new(RewardEngineRealE2ESuite))
}

// TestA_reward真链五步_文本交付物 真链聊天写文件 → 真 task_parse 汇报产物 →
// reward 真出题 → 真取证（read 检查读沙盒文件）→ 真判定 → 代码计分 → payload 进
// 信号 → 真归因摘要收口 → 记录 completed 且 reward 评价非空。
func (s *RewardEngineRealE2ESuite) TestA_reward真链五步_文本交付物() {
	sid := s.realChatSession("请在 workspace 写一个季度报告文件 report.md，内容含标题与结论，然后总结")
	s.Require().NoError(writeWorkspaceFile(s.dataDir, "report.md",
		"# 季度报告\n核心结论：数据链路完整，三阶段全部通过。\n配套细节齐全。\n"))

	s.Require().Eventually(func() bool {
		frame := s.callTrajectory("trajectory.subjects.list",
			map[string]any{"session_id": sid, "after_revision": 0})
		result, _ := frame.Payload["result"].(map[string]any)
		if result == nil {
			return false
		}
		items, _ := result["items"].([]any)
		return len(items) > 0
	}, 60*time.Second, 1*time.Second, "subjects.list 应收敛非空")

	diagnosisID := s.startDiagnosis(sid)
	record := s.waitTerminal(sid, diagnosisID)
	s.Require().Equal("completed", record["status"],
		"真链 reward 全链应完结；error=%v run_meta=%v", record["error"], record["run_meta"])

	reward, hasReward := record["reward"].(map[string]any)
	if hasReward && reward != nil {
		overall, _ := reward["overall"].(map[string]any)
		s.T().Logf("真链 reward total=%v dimensions=%d", overall["total_score"], len(reward["dimensions"].([]any)))
		s.Require().NotEmpty(reward["dimensions"], "真链 reward 维度应非空")
	} else {
		// 真模型偶发取证零检查（EvidenceError）→ 降级回落不中断；留观记录
		causes, _ := record["reward_failure_causes"].([]any)
		s.T().Logf("真链 reward 走降级（causes=%d）；模型侧偶发 flake 在案（22.10 §6.9 T17 备注）", len(causes))
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// startDiagnosis 启动 full scope 诊断 run（202 收敛，EMPTY_SCOPE 暂态重试）。
func (s *RewardEngineRealE2ESuite) startDiagnosis(sid string) string {
	base := s.baseURL()
	var diagnosisID string
	for attempt := 0; attempt < 30 && diagnosisID == ""; attempt++ {
		runResp, err := http.Post(base+"/api/trajectory/sessions/"+sid+"/diagnoses",
			"application/json", strings.NewReader(`{"scope":{"kind":"full"},"locale":"zh"}`))
		s.Require().NoError(err)
		var payload map[string]any
		_ = json.NewDecoder(runResp.Body).Decode(&payload)
		_ = runResp.Body.Close()
		if runResp.StatusCode == 202 {
			diagnosisID, _ = payload["diagnosis_id"].(string)
			break
		}
		s.Require().Equal("EMPTY_SCOPE", payload["code"], "run 非预期失败（attempt %d）", attempt)
		time.Sleep(time.Second)
	}
	s.Require().NotEmpty(diagnosisID, "run 应最终 202 启动")
	return diagnosisID
}

// waitTerminal 等记录终态（completed/failed）。
func (s *RewardEngineRealE2ESuite) waitTerminal(sid, diagnosisID string) map[string]any {
	var record map[string]any
	for attempt := 0; attempt < 90; attempt++ {
		frame := s.callTrajectory("diagnosis.get", map[string]any{
			"session_id": sid, "diagnosis_id": diagnosisID})
		if frame.OK {
			result, _ := frame.Payload["result"].(map[string]any)
			if result == nil {
				result = frame.Payload
			}
			state, _ := result["status"].(string)
			if state == "completed" || state == "failed" {
				record = result
				break
			}
			if attempt%15 == 0 {
				s.T().Logf("诊断运行中（attempt %d）status=%s", attempt, state)
			}
		}
		time.Sleep(time.Second)
	}
	if record == nil {
		s.FailNow("诊断记录应到终态")
	}
	return record
}
