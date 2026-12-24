package reward

import (
	"context"
	"os"
	"strings"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeEvidenceRunner 脚本化 runner：按脚本依次调用 run_checks/read_evidence，
// 然后空回复停止。
type fakeEvidenceRunner struct {
	steps  []func(run *EvidenceRun, seed map[string]any)
	called int
}

func (f *fakeEvidenceRunner) RunRound(ctx context.Context, run *EvidenceRun, seed map[string]any, turns int, already []map[string]any, stop <-chan struct{}) string {
	if f.called < len(f.steps) {
		step := f.steps[f.called]
		f.called++
		step(run, seed)
		return ""
	}
	return ""
}

// TestEvidenceRun_RunChecks_read检查 测试 run_checks（evidence_agent.py:177-218）。
func TestEvidenceRun_RunChecks_read检查(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello\nreward\n"), 0o644))
	run := NewEvidenceRun([]map[string]any{{"id": "quality"}}, map[string]any{"root": root, "tools": []any{"read"}}, t.TempDir(), nil)
	out := run.RunChecks([]any{
		map[string]any{"tool": "read", "path": "a.txt", "criteria": []any{"quality"}},
	})
	results := out["results"].([]any)
	require.Len(t, results, 1)
	row := results[0].(map[string]any)
	assert.Equal(t, true, row["ok"])
	assert.Contains(t, row["result"], "hello")
	// 重复检查：引用已有结果
	out = run.RunChecks([]any{
		map[string]any{"tool": "read", "path": "a.txt", "criteria": []any{"quality"}},
	})
	results = out["results"].([]any)
	require.Len(t, results, 1)
	assert.Equal(t, "c1", results[0].(map[string]any)["id"])
}

// TestEvidenceRun_空转计数 测试 stalled → stop（evidence_agent.py:166-175）。
func TestEvidenceRun_空转计数(t *testing.T) {
	run := NewEvidenceRun([]map[string]any{{"id": "quality"}}, map[string]any{"root": t.TempDir()}, t.TempDir(), nil)
	logs := []string{}
	run.log = func(line string) { logs = append(logs, line) }
	// 空列表 = 空转
	run.RunChecks([]any{})
	run.RunChecks([]any{})
	// 第 2 次空转 → idle=2 ≥ IdleHint → stop 字段出现
	assert.Empty(t, run.Stop(), "未到 IdleStop 不关 stop")
	run.RunChecks([]any{})
	run.RunChecks([]any{})
	select {
	case <-run.Stop():
		assert.Contains(t, logs, "evidence agent stopped: 4 tool calls in a row without a new check")
	default:
		t.Fatal("连续 4 次空转应关闭 stop")
	}
}

// TestEvidenceRun_ReadEvidence 测试 read_evidence（evidence_agent.py:223-237）。
func TestEvidenceRun_ReadEvidence(t *testing.T) {
	root := t.TempDir()
	run := NewEvidenceRun([]map[string]any{{"id": "quality"}}, map[string]any{"root": root}, t.TempDir(), nil)
	run.RunChecks([]any{map[string]any{"tool": "read", "path": "", "criteria": []any{"quality"}}})
	// 非法 id
	out := run.ReadEvidence("bogus", "", 1, 80)
	assert.Contains(t, out["action_error"], "no saved result")
	// 合法 id：c1 已存
	out = run.ReadEvidence("c1", "", 1, 80)
	assert.Equal(t, "c1", out["id"])
}

// TestEvidenceRun_轮限与空回复停止 测试 Gather 全链（evidence_agent.py:431-483）。
func TestEvidenceRun_轮限与空回复停止(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.txt"), []byte("data"), 0o644))
	logs := []string{}
	criteria := []map[string]any{{"id": "quality", "name": "质量", "claims": []any{
		map[string]any{"text": "文件存在", "level": "floor"}}}}
	evidenceCtx := map[string]any{"root": root, "tools": []any{"read"},
		"plan_input": map[string]any{"final_reply": "文本回复", "workspace": map[string]any{}}}
	// 情形一：agent 不跑任何检查、纯文本回复 → 直接判（evidence_agent.py:469-474）
	runner := &fakeEvidenceRunner{}
	out, err := Gather(context.Background(), criteria, evidenceCtx, runner, func(l string) { logs = append(logs, l) }, Rounds, nil)
	require.NoError(t, err)
	assert.Empty(t, out["quality"].Facts)
	assert.Contains(t, strings.Join(logs, "\n"), "text-only reply supplied directly")
	// 情形二：有文件交付物但 agent 零检查 → EvidenceError
	evidenceCtx2 := map[string]any{"root": root, "tools": []any{"read"},
		"plan_input": map[string]any{"final_reply": "", "workspace": map[string]any{"files": []any{"a.txt"}}}}
	_, err = Gather(context.Background(), criteria, evidenceCtx2, &fakeEvidenceRunner{}, nil, Rounds, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ran no check")
}

// TestEvidenceRun_带检查的runner 测试 runner 驱动 run_checks 后判定。
func TestEvidenceRun_带检查的runner(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.txt"), []byte("data"), 0o644))
	criteria := []map[string]any{{"id": "quality", "name": "质量", "claims": []any{
		map[string]any{"text": "文件存在", "level": "floor"}}}}
	evidenceCtx := map[string]any{"root": root, "tools": []any{"read"},
		"plan_input": map[string]any{"final_reply": "", "workspace": map[string]any{"files": []any{"a.txt"}}}}
	runner := &fakeEvidenceRunner{steps: []func(*EvidenceRun, map[string]any){
		func(run *EvidenceRun, seed map[string]any) {
			run.RunChecks([]any{map[string]any{"tool": "read", "path": "a.txt", "criteria": []any{"quality"}}})
		},
	}}
	evidenceMap, err := Gather(context.Background(), criteria, evidenceCtx, runner, nil, Rounds, nil)
	require.NoError(t, err)
	evidence := evidenceMap["quality"]
	require.Len(t, evidence.Facts, 1)
	assert.Contains(t, evidence.Facts[0]["output"], "data")
}

// TestEvidenceRun_预取证计入 测试 prefetched/AddDone（evidence_agent.py:141-153, 443-444）。
func TestEvidenceRun_预取证计入(t *testing.T) {
	root := t.TempDir()
	criteria := []map[string]any{{"id": "quality", "name": "质量", "claims": []any{}}}
	evidenceCtx := map[string]any{"root": root, "tools": []any{"read"},
		"plan_input": map[string]any{"final_reply": "", "workspace": map[string]any{"files": []any{"a.txt"}}}}
	logs := []string{}
	_, err := Gather(context.Background(), criteria, evidenceCtx, &fakeEvidenceRunner{}, func(l string) { logs = append(logs, l) },
		Rounds, []Prefetched{{
			Check: map[string]any{"tool": "read", "path": "missing.txt"},
			Facts: map[string]any{"tool": "read", "could_not_run": "Error: missing"},
		}})
	// 预取检查失败 → 全部检查失败 → EvidenceError（evidence_agent.py:477-479）
	require.Error(t, err)
	assert.Contains(t, err.Error(), "every check failed")
}

// TestWithTool_字段推断 测试 with_tool（evidence_agent.py:55-62）。
func TestWithTool_字段推断(t *testing.T) {
	assert.Equal(t, "browser", WithTool(map[string]any{"page": "index.html"})["tool"])
	assert.Equal(t, "browser", WithTool(map[string]any{"actions": []any{}})["tool"])
	assert.Equal(t, "python", WithTool(map[string]any{"code": "print(1)"})["tool"])
	assert.Equal(t, "read", WithTool(map[string]any{"path": "a.txt"})["tool"])
	assert.Empty(t, WithTool(map[string]any{})["tool"])
	assert.Equal(t, "browser", WithTool(map[string]any{"tool": "browser"})["tool"], "已声明不覆盖")
}

// TestCheckKey_簿记字段除外 测试 check_key（evidence_agent.py:91-94）。
func TestCheckKey_簿记字段除外(t *testing.T) {
	a := CheckKey(map[string]any{"tool": "read", "path": "a.txt", "note": "x"})
	b := CheckKey(map[string]any{"path": "a.txt", "tool": "read", "note": "y", "criteria": []any{"q"}})
	assert.Equal(t, a, b, "note/criteria 不参与判重")
}

// TestCheckFailed 测试 check_failed（evidence_agent.py:104-106）。
func TestCheckFailed(t *testing.T) {
	assert.NotEmpty(t, CheckFailed(map[string]any{"skipped": "tool missing"}))
	assert.NotEmpty(t, CheckFailed(map[string]any{"timed_out": 240}))
	assert.Empty(t, CheckFailed(map[string]any{"exit_code": 0}))
}
