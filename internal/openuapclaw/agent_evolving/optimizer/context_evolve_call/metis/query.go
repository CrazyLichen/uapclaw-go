package metis

import (
	"context"
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call/contracts"
)

// ──────────────────────────── 结构体 ────────────────────────────

// MetisQueryService 基于 MetisMemoryStore 的读侧服务：Manager 选择 + 依赖闭包 + 渲染。
// Python: query.py:69 MetisQueryService
type MetisQueryService struct {
	// store 记忆库
	store *MetisMemoryStore
	// llm Manager 兼容的 LLM 适配器
	llm PromptLLM
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewMetisQueryService 绑定记忆库与 Manager 兼容的 LLM 适配器。
// Python: MetisQueryService.__init__(store=, llm=)
func NewMetisQueryService(store *MetisMemoryStore, llm PromptLLM) *MetisQueryService {
	return &MetisQueryService{store: store, llm: llm}
}

// Retrieve 为一条任务 query 选择、扩展并渲染相关记忆。
// Python: query.py:85 retrieve
func (s *MetisQueryService) Retrieve(ctx context.Context, scopeID string, query string) (*contracts.ContextRetrievalResult, error) {
	candTips, candTools, err := s.store.LoadCandidates(ctx, scopeID)
	if err != nil {
		return nil, err
	}
	if len(candTips) == 0 && len(candTools) == 0 {
		return contracts.NewContextRetrievalResult(
			"",
			map[string]any{"selected_tip_ids": []string{}},
			nil,
		), nil
	}
	selTipIDs, selToolIDs, err := ManagerSelect(ctx, s.llm, query, candTips, candTools)
	if err != nil {
		return nil, err
	}
	selToolSet := make(map[string]struct{}, len(selToolIDs))
	for _, id := range selToolIDs {
		selToolSet[id] = struct{}{}
	}
	selectedTools := make([]*CodeTool, 0, len(selToolIDs))
	for _, tool := range candTools {
		if _, ok := selToolSet[tool.ID]; ok {
			selectedTools = append(selectedTools, tool)
		}
	}
	byName := make(map[string]*CodeTool, len(candTools))
	for _, tool := range candTools {
		byName[tool.FunctionName] = tool
	}
	selectedNames := make([]string, 0, len(selectedTools))
	for _, tool := range selectedTools {
		selectedNames = append(selectedNames, tool.FunctionName)
	}
	pulled := ExpandPlanToTools(selTipIDs, candTips, selectedNames, candTools)
	for _, name := range pulled {
		if tool, ok := byName[name]; ok {
			selectedTools = append(selectedTools, tool)
		}
	}
	expanded, _ := ExpandCodeDependencies(selectedTools, candTools)
	selTipSet := make(map[string]struct{}, len(selTipIDs))
	for _, id := range selTipIDs {
		selTipSet[id] = struct{}{}
	}
	selectedTips := make([]Tip, 0, len(selTipIDs))
	selectedTipIDsOut := make([]string, 0, len(selTipIDs))
	for _, tip := range candTips {
		if _, ok := selTipSet[tip.Base().ID]; ok {
			selectedTips = append(selectedTips, tip)
			selectedTipIDsOut = append(selectedTipIDsOut, tip.Base().ID)
		}
	}
	expandedIDs := make([]string, 0, len(expanded))
	for _, tool := range expanded {
		expandedIDs = append(expandedIDs, tool.ID)
	}
	logger.Info(logComponent).
		Str("scope_id", scopeID).
		Int("tips", len(selectedTips)).
		Int("tools", len(expanded)).
		Int("via_closure", len(expanded)-len(selToolIDs)).
		Msg(fmt.Sprintf("[MetisQueryService] scope=%s: %d tips, %d tools injected (%d via closure)",
			scopeID, len(selectedTips), len(expanded), len(expanded)-len(selToolIDs)))
	return contracts.NewContextRetrievalResult(
		RenderMemoryString(selectedTips, expanded),
		map[string]any{"selected_tip_ids": selectedTipIDsOut},
		map[string]any{
			"selected_tool_ids": expandedIDs,
			"tips_injected":     len(selectedTips),
			"tools_injected":    len(expanded),
		},
	), nil
}

// RenderMemoryString 将选中 Tips 与 Tools 渲染为注入文本。
// Python: query.py:35 render_memory_string
func RenderMemoryString(tips []Tip, tools []*CodeTool) string {
	blocks := []string{}
	liveTips := make([]Tip, 0, len(tips))
	for _, tip := range tips {
		if tip != nil && !tip.Base().IsInvalidated {
			liveTips = append(liveTips, tip)
		}
	}
	if len(liveTips) > 0 {
		lines := []string{"## Distilled Knowledge"}
		n := 1
		for _, cat := range categoryOrder {
			catTips := make([]Tip, 0)
			for _, tip := range liveTips {
				if tip.Base().Category == cat {
					catTips = append(catTips, tip)
				}
			}
			if len(catTips) == 0 {
				continue
			}
			lines = append(lines, fmt.Sprintf("\n### %s", categoryLabelMap[cat]))
			for _, tip := range catTips {
				lines = append(lines, fmt.Sprintf("[%d] %s", n, tip.Base().Content))
				n++
			}
		}
		blocks = append(blocks, strings.Join(lines, "\n"))
	}
	if len(tools) > 0 {
		lines := []string{"## Distilled Tools"}
		for _, tool := range tools {
			lines = append(lines, "\n"+toolBlock(tool))
		}
		blocks = append(blocks, strings.Join(lines, "\n"))
	}
	return strings.Join(blocks, "\n\n")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// toolBlock 渲染单工具注入文本：签名标题、docstring、完整源码。
// Python: query.py:23 _tool_block
func toolBlock(tool *CodeTool) string {
	sig := ToolSignature(tool)
	lines := []string{fmt.Sprintf("### `%s`", sig)}
	if strings.TrimSpace(tool.Docstring) != "" {
		lines = append(lines, strings.TrimSpace(tool.Docstring))
	}
	lines = append(lines, "```python")
	lines = append(lines, fmt.Sprintf("def %s:", sig))
	body := tool.Implementation
	if body == "" {
		body = "pass"
	}
	for _, ln := range strings.Split(body, "\n") {
		lines = append(lines, "    "+ln)
	}
	lines = append(lines, "```")
	return strings.Join(lines, "\n")
}
