package ttse

import (
	"context"
	"strings"
	"testing"

	foundationtool "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
)

func TestCreateTTSEConsultTools_工具卡契约(t *testing.T) {
	store, _, _ := newTestStore(t)
	tools := CreateTTSEConsultTools(store)
	if len(tools) != 1 {
		t.Fatalf("tools len=%d want 1", len(tools))
	}
	card := tools[0].Card()
	if card.ID != TTSEConsultToolName || card.Name != TTSEConsultToolName {
		t.Fatalf("card id/name=%q/%q", card.ID, card.Name)
	}
	if card.Description != consultDescription() {
		t.Fatalf("description 不符: %q", card.Description)
	}
	if len(card.InputParams) != 2 {
		t.Fatalf("InputParams len=%d want 2", len(card.InputParams))
	}
	required := map[string]bool{}
	for _, p := range card.InputParams {
		if p.Required {
			required[p.Name] = true
		}
	}
	if !required["category"] || !required["query"] {
		t.Fatalf("required 参数缺失: %+v", card.InputParams)
	}
	if !card.Idempotent || card.Stateless {
		t.Fatalf("idempotent=%v stateless=%v", card.Idempotent, card.Stateless)
	}
	if card.ParallelSafe == nil || !*card.ParallelSafe {
		t.Fatalf("parallel_safe 应为 true: %v", card.ParallelSafe)
	}
}

func TestCreateTTSEConsultTools_检索与参数提示(t *testing.T) {
	store, _, _ := newTestStore(t)
	if !store.AddFact("alpha fact about widget") {
		t.Fatal("AddFact 失败")
	}
	if !store.AddTip("When widget missing: use bash to list files") {
		t.Fatal("AddTip 失败")
	}
	tools := CreateTTSEConsultTools(store)
	if len(tools) != 1 {
		t.Fatalf("tools len=%d", len(tools))
	}
	ctx := context.Background()

	out, err := tools[0].Invoke(ctx, map[string]any{"category": "all", "query": "widget"})
	if err != nil {
		t.Fatalf("Invoke err=%v", err)
	}
	text, _ := out["result"].(string)
	if !strings.Contains(text, "# FACT") || !strings.Contains(text, "alpha fact about widget") {
		t.Fatalf("结果缺 FACT: %q", text)
	}
	if !strings.Contains(text, "# TIP") || !strings.Contains(text, "use bash") {
		t.Fatalf("结果缺 TIP: %q", text)
	}
	// 命中后注入时钟计数增加。
	foundHit := false
	for _, rec := range store.FactsRecords() {
		if rec["text"] == "alpha fact about widget" {
			if hits, ok := rec["inject_hits"].(int); ok && hits > 0 {
				foundHit = true
			}
			if hitsF, ok := rec["inject_hits"].(float64); ok && hitsF > 0 {
				foundHit = true
			}
		}
	}
	if !foundHit {
		t.Fatalf("命中后 inject_hits 应增加: %+v", store.FactsRecords())
	}

	out, err = tools[0].Invoke(ctx, map[string]any{"category": "all", "query": ""})
	if err != nil {
		t.Fatalf("缺 query err=%v", err)
	}
	text, _ = out["result"].(string)
	if !strings.HasPrefix(text, "query is required.") {
		t.Fatalf("缺 query 提示不符: %q", text)
	}

	out, err = tools[0].Invoke(ctx, map[string]any{"category": "unknown-cat", "query": "q"})
	if err != nil {
		t.Fatalf("未知类目 err=%v", err)
	}
	text, _ = out["result"].(string)
	if !strings.Contains(text, "Unknown category `unknown-cat`") {
		t.Fatalf("未知类目提示不符: %q", text)
	}

	emptyStore, _, _ := newTestStore(t)
	emptyTools := CreateTTSEConsultTools(emptyStore)
	out, err = emptyTools[0].Invoke(ctx, map[string]any{"category": "all", "query": "no_such_token_xyz"})
	if err != nil {
		t.Fatalf("无匹配 err=%v", err)
	}
	text, _ = out["result"].(string)
	if !strings.Contains(text, "No FACT/TIP rules matched") {
		t.Fatalf("无匹配输出不符: %q", text)
	}
}

func TestCreateTTSEConsultTools_选项与默认值(t *testing.T) {
	store, _, _ := newTestStore(t)
	store.AddFact("a long fact " + strings.Repeat("x", 100))
	tools := CreateTTSEConsultTools(store, ConsultToolOptions{MaxChars: 25, MaxRules: 1, DefaultTopK: -1, RRFK: -1})
	if len(tools) != 1 {
		t.Fatalf("tools len=%d", len(tools))
	}
	out, err := tools[0].Invoke(context.Background(), map[string]any{"category": "all", "query": "long fact"})
	if err != nil {
		t.Fatalf("Invoke err=%v", err)
	}
	text, _ := out["result"].(string)
	if !strings.Contains(text, "… [truncated]") {
		t.Fatalf("应触发截断: %q", text)
	}
	// 空选项回落默认且不 panic。
	if len(CreateTTSEConsultTools(store, ConsultToolOptions{})) != 1 {
		t.Fatal("默认选项构造失败")
	}
	var _ foundationtool.Tool = tools[0]
}
