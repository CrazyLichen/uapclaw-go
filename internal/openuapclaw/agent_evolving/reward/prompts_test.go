package reward

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestCriteriaPrompt_渲染 测试 budget 替换与 {{ }} 折叠（prompts.py:58-59）。
func TestCriteriaPrompt_渲染(t *testing.T) {
	rendered := CriteriaPrompt(3)
	assert.Contains(t, rendered, `at most 3 for the outcome`)
	assert.Contains(t, rendered, `{"criteria": [{"id": "short-id"`)
	assert.NotContains(t, rendered, "{{")
	assert.NotContains(t, rendered, "}}")
}

// TestPrompt_常量段完整性 测试各 prompt 关键标记存在。
func TestPrompt_常量段完整性(t *testing.T) {
	assert.True(t, strings.Contains(EvidenceAgentPrompt, "run_checks(checks=[...])"))
	assert.True(t, strings.Contains(EvidenceAgentPrompt, "read_evidence(id"))
	assert.Contains(t, EvidenceAgentPrompt, "browser actions:")
	assert.Contains(t, JudgePrompt, `"status": "met"`)
	assert.Contains(t, ArtJudgePrompt, `"severity": "major|minor"`)
	assert.Contains(t, FeedbackPrompt, `"from": "user_note"`)
	assert.Contains(t, CriteriaFeedback, "Feedback")
	assert.Contains(t, BlindNote, "cannot see screenshots")
	assert.Contains(t, ReaderNote, "shown to the user")
	assert.Contains(t, CheckGuidance, "Checks measure")
	assert.Contains(t, CheckTools, `"tool": "python"`)
}
