package reward

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRanks_并列均值 测试 ranks（rewardpack.py:58-69）。
func TestRanks_并列均值(t *testing.T) {
	assert.Equal(t, []float64{0, 1.5, 1.5, 3}, Ranks([]float64{10, 30, 30, 50}))
}

// TestSpearman 边界与正常值（rewardpack.py:72-79）。
func TestSpearman(t *testing.T) {
	assert.True(t, isNaN(Spearman([]float64{1, 2}, []float64{1, 2})))
	value := Spearman([]float64{1, 2, 3, 4, 5}, []float64{2, 1, 4, 3, 5})
	assert.Equal(t, 0.8, value)
}

// TestRewardPackCandidate 测试 candidate（rewardpack.py:50-55）。
func TestRewardPackCandidate(t *testing.T) {
	deliverable, reply := RewardPackCandidate(map[string]any{
		"artifacts":      []any{map[string]any{"file": "a.md", "text": "正文"}},
		"final_response": "回复"})
	assert.Equal(t, "正文", deliverable["a.md"])
	assert.NotEmpty(t, deliverable["(workspace changes)"])
	assert.Equal(t, "回复", reply)
}

// TestRewardPackSummary 测试 summarize（rewardpack.py:82-108）。
func TestRewardPackSummary(t *testing.T) {
	rows := []map[string]any{
		{"task": "t", "round": "1", "arm": "A", "total": 60, "official": 3},
		{"task": "t", "round": "1", "arm": "B", "total": 80, "official": 4},
	}
	summary := RewardPackSummary(rows)
	assert.Equal(t, 2, summary["candidates"])
	assert.Equal(t, "1/1", summary["pairwise_agreement"], "官方 B>A 且我们 B>A → 一致")
	assert.Equal(t, 70.0, summary["mean_total"])
}

// TestRunCLI_文本作品闭环 测试 RunCLI（__main__.py main 一比一；D-22.10a-4）。
func TestRunCLI_文本作品闭环(t *testing.T) {
	dir := t.TempDir()
	taskFile := filepath.Join(dir, "task.md")
	require.NoError(t, os.WriteFile(taskFile, []byte("写标题"), 0o644))
	outPath := filepath.Join(dir, "result.json")
	modelFromRouteOverride = func(route any) (*Model, error) {
		routeMap := route.(map[string]any)
		if stringOf(routeMap["model"]) == "p" {
			return fakeModel("p", `{"criteria": [{"id": "quality", "name": "质量", "scope": "terminal", "claims": [
		{"text": "有标题", "level": "floor"}]}]}`), nil
		}
		return fakeModel("j", `{"claims": [{"index": 0, "status": "met", "reason": "ok"}], "summary": "达标"}`), nil
	}
	defer func() { modelFromRouteOverride = nil }()
	t.Setenv("REWARD_CONFIG", "")
	t.Setenv("REWARD_HOME", dir)
	t.Setenv("JIUWENSWARM_HOME", filepath.Join(dir, "none"))
	// 缺省配置需要 session 记录 → 直接注入 config 文件
	configFile := filepath.Join(dir, "reward_config.json")
	require.NoError(t, os.WriteFile(configFile, []byte(`{
		"producer": {"model": "p", "base_url": "http://fake", "api_key": "k"},
		"judge": {"model": "j", "base_url": "http://fake", "api_key": "k"},
		"criteria_budget": 3}`), 0o644))
	lines := []string{}
	err := RunCLI(context.Background(), map[string]string{
		"task": taskFile, "config": configFile, "out": outPath,
		"txt_response": "报告标题正确",
	}, func(line string) { lines = append(lines, line) }, noOpRunner{})
	require.NoError(t, err)
	require.FileExists(t, outPath)
	assert.Contains(t, strings.Join(lines, "\n"), "**总分 100 / 100**")
}

// isNaN NaN 判断。
func isNaN(value float64) bool { return value != value }
