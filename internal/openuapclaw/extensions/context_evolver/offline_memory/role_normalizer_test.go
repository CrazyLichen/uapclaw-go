package offlinememory

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
)

// testRosterMember 测试用 RosterMemberLike 实现。
type testRosterMember struct {
	name        string
	displayName string
	desc        string
}

// MemberName 返回成员名。
func (m testRosterMember) MemberName() string { return m.name }

// DisplayName 返回展示名。
func (m testRosterMember) DisplayName() string { return m.displayName }

// Desc 返回描述。
func (m testRosterMember) Desc() string { return m.desc }

// TestRoleNormalizer_Construction 验证两种模式构造约束与动态种子写入。
func TestRoleNormalizer_Construction(t *testing.T) {
	t.Run("非法模式", func(t *testing.T) {
		_, err := NewRoleNormalizer("bogus", nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "mode must be 'predefined' or 'dynamic'")
	})
	t.Run("dynamic 缺 taxonomy_path", func(t *testing.T) {
		model, _ := newFakeModel(t)
		_, err := NewRoleNormalizer("dynamic", nil, WithRoleNormalizerModel(model))
		require.Error(t, err)
		assert.Equal(t, "dynamic mode requires taxonomy_path", err.Error())
	})
	t.Run("dynamic 缺 model", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "role_taxonomy.yaml")
		_, err := NewRoleNormalizer("dynamic", &path)
		require.Error(t, err)
		assert.Equal(t, "dynamic mode requires a model for role classification", err.Error())
	})
	t.Run("predefined 可无 model/taxonomy", func(t *testing.T) {
		r, err := NewRoleNormalizer("predefined", nil)
		require.NoError(t, err)
		require.NotNil(t, r)
		assert.Equal(t, "predefined", r.mode)
		assert.Equal(t, 3, r.retries)
	})
	t.Run("dynamic 缺失 taxonomy 写入 SEED 7 项", func(t *testing.T) {
		model, _ := newFakeModel(t)
		path := filepath.Join(t.TempDir(), "role_taxonomy.yaml")
		r, err := NewRoleNormalizer("dynamic", &path, WithRoleNormalizerModel(model))
		require.NoError(t, err)
		assert.Len(t, r.taxonomy, 7)
		assert.Len(t, SeedTaxonomy, 7)
		assert.Equal(t, SeedTaxonomy["leader"], r.taxonomy["leader"])
		loaded, err := LoadYAML(path)
		require.NoError(t, err)
		assert.Len(t, loaded, 7)
		assert.Contains(t, loaded, "reviewer")
		// 二次构造读取已有 taxonomy
		r2, err := NewRoleNormalizer("dynamic", &path, WithRoleNormalizerModel(model))
		require.NoError(t, err)
		assert.Len(t, r2.taxonomy, 7)
	})
	t.Run("dynamic 读取已有 taxonomy 非字符串值", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "role_taxonomy.yaml")
		require.NoError(t, SaveYAML(path, map[string]any{
			"leader":  "desc",
			"numeric": 42,
			"nullval": nil,
		}))
		model, _ := newFakeModel(t)
		r, err := NewRoleNormalizer("dynamic", &path, WithRoleNormalizerModel(model))
		require.NoError(t, err)
		assert.Equal(t, "desc", r.taxonomy["leader"])
		assert.Equal(t, "42", r.taxonomy["numeric"])
		_, hasNull := r.taxonomy["nullval"]
		assert.False(t, hasNull)
	})
	t.Run("dynamic 读取非法 taxonomy 报错", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "bad.yaml")
		require.NoError(t, SaveText(path, ": bad: ["))
		model, _ := newFakeModel(t)
		_, err := NewRoleNormalizer("dynamic", &path, WithRoleNormalizerModel(model))
		require.Error(t, err)
	})
}

// TestRoleNormalizer_PredefinedIdentity 验证 predefined 直接返回 member_name 且不调 LLM。
func TestRoleNormalizer_PredefinedIdentity(t *testing.T) {
	model, client := newFakeModel(t)
	r, err := NewRoleNormalizer("predefined", nil, WithRoleNormalizerModel(model))
	require.NoError(t, err)
	role, err := r.Resolve(context.Background(), testRosterMember{name: "researcher_1", displayName: "Researcher", desc: "gathers evidence"})
	require.NoError(t, err)
	assert.Equal(t, "researcher_1", role)
	assert.Equal(t, 0, client.callCount())
}

// TestRoleNormalizer_DynamicClassify 验证 dynamic 归类、缓存与消息结构。
func TestRoleNormalizer_DynamicClassify(t *testing.T) {
	path := filepath.Join(t.TempDir(), "role_taxonomy.yaml")
	model, client := newFakeModel(t,
		textResp(`{"role_type":" Researcher ","is_new":false}`),
		textResp(`{"role_type":"writer","is_new":false}`),
	)
	r, err := NewRoleNormalizer("dynamic", &path, WithRoleNormalizerModel(model))
	require.NoError(t, err)
	member := testRosterMember{name: "moe-expert", displayName: "MoE Expert", desc: "researches MoE architectures"}
	first, err := r.Resolve(context.Background(), member)
	require.NoError(t, err)
	assert.Equal(t, "researcher", first)
	assert.Equal(t, 1, client.callCount())

	// 同 (display_name, desc) 走缓存，不再调用模型
	second, err := r.Resolve(context.Background(), member)
	require.NoError(t, err)
	assert.Equal(t, "researcher", second)
	assert.Equal(t, 1, client.callCount())

	// 不同 persona 触发第二次调用
	other, err := r.Resolve(context.Background(), testRosterMember{name: "copy", displayName: "Copy Editor", desc: "writes final doc"})
	require.NoError(t, err)
	assert.Equal(t, "writer", other)
	assert.Equal(t, 2, client.callCount())

	texts := client.callTexts(t, 0)
	require.Len(t, texts, 2)
	assert.Equal(t, classifySystemPrompt, texts[0])
	assert.Contains(t, texts[1], "Current taxonomy:")
	assert.Contains(t, texts[1], "- leader:")
	assert.Contains(t, texts[1], "display_name: MoE Expert")
	assert.Contains(t, texts[1], "desc: researches MoE architectures")
}

// TestRoleNormalizer_DynamicNewRole 验证 is_new 新角色写回 taxonomy。
func TestRoleNormalizer_DynamicNewRole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "role_taxonomy.yaml")
	model, _ := newFakeModel(t, textResp(`{
		"role_type": "fact researcher",
		"is_new": true,
		"new_description": "Verifies factual claims against sources."
	}`))
	r, err := NewRoleNormalizer("dynamic", &path, WithRoleNormalizerModel(model))
	require.NoError(t, err)
	role, err := r.Resolve(context.Background(), testRosterMember{
		name: "fact-checker", displayName: "Fact Checker", desc: "verifies claims",
	})
	require.NoError(t, err)
	assert.Equal(t, "fact_researcher", role)
	taxonomy, err := LoadYAML(path)
	require.NoError(t, err)
	assert.Equal(t, "Verifies factual claims against sources.", taxonomy["fact_researcher"])
}

// TestRoleNormalizer_DynamicExistingNotOverwritten 验证已存在 taxonomy 不被 is_new 覆盖。
func TestRoleNormalizer_DynamicExistingNotOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "role_taxonomy.yaml")
	require.NoError(t, SaveYAML(path, map[string]any{"fact_researcher": "original"}))
	model, _ := newFakeModel(t, textResp(`{
		"role_type": "fact_researcher", "is_new": true, "new_description": "changed"
	}`))
	r, err := NewRoleNormalizer("dynamic", &path, WithRoleNormalizerModel(model))
	require.NoError(t, err)
	role, err := r.Resolve(context.Background(), testRosterMember{name: "fc", displayName: "FC", desc: "d"})
	require.NoError(t, err)
	assert.Equal(t, "fact_researcher", role)
	taxonomy, err := LoadYAML(path)
	require.NoError(t, err)
	assert.Equal(t, "original", taxonomy["fact_researcher"])
}

// TestRoleNormalizer_DynamicNewDescriptionFallbacks 验证 new_description null/空回落 member.desc。
func TestRoleNormalizer_DynamicNewDescriptionFallbacks(t *testing.T) {
	t.Run("null 回落 desc", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "role_taxonomy.yaml")
		model, _ := newFakeModel(t, textResp(`{"role_type":"data analyst","is_new":true,"new_description":null}`))
		r, err := NewRoleNormalizer("dynamic", &path, WithRoleNormalizerModel(model))
		require.NoError(t, err)
		role, err := r.Resolve(context.Background(), testRosterMember{
			name: "da", displayName: "Data Analyst", desc: "分析数据",
		})
		require.NoError(t, err)
		assert.Equal(t, "data_analyst", role)
		taxonomy, err := LoadYAML(path)
		require.NoError(t, err)
		assert.Equal(t, "分析数据", taxonomy["data_analyst"])
	})
	t.Run("空串回落 desc", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "role_taxonomy.yaml")
		model, _ := newFakeModel(t, textResp(`{"role_type":"ops","is_new":true,"new_description":"  "}`))
		r, err := NewRoleNormalizer("dynamic", &path, WithRoleNormalizerModel(model))
		require.NoError(t, err)
		role, err := r.Resolve(context.Background(), testRosterMember{name: "o", displayName: "Ops", desc: "fallback desc"})
		require.NoError(t, err)
		assert.Equal(t, "ops", role)
		taxonomy, err := LoadYAML(path)
		require.NoError(t, err)
		assert.Equal(t, "fallback desc", taxonomy["ops"])
	})
}

// TestRoleNormalizer_EmptyRoleTypeFallback 验证空 role_type 回落 domain_specialist。
func TestRoleNormalizer_EmptyRoleTypeFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "role_taxonomy.yaml")
	model, _ := newFakeModel(t, textResp(`{"role_type":"   ","is_new":false}`))
	r, err := NewRoleNormalizer("dynamic", &path, WithRoleNormalizerModel(model))
	require.NoError(t, err)
	role, err := r.Resolve(context.Background(), testRosterMember{name: "m", displayName: "Mystery", desc: "unclear"})
	require.NoError(t, err)
	assert.Equal(t, "domain_specialist", role)
}

// TestRoleNormalizer_ResolveRoster 验证顺序解析全部成员。
func TestRoleNormalizer_ResolveRoster(t *testing.T) {
	path := filepath.Join(t.TempDir(), "role_taxonomy.yaml")
	model, client := newFakeModel(t,
		textResp(`{"role_type":"researcher","is_new":false}`),
		textResp(`{"role_type":"writer","is_new":false}`),
	)
	r, err := NewRoleNormalizer("dynamic", &path, WithRoleNormalizerModel(model))
	require.NoError(t, err)
	mapping, err := r.ResolveRoster(context.Background(), []RosterMemberLike{
		testRosterMember{name: "moe-expert", displayName: "MoE Expert", desc: "researches MoE"},
		testRosterMember{name: "copy-editor", displayName: "Copy Editor", desc: "writes final doc"},
	})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"moe-expert":  "researcher",
		"copy-editor": "writer",
	}, mapping)
	assert.Equal(t, 2, client.callCount())
}

// TestRoleNormalizer_重试与错误 覆盖默认/自定义重试、校验失败、调用异常与 nil 成员。
func TestRoleNormalizer_重试与错误(t *testing.T) {
	t.Run("持久非法 JSON 耗尽", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "role_taxonomy.yaml")
		model, client := newFakeModel(t, textResp("bad"), textResp("bad"), textResp("bad"))
		r, err := NewRoleNormalizer("dynamic", &path, WithRoleNormalizerModel(model))
		require.NoError(t, err)
		_, err = r.Resolve(context.Background(), testRosterMember{name: "m", displayName: "M", desc: "d"})
		require.Error(t, err)
		assert.Equal(t, 3, client.callCount())
		var baseErr *exception.BaseError
		require.ErrorAs(t, err, &baseErr)
		assert.Equal(t, exception.StatusToolchainEvolvingMemoryLlmGenerationExecutionError, baseErr.Status())
		assert.Contains(t, err.Error(), "role classification failed after 3 attempts")
	})
	t.Run("自定义重试次数", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "role_taxonomy.yaml")
		model, _ := newFakeModel(t, textResp(`{"role_type":123}`), textResp(`{"role_type":123}`))
		r, err := NewRoleNormalizer("dynamic", &path,
			WithRoleNormalizerModel(model), WithRoleNormalizerRetries(2))
		require.NoError(t, err)
		_, err = r.Resolve(context.Background(), testRosterMember{name: "m", displayName: "M", desc: "d"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "after 2 attempts")
	})
	t.Run("校验错误类型", func(t *testing.T) {
		for _, bad := range []string{
			`["x"]`,
			`{"is_new":"yes"}`,
			`{"new_description": 1}`,
		} {
			path := filepath.Join(t.TempDir(), "role_taxonomy.yaml")
			model, _ := newFakeModel(t, textResp(bad))
			r, err := NewRoleNormalizer("dynamic", &path,
				WithRoleNormalizerModel(model), WithRoleNormalizerRetries(1))
			require.NoError(t, err)
			_, err = r.Resolve(context.Background(), testRosterMember{name: "m", displayName: "M", desc: "d"})
			require.Error(t, err, bad)
		}
	})
	t.Run("调用异常直接返回", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "role_taxonomy.yaml")
		wantErr := errors.New("llm down")
		model, client := newFakeModel(t, fakeLLMResponse{err: wantErr})
		r, err := NewRoleNormalizer("dynamic", &path, WithRoleNormalizerModel(model))
		require.NoError(t, err)
		_, err = r.Resolve(context.Background(), testRosterMember{name: "m", displayName: "M", desc: "d"})
		require.ErrorIs(t, err, wantErr)
		assert.Equal(t, 1, client.callCount())
	})
}

// TestRoleNormalizer_NilMemberAndTaxonomyFormat 验证 nil 成员与 taxonomy 排序格式。
func TestRoleNormalizer_NilMemberAndTaxonomyFormat(t *testing.T) {
	r, err := NewRoleNormalizer("predefined", nil)
	require.NoError(t, err)
	_, err = r.Resolve(context.Background(), nil)
	require.Error(t, err)
	assert.Equal(t, "- a: desc a\n- b: desc b", formatTaxonomy(map[string]string{"b": "desc b", "a": "desc a"}))
}
