package runtime

import (
	"reflect"
	"strings"
	"testing"

	commonmodels "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/common"
)

// TestBuildProgressiveRoot 点分层级构建与排序
func TestBuildProgressiveRoot(t *testing.T) {
	choices := []ProgressiveChoice{
		{ChoiceID: "mail-send", Payload: "office.mail.send", Description: "send mail"},
		{ChoiceID: "flat1", Payload: "standalone", Description: ""},
		{ChoiceID: "web-search", Payload: "search.web.query", Description: "web query"},
		{ChoiceID: "skip-empty", Payload: "", Description: "x"},
	}
	cache := map[string]*commonmodels.RetrieverNode{}
	root := BuildProgressiveRoot(choices, cache)
	if root == nil {
		t.Fatal("root 空")
	}
	if root.NodeID != "ROOT" || len(root.Items) != 1 || root.Items[0].ItemID != "flat1" {
		t.Fatalf("根条目漂移: %+v", root.Items)
	}
	// 一级分支 id 为首段（office/search），二级才是 office.mail
	found := map[string]bool{}
	for _, c := range root.Children {
		found[c.NodeID] = true
		if c.NodeID == "office" || c.NodeID == "search" {
			if len(c.Children) != 1 || c.Children[0].NodeID != c.NodeID+".mail" && c.Children[0].NodeID != c.NodeID+".web" {
				t.Fatalf("二级分支漂移: %+v", c.Children)
			}
		}
	}
	if !found["office"] || !found["search"] {
		t.Fatalf("分支缺失: %v", found)
	}
	// 缓存命中
	root2 := BuildProgressiveRoot(choices, cache)
	if root2 != root {
		t.Fatal("缓存未命中")
	}
}

// TestBuildProgressiveRootEmpty 全空选择返回 nil
func TestBuildProgressiveRootEmpty(t *testing.T) {
	if got := BuildProgressiveRoot([]ProgressiveChoice{{ChoiceID: "x", Payload: ""}}, nil); got != nil {
		t.Fatal("应 nil")
	}
	if got := BuildProgressiveRoot(nil, nil); got != nil {
		t.Fatal("空应 nil")
	}
}

// TestChoicesCacheKey 键序敏感与稳定性
func TestChoicesCacheKey(t *testing.T) {
	c1 := []ProgressiveChoice{{ChoiceID: "a", Payload: "p1", Description: "d"}}
	c2 := []ProgressiveChoice{{ChoiceID: "a", Payload: "p1", Description: "d"}}
	if ChoicesCacheKey(c1) != ChoicesCacheKey(c2) {
		t.Fatal("同输入应同键")
	}
	if ChoicesCacheKey(c1) == ChoicesCacheKey([]ProgressiveChoice{{ChoiceID: "a", Payload: "p2"}}) {
		t.Fatal("异输入应异键")
	}
	if len(ChoicesCacheKey(c1)) != 64 {
		t.Fatal("sha256 hex 长度")
	}
}

// TestFreezeProgressiveRoot 排序与描述空串
func TestFreezeProgressiveRoot(t *testing.T) {
	builder := &nodeBuilder{nodeID: "R", label: "R", children: map[string]*nodeBuilder{
		"b": {nodeID: "b", label: "B"},
		"a": {nodeID: "a", label: "A"},
	}}
	builder.items = []commonmodels.RetrieverItem{
		{ItemID: "x2", Label: "X"},
		{ItemID: "x1", Label: "X"},
	}
	frozen := FreezeProgressiveRoot(builder)
	if frozen.Children[0].NodeID != "a" {
		t.Fatal("子排序漂移")
	}
	if frozen.Items[0].ItemID != "x1" {
		t.Fatal("条目排序漂移")
	}
	if frozen.Description != "" {
		t.Fatal("描述恒空")
	}
}

// TestBuildProgressiveItemLabel 标签回退
func TestBuildProgressiveItemLabel(t *testing.T) {
	if BuildProgressiveItemLabel("id", "a.b.c") != "id" {
		t.Fatal("id 优先")
	}
	if BuildProgressiveItemLabel("", "a.b.c") != "c" {
		t.Fatal("末段回退")
	}
	if BuildProgressiveItemLabel("", "") != "" {
		t.Fatal("全空")
	}
}

// TestDefaultCurrentSubtreeProvider 缓存语义与降级占位
func TestDefaultCurrentSubtreeProvider(t *testing.T) {
	node := &commonmodels.RetrieverNode{NodeID: "n1"}
	p := &DefaultCurrentSubtreeProvider{
		Config:           NewProgressiveRetrieverConfig(),
		SubtreeItemCount: func(n *commonmodels.RetrieverNode) int { return 0 },
		Cache:            map[string]*CurrentSubtree{},
	}
	cursor := &SearchCursor{Node: node, Depth: 1, BranchPath: []string{"ROOT", "n1"}, TopK: 5}
	sub1 := p.GetCurrentSubtree(cursor)
	if sub1.Fragment == nil {
		t.Fatal("片段占位应非 nil（⤴️16.5 前降级）")
	}
	if len(sub1.SelectableTargets) != 0 {
		t.Fatal("降级应无可选目标")
	}
	sub2 := p.GetCurrentSubtree(cursor)
	// Python 语义：每次返回新 CurrentSubtree 包装，但 fragment 复用缓存实例
	if sub1.Fragment != sub2.Fragment {
		t.Fatal("缓存 fragment 应同实例")
	}
}

// TestProgressiveRetrieverConfigDefaults 默认值逐项
func TestProgressiveRetrieverConfigDefaults(t *testing.T) {
	cfg := NewProgressiveRetrieverConfig()
	if cfg.TopK != 5 || cfg.MaxTokens != 96 || cfg.MaxBranchChoices != 6 || cfg.MaxParallelBranches != 3 {
		t.Fatal("数值默认漂移")
	}
	if !cfg.EnableParallelBranches || !cfg.RoundRobinBranchReduce || !cfg.CompactBoundaryCodesEnabled || !cfg.FlattenFullTreeInPrompt {
		t.Fatal("布尔默认漂移")
	}
	if cfg.ExposureThreshold != 1_000_000_000 || cfg.MaxExposureDepthPerCall != 99 {
		t.Fatal("暴露阈值漂移")
	}
	if cfg.SelectionMode != "generate" || cfg.ScoringFallbackMode != "error" || cfg.ScoringMaxCandidates != 512 {
		t.Fatal("打分默认漂移")
	}
	if len(cfg.CompactBoundaryCodebook) != 512 {
		t.Fatalf("码表长度=%d", len(cfg.CompactBoundaryCodebook))
	}
	if cfg.CompactBoundaryCodebook[0] != "IU" || cfg.CompactBoundaryCodebook[511] != "KU" {
		t.Fatal("码表序漂移")
	}
	if cfg.LLMClientConfig == nil {
		t.Fatal("LLM 客户端配置默认非 nil")
	}
	// Python dataclass frozen 形态 → Go 值拷贝等价
	clone := *cfg
	clone.CompactBoundaryCodebook = append([]string(nil), cfg.CompactBoundaryCodebook...)
	if !reflect.DeepEqual(cfg.CompactBoundaryCodebook, clone.CompactBoundaryCodebook) {
		t.Fatal("码表拷贝漂移")
	}
}

// TestSelectableTargetPlaceholder 占位形态
func TestSelectableTargetPlaceholder(t *testing.T) {
	target := &SelectableTarget{Resolution: &SelectableResolution{}}
	if target.IsTerminal() {
		t.Fatal("占位应恒 false")
	}
	if target.BranchPath() != nil {
		t.Fatal("占位应恒 nil")
	}
	_ = strings.TrimSpace("")
}
