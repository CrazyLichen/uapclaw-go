package reward

import (
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestProgress_阶段推进与收口 测试 Progress stage/tick/finish/fail
// （progress.py:12-67）。
func TestProgress_阶段推进与收口(t *testing.T) {
	path := ""
	progress := NewProgress(path, "diag")
	assert.Equal(t, "criteria", progress.State["stage"])
	progress.Stage("evidence", 5, "")
	assert.Equal(t, "evidence", progress.State["stage"])
	assert.Equal(t, float64(5), progress.State["total"])
	progress.Tick("")
	assert.Equal(t, float64(1), progress.State["done"])
	progress.Finish(88)
	assert.Equal(t, "finished", progress.State["execution"])
	assert.Equal(t, "done", progress.State["stage"])
	assert.Equal(t, 100, progress.State["percent"])
	assert.Equal(t, float64(88), progress.State["score"])
	failed := NewProgress("", "diag")
	failed.Fail(errors.New("boom"))
	assert.Equal(t, "failed", failed.State["execution"])
	assert.Contains(t, failed.State["error"], "boom")
}

// TestProgress_写盘与轮换 测试写 JSON 文件（progress.py:36-42）与
// ForSession 无会话时 no-op（progress.py:27-34）。
func TestProgress_写盘与轮换(t *testing.T) {
	dir := t.TempDir()
	progress := NewProgress(dir+"/card.json", "")
	progress.Stage("judging", 3, "判定中")
	assert.FileExists(t, dir+"/card.json")
	noop := ForSession("diag")
	assert.Empty(t, noop.Path(), "无会话目录 → 无文件 no-op")
}

// TestRewardOptions_ForRun 私有副本（options.py:39-41）。
func TestRewardOptions_ForRun(t *testing.T) {
	options := &RewardOptions{Log: nil, Warnings: []string{"w1"}}
	run := options.ForRun()
	assert.NotNil(t, run.Log, "log 恒可调用")
	run.Warnings = append(run.Warnings, "w2")
	assert.Len(t, options.Warnings, 1, "不改原列表")
}

// TestQuiet 安静日志（options.py:8-9）。
func TestQuiet(t *testing.T) {
	assert.NotPanics(t, func() { Quiet("anything") })
	assert.NotNil(t, Quiet)
	_ = os.Getenv("REWARD_HOME") // 触碰环境读取面
}
