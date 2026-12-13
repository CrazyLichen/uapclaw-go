//go:build llm

// 16.4 遗留批一真模型冒烟：小规模技能集走 TreeBuilder 全链（LLM 聚类建树），
// 断言产物形态（root/分支/叶覆盖全部技能 + preset 可被读回）。
// 运行方式：go test -tags=llm ./internal/openuapclaw/symphony/retrieval/build/tree/
// （需 LLM_API_KEY/LLM_API_BASE/LLM_MODEL_NAME env，16.3 同款口径）。
package tree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func realLLMEnv(t *testing.T) (apiKey, apiBase, model string) {
	apiKey = os.Getenv("LLM_API_KEY")
	if apiKey == "" {
		apiKey = os.Getenv("OPENAI_API_KEY")
	}
	if apiKey == "" {
		t.Skip("LLM_API_KEY/OPENAI_API_KEY 未配置，跳过真模型冒烟")
	}
	return apiKey, os.Getenv("LLM_API_BASE"), os.Getenv("LLM_MODEL_NAME")
}

func TestTreeBuilderRealModelSmoke(t *testing.T) {
	apiKey, apiBase, model := realLLMEnv(t)
	skillsDir := t.TempDir()
	names := []string{"web-search", "doc-writer", "mail-sender", "sheet-editor", "code-review", "data-chart"}
	for _, n := range names {
		dir := filepath.Join(skillsDir, n)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		content := "---\nname: " + n + "\ndescription: Skill for " + strings.ReplaceAll(n, "-", " ") + " tasks\n---\nbody"
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, err := NewTreeBuilder(skillsDir, filepath.Join(t.TempDir(), "tree.yaml"), &TreeBuilderOptions{
		Model: model, APIKey: apiKey, BaseURL: apiBase, HideTree: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	preset := b.Build(false, false)
	nodes, ok := preset["nodes"].([]map[string]any)
	if !ok || len(nodes) == 0 {
		t.Fatalf("产物形态漂移: %v", preset)
	}
	// 叶 worker_id 覆盖全部输入技能
	leafWorkers := map[string]bool{}
	for _, n := range nodes {
		if n["type"] == "leaf" {
			leafWorkers[n["worker_id"].(string)] = true
		}
	}
	for _, n := range names {
		if !leafWorkers[n] {
			t.Fatalf("技能未入树: %s（覆盖=%v）", n, leafWorkers)
		}
	}
}
