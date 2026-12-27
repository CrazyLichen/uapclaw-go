package offlinememory

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
)

// TestPrompts_L2 验证 L2 提示词关键约束与用户提示词拼接。
func TestPrompts_L2(t *testing.T) {
	assert.Contains(t, L2SystemPrompt, "correlation_notes")
	assert.Contains(t, L2SystemPrompt, "profile")
	assert.Contains(t, L2SystemPrompt, "MANDATORY")
	assert.Contains(t, L2SystemPrompt, "200 to 500 words")

	prompt := BuildL2UserPrompt("backend_dev", "tech_lead", "", "")
	assert.Contains(t, prompt, "Reflecting member (role_type): backend_dev")
	assert.Contains(t, prompt, "Partner (role_type): tech_lead")
	assert.Contains(t, prompt, "(no direct messages found — should not normally happen)")
	assert.NotContains(t, prompt, "PREVIOUS correlation notes")

	withNotes := BuildL2UserPrompt("researcher", "writer", "evidence text", "old notes")
	assert.Contains(t, withNotes, "evidence text")
	assert.Contains(t, withNotes, "## This member's PREVIOUS correlation notes about this partner")
	assert.Contains(t, withNotes, "old notes")
}

// TestPrompts_L3 验证 L3 提示词关键段与用户提示词/playbook 格式化。
func TestPrompts_L3(t *testing.T) {
	assert.Contains(t, L3SystemPrompt, "PROCESS EVIDENCE")
	assert.Contains(t, L3SystemPrompt, "GROUND TRUTH")
	assert.Contains(t, L3SystemPrompt, "agent_change")
	assert.Contains(t, L3SystemPrompt, "workflow")
	assert.Contains(t, L3SystemPrompt, "constitution")
	assert.Contains(t, L3SystemPrompt, "communication")

	user := BuildL3UserPrompt("coding", "hierarchical", "episode evidence", "playbook block")
	assert.Contains(t, user, "Task category: coding")
	assert.Contains(t, user, "Team mode: hierarchical")
	assert.Contains(t, user, "## This episode's evidence")
	assert.Contains(t, user, "episode evidence")
	assert.Contains(t, user, "## Current playbook (accumulated from previous episodes)")
	assert.Contains(t, user, "playbook block")

	// 空 playbook
	assert.Equal(t,
		`(playbook is currently empty for this task_category — everything you find is "new")`,
		FormatPlaybookForPrompt(map[string]any{}))

	// 活动条目按 support 降序；deprecated 过滤
	items := map[string]any{
		"low":        map[string]any{"category": "workflow", "support_count": 1, "contradict_count": 0, "description": "low"},
		"high":       map[string]any{"category": "agent_change", "support_count": 5, "contradict_count": 2, "description": "high"},
		"inactive":   map[string]any{"status": "deprecated", "support_count": 99, "description": "gone"},
		"bad":        "not-map",
		"tie_b":      map[string]any{"support_count": 3, "description": "tie b"},
		"tie_a":      map[string]any{"support_count": 3, "description": "tie a"},
		"missing_st": map[string]any{"support_count": 0, "description": "zero"},
	}
	block := FormatPlaybookForPrompt(items)
	lines := strings.Split(block, "\n")
	require.Len(t, lines, 5)
	assert.Equal(t, "- id=high [agent_change] support=5 contradict=2: high", lines[0])
	assert.Equal(t, "- id=tie_a [] support=3 contradict=0: tie a", lines[1])
	assert.Equal(t, "- id=tie_b [] support=3 contradict=0: tie b", lines[2])
	assert.Equal(t, "- id=low [workflow] support=1 contradict=0: low", lines[3])
	assert.Equal(t, "- id=missing_st [] support=0 contradict=0: zero", lines[4])
}

// TestReflectPair_成功解析 验证 L2 解析结果与消息结构。
func TestReflectPair_成功解析(t *testing.T) {
	model, client := newFakeModel(t, textResp(`{
		"correlation_notes": "Communicates clearly and follows up promptly.",
		"profile": {"reliability": "high", "strengths": ["clear communicator"]}
	}`))
	res, err := ReflectPair(context.Background(), model, ReflectPairOptions{
		ReflectingRole: "researcher",
		PartnerRole:    "writer",
		EvidenceBlock:  "[t1] researcher -> writer: draft",
		ExistingNotes:  "old",
	})
	require.NoError(t, err)
	assert.Equal(t, "Communicates clearly and follows up promptly.", res.CorrelationNotes)
	assert.Equal(t, "high", res.Profile["reliability"])
	assert.Equal(t, []any{"clear communicator"}, res.Profile["strengths"])
	assert.Equal(t, 1, client.callCount())

	texts := client.callTexts(t, 0)
	require.Len(t, texts, 2)
	assert.Equal(t, L2SystemPrompt, texts[0])
	assert.Equal(t, BuildL2UserPrompt("researcher", "writer", "[t1] researcher -> writer: draft", "old"), texts[1])
}

// TestReflectPair_缺失字段默认空与代码块解析 验证默认值与 markdown code fence。
func TestReflectPair_缺失字段默认空(t *testing.T) {
	model, _ := newFakeModel(t, textResp("```json\n{}\n```"))
	res, err := ReflectPair(context.Background(), model, ReflectPairOptions{
		ReflectingRole: "researcher", PartnerRole: "writer", EvidenceBlock: "ev",
	})
	require.NoError(t, err)
	assert.Equal(t, "", res.CorrelationNotes)
	assert.NotNil(t, res.Profile)
	assert.Empty(t, res.Profile)
}

// TestReflectPair_重试与耗尽 验证一次坏响应后恢复与持续非法 JSON 耗尽错误。
func TestReflectPair_重试后成功(t *testing.T) {
	model, client := newFakeModel(t,
		textResp("not json"),
		textResp(`{"correlation_notes":"ok","profile":{}}`),
	)
	res, err := ReflectPair(context.Background(), model, ReflectPairOptions{
		ReflectingRole: "a", PartnerRole: "b", EvidenceBlock: "e", Retries: 3,
	})
	require.NoError(t, err)
	assert.Equal(t, "ok", res.CorrelationNotes)
	assert.Equal(t, 2, client.callCount())
}

func TestReflectPair_耗尽重试返回BaseError(t *testing.T) {
	model, client := newFakeModel(t, textResp("bad1"), textResp("bad2"), textResp("bad3"))
	_, err := ReflectPair(context.Background(), model, ReflectPairOptions{
		ReflectingRole: "a", PartnerRole: "b", EvidenceBlock: "e", Retries: 3,
	})
	require.Error(t, err)
	assert.Equal(t, 3, client.callCount())
	var baseErr *exception.BaseError
	require.ErrorAs(t, err, &baseErr)
	assert.Equal(t, exception.StatusToolchainEvolvingMemoryLlmGenerationExecutionError, baseErr.Status())
	assert.Contains(t, err.Error(), "L2 reflection failed after 3 attempts")
}

// TestReflectPair_默认重试次数 验证 Retries=0 时按 3 次默认。
func TestReflectPair_默认重试次数(t *testing.T) {
	model, client := newFakeModel(t, textResp("bad"), textResp("bad"), textResp("bad"))
	_, err := ReflectPair(context.Background(), model, ReflectPairOptions{})
	require.Error(t, err)
	assert.Equal(t, 3, client.callCount())
	assert.Contains(t, err.Error(), "after 3 attempts")
}

// TestReflectPair_校验失败重试 覆盖非对象、字段类型错误、profile null。
func TestReflectPair_校验失败重试(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"非对象", `["a"]`},
		{"correlation_notes 非字符串", `{"correlation_notes": 123}`},
		{"profile null", `{"profile": null}`},
		{"profile 非对象", `{"profile": "x"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			model, client := newFakeModel(t, textResp(tc.content), textResp(tc.content))
			_, err := ReflectPair(context.Background(), model, ReflectPairOptions{Retries: 2})
			require.Error(t, err)
			assert.Equal(t, 2, client.callCount())
		})
	}
}

// TestReflectPair_调用异常直接返回 验证模型调用错误不重试。
func TestReflectPair_调用异常直接返回(t *testing.T) {
	wantErr := errors.New("network down")
	model, client := newFakeModel(t, fakeLLMResponse{err: wantErr})
	_, err := ReflectPair(context.Background(), model, ReflectPairOptions{Retries: 3})
	require.ErrorIs(t, err, wantErr)
	assert.Equal(t, 1, client.callCount())
}
