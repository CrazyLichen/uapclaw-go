package adapter

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/ttse"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
)

func TestGetTTSEEmbeddingConfig_缺字段禁用(t *testing.T) {
	cases := []map[string]any{
		nil,
		{},
		{"react": map[string]any{"ttse": map[string]any{"embedding": map[string]any{"api_key": "k"}}}},
		{"ttse": map[string]any{"embedding": map[string]any{"api_key": " k ", "base_url": " ", "model": "m"}}},
		{"ttse": map[string]any{"embedding": map[string]any{"api_key": "k", "base_url": "https://example.invalid/v1"}}},
		{"react": map[string]any{"ttse": map[string]any{"embedding": "bad"}}},
		{"react": map[string]any{"ttse": map[string]any{"embedding": map[string]any{"api_key": "k"}}},
			"ttse": map[string]any{"embedding": map[string]any{"api_key": "k", "base_url": "b", "model": "m"}}},
	}
	for _, cfg := range cases {
		if got := getTTSEEmbeddingConfig(cfg); got != nil {
			t.Fatalf("got=%+v", got)
		}
	}
}

func TestGetTTSEEmbeddingConfig_trim与顶层兼容(t *testing.T) {
	got := getTTSEEmbeddingConfig(map[string]any{"ttse": map[string]any{"embedding": map[string]any{
		"api_key": " k ", "base_url": " https://example.invalid/v1 ", "model": " m ",
	}}})
	if got == nil || got.APIKey != "k" || got.BaseURL != "https://example.invalid/v1" || got.Model != "m" {
		t.Fatalf("got=%+v", got)
	}
	// react.ttse 优先于顶层 ttse。
	got = getTTSEEmbeddingConfig(map[string]any{
		"react": map[string]any{"ttse": map[string]any{"embedding": map[string]any{
			"api_key": "react-key", "base_url": " https://react.invalid/v1 ", "model": "react-model",
		}}},
		"ttse": map[string]any{"embedding": map[string]any{
			"api_key": "top-key", "base_url": "https://top.invalid/v1", "model": "top-model",
		}},
	})
	require.NotNil(t, got)
	assert.Equal(t, "react-key", got.APIKey)
	assert.Equal(t, "https://react.invalid/v1", got.BaseURL)
	assert.Equal(t, "react-model", got.Model)
}

func TestEmbeddingFieldString(t *testing.T) {
	assert.Equal(t, "", embeddingFieldString(nil))
	assert.Equal(t, "x", embeddingFieldString("x"))
	assert.Equal(t, "123", embeddingFieldString(123))
}

func TestTTSEEmbeddingProvider_HTTPProbe(t *testing.T) {
	var gotPath, gotAuth, gotModel string
	var gotInput []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		var body struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		gotModel = body.Model
		gotInput = body.Input
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []any{map[string]any{"index": 0, "embedding": []float64{0.25, 0.5, 0.75}}},
		})
	}))
	defer server.Close()

	provider := buildTTSEEmbeddingProvider(map[string]any{"embedding": map[string]any{
		"api_key": " sk-test ", "base_url": " " + server.URL + " ", "model": " embed-m ",
	}})
	require.NotNil(t, provider)
	assert.Equal(t, "openai_compatible", provider.ID())
	assert.Equal(t, "embed-m", provider.Model())
	vec, err := provider.EmbedQuery(context.Background(), "hello")
	require.NoError(t, err)
	assert.Equal(t, []float64{0.25, 0.5, 0.75}, vec)
	if dm, ok := provider.(interface{ Dims() int }); ok {
		assert.Equal(t, 3, dm.Dims())
	}
	assert.Equal(t, "/embeddings", gotPath)
	assert.Equal(t, "Bearer sk-test", gotAuth)
	assert.Equal(t, "embed-m", gotModel)
	assert.Equal(t, []string{"hello"}, gotInput)

	// 缺字段时不构造 provider。
	assert.Nil(t, buildTTSEEmbeddingProvider(map[string]any{"embedding": map[string]any{"api_key": "k"}}))
}

func TestTTSEEmbeddingErrorPath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "embedding down", http.StatusInternalServerError)
	}))
	defer server.Close()
	provider := buildTTSEEmbeddingProvider(map[string]any{"embedding": map[string]any{
		"api_key": "k", "base_url": server.URL, "model": "m",
	}})
	require.NotNil(t, provider)
	_, err := provider.EmbedDocuments(context.Background(), []string{"x"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "embedding down")
}

func TestTTSEEmbeddingBuild与Dream口径(t *testing.T) {
	ttse.ResetSharedStoresForTest()
	t.Cleanup(ttse.ResetSharedStoresForTest)
	t.Setenv("OPENUAPCLAW_TTSE_TEST_DREAM", "")

	d := NewDeepAdapter()
	d.workspaceDir = t.TempDir()
	d.SetModelForTest(usableTestModel(), "test-model")
	base := map[string]any{"react": map[string]any{"ttse": map[string]any{
		"enabled": true,
		"embedding": map[string]any{
			"api_key": "k", "base_url": "https://example.invalid/v1", "model": "embed-model",
		},
	}}}
	d.SetConfigSnapshotsForTest(map[string]any{}, base)
	rail := d.buildTTSERail(d.configCacheSnapshot())
	require.NotNil(t, rail)
	cfg := rail.Config()
	require.NotNil(t, cfg.Embedding)
	assert.Equal(t, "openai_compatible", cfg.Embedding.ID())
	assert.Equal(t, "embed-model", cfg.Embedding.Model())
	assert.Equal(t, 50, cfg.DreamInterval)
	assert.Equal(t, 24.0, cfg.DreamMinHours)

	// 测试进程变量只覆盖 Host 构造的 dream 间隔/最小小时。
	t.Setenv("OPENUAPCLAW_TTSE_TEST_DREAM", "1")
	d2 := NewDeepAdapter()
	d2.workspaceDir = t.TempDir()
	d2.SetModelForTest(usableTestModel(), "test-model")
	d2.SetConfigSnapshotsForTest(map[string]any{}, base)
	rail2 := d2.buildTTSERail(d2.configCacheSnapshot())
	require.NotNil(t, rail2)
	assert.Equal(t, 1, rail2.Config().DreamInterval)
	assert.Equal(t, 0.0, rail2.Config().DreamMinHours)

	// 非 "1" 不改变行为。
	t.Setenv("OPENUAPCLAW_TTSE_TEST_DREAM", "true")
	interval, minHours := ttseDreamKnobs()
	assert.Equal(t, ttseDreamInterval, interval)
	assert.Equal(t, ttseDreamMinHours, minHours)
}

func TestSyncTTSERailConfig_Embedding热更新(t *testing.T) {
	ttse.ResetSharedStoresForTest()
	t.Cleanup(ttse.ResetSharedStoresForTest)
	t.Setenv("OPENUAPCLAW_TTSE_TEST_DREAM", "1")

	d := NewDeepAdapter()
	d.workspaceDir = t.TempDir()
	d.SetModelForTest(usableTestModel(), "test-model")
	railCfg := ttse.NewTTSEConfig()
	railCfg.StorePath = filepath.Join(d.workspaceDir, ".ttse", "work", "bank.json")
	rail := evolution.NewTTSERail(usableTestModel(), "test-model", railCfg)
	d.setTTSERail(rail)

	makeBase := func(model string) map[string]any {
		return map[string]any{"react": map[string]any{"ttse": map[string]any{
			"enabled": true,
			"embedding": map[string]any{
				"api_key": "k", "base_url": "https://example.invalid/v1", "model": model,
			},
		}}}
	}

	// 首次同步注入 embedding，并同步测试 dream 口径。
	d.SetConfigSnapshotsForTest(map[string]any{}, makeBase("m1"))
	d.syncTTSERailConfig(d.configCacheSnapshot())
	got := rail.Config()
	require.NotNil(t, got.Embedding)
	assert.Equal(t, "m1", got.Embedding.Model())
	assert.Equal(t, 1, got.DreamInterval)
	assert.Equal(t, 0.0, got.DreamMinHours)
	first := got.Embedding

	// 同 ID/Model 不重复 attach。
	d.syncTTSERailConfig(d.configCacheSnapshot())
	assert.True(t, rail.Config().Embedding == first, "同 ID/Model 不应替换 provider")

	// 模型变化触发热更新替换。
	d.SetConfigSnapshotsForTest(map[string]any{}, makeBase("m2"))
	d.syncTTSERailConfig(d.configCacheSnapshot())
	second := rail.Config().Embedding
	require.NotNil(t, second)
	assert.Equal(t, "m2", second.Model())
	assert.False(t, second == first, "模型变化应替换 provider")

	// 后续配置缺失字段时保留既有 provider（对齐 Python 仅在非空时 attach）。
	d.SetConfigSnapshotsForTest(map[string]any{}, map[string]any{
		"react": map[string]any{"ttse": map[string]any{"enabled": true}},
	})
	d.syncTTSERailConfig(d.configCacheSnapshot())
	assert.True(t, rail.Config().Embedding == second)
}
