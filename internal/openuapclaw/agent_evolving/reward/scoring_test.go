package reward

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// criterionFixture 造一个 2 floor + 2 challenge 的维度。
func criterionFixture() map[string]any {
	return map[string]any{"id": "quality", "claims": []any{
		map[string]any{"text": "f1", "level": "floor"},
		map[string]any{"text": "f2", "level": "floor"},
		map[string]any{"text": "c1", "level": "challenge"},
		map[string]any{"text": "c2", "level": "challenge"},
	}}
}

// TestScore_全矩阵 测试 score 计分规则（scoring.py:18-42）。
func TestScore_全矩阵(t *testing.T) {
	c := criterionFixture()
	// 全 met → 100
	score, ok := Score(c, []string{"met", "met", "met", "met"})
	require.True(t, ok)
	assert.Equal(t, 100, score)
	// floor 全 met + challenge 全 partial = 75（scoring.py:9 注释）
	score, _ = Score(c, []string{"met", "met", "partial", "partial"})
	assert.Equal(t, 75, score)
	// 任一 floor unmet → 封顶 25
	score, _ = Score(c, []string{"unmet", "met", "met", "met"})
	assert.Equal(t, FloorFailCap, score)
	// 全 unknown → 不计分
	_, ok = Score(c, []string{"unknown", "unknown", "unknown", "unknown"})
	assert.False(t, ok)
	// 空 → 不计分
	_, ok = Score(c, nil)
	assert.False(t, ok)
	// 只有 challenge 落定（floor unknown）→ 按 challenge 计
	score, ok = Score(c, []string{"unknown", "unknown", "met", "met"})
	require.True(t, ok)
	assert.Equal(t, 100, score)
	// 只有 floor 落定
	score, _ = Score(c, []string{"met", "partial", "unknown", "unknown"})
	assert.Equal(t, 75, score)
}

// TestTotal_平均 测试 total（scoring.py:45-48）。
func TestTotal_平均(t *testing.T) {
	total, ok := Total([]map[string]any{{"score": 80}, {"score": 100}, {"score": nil, "scored": false}})
	require.True(t, ok)
	assert.Equal(t, 90, total)
	_, ok = Total([]map[string]any{{"score": nil, "scored": false}})
	assert.False(t, ok)
}

// TestToResult_未知状态归unknown 测试 to_result（scoring.py:51-64）。
func TestToResult_未知状态归unknown(t *testing.T) {
	c := criterionFixture()
	verdict := map[string]any{"claims": []any{
		map[string]any{"index": 0, "status": "met", "reason": "证据齐"},
		map[string]any{"index": 1, "status": "bogus", "reason": ""},
		map[string]any{"index": 2, "status": "partial", "reason": "只做一半"},
	}, "summary": "总体尚可"}
	result := ToResult(c, verdict, nil)
	assert.Equal(t, "quality", result["id"])
	assert.Equal(t, "met", anyItems(result["claims"])[0].(map[string]any)["status"])
	assert.Equal(t, "unknown", anyItems(result["claims"])[1].(map[string]any)["status"], "非法状态归 unknown")
	assert.Equal(t, "总体尚可", result["summary"])
}

// TestClaimGains 测试 claim_gains（scoring.py:67-79）。
func TestClaimGains(t *testing.T) {
	c := criterionFixture()
	result := ToResult(c, map[string]any{"claims": []any{
		map[string]any{"index": 0, "status": "met"},
		map[string]any{"index": 1, "status": "met"},
		map[string]any{"index": 2, "status": "unmet"},
		map[string]any{"index": 3, "status": "met"},
	}}, nil)
	// floor unmet：criterion 已封顶 25；把它改成 met → floor 全 met，challenge 2/4 → 62.5→63
	gains := ClaimGains([]map[string]any{result})
	gain := gains["quality#2"]
	assert.Greater(t, gain, float64(0))
}

// TestFallbackComment 测试 fallback_comment（result.py:35-39）。
func TestFallbackComment(t *testing.T) {
	result := map[string]any{"claims": []any{
		map[string]any{"status": "unmet", "reason": "缺图"},
		map[string]any{"status": "partial", "reason": "排版乱"},
	}}
	assert.Equal(t, "缺图；排版乱", FallbackComment(result))
}

// TestBuild_结果JSON形态 测试 build（result.py:42-64）。
func TestBuild_结果JSON形态(t *testing.T) {
	c := criterionFixture()
	scored := ToResult(c, map[string]any{"claims": []any{
		map[string]any{"index": 0, "status": "met"},
		map[string]any{"index": 1, "status": "met"},
		map[string]any{"index": 2, "status": "unmet"},
		map[string]any{"index": 3, "status": "met"},
	}}, []any{})
	result := Build("任务", []map[string]any{scored}, 25, "基础达成", map[string]any{"warnings": []any{"w"}})
	assert.Equal(t, SchemaVersion, result["schema_version"])
	meta := result["meta"].(map[string]any)
	assert.Equal(t, "任务", meta["task"])
	assert.Equal(t, ScoringRule, meta["scoring"])
	total := result["total"].(map[string]any)
	assert.Equal(t, 25, total["score"])
	items := anyItems(result["sub_category_items"])
	require.Len(t, items, 4)
	first := items[0].(map[string]any)
	assert.Equal(t, "floor", first["type"])
	assert.Equal(t, float64(0), first["gain"])
}

// TestFilesShown 测试 files_shown（result.py:78-85）。
func TestFilesShown(t *testing.T) {
	assert.Equal(t, "无", FilesShown(nil))
	assert.Equal(t, "a.md、b.txt", FilesShown([]string{"a.md", "b.txt"}))
	long := []string{"a.md", "b.md", "c.txt", "d/e.json", "f/g.md", "h.png"}
	shown := FilesShown(long)
	assert.Contains(t, shown, "等 6 个文件")
}

// TestRenderMarkdown 测试 render（result.py:88-135）。
func TestRenderMarkdown(t *testing.T) {
	c := criterionFixture()
	scored := ToResult(c, map[string]any{"claims": []any{
		map[string]any{"index": 0, "status": "met"},
		map[string]any{"index": 1, "status": "unmet", "reason": "缺章节"},
		map[string]any{"index": 2, "status": "partial", "reason": "只做一半"},
		map[string]any{"index": 3, "status": "met"},
	}, "summary": "总体尚可"}, []any{})
	result := Build("任务", []map[string]any{scored}, 25, "基础达成",
		map[string]any{"deliverable": []any{"a.md"}, "final_reply": "回复"})
	text := RenderMarkdown(result, "")
	assert.Contains(t, text, "**总分 25 / 100**")
	assert.Contains(t, text, "✗ f2——缺章节")
	assert.Contains(t, text, "◐ c1——只做一半")
	assert.Contains(t, text, "计分：")
}
