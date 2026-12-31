// symphony_toolkits.go Agent 可调的 Symphony 编排工具（16.6b）。
// 一比一对齐 jiuwenswarm/agents/harness/common/tools/symphony_toolkits.py（458 行）：
// SymphonyToolkit 三工具真身（read/refresh/compose）、1800s/3300s 超时包裹与
// graph_build_timeout 终态 payload、candidate_skill_ids JSON 字符串 coerce、
// compact 投影、is_enabled 门控；进程级服务单例对齐 service.py:1246-1257。
// 对应 Python 代码：jiuwenswarm/agents/harness/common/tools/symphony_toolkits.py
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SymphonyToolkit 把进程内 Symphony 服务暴露为模型可调工具。
// Python: SymphonyToolkit (symphony_toolkits.py:55-65)
type SymphonyToolkit struct {
	// service 可选服务（None 时懒取进程单例）
	service *swarmsymphony.SwarmSymphonyService
	// llmConfigProvider 请求级模型配置提供者（缺省 CurrentRequestLLMConfig）
	llmConfigProvider func(ctx context.Context) (*swarmsymphony.LLMConfig, error)
}

// symphonyTool 工具适配器（Python LocalFunction 子类承载：Card+Invoke+Stream）。
type symphonyTool struct {
	// card 工具卡
	card *tool.ToolCard
	// invoke 一次性执行体（Python func=绑定方法）
	invoke func(ctx context.Context, inputs map[string]any) (map[string]any, error)
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// defaultServiceTimeoutS 默认服务超时秒（symphony_toolkits.py:22）
	defaultServiceTimeoutS = 1800.0
	// composeServiceTimeoutS compose（plan）服务超时秒（:23）
	composeServiceTimeoutS = 3300.0
)

// 请求级绑定 extra 键（Python ContextVar 语言的 Go 调用级载体，D-16.6b-1/5）。

// SymphonyRequestLLMRefExtraKey 请求级 LLM 配置引用 extra 键（rail 写、工具读）。
const SymphonyRequestLLMRefExtraKey = "_symphony_request_llm_config_ref"

// SymphonyToolProgressExtraKey 工具进度回调 extra 键（stream handler 写、工具读）。
const SymphonyToolProgressExtraKey = "_symphony_tool_progress_token"

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// sharedServiceMu 进程服务单例锁（Python global 无锁；Go 显式锁，D-16.6b-3）
	sharedServiceMu sync.Mutex
	// sharedService 进程级 Symphony 服务单例（service.py:1245 _SHARED_SERVICE）
	sharedService *swarmsymphony.SwarmSymphonyService
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSymphonyToolkit 构造工具集（Python __init__ :58-64）。
func NewSymphonyToolkit(
	service *swarmsymphony.SwarmSymphonyService,
	llmConfigProvider func(ctx context.Context) (*swarmsymphony.LLMConfig, error),
) *SymphonyToolkit {
	if llmConfigProvider == nil {
		llmConfigProvider = swarmsymphony.CurrentRequestLLMConfig
	}
	return &SymphonyToolkit{service: service, llmConfigProvider: llmConfigProvider}
}

// GetSwarmSymphonyService 取进程级服务单例，懒建（service.py:1246-1250）。
func GetSwarmSymphonyService() *swarmsymphony.SwarmSymphonyService {
	sharedServiceMu.Lock()
	defer sharedServiceMu.Unlock()
	if sharedService == nil {
		sharedService = swarmsymphony.NewSwarmSymphonyService()
	}
	return sharedService
}

// SetSwarmSymphonyService 覆盖/重置进程服务（测试与受控嵌入；service.py:1253-1257）。
func SetSwarmSymphonyService(service *swarmsymphony.SwarmSymphonyService) {
	sharedServiceMu.Lock()
	defer sharedServiceMu.Unlock()
	sharedService = service
}

// GraphStatus 读图谱存在/stale 状态（Python graph_status :159-162）。
func (t *SymphonyToolkit) GraphStatus(ctx context.Context) map[string]any {
	if !t.IsEnabled(nil) {
		return symphonyDisabledPayload("symphony_read_graph")
	}
	return t.callService(ctx, "graph_status", symphonyServiceCall{})
}

// RefreshGraph 抽取已装 Skill 特征并刷新图谱（Python refresh_graph :164-175）。
func (t *SymphonyToolkit) RefreshGraph(ctx context.Context) map[string]any {
	if !t.IsEnabled(nil) {
		return symphonyDisabledPayload("symphony_refresh_graph")
	}
	kwargs := symphonyServiceCall{progress: CurrentToolProgress(ctx)}
	llmConfig, errPayload := t.llmConfigKwargs(ctx, "refresh_graph")
	if errPayload != nil {
		return errPayload
	}
	kwargs.llmConfig = llmConfig
	return t.callService(ctx, "refresh_graph", kwargs)
}

// Plan 编排执行计划（Python plan :291-318）。
func (t *SymphonyToolkit) Plan(ctx context.Context, query string, mode string, candidateSkillIDs []any) map[string]any {
	if !t.IsEnabled(nil) {
		return compactPlanPayload(symphonyDisabledPayload("symphony_compose_graph"))
	}
	queryText := strings.TrimSpace(query)
	modeText := strings.TrimSpace(mode)
	normalizedCandidateSkillIDs := normalizeCandidateSkillIDs(candidateSkillIDs)
	call := symphonyServiceCall{
		mode:              modeText,
		candidateSkillIDs: normalizedCandidateSkillIDs,
		progress:          CurrentToolProgress(ctx),
	}
	llmConfig, errPayload := t.llmConfigKwargs(ctx, "plan")
	if errPayload != nil {
		return compactPlanPayload(errPayload)
	}
	call.llmConfig = llmConfig
	return compactPlanPayload(t.callService(ctx, "plan", call.withQuery(queryText)))
}

// IsEnabled Symphony 配置开关（Python is_enabled :320-328）。
func (t *SymphonyToolkit) IsEnabled(config map[string]any) bool {
	return (&SymphonyToolkit{}).isEnabledWith(config)
}

// GetTools 工具暴露列表（Python get_tools :330-427）。
func (t *SymphonyToolkit) GetTools(ctx context.Context, config map[string]any) []tool.Tool {
	if !t.isEnabledWith(config) {
		return nil
	}
	return []tool.Tool{
		t.makeTool("symphony_read_graph",
			"Read whether the Skill Graph exists or is stale before composing Skill execution.",
			nil,
			func(toolCtx context.Context, _ map[string]any) (map[string]any, error) {
				return t.GraphStatus(toolCtx), nil
			},
			false),
		t.makeTool("symphony_refresh_graph",
			("Extract installed Skill features and refresh the Skill Graph. " +
				"If a result reports graph_build_timeout or manual_graph_build, " +
				"do not call this tool or symphony_compose_graph again in this round."),
			nil,
			func(toolCtx context.Context, _ map[string]any) (map[string]any, error) {
				return t.RefreshGraph(toolCtx), nil
			},
			true),
		t.makeTool("symphony_compose_graph",
			("Compose an execution plan for a task that requires multiple installed " +
				"skills or an ordered skill workflow. Discovery, comparison, and " +
				"recommendation alone do not require this tool. Pass only shortlisted " +
				"exact skill IDs in candidate_skill_ids; omit that argument when the " +
				"user requested a plan but no candidate is known. Before composing, use " +
				"discovery metadata directly; do not call skill_tool, read_file, or read " +
				"any SKILL.md. The tool may refresh a missing or stale graph before " +
				"composing. Use its returned plan and ask for any missing inputs it " +
				"reports. When the plan is ready, choose one currently executable Skill, " +
				"read only that Skill's SKILL.md immediately before executing it, and do " +
				"not preload all selected Skill instructions. When the plan needs input " +
				"or no plan is available, do not read Skills merely for orchestration. " +
				"If it returns graph_build_timeout or manual_graph_build, do not retry " +
				"graph tools in the same round."),
			[]*schema.Param{
				{Name: "query", Description: "The user's original task, without retrieval commands or internal notes.", Type: schema.ParamTypeString, Required: true},
				{Name: "mode", Description: ("Optional planning mode. Use fast for simple tasks, " +
					"short execution chains, or when candidate skills are " +
					"already clear; fast is the default. Use beam for " +
					"complex multi-step tasks, tasks with multiple possible " +
					"skill paths, or when prerequisite skills need to be " +
					"discovered through bidirectional search."), Type: schema.ParamTypeString},
				{Name: "candidate_skill_ids", Description: ("Exact installed skill IDs already shortlisted for the task. " +
					"Batch all relevant IDs in this one argument; do not include " +
					"weak matches or every skill from a catalog overview."), Type: schema.ParamTypeArray,
					Items: &schema.Param{Type: schema.ParamTypeString}},
			},
			func(toolCtx context.Context, inputs map[string]any) (map[string]any, error) {
				// Python _ComposeGraphLocalFunction.invoke :50-52 先 coerce 再调
				coerced := coerceComposeInputs(inputs)
				inputsDict, _ := coerced.(map[string]any)
				query, _ := inputsDict["query"].(string)
				mode, _ := inputsDict["mode"].(string)
				candidateIDs, _ := inputsDict["candidate_skill_ids"].([]any)
				return t.Plan(toolCtx, query, mode, candidateIDs), nil
			},
			true),
	}
}

// Card/Invoke/Stream —— symphonyTool 实现 tool.Tool ────────────────────────────

// Card 返回工具卡。
func (s *symphonyTool) Card() *tool.ToolCard { return s.card }

// AcceptsToolCallbackContext 声明需要执行期回调上下文（rail 绑定注入缝）。
func (s *symphonyTool) AcceptsToolCallbackContext() bool { return true }

// Invoke 一次性执行：从调用级 extra 读 rail 绑定的请求级模型引用与进度
// 回调并注入 ctx（Python ContextVar before_tool_call 作用域等价，D-16.6b-5）。
func (s *symphonyTool) Invoke(ctx context.Context, inputs map[string]any, opts ...tool.ToolOption) (map[string]any, error) {
	o := tool.NewToolCallOptions(opts...)
	if o.CallbackContext != nil {
		extra := o.CallbackContext.Extra()
		if ref, ok := extra[SymphonyRequestLLMRefExtraKey].(string); ok && ref != "" {
			ctx = swarmsymphony.BindRequestLLMConfig(ctx, ref)
		}
		if cb, ok := extra[SymphonyToolProgressExtraKey].(ToolProgressCallback); ok && cb != nil {
			ctx = BindToolProgress(ctx, cb)
		}
	}
	return s.invoke(ctx, inputs)
}

// Stream 不支持流式（Python LocalFunction 无 stream）。
func (s *symphonyTool) Stream(_ context.Context, _ map[string]any, _ ...tool.ToolOption) (<-chan tool.StreamChunk, error) {
	return nil, tool.ErrStreamNotSupported
}

// GetCallTimeout 外层预算默认实现（Tool 接口钩子；refresh/compose 内部自带期限）。
func (s *symphonyTool) GetCallTimeout(inputs map[string]any, defaultTimeout float64) float64 {
	return tool.BaseCallTimeout(inputs, defaultTimeout)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// isEnabledWith 配置开关判定（Python is_enabled config 分支 :321-328）。
func (t *SymphonyToolkit) isEnabledWith(config map[string]any) bool {
	cfg, err := swarmcommon.LoadSymphonyConfig(config)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("failed to load Symphony config; tools disabled")
		return false
	}
	return cfg.Enabled
}

// resolveTimeoutS 超时秒（Python _resolve_timeout_s :66-68 staticmethod 直返缺省）。
func (t *SymphonyToolkit) resolveTimeoutS(defaultS float64) float64 { return defaultS }

// callService 服务调用与超时包裹（Python _call_service :70-125）。
// Python asyncio.timeout → Go context.WithTimeout（偏差 D-16.6b-2）。
func (t *SymphonyToolkit) callService(ctx context.Context, operation string, call symphonyServiceCall) map[string]any {
	logger.Info(logComponent).Str("operation", operation).Msg("[SymphonyToolkit] calling service")
	defaultTimeoutS := defaultServiceTimeoutS
	if operation == "plan" {
		defaultTimeoutS = composeServiceTimeoutS
	}
	timeoutS := t.resolveTimeoutS(defaultTimeoutS)

	// timeout_payload :87-101
	timeoutPayload := func() map[string]any {
		if operation != "plan" && operation != "refresh_graph" {
			return map[string]any{
				"success": false,
				"detail":  fmt.Sprintf("symphony.%s: timeout after %gs", operation, timeoutS),
			}
		}
		return map[string]any{
			"success":   false,
			"reason":    "graph_build_timeout",
			"timed_out": true,
			"retryable": false,
			"operation": operation,
			"timeout_s": timeoutS,
			"detail":    fmt.Sprintf("symphony.%s: timeout after %gs", operation, timeoutS),
		}
	}

	service := t.service
	if service == nil {
		service = GetSwarmSymphonyService()
	}
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutS*float64(time.Second)))
	defer cancel()

	payload, callErr := invokeSymphonyOperation(callCtx, service, operation, call)
	if callErr != nil {
		if errors.Is(callErr, context.DeadlineExceeded) || callCtx.Err() == context.DeadlineExceeded {
			return timeoutPayload()
		}
		logger.Error(logComponent).Err(callErr).Str("operation", operation).Msg("Symphony service failed")
		return map[string]any{"success": false, "detail": fmt.Sprintf("symphony.%s: %v", operation, callErr)}
	}
	if callCtx.Err() == context.DeadlineExceeded {
		return timeoutPayload()
	}
	if payloadDict, ok := payload.(map[string]any); ok {
		return payloadDict
	}
	return map[string]any{"success": true, "result": payload}
}

// llmConfigKwargs 请求级模型配置解析（Python _llm_config_kwargs :136-157）。
func (t *SymphonyToolkit) llmConfigKwargs(ctx context.Context, operation string) (*swarmsymphony.LLMConfig, map[string]any) {
	llmConfig, err := t.llmConfigProvider(ctx)
	if err != nil {
		logger.Error(logComponent).Err(err).Str("operation", operation).
			Msg("Symphony request model resolution failed")
		return nil, map[string]any{
			"success":   false,
			"reason":    "llm_config_unavailable",
			"retryable": false,
			"operation": operation,
			"detail": fmt.Sprintf("symphony.%s: request-selected model configuration "+
				"is unavailable (%T)", operation, err),
		}
	}
	return llmConfig, nil
}

// symphonyServiceCall 服务调用实参的具形参承载。
// Python: *args（query 位置实参）/**kwargs（mode/candidate_skill_ids/progress/
// llm_config 关键字实参）→ Go 具体字段直排。
// 偏差 D-16.6b-9：Python 动态 *args/**kwargs 在 Go 无对应物，经用户 2026-12-21
// 拍板以具体形参结构承载，不再用 map[string]any 仿真；回收条件：上游变更
// 服务方法签名时同步调整本结构字段。
type symphonyServiceCall struct {
	// query Python plan 的位置实参 *args[0]（用户原始任务）。
	query string
	// mode 规划模式（fast/beam，空则由服务侧取默认）。
	mode string
	// candidateSkillIDs 已入围的精确技能 ID。
	candidateSkillIDs []string
	// progress 构建进度回调（tool_progress_context 当前绑定）。
	progress func(map[string]any)
	// llmConfig 请求级模型配置（nil 表示走服务侧默认解析）。
	llmConfig *swarmsymphony.LLMConfig
}

// withQuery 返回携带位置实参 query 的副本（Python plan 调用点 args 展开形态）。
func (c symphonyServiceCall) withQuery(query string) symphonyServiceCall {
	c.query = query
	return c
}

// invokeSymphonyOperation 按操作名分派服务方法（Python getattr(service, operation)）。
func invokeSymphonyOperation(ctx context.Context, service *swarmsymphony.SwarmSymphonyService, operation string, call symphonyServiceCall) (any, error) {
	switch operation {
	case "graph_status":
		return service.GraphStatus(ctx)
	case "refresh_graph":
		return service.RefreshGraph(ctx, false, call.progress, call.llmConfig), nil
	case "plan":
		return service.Plan(ctx, call.query, call.mode, call.candidateSkillIDs, call.progress, call.llmConfig), nil
	default:
		return nil, fmt.Errorf("symphony.%s: unknown operation", operation)
	}
}

// makeTool 工具卡装配（Python make_tool :334-355；resilience timeout_s=None
// 仅挂 refresh/compose）。
func (t *SymphonyToolkit) makeTool(name, description string, params []*schema.Param, fn func(context.Context, map[string]any) (map[string]any, error), usesInternalTimeout bool) tool.Tool {
	properties := map[string]any{}
	if usesInternalTimeout {
		properties["resilience"] = map[string]any{"timeout_s": nil}
	}
	return &symphonyTool{
		card:   tool.NewToolCardWithID(name, name, description, params, properties),
		invoke: fn,
	}
}

// symphonyDisabledPayload 禁用 payload（Python _disabled_payload :127-134）。
func symphonyDisabledPayload(method string) map[string]any {
	return map[string]any{
		"success":  false,
		"disabled": true,
		"method":   method,
		"detail":   "Symphony is disabled by config: symphony.enabled=false",
	}
}

// compactPlanPayload plan 结果压缩投影（Python _compact_plan_payload :177-217）。
func compactPlanPayload(payload map[string]any) map[string]any {
	success := true
	if v, ok := payload["success"]; ok {
		success, _ = v.(bool)
	}
	compact := map[string]any{"success": success}
	if success {
		plannedGraph, _ := payload["planned_graph"].(map[string]any)
		if plannedGraph == nil {
			return map[string]any{
				"success": false,
				"detail":  "Symphony orchestration returned no planned_graph",
			}
		}
		compact["planned_graph"] = plannedGraph
		if graphBuild, ok := payload["graph_build"].(map[string]any); ok && graphBuild["rebuilt"] == true {
			compact["graph_build"] = compactGraphBuild(graphBuild)
		}
		return compact
	}
	for _, key := range []string{
		"disabled", "method", "reason", "detail", "error", "timed_out",
		"retryable", "build_status", "operation", "timeout_s",
	} {
		if value, ok := payload[key]; ok && !pythonEmptyValue(value) {
			compact[key] = value
		}
	}
	if graphStatus, ok := payload["graph_status"].(map[string]any); ok {
		compact["graph_status"] = compactGraphStatus(graphStatus)
	}
	if graphBuild, ok := payload["graph_build"].(map[string]any); ok {
		compact["graph_build"] = compactGraphBuild(graphBuild)
	}
	return compact
}

// compactGraphStatus 状态投影（Python _compact_graph_status :219-236）。
func compactGraphStatus(status map[string]any) map[string]any {
	return copyCompactFields(status, []string{
		"success", "exists", "stale", "skill_count",
		"changed_count", "added_count", "removed_count",
		"resume_available", "detail", "reason",
	})
}

// compactGraphBuild 构建投影（Python _compact_graph_build :238-268）。
func compactGraphBuild(update map[string]any) map[string]any {
	compact := copyCompactFields(update, []string{
		"rebuilt", "success", "skill_count", "reused_count",
		"extracted_count", "removed_count", "edge_count",
		"diagnostics_count", "relation_reused_count",
		"relation_resolved_count", "version", "graph_created_at",
		"llm_total_tokens", "reason", "detail",
	})
	if _, ok := compact["rebuilt"]; !ok {
		compact["rebuilt"] = true
	}
	if compact["rebuilt"] == true {
		if progress := compactBuildProgress(update["build_progress"]); len(progress) > 0 {
			compact["build_progress"] = progress
		}
		totalTokens := llmTotalTokens(update["llm_token_usage"])
		if totalTokens > 0 && update["success"] != false {
			compact["llm_total_tokens"] = totalTokens
		}
	}
	return compact
}

// llmTotalTokens token 汇总数（Python _llm_total_tokens :270-280）。
func llmTotalTokens(tokenUsage any) int {
	usage, ok := tokenUsage.(map[string]any)
	if !ok {
		return 0
	}
	total, ok := usage["total"].(map[string]any)
	if !ok {
		return 0
	}
	return pythonMaxZeroInt(total["total_tokens"])
}

// compactBuildProgress 进度投影（Python _compact_build_progress :282-289）。
func compactBuildProgress(progress any) map[string]any {
	progressDict, ok := progress.(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return copyCompactFields(progressDict, []string{"stage", "label", "percent", "status", "current", "total"})
}

// copyCompactFields 白名单投影，裁 None/""/[]/{}（Python _copy_compact_fields :430-442）。
func copyCompactFields(payload map[string]any, keys []string) map[string]any {
	compact := map[string]any{}
	for _, key := range keys {
		value, ok := payload[key]
		if !ok {
			continue
		}
		if pythonEmptyValue(value) {
			continue
		}
		compact[key] = value
	}
	return compact
}

// pythonEmptyValue Python `value in (None, "", [], {})` 判定（False/0 保留）。
func pythonEmptyValue(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	default:
		return false
	}
}

// pythonMaxZeroInt int(token 或 0) 后钳非负（Python max(0, int(...))）。
func pythonMaxZeroInt(value any) int {
	switch v := value.(type) {
	case int:
		return pythonMaxZero(v)
	case int64:
		return pythonMaxZero(int(v))
	case float64:
		return pythonMaxZero(int(v))
	case string:
		var parsed int
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &parsed); err != nil {
			return 0
		}
		return pythonMaxZero(parsed)
	default:
		return 0
	}
}

// pythonMaxZero 非负钳制。
func pythonMaxZero(v int) int {
	if v < 0 {
		return 0
	}
	return v
}

// coerceComposeInputs compose 入参 JSON 字符串还原（Python _coerce_compose_inputs :32-47）。
func coerceComposeInputs(inputs any) any {
	inputsDict, ok := inputs.(map[string]any)
	if !ok {
		return inputs
	}
	encodedCandidateIDs, ok := inputsDict["candidate_skill_ids"].(string)
	if !ok {
		return inputs
	}
	var decodedCandidateIDs []any
	if err := json.Unmarshal([]byte(encodedCandidateIDs), &decodedCandidateIDs); err != nil {
		return inputs
	}
	normalizedInputs := map[string]any{}
	for key, value := range inputsDict {
		normalizedInputs[key] = value
	}
	normalizedInputs["candidate_skill_ids"] = decodedCandidateIDs
	return normalizedInputs
}

// normalizeCandidateSkillIDs 候选去空去重保序（Python _normalize_candidate_skill_ids :445-458）。
func normalizeCandidateSkillIDs(values any) []string {
	if values == nil {
		return nil
	}
	list, ok := values.([]any)
	if !ok {
		// Python isinstance((list, tuple)) 为假 → []
		return []string{}
	}
	output := []string{}
	seen := map[string]struct{}{}
	for _, value := range list {
		currentSkillID := strings.TrimSpace(pythonStrOrEmpty(value))
		if currentSkillID == "" {
			continue
		}
		if _, dup := seen[currentSkillID]; dup {
			continue
		}
		seen[currentSkillID] = struct{}{}
		output = append(output, currentSkillID)
	}
	return output
}

// pythonStrOrEmpty 模拟 Python 的 str(value or "")，空值返回空串。
func pythonStrOrEmpty(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		return fmt.Sprintf("%v", v)
	}
}
