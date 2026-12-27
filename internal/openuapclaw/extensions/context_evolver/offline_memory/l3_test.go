package offlinememory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
)

// mustParseTime 断言时间戳可被 RFC3339Nano 解析。
func mustParseTime(t *testing.T, raw any) time.Time {
	t.Helper()
	s, ok := raw.(string)
	require.True(t, ok, "时间字段应为字符串: %T", raw)
	parsed, err := time.Parse(time.RFC3339Nano, s)
	require.NoError(t, err, "无法解析时间 %q", s)
	require.False(t, parsed.IsZero())
	return parsed
}

// TestL3_ApplyActions_NewAction 验证 new 动作创建条目、counts 与 agent_change 同步 taxonomy。
func TestL3_ApplyActions_NewAction(t *testing.T) {
	playbook := map[string]any{"items": map[string]any{}}
	actions := []map[string]any{{
		"verdict":     "new",
		"category":    "workflow",
		"description": "when N roles write independent sections, add an integration pass",
	}}
	got, counts := ApplyActions(playbook, actions, "sample_1", "general", nil)
	assert.Equal(t, playbook, got)
	assert.Equal(t, map[string]int{"reinforced": 0, "contradicted": 0, "added": 1, "skipped": 0}, counts)
	items := playbook["items"].(map[string]any)
	require.Len(t, items, 1)
	var item map[string]any
	for _, raw := range items {
		item = raw.(map[string]any)
	}
	assert.Equal(t, "workflow", item["category"])
	assert.Equal(t, "when N roles write independent sections, add an integration pass", item["description"])
	assert.Equal(t, "", item["action"])
	assert.Equal(t, "", item["recommended_role_type"])
	assert.Equal(t, "", item["trigger_condition"])
	assert.Equal(t, "", item["expertise"])
	assert.Equal(t, 1, item["support_count"])
	assert.Equal(t, 0, item["contradict_count"])
	assert.Equal(t, []any{"sample_1"}, item["evidence_sample_ids"])
	assert.Equal(t, "general", item["task_category"])
	assert.Equal(t, "active", item["status"])
	first := mustParseTime(t, item["first_seen"])
	last := mustParseTime(t, item["last_updated"])
	assert.WithinDuration(t, first, last, time.Second)
}

// TestL3_ApplyActions_PlaybookInitAndAgentChangeTaxonomy 验证缺省 items、taxonomy 同步与 expertise 回落。
func TestL3_ApplyActions_PlaybookInitAndAgentChangeTaxonomy(t *testing.T) {
	taxPath := filepath.Join(t.TempDir(), "role_taxonomy.yaml")
	playbook := map[string]any{"items": "bad"} // 非 map 重置为空
	actions := []map[string]any{{
		"verdict":               "new",
		"category":              "agent_change",
		"action":                "include",
		"recommended_role_type": "fact_researcher",
		"trigger_condition":     "task needs independent fact-checking",
		"expertise":             "Verifies factual claims against sources.",
		"description":           "fallback desc",
	}}
	_, counts := ApplyActions(playbook, actions, "s1", "general", &taxPath)
	assert.Equal(t, 1, counts["added"])
	taxonomy, err := LoadYAML(taxPath)
	require.NoError(t, err)
	assert.Equal(t, "Verifies factual claims against sources.", taxonomy["fact_researcher"])

	// expertise 为空时 taxonomy 描述回落 description
	taxPath2 := filepath.Join(t.TempDir(), "role_taxonomy.yaml")
	playbook2 := map[string]any{}
	actions2 := []map[string]any{{
		"verdict":               "new",
		"category":              "agent_change",
		"recommended_role_type": "reviewer2",
		"description":           "description fallback",
	}}
	_, _ = ApplyActions(playbook2, actions2, "s1", "general", &taxPath2)
	taxonomy2, err := LoadYAML(taxPath2)
	require.NoError(t, err)
	assert.Equal(t, "description fallback", taxonomy2["reviewer2"])
}

// TestL3_ApplyActions_ReinforceContradict 验证计数、证据截断、description 不重写、未知项/verdict。
func TestL3_ApplyActions_ReinforceContradict(t *testing.T) {
	evidence := make([]any, 0, EvidenceCap+2)
	for i := 0; i < EvidenceCap+2; i++ {
		evidence = append(evidence, "old")
	}
	playbook := map[string]any{"items": map[string]any{
		"abc123": map[string]any{
			"description":         "original text",
			"support_count":       float64(1),
			"contradict_count":    0,
			"evidence_sample_ids": evidence,
			"status":              "active",
		},
	}}
	_, counts := ApplyActions(playbook, []map[string]any{
		{"verdict": "reinforce", "item_id": "abc123"},
		{"verdict": "contradict", "item_id": "abc123"},
		{"verdict": "contradict", "item_id": "missing"},
		{"verdict": "bogus"},
		{"item_id": "abc123"},
	}, "s1", "general", nil)
	assert.Equal(t, map[string]int{"reinforced": 1, "contradicted": 1, "added": 0, "skipped": 3}, counts)
	item := playbook["items"].(map[string]any)["abc123"].(map[string]any)
	assert.Equal(t, 2, getIntOr(item, "support_count", 0))
	assert.Equal(t, 1, getIntOr(item, "contradict_count", 0))
	assert.Equal(t, "original text", item["description"])
	ev := item["evidence_sample_ids"].([]any)
	require.Len(t, ev, EvidenceCap)
	assert.Equal(t, "old", ev[0])
	assert.Equal(t, "s1", ev[len(ev)-1])
	mustParseTime(t, item["last_updated"])
}

// TestL3_ApplyActions_EvidenceAppendWhenMissing 验证旧条目无 evidence_sample_ids 时初始化并追加。
func TestL3_ApplyActions_EvidenceAppendWhenMissing(t *testing.T) {
	playbook := map[string]any{"items": map[string]any{
		"x": map[string]any{"support_count": 1, "contradict_count": 0},
	}}
	_, counts := ApplyActions(playbook, []map[string]any{{"verdict": "reinforce", "item_id": "x"}}, "s2", "cat", nil)
	assert.Equal(t, 1, counts["reinforced"])
	item := playbook["items"].(map[string]any)["x"].(map[string]any)
	assert.Equal(t, []any{"s2"}, item["evidence_sample_ids"])
}

// TestL3_ApplyActions_SyncErrorWarn 验证 taxonomy 写入失败仅告警不 panic。
func TestL3_ApplyActions_SyncErrorWarn(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o644))
	badPath := filepath.Join(blocker, "tax.yaml") // 父路径是文件，保存失败
	_, counts := ApplyActions(map[string]any{"items": map[string]any{}}, []map[string]any{{
		"verdict":               "new",
		"category":              "agent_change",
		"recommended_role_type": "r",
		"description":           "d",
	}}, "s1", "general", &badPath)
	assert.Equal(t, 1, counts["added"])
}

// TestL3_FormatItemsForDedup 验证去重格式化排序、过滤与默认字段。
func TestL3_FormatItemsForDedup(t *testing.T) {
	assert.Equal(t, "(no active items)", FormatItemsForDedup(map[string]any{}))
	items := map[string]any{
		"b":    map[string]any{"category": "workflow", "support_count": 2, "contradict_count": 1, "description": "desc b"},
		"a":    map[string]any{"status": "active", "description": "desc a"},
		"gone": map[string]any{"status": "deprecated", "description": "desc gone"},
		"bad":  "not-map",
		"c":    map[string]any{"status": "active", "category": "comm", "support_count": 3, "contradict_count": 0, "description": "desc c"},
	}
	out := FormatItemsForDedup(items)
	lines := strings.Split(out, "\n")
	require.Len(t, lines, 3)
	assert.Equal(t, "- id=a [] support=0 contradict=0: desc a", lines[0])
	assert.Equal(t, "- id=b [workflow] support=2 contradict=1: desc b", lines[1])
	assert.Equal(t, "- id=c [comm] support=3 contradict=0: desc c", lines[2])
}

// TestL3_ProposeActions 覆盖成功、空列表、缺省、重试耗尽、校验与调用异常。
func TestL3_ProposeActions(t *testing.T) {
	t.Run("成功解析 actions", func(t *testing.T) {
		model, client := newFakeModel(t, textResp(`{"actions":[{"verdict":"new","category":"workflow","item_id":"x","n":1}]}`))
		res, err := ProposeActions(context.Background(), model, "general", "dynamic", "evidence", "(empty)", 3)
		require.NoError(t, err)
		require.Len(t, res.Actions, 1)
		assert.Equal(t, "new", res.Actions[0]["verdict"])
		assert.Equal(t, float64(1), res.Actions[0]["n"])
		texts := client.callTexts(t, 0)
		require.Len(t, texts, 2)
		assert.Equal(t, L3SystemPrompt, texts[0])
		assert.Contains(t, texts[1], "Task category: general")
	})
	t.Run("空 actions 正常", func(t *testing.T) {
		model, _ := newFakeModel(t, textResp(`{"actions":[]}`))
		res, err := ProposeActions(context.Background(), model, "general", "dynamic", "ev", "(empty)", 3)
		require.NoError(t, err)
		assert.Empty(t, res.Actions)
		assert.NotNil(t, res.Actions)
	})
	t.Run("缺失 actions 默认空", func(t *testing.T) {
		model, _ := newFakeModel(t, textResp(`{}`))
		res, err := ProposeActions(context.Background(), model, "general", "dynamic", "ev", "(empty)", 0)
		require.NoError(t, err)
		assert.Empty(t, res.Actions)
	})
	t.Run("重试后成功", func(t *testing.T) {
		model, client := newFakeModel(t, textResp("bad"), textResp(`{"actions":[]}`))
		res, err := ProposeActions(context.Background(), model, "g", "m", "e", "p", 3)
		require.NoError(t, err)
		assert.Empty(t, res.Actions)
		assert.Equal(t, 2, client.callCount())
	})
	t.Run("重试耗尽", func(t *testing.T) {
		model, client := newFakeModel(t, textResp("bad"), textResp("bad"))
		_, err := ProposeActions(context.Background(), model, "g", "m", "e", "p", 2)
		require.Error(t, err)
		assert.Equal(t, 2, client.callCount())
		var baseErr *exception.BaseError
		require.ErrorAs(t, err, &baseErr)
		assert.Equal(t, exception.StatusToolchainEvolvingMemoryLlmGenerationExecutionError, baseErr.Status())
		assert.Contains(t, err.Error(), "L3 propose_actions failed after 2 attempts")
	})
	t.Run("校验失败类型", func(t *testing.T) {
		for _, bad := range []string{
			`["x"]`,
			`{"actions": null}`,
			`{"actions": "x"}`,
			`{"actions": [1]}`,
		} {
			model, client := newFakeModel(t, textResp(bad))
			_, err := ProposeActions(context.Background(), model, "g", "m", "e", "p", 1)
			require.Error(t, err, bad)
			assert.Equal(t, 1, client.callCount())
		}
	})
	t.Run("调用异常直接返回", func(t *testing.T) {
		wantErr := errors.New("llm err")
		model, client := newFakeModel(t, fakeLLMResponse{err: wantErr})
		_, err := ProposeActions(context.Background(), model, "g", "m", "e", "p", 3)
		require.ErrorIs(t, err, wantErr)
		assert.Equal(t, 1, client.callCount())
	})
}

// TestL3_ProposeMerges 覆盖合并提案成功、空、重试耗尽、校验与异常。
func TestL3_ProposeMerges(t *testing.T) {
	t.Run("成功解析 merges", func(t *testing.T) {
		model, client := newFakeModel(t, textResp(`{"merges":[{"keep_id":"a","merge_ids":["b"],"merged_description":"combined"}]}`))
		res, err := ProposeMerges(context.Background(), model, "general", "- id=a ...\n- id=b ...", 3)
		require.NoError(t, err)
		require.Len(t, res.Merges, 1)
		assert.Equal(t, "a", res.Merges[0].KeepID)
		assert.Equal(t, []string{"b"}, res.Merges[0].MergeIDs)
		assert.Equal(t, "combined", res.Merges[0].MergedDescription)
		texts := client.callTexts(t, 0)
		require.Len(t, texts, 2)
		assert.Contains(t, texts[0], "consolidating a playbook")
		assert.Contains(t, texts[1], "Task category: general")
		assert.Contains(t, texts[1], "- id=a ...")
	})
	t.Run("空 merges 与缺省", func(t *testing.T) {
		for _, body := range []string{`{"merges":[]}`, `{}`} {
			model, _ := newFakeModel(t, textResp(body))
			res, err := ProposeMerges(context.Background(), model, "g", "(no active items)", 3)
			require.NoError(t, err)
			assert.NotNil(t, res.Merges)
			assert.Empty(t, res.Merges)
		}
	})
	t.Run("重试后成功与耗尽", func(t *testing.T) {
		model, client := newFakeModel(t, textResp("bad"), textResp(`{"merges":[]}`))
		_, err := ProposeMerges(context.Background(), model, "g", "items", 0)
		require.NoError(t, err)
		assert.Equal(t, 2, client.callCount())

		model2, client2 := newFakeModel(t, textResp("bad"), textResp("bad"), textResp("bad"))
		_, err = ProposeMerges(context.Background(), model2, "g", "items", 0)
		require.Error(t, err)
		assert.Equal(t, 3, client2.callCount())
		assert.Contains(t, err.Error(), "L3 propose_merges failed after 3 attempts")
		var baseErr *exception.BaseError
		require.ErrorAs(t, err, &baseErr)
	})
	t.Run("校验失败类型", func(t *testing.T) {
		for _, bad := range []string{
			`["x"]`,
			`{"merges": null}`,
			`{"merges": "x"}`,
			`{"merges": [1]}`,
			`{"merges":[{"keep_id":1}]}`,
			`{"merges":[{"merge_ids":"x"}]}`,
			`{"merges":[{"merge_ids":[1]}]}`,
			`{"merges":[{"merged_description":1}]}`,
		} {
			model, _ := newFakeModel(t, textResp(bad), textResp(bad))
			_, err := ProposeMerges(context.Background(), model, "g", "items", 2)
			require.Error(t, err, bad)
		}
	})
	t.Run("调用异常", func(t *testing.T) {
		wantErr := errors.New("down")
		model, client := newFakeModel(t, fakeLLMResponse{err: wantErr})
		_, err := ProposeMerges(context.Background(), model, "g", "items", 3)
		require.ErrorIs(t, err, wantErr)
		assert.Equal(t, 1, client.callCount())
	})
}

// TestL3_ApplyDeprecationPass 验证废弃条件、跳过非 active/非 map 与排序返回。
func TestL3_ApplyDeprecationPass(t *testing.T) {
	items := map[string]any{
		"deprecate": map[string]any{"status": "active", "support_count": 2, "contradict_count": 2},
		"support":   map[string]any{"status": "active", "support_count": 3, "contradict_count": 1},
		"few":       map[string]any{"status": "active", "support_count": 0, "contradict_count": 1},
		"already":   map[string]any{"status": "deprecated", "support_count": 0, "contradict_count": 9},
		"z":         map[string]any{"support_count": 0, "contradict_count": 3},
		"bad":       "not-map",
	}
	deprecated := ApplyDeprecationPass(items)
	assert.Equal(t, []string{"deprecate", "z"}, deprecated)
	assert.Equal(t, "deprecated", items["deprecate"].(map[string]any)["status"])
	assert.Equal(t, "deprecated", items["z"].(map[string]any)["status"])
	mustParseTime(t, items["deprecate"].(map[string]any)["last_updated"])
	assert.Equal(t, "active", items["support"].(map[string]any)["status"])
	assert.Equal(t, "active", items["few"].(map[string]any)["status"])
}

// TestL3_ApplyMerges 验证 map/typed 合并、计数累加、证据并集截断、描述与跳过分支。
func TestL3_ApplyMerges_MapInput(t *testing.T) {
	items := map[string]any{
		"keep": map[string]any{
			"status":              "active",
			"support_count":       2,
			"contradict_count":    0,
			"evidence_sample_ids": []any{"s1"},
			"description":         "keep desc",
		},
		"dupe": map[string]any{
			"status":              "active",
			"support_count":       1,
			"contradict_count":    1,
			"evidence_sample_ids": []any{"s2", "s1"},
		},
		"self": map[string]any{"status": "active"},
		"inactive": map[string]any{
			"status": "deprecated",
		},
		"bad": "not-map",
	}
	applied := ApplyMerges(items, []any{
		map[string]any{
			"keep_id":            "keep",
			"merge_ids":          []any{"dupe", "keep", "missing", "inactive", "bad"},
			"merged_description": "  consolidated  ",
		},
		map[string]any{"keep_id": "missing", "merge_ids": []any{"keep"}},
		map[string]any{"keep_id": "inactive", "merge_ids": []any{"keep"}},
		map[string]any{"keep_id": "keep", "merge_ids": []any{"missing"}},
	})
	require.Len(t, applied, 1)
	assert.Equal(t, "keep", applied[0].KeepID)
	assert.Equal(t, []string{"dupe"}, applied[0].MergeIDs)
	keep := items["keep"].(map[string]any)
	assert.Equal(t, 3, getIntOr(keep, "support_count", 0))
	assert.Equal(t, 1, getIntOr(keep, "contradict_count", 0))
	assert.ElementsMatch(t, []any{"s1", "s2"}, keep["evidence_sample_ids"])
	assert.Equal(t, "consolidated", keep["description"])
	dupe := items["dupe"].(map[string]any)
	assert.Equal(t, "deprecated", dupe["status"])
	assert.Equal(t, "keep", dupe["merged_into"])
	mustParseTime(t, dupe["last_updated"])
	mustParseTime(t, keep["last_updated"])
}

// TestL3_ApplyMerges_TypedAndEvidenceCap 验证 typed L3MergeGroup、证据截断与空 merged_description。
func TestL3_ApplyMerges_TypedAndEvidenceCap(t *testing.T) {
	keepEvidence := make([]any, 0, EvidenceCap)
	dupeEvidence := make([]any, 0, 4)
	for i := 0; i < EvidenceCap; i++ {
		keepEvidence = append(keepEvidence, "k")
	}
	for i := 0; i < 4; i++ {
		dupeEvidence = append(dupeEvidence, "d")
	}
	items := map[string]any{
		"keep": map[string]any{
			"support_count":       1,
			"contradict_count":    0,
			"evidence_sample_ids": keepEvidence,
			"description":         "original",
		},
		"dupe": map[string]any{
			"support_count":       2,
			"contradict_count":    1,
			"evidence_sample_ids": dupeEvidence,
		},
	}
	// 值类型 L3MergeGroup，空 merged_description 不应覆盖原描述
	applied := ApplyMerges(items, []any{
		L3MergeGroup{KeepID: "keep", MergeIDs: []string{"dupe"}, MergedDescription: "  "},
	})
	require.Len(t, applied, 1)
	keep := items["keep"].(map[string]any)
	assert.Equal(t, "original", keep["description"])
	assert.Equal(t, 3, getIntOr(keep, "support_count", 0))
	assert.Equal(t, 1, getIntOr(keep, "contradict_count", 0))
	ev := keep["evidence_sample_ids"].([]any)
	require.Len(t, ev, EvidenceCap)
	assert.Equal(t, "d", ev[len(ev)-1])

	// 指针类型 L3MergeGroup 可写描述
	items2 := map[string]any{
		"k": map[string]any{"status": "active", "support_count": 1},
		"m": map[string]any{"status": "active", "support_count": 1},
	}
	applied2 := ApplyMerges(items2, []any{
		&L3MergeGroup{KeepID: "k", MergeIDs: []string{"m"}, MergedDescription: "typed desc"},
	})
	require.Len(t, applied2, 1)
	assert.Equal(t, "typed desc", items2["k"].(map[string]any)["description"])

	// 指针 nil 与 map[string]string 分支
	assert.Empty(t, ApplyMerges(items2, []any{(*L3MergeGroup)(nil)}))
	assert.Empty(t, ApplyMerges(items2, []any{map[string]string{"keep_id": "k"}}))
}

// TestL3_SyncRecommendedRoleType 直接验证同步函数分支（空/已存在/新增/默认描述/错误）。
func TestL3_SyncRecommendedRoleType(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "role_taxonomy.yaml")
	require.NoError(t, syncRecommendedRoleType("", "desc", path))
	tax, err := LoadYAML(path)
	require.NoError(t, err)
	assert.Empty(t, tax)

	require.NoError(t, syncRecommendedRoleType("leader", "desc", path))
	tax, err = LoadYAML(path)
	require.NoError(t, err)
	assert.Equal(t, "desc", tax["leader"])

	// 已存在不覆盖
	require.NoError(t, syncRecommendedRoleType("leader", "changed", path))
	tax, _ = LoadYAML(path)
	assert.Equal(t, "desc", tax["leader"])

	// 空描述回落默认文案
	require.NoError(t, syncRecommendedRoleType("new_role", "  ", path))
	tax, err = LoadYAML(path)
	require.NoError(t, err)
	assert.Equal(t, "Recommended role type (auto-synced from playbook item).", tax["new_role"])

	// 构造不可写路径：让 SaveYAML 的 MkdirAll 失败
	blocker := filepath.Join(dir, "blocker")
	require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o644))
	require.Error(t, syncRecommendedRoleType("x", "d", filepath.Join(blocker, "tax.yaml")))
}
