package metis

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
)

func buildTestTrajectory(t *testing.T) *trajectory.Trajectory {
	t.Helper()
	attrs := trajectory.WriteLLMExchange(nil, []map[string]any{
		{"role": "assistant", "content": "answer text", "tool_calls": []any{
			map[string]any{"name": "list_items", "function": map[string]any{"name": "list_items"}},
		}},
	})
	llmSpan := map[string]any{
		"traceId": "t1", "spanId": "s1", "name": "llm.call",
		"startTimeUnixNano": "1", "endTimeUnixNano": "2",
		"attributes": trajectory.AttributesFromMap(attrs),
	}
	toolSpan := map[string]any{
		"traceId": "t1", "spanId": "s2", "name": "tool.list_items",
		"startTimeUnixNano": "3", "endTimeUnixNano": "4",
		"attributes": trajectory.AttributesFromMap(map[string]any{
			"gen_ai.tool.name":           "list_items",
			"gen_ai.tool.call.id":        "c1",
			"gen_ai.tool.call.arguments": `{"page":1}`,
			"gen_ai.tool.call.result":    `{"items":[1]}`,
		}),
	}
	resourceAttr := []any{
		map[string]any{"key": trajectory.TrajectoryID, "value": map[string]any{"stringValue": "traj-1"}},
	}
	payload := map[string]any{
		"resourceSpans": []any{
			map[string]any{
				"resource": map[string]any{"attributes": resourceAttr},
				"scopeSpans": []any{
					map[string]any{"scope": map[string]any{}, "spans": []any{llmSpan, toolSpan}},
				},
			},
		},
	}
	traj, err := trajectory.FromOTLP(payload)
	require.NoError(t, err)
	return traj
}

func TestRenderTrajectoryText_基本渲染(t *testing.T) {
	traj := buildTestTrajectory(t)
	text := RenderTrajectoryText(traj)
	assert.Contains(t, text, "[step 1 | assistant]")
	assert.Contains(t, text, "answer text")
	assert.Contains(t, text, "calls: list_items")
	assert.Contains(t, text, "[step 2 | tool]")
	assert.Contains(t, text, "tool: list_items")
	assert.Contains(t, text, `args: {"page":1}`)
	assert.Contains(t, text, `result: {"items":[1]}`)
	assert.Equal(t, "", RenderTrajectoryText(nil))
}

func TestClipText与AsText(t *testing.T) {
	assert.Equal(t, "abc", clipText("  abc  ", 10))
	long := strings.Repeat("x", 11)
	assert.Equal(t, "xxxxxxx...", clipText(long, 10))
	assert.Equal(t, "", asText(nil))
	assert.Equal(t, "raw", asText("raw"))
	assert.Contains(t, asText(map[string]any{"a": 1}), `"a":1`)
}
