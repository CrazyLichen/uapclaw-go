package tools

import (
	"fmt"
	"strings"
	"sync"

	"github.com/google/uuid"
	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// registry 工具名称到提供者的映射
	registry sync.Map
)

// ──────────────────────────── 导出函数 ────────────────────────────

// RegisterToolProvider 注册工具元数据提供者
func RegisterToolProvider(provider ToolMetadataProvider) {
	registry.Store(provider.GetName(), provider)
}

// GetToolProvider 按名称查找工具元数据提供者
func GetToolProvider(name string) (ToolMetadataProvider, bool) {
	v, ok := registry.Load(name)
	if !ok {
		return nil, false
	}
	return v.(ToolMetadataProvider), true
}

// AllProviders 返回所有已注册的工具元数据提供者
func AllProviders() []ToolMetadataProvider {
	var result []ToolMetadataProvider
	registry.Range(func(_, v any) bool {
		result = append(result, v.(ToolMetadataProvider))
		return true
	})
	return result
}

// BuildToolCard 统一建卡函数。从 registry 获取 description + inputParams，
// 转换为 []*schema.Param 后构建 ToolCard。
// Python: openjiuwen/harness/prompts/tools/__init__.py build_tool_card()
func BuildToolCard(
	name string,
	toolID string,
	language string,
	formatArgs map[string]string,
	agentID string,
) (*tool.ToolCard, error) {
	// 1. 从 registry 查找 provider
	provider, ok := GetToolProvider(name)
	if !ok {
		return nil, fmt.Errorf("工具 %q 未在 prompts/tools 注册表中注册", name)
	}

	// 2. 获取 description
	description := provider.GetDescription(language)

	// 3. 如果有 formatArgs，填充描述中的占位符
	for key, value := range formatArgs {
		description = strings.ReplaceAll(description, "{"+key+"}", value)
	}

	// 4. 获取 input_params 并转换
	inputParamsMap := provider.GetInputParams(language)
	inputParams, err := cschema.ParseJSONSchemaMap(inputParamsMap)
	if err != nil {
		return nil, fmt.Errorf("工具 %q: 解析输入参数失败: %w", name, err)
	}

	// 5. 生成 tool_id
	var finalID string
	if agentID != "" {
		finalID = toolID + "_" + agentID
	} else {
		finalID = toolID + "_" + uuid.New().String()[:8]
	}

	// 6. 构建 ToolCard
	card := tool.NewToolCardWithID(finalID, name, description, inputParams, nil)
	return card, nil
}

// ToolCardBuildOptions 建卡选项（对齐 Python ToolCardBuildOptions）。
// ParallelSafe 为 nil 时沿用默认 true；Idempotent 为 nil 时沿用
// provider 声明（当前基类统一 false，secure-by-default）。
type ToolCardBuildOptions struct {
	// FormatArgs 描述占位符填充参数
	FormatArgs map[string]string
	// ParallelSafe 是否可与同轮其他工具调用并发执行（nil → true）
	ParallelSafe *bool
	// Idempotent 是否幂等（nil → provider 声明，当前统一 false）
	Idempotent *bool
}

// BuildToolCardWithOptions 带选项的统一建卡函数。
// Python: build_tool_card(..., options=ToolCardBuildOptions(...)) (tools/__init__.py:247-287)
func BuildToolCardWithOptions(
	name string,
	toolID string,
	language string,
	options *ToolCardBuildOptions,
	agentID string,
) (*tool.ToolCard, error) {
	var formatArgs map[string]string
	var parallelSafe *bool
	idempotentOverride := false
	haveIdempotentOverride := false
	if options != nil {
		formatArgs = options.FormatArgs
		parallelSafe = options.ParallelSafe
		if options.Idempotent != nil {
			idempotentOverride = *options.Idempotent
			haveIdempotentOverride = true
		}
	}
	card, err := BuildToolCard(name, toolID, language, formatArgs, agentID)
	if err != nil {
		return nil, err
	}
	// Python: idempotent = provider.is_idempotent() if provider else False；
	// Go provider 暂无 is_idempotent 钩子（secure-by-default 统一 false），
	// 仅当显式传值时覆盖。
	card.ParallelSafe = parallelSafe
	if haveIdempotentOverride {
		card.Idempotent = idempotentOverride
	}
	return card, nil
}
