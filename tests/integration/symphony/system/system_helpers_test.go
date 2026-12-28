//go:build integration

package symphonysystem

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	workflows "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/workflows"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
)

// writeSystemSkill 在技能根下写一个带 frontmatter 的最小技能。
func writeSystemSkill(t *testing.T, root, dirName, name, description, body string) string {
	t.Helper()
	dir := filepath.Join(root, dirName)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	content := "---\nname: " + name + "\ndescription: " + description + "\n---\n# " + name + "\n\n" + body + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644))
	return dir
}

// writeSystemSkillRaw 以给定 frontmatter 写技能目录（供 capability_id 重复等用例）。
func writeSystemSkillRaw(t *testing.T, root, dirName, frontmatter, body string) string {
	t.Helper()
	dir := filepath.Join(root, dirName)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	content := "---\n" + frontmatter + "---\n" + body + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644))
	return dir
}

// writeBadSystemSkill 写一个 frontmatter 非法、应被隔离为诊断的技能。
func writeBadSystemSkill(t *testing.T, root, dirName string) string {
	t.Helper()
	dir := filepath.Join(root, dirName)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"),
		[]byte("---\nname: [unclosed\n---\nbad body"), 0o644))
	return dir
}

// systemFakeLLMURL 起一个 OpenAI 兼容协议端 fake，返回 api_base。
func systemFakeLLMURL(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"{\"matches\":[]}"}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// systemConfig 构造路径隔离的真实 SymphonyConfig + LLMConfig。
func systemConfig(t *testing.T, apiBase, skillsRoot, graphDir string) (*swarmcommon.SymphonyConfig, *swarmsymphony.LLMConfig) {
	t.Helper()
	return systemConfigWithModel(t, apiBase, skillsRoot, graphDir, "fake-model")
}

// systemConfigWithModel 构造指定模型名的隔离配置（供 LLM 身份失效断言）。
func systemConfigWithModel(t *testing.T, apiBase, skillsRoot, graphDir, modelName string) (*swarmcommon.SymphonyConfig, *swarmsymphony.LLMConfig) {
	t.Helper()
	raw := map[string]any{
		"paths":         map[string]any{"skills_root": skillsRoot, "graph_dir": graphDir},
		"orchestration": map[string]any{"mode": "fast", "top_k": 3, "max_depth": 4, "min_edge_confidence": 0.5},
		"models": map[string]any{"defaults": []any{map[string]any{
			"is_default":          true,
			"model_client_config": map[string]any{"client_provider": "llm_OpenAI", "api_key": "k", "api_base": apiBase},
			"model_config_obj":    map[string]any{"model_name": modelName},
		}}},
	}
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) { return raw, nil })
	t.Cleanup(func() { swarmcommon.SetSymphonyConfigLoader(nil) })
	config := swarmcommon.SymphonyConfigFromDict(raw)
	config.Enabled = true
	llm := &swarmsymphony.LLMConfig{
		Model:             modelName,
		ModelClientConfig: map[string]any{"client_provider": "llm_OpenAI", "api_key": "k", "api_base": apiBase},
		ModelConfigObj:    map[string]any{"model_name": modelName},
	}
	return config, llm
}

// newSystemSwarmService 构造真实服务（ConfigProvider 指向隔离配置）。
func newSystemSwarmService(t *testing.T, config *swarmcommon.SymphonyConfig) *swarmsymphony.SwarmSymphonyService {
	t.Helper()
	svc := swarmsymphony.NewSwarmSymphonyService()
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return config, nil }
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

// buildSystemGraph 直接走真实构谱入口（真 scanner + 真 fingerprint + 真 graph 管线）。
func buildSystemGraph(t *testing.T, ctx context.Context, skillsRoot, graphDir string, config *swarmcommon.SymphonyConfig, llm *swarmsymphony.LLMConfig, force bool) *swarmsymphony.GraphBuildOutcome {
	t.Helper()
	outcome, err := swarmsymphony.BuildGraphEntry(ctx, skillsRoot, graphDir, llm, force, nil, config, nil, false, nil)
	require.NoError(t, err)
	require.NotNil(t, outcome)
	return outcome
}

// swarmsymphonyBuildRaw 底层 BuildGraphEntry 包装（需要错误路径时用）。
func swarmsymphonyBuildRaw(ctx context.Context, skillsRoot, graphDir string, config *swarmcommon.SymphonyConfig, llm *swarmsymphony.LLMConfig) (*swarmsymphony.GraphBuildOutcome, error) {
	return swarmsymphony.BuildGraphEntry(ctx, skillsRoot, graphDir, llm, true, nil, config, nil, false, nil)
}

// readPublishedGraph 读当前已发布图谱工件。
func readPublishedGraph(t *testing.T, graphDir string) map[string]any {
	t.Helper()
	payload, err := artifactstore.NewGraphArtifactStore(graphDir).Read("")
	require.NoError(t, err)
	return payload
}

// publishedCapabilityIDs 提取 capabilities 的 id 集合（双键兼容）。
func publishedCapabilityIDs(payload map[string]any) map[string]bool {
	out := map[string]bool{}
	items, _ := payload["capabilities"].([]any)
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		for _, key := range []string{"id", "capability_id"} {
			if v, _ := item[key].(string); v != "" {
				out[v] = true
				break
			}
		}
	}
	return out
}

// canonicalGraph 对图谱工件做语义规范化：仅保留结构字段并稳定排序，
// 忽略 generated_at/版本号等易变字段。
func canonicalGraph(payload map[string]any) string {
	out := map[string]any{}
	for _, key := range []string{"capabilities", "nodes", "edges", "lookup"} {
		if v, ok := payload[key]; ok {
			out[key] = normalizeJSON(v)
		}
	}
	encoded, _ := json.Marshal(out)
	return string(encoded)
}

func normalizeJSON(v any) any {
	switch items := v.(type) {
	case []any:
		converted := make([]any, 0, len(items))
		for _, item := range items {
			converted = append(converted, normalizeJSON(item))
		}
		sort.SliceStable(converted, func(i, j int) bool {
			a, _ := json.Marshal(converted[i])
			b, _ := json.Marshal(converted[j])
			return string(a) < string(b)
		})
		return converted
	case map[string]any:
		out := map[string]any{}
		for key, item := range items {
			if key == "generated_at" || key == "version" || key == "updated_at" || key == "timestamp" {
				continue
			}
			out[key] = normalizeJSON(item)
		}
		return out
	default:
		return v
	}
}

// normalizeJSONText 规范化 JSON 文本（对象键排序，去掉易变字段；JSONL 按行规范化后排序）。
func normalizeJSONText(text string) string {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "{") {
		var value any
		if err := json.Unmarshal([]byte(trimmed), &value); err != nil {
			return text
		}
		encoded, _ := json.Marshal(normalizeJSON(value))
		return string(encoded)
	}
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "{") {
			var value any
			if err := json.Unmarshal([]byte(line), &value); err == nil {
				encoded, _ := json.Marshal(normalizeJSON(value))
				line = string(encoded)
			}
		}
		lines = append(lines, line)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// toJSON 把任意值重新编码为 JSON 文本（用于 JSONEq 比较）。
func toJSON(t *testing.T, value any) string {
	t.Helper()
	if text, ok := value.(string); ok {
		return text
	}
	encoded, err := json.Marshal(value)
	require.NoError(t, err)
	return string(encoded)
}

// waitUntil 有界等待条件成立（短退避，不无限 sleep）。
func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", desc)
}

// skillIDsFromIndex 从 skill_index search 文本行提取 id。
func skillIDsFromIndex(content string) []string {
	var ids []string
	for _, line := range strings.Split(content, "\n") {
		idx := strings.Index(line, "- [skill] ")
		if idx < 0 {
			continue
		}
		rest := line[idx+len("- [skill] "):]
		fields := strings.Fields(rest)
		if len(fields) > 0 {
			ids = append(ids, fields[0])
		}
	}
	return ids
}

// skillDirsUnder 返回技能根下所有含 SKILL.md 的直接子目录（排序稳定）。
func skillDirsUnder(t *testing.T, skillsRoot string) []string {
	t.Helper()
	entries, err := os.ReadDir(skillsRoot)
	require.NoError(t, err)
	var out []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(skillsRoot, entry.Name())
		if _, statErr := os.Stat(filepath.Join(dir, "SKILL.md")); statErr == nil {
			out = append(out, dir)
		}
	}
	sort.Strings(out)
	return out
}

// buildFullTreeIndex 真实全量构建检索树索引。
func buildFullTreeIndex(t *testing.T, skillsRoot, outDir string) {
	t.Helper()
	resolved, err := workflows.ResolveBuildConfig(workflows.NewBuildConfig(), nil)
	require.NoError(t, err)
	w, err := workflows.NewIndexBuildWorkflow(skillDirsUnder(t, skillsRoot), outDir, resolved, "skill", nil, nil)
	require.NoError(t, err)
	_, err = w.Build()
	require.NoError(t, err)
}

// buildIncrementalTreeIndex 真实增量构建检索树索引。
func buildIncrementalTreeIndex(t *testing.T, skillsRoot, baseDir, outDir string, added, removed []string) {
	t.Helper()
	resolved, err := workflows.ResolveBuildConfig(workflows.NewBuildConfig(), nil)
	require.NoError(t, err)
	w, err := workflows.NewIncrementalIndexBuildWorkflow(
		skillDirsUnder(t, skillsRoot), outDir, resolved, baseDir, added, removed, "skill", nil, nil)
	require.NoError(t, err)
	_, err = w.Build()
	require.NoError(t, err)
}

// manifestSemantic 规范化 manifest 语义（忽略 mode 与时间字段）。
func manifestSemantic(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	require.NoError(t, err)
	var value map[string]any
	require.NoError(t, json.Unmarshal(raw, &value))
	for _, key := range []string{"mode", "generated_at", "timestamp", "built_at"} {
		delete(value, key)
	}
	encoded, err := json.Marshal(normalizeJSON(value))
	require.NoError(t, err)
	return string(encoded)
}

// readIndexArtifacts 读 catalog/tree/manifest 做语义规范化。
func readIndexArtifacts(t *testing.T, dir string) map[string]any {
	t.Helper()
	out := map[string]any{}
	for _, name := range []string{"catalog.jsonl", "tree_index.yaml", "manifest.json"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		out[name] = normalizeJSONText(string(raw))
	}
	return out
}

func loadEmptyArtifactsFixture(root string) (*artifactstore.GraphArtifacts, error) {
	return artifactstore.LoadGraphArtifacts(root, "")
}

// SystemHelpersSuite 公共助手自检（审计要求每个 active 文件调用 suite.Run）。
type SystemHelpersSuite struct {
	suite.Suite
}

// TestSystemHelpersSuite 套件入口。
func TestSystemHelpersSuite(t *testing.T) {
	suite.Run(t, new(SystemHelpersSuite))
}

// TestCanonicalGraphIgnoresVolatileFields 规范化忽略易变字段并稳定排序。
func (s *SystemHelpersSuite) TestCanonicalGraphIgnoresVolatileFields() {
	a := map[string]any{
		"generated_at": "2026-12-27T00:00:00Z",
		"capabilities": []any{
			map[string]any{"id": "b"},
			map[string]any{"id": "a"},
		},
	}
	b := map[string]any{
		"generated_at": "2026-12-28T00:00:00Z",
		"capabilities": []any{
			map[string]any{"id": "a"},
			map[string]any{"id": "b"},
		},
	}
	s.Equal(canonicalGraph(a), canonicalGraph(b))
	s.NotContains(canonicalGraph(a), "generated_at")
}
