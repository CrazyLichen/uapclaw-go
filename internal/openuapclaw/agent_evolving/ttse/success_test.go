package ttse

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

func successSixToolMessages() []map[string]any {
	msgs := []map[string]any{
		{"role": "user", "content": "画北京气温中文折线图"},
	}
	for i := 0; i < 6; i++ {
		msgs = append(msgs,
			map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"name": "python_exec", "arguments": "{}"}}},
			map[string]any{"role": "tool", "name": "python_exec", "content": "ok"},
		)
	}
	msgs = append(msgs, map[string]any{"role": "assistant", "content": "已生成 output/beijing.png"})
	return msgs
}

func TestClassifyExplicitScore(t *testing.T) {
	if got := ClassifyExplicitScore(0.7, 0.7); got != "success" {
		t.Errorf("边界应 success: %s", got)
	}
	if got := ClassifyExplicitScore(0.5, 0.7); got != "partial" {
		t.Errorf("中间应 partial: %s", got)
	}
	if got := ClassifyExplicitScore(0, 0.7); got != "fail" {
		t.Errorf("0 应 fail: %s", got)
	}
}

func TestTrajectoryErrorSuccessDetector(t *testing.T) {
	d := NewTrajectoryErrorSuccessDetector(0.999)
	ctx := context.Background()
	score := 0.5
	out, err := d.Detect(ctx, nil, nil, nil, &SuccessDetectContext{ExplicitScore: &score})
	if err != nil || out.Outcome != "partial" || out.Reason != "explicit-score" {
		t.Fatalf("显式分不符: %+v err=%v", out, err)
	}
	out, _ = d.Detect(ctx, nil, nil, nil, nil)
	if out.Outcome != "success" || out.Reason != "no-error-default" {
		t.Fatalf("默认 success 不符: %+v", out)
	}
	// 含 error 属性的 OTLP span → fail。
	payload := map[string]any{
		"resourceSpans": []any{map[string]any{
			"resource": map[string]any{"attributes": []any{
				map[string]any{"key": "uapclaw.trajectory_id", "value": map[string]any{"stringValue": "t1"}},
			}},
			"scopeSpans": []any{map[string]any{"spans": []any{map[string]any{
				"name": "tool.call",
				"attributes": []any{map[string]any{
					"key": "error", "value": map[string]any{"stringValue": "boom"},
				}},
			}}}},
		}},
	}
	traj, err := trajectory.NewTrajectory(payload)
	if err != nil {
		t.Fatalf("构造轨迹失败: %v", err)
	}
	if !trajectoryHasError(traj) {
		t.Fatalf("应检测到 span error 属性")
	}
	out, _ = d.Detect(ctx, traj, nil, nil, nil)
	if out.Outcome != "fail" || out.Reason != "trajectory-error" {
		t.Fatalf("轨迹错误应 fail: %+v", out)
	}
}

func TestSignalBasedSuccessDetector_显式分与执行失败与门限(t *testing.T) {
	ctx := context.Background()
	cfg := NewTTSEConfig()
	cfg.SuccessThreshold = 0.7
	cfg.DetectMinToolCalls = 5
	cfg.DetectFinalReplyChars = 1500
	model := newTTSEFakeModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		if strings.Contains(prompt, "impartial judge") {
			return llmschema.NewAssistantMessage(`{"outcome":"success","reason":"reply confirms chart saved"}`), nil
		}
		return llmschema.NewAssistantMessage(`{"is_feedback": false}`), nil
	})
	det := NewSignalBasedSuccessDetector(model, "m", cfg, nil, nil, "en")
	// 显式分短路。
	score := 0.8
	out, err := det.Detect(ctx, nil, nil, nil, &SuccessDetectContext{ExplicitScore: &score})
	if err != nil || out.Outcome != "success" || out.Score != 0.8 {
		t.Fatalf("显式分 success 不符: %+v", out)
	}
	out, _ = det.Detect(ctx, nil, nil, map[string]any{"ttse_score": 0.0}, nil)
	if out.Outcome != "fail" {
		t.Fatalf("snapshot score 0 应 fail: %+v", out)
	}
	// execution_failure（ttse_consult 的失败文本不算，普通工具失败算）。
	msgs := []map[string]any{
		{"role": "user", "content": "task"},
		{"role": "assistant", "tool_calls": []any{map[string]any{"name": "bash", "arguments": "{}"}}},
		{"role": "tool", "name": "bash", "content": "permission denied"},
	}
	out, _ = det.Detect(ctx, nil, msgs, nil, nil)
	if out.Outcome != "partial" || out.Reason != "signal:execution_failure" {
		t.Fatalf("执行失败应 partial: %+v", out)
	}
	consultMsgs := []map[string]any{
		{"role": "assistant", "tool_calls": []any{map[string]any{"name": "ttse_consult", "arguments": "{}"}}},
		{"role": "tool", "name": "ttse_consult", "content": "历史上失败的经验很多 error"},
		{"role": "user", "content": "task"},
	}
	// 无 tool_calls 计数 <5 且无 feedback → skip。
	out, _ = det.Detect(ctx, nil, consultMsgs, nil, nil)
	if out.Outcome != "skip" || out.Reason != "gate:tool_calls=1<5" {
		t.Fatalf("门限 skip 不符: %+v", out)
	}
	// snapshot ttse_invoke_tool_calls 覆盖计数 → 进入 Judge。
	out, _ = det.Detect(ctx, nil, consultMsgs, map[string]any{
		"ttse_invoke_tool_calls": 6,
		"ttse_task_query":        "snapshot 查询",
	}, nil)
	if out.Outcome != "success" || out.Reason != "judge:reply confirms chart saved" || out.Score != 1.0 {
		t.Fatalf("snapshot 门限/Judge 不符: %+v", out)
	}
}

func TestSignalBasedSuccessDetector_用户反馈与Judge分支(t *testing.T) {
	ctx := context.Background()
	cfg := NewTTSEConfig()
	baseMsgs := successSixToolMessages()
	// user_intent 命中 → partial。
	feedbackMsgs := append([]map[string]any{}, baseMsgs...)
	feedbackMsgs = append(feedbackMsgs, map[string]any{"role": "user", "content": "不对，应该用 python_exec"})
	feedbackModel := newTTSEFakeModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		if strings.Contains(prompt, "is_feedback") {
			return llmschema.NewAssistantMessage(`{"is_feedback": true, "excerpt": "不对"}`), nil
		}
		return llmschema.NewAssistantMessage("unexpected"), nil
	})
	det := NewSignalBasedSuccessDetector(feedbackModel, "m", cfg, nil, nil, "cn")
	out, _ := det.Detect(ctx, nil, feedbackMsgs, nil, nil)
	if out.Outcome != "partial" || out.Reason != "signal:user_intent" {
		t.Fatalf("user_intent 应 partial: %+v", out)
	}
	// 无 feedback 的 Judge：captured prompt 校验 query 来源 + 多 outcome 分支。
	var capturedPrompt string
	judgeResp := `{"outcome":"partial","reason":"部分目标未满足"}`
	judgeModel := newTTSEFakeModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		if strings.Contains(prompt, "is_feedback") {
			return llmschema.NewAssistantMessage(`{"is_feedback": false}`), nil
		}
		capturedPrompt = prompt
		return llmschema.NewAssistantMessage(judgeResp), nil
	})
	det2 := NewSignalBasedSuccessDetector(judgeModel, "m", cfg, nil, nil, "en")
	out, err := det2.Detect(ctx, nil, baseMsgs, map[string]any{"ttse_task_query": "snapshot query"}, nil)
	if err != nil || out.Outcome != "partial" || out.Score != 0.5 || out.Reason != "judge:部分目标未满足" {
		t.Fatalf("Judge partial 不符: %+v err=%v", out, err)
	}
	if !strings.Contains(capturedPrompt, "snapshot query") || !strings.Contains(capturedPrompt, "已生成 output/beijing.png") {
		t.Fatalf("Judge prompt 缺 query/reply: %s", capturedPrompt)
	}
	// fail outcome。
	judgeResp = `{"outcome":"fail","reason":"no goal satisfied"}`
	out, _ = det2.Detect(ctx, nil, baseMsgs, nil, nil)
	if out.Outcome != "fail" || out.Score != 0 || out.Reason != "judge:no goal satisfied" {
		t.Fatalf("Judge fail 不符: %+v", out)
	}
	// bad json / bad outcome → skip。
	for _, resp := range []string{"not json", `{"outcome":"weird","reason":"x"}`} {
		judgeResp = resp
		out, _ = det2.Detect(ctx, nil, baseMsgs, nil, nil)
		if out.Outcome != "skip" || !strings.HasPrefix(out.Reason, "judge_bad_") {
			t.Fatalf("坏 Judge 输出 %q 应 skip: %+v", resp, out)
		}
	}
	// Judge LLM 错误 → skip judge_error。
	errModel := newTTSEFakeModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		if strings.Contains(prompt, "is_feedback") {
			return llmschema.NewAssistantMessage(`{"is_feedback": false}`), nil
		}
		return nil, errors.New("judge down")
	})
	det3 := NewSignalBasedSuccessDetector(errModel, "m", cfg, nil, nil, "en")
	out, _ = det3.Detect(ctx, nil, baseMsgs, nil, nil)
	if out.Outcome != "skip" || !strings.HasPrefix(out.Reason, "judge_error:") {
		t.Fatalf("Judge 错误应 skip: %+v", out)
	}
	det3.UpdateLLM(nil, "new-model")
}

func TestParseJudgeJSON与任务Query辅助(t *testing.T) {
	if _, ok := parseJudgeJSON(""); ok {
		t.Errorf("空不应解析")
	}
	if data, ok := parseJudgeJSON("```json\n{\"outcome\":\"success\"}\n```"); !ok || data["outcome"] != "success" {
		t.Errorf("围栏 JSON 解析失败")
	}
	if data, ok := parseJudgeJSON("前缀 {\"outcome\":\"fail\"} 后缀"); !ok || data["outcome"] != "fail" {
		t.Errorf("对象子串解析失败")
	}
	if _, ok := parseJudgeJSON("```\nnot json\n```"); ok {
		t.Errorf("坏围栏不应解析")
	}
	if got := outcomeFromJudge(map[string]any{"outcome": "success"}); got == nil || got.Reason != "judge:judge" {
		t.Errorf("缺 reason 应默认 judge: %+v", got)
	}
	if got := outcomeFromJudge(map[string]any{"outcome": "bogus"}); got != nil {
		t.Errorf("非法 outcome 应 nil")
	}
	msgs := []map[string]any{
		{"role": "user", "content": "first"},
		{"role": "user", "content": "last user"},
	}
	if got := taskQuery(&SuccessDetectContext{Query: "ctx q"}, nil, msgs); got != "ctx q" {
		t.Errorf("ctx query 优先失败: %q", got)
	}
	if got := taskQuery(nil, map[string]any{"ttse_task_query": "snap q"}, msgs); got != "snap q" {
		t.Errorf("snapshot query 优先失败: %q", got)
	}
	if got := taskQuery(nil, nil, msgs); got != "last user" {
		t.Errorf("最后 user 回退失败: %q", got)
	}
	if got := taskQuery(nil, nil, nil); got != "" {
		t.Errorf("无 query 应为空: %q", got)
	}
	score := 0.4
	if got := explicitScore(nil, &SuccessDetectContext{ExplicitScore: &score}); got == nil || *got != 0.4 {
		t.Errorf("ctx 显式分失败: %v", got)
	}
	if got := explicitScore(map[string]any{"ttse_score": "0.9"}, nil); got == nil || *got != 0.9 {
		t.Errorf("snapshot 字符串分失败: %v", got)
	}
	if got := explicitScore(map[string]any{"ttse_score": "bad"}, nil); got != nil {
		t.Errorf("非法分应 nil")
	}
}
