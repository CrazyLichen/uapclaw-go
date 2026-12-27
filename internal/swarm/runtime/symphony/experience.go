package symphony

// experience.go 执行图演进共享构造与候选 recipe 引用解析
// （一比一对齐 jiuwenswarm/runtime/symphony/experience.py:15-73）。
// 适配器 DeepAdapter 与 swarm provider 共用 BuildGraphEvolutionRail，
// 不复制第二份 service/runtime/提交/评估消费装配。

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability/demand"
	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	syminterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/observation"
)

// ──────────────────────────── 结构体 ────────────────────────────

// GraphEvolutionRailParams 执行图演进 rail 构造参数（Python
// experience.py:15-22 具形参承载；Go 无动态 kwargs）。
type GraphEvolutionRailParams struct {
	// Service 进程级 Symphony 服务（调用方经 tools.GetSwarmSymphonyService 注入；
	// 语言层规避 runtime/symphony ↔ tools 包循环依赖，见 D-16.11-4）
	Service *SwarmSymphonyService
	// GraphDir 图谱根目录（config.paths.graph_dir）
	GraphDir string
	// CaptureMode 捕获模式（agent / team；对齐 Python Literal）
	CaptureMode string
	// Model 边判决 LLM（nil 时评估 fail-closed）
	Model *corellm.Model
	// ChannelID 调用期动态取通道（Python channel_id callable）
	ChannelID func() string
	// TrajectorySpanProcessor 可选轨迹 span processor（nil 时取进程 demand 单例）
	TrajectorySpanProcessor *trajectory.TrajectorySpanProcessor
}

// graphEvolutionSubmitter 提交缝实现：service.submit_evolution_and_notify
// （Python experience.py:31-44 闭包等价承载）。
type graphEvolutionSubmitter struct {
	// service 进程级 Symphony 服务
	service *SwarmSymphonyService
	// captureMode 构造期捕获的捕获模式（对齐 Python mode 闭包）
	captureMode string
	// channelID 调用期动态通道回调
	channelID func() string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildGraphEvolutionRail 共享执行图演进 rail 构造（对齐 Python
// experience.py:15-58 _build_graph_evolution_rail）：
//   - 调用方注入 params.Service.RuntimeFor(ctx) 急切创建 runtime（D-16.11-4）；
//   - PublishedCapabilitySnapshotProvider(ResolveGraphArtifactDir(graphDir))；
//   - graph snapshot 经 runtime.CaptureGraphSnapshot；
//   - 提交走 service.SubmitEvolutionAndNotify（模式用 params.CaptureMode）；
//   - 评估轨迹写侧保留 Go-only D-16.10-8（对 Deep/team 统一）；
//   - trajectory processor 默认取进程 demand 单例（等价 get_trajectory_span_processor）。
func BuildGraphEvolutionRail(ctx context.Context, params GraphEvolutionRailParams) (*evolution.SymphonyGraphEvolutionRail, error) {
	service := params.Service
	if service == nil {
		return nil, fmt.Errorf("symphony service unavailable")
	}
	runtime, err := service.RuntimeFor(ctx)
	if err != nil {
		return nil, err
	}
	capabilityProvider := evolution.NewPublishedCapabilitySnapshotProvider(
		ResolveGraphArtifactDir(params.GraphDir))
	graphSnapshotProvider := func() map[string]any {
		snapshot, snapErr := runtime.CaptureGraphSnapshot()
		if snapErr != nil {
			logger.Warn(logger.ComponentAgentCore).Err(snapErr).
				Msg("Symphony graph snapshot unavailable")
			return nil
		}
		return snapshot
	}
	var evaluatorLLM syminterfaces.SymphonyLLM
	if params.Model != nil {
		evaluatorLLM = NewCoreModelSymphonyLLM(params.Model)
	}
	spanProcessor := params.TrajectorySpanProcessor
	if spanProcessor == nil {
		if p := demand.GetTrajectorySpanProcessor(); p != nil {
			spanProcessor, _ = p.(*trajectory.TrajectorySpanProcessor)
		}
	}
	evaluationStore := observation.NewEvaluationCaseStore(params.GraphDir)
	evaluationConsumer := func(_ context.Context, prepared *evolution.SymphonyGraphEvolutionInput) {
		defer func() {
			if recovered := recover(); recovered != nil {
				logger.Warn(logger.ComponentAgentCore).Msg("Symphony evaluation trace consumer failed")
			}
		}()
		cases := evolution.ProjectSymphonyEvaluationCases(prepared)
		if len(cases) == 0 {
			return
		}
		if appendErr := evaluationStore.Append(cases); appendErr != nil {
			logger.Warn(logger.ComponentAgentCore).Err(appendErr).
				Msg("Symphony evaluation trace store append failed")
		}
	}
	rail, railErr := evolution.NewSymphonyGraphEvolutionRail(
		spanProcessor,
		capabilityProvider,
		graphSnapshotProvider,
		evaluatorLLM,
		&graphEvolutionSubmitter{
			service:     service,
			captureMode: params.CaptureMode,
			channelID:   params.ChannelID,
		},
		evaluationConsumer,
		true,
		3,
		200,
	)
	if railErr != nil {
		return nil, railErr
	}
	logger.Info(logger.ComponentAgentCore).
		Str("graph_dir", params.GraphDir).
		Bool("evaluator_llm", evaluatorLLM != nil).
		Msg("Symphony graph evolution rail assembled")
	return rail, nil
}

// ParseRecipeReference 归一候选 recipe 引用（对齐 experience.py:61
// _parse_recipe_reference：保留 Host 错误原因——invalid_recipe_version/
// invalid_recipe 文案逐字）。
func ParseRecipeReference(recipeID, rawVersion any) (string, int, error) {
	id := strings.TrimSpace(pyStrOf(recipeID))
	switch v := rawVersion.(type) {
	case bool:
		return "", 0, errInvalidRecipeVersion()
	case int:
		return parseRecipeVersion(id, v)
	case float64:
		// Go encoding/json 统一把 JSON 数字解为 float64（Python 为 int/float 区分；
		// JSON 整数字面量在 Go 到达此处为整值 float64——整值接受、非整值拒绝，
		// 对应 Python int 接受 / float 拒绝；登记偏差 D-16.11-1）。
		if math.IsNaN(v) || math.IsInf(v, 0) || v != math.Trunc(v) {
			return "", 0, errInvalidRecipeVersion()
		}
		return parseRecipeVersion(id, int(v))
	case string:
		version, ok := pyIntOf(v)
		if !ok {
			return "", 0, errInvalidRecipeVersion()
		}
		return parseRecipeVersion(id, version)
	default:
		return "", 0, errInvalidRecipeVersion()
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// SubmitEvolution 提交图对至 service 真链（experience.py:31-44）。
func (s *graphEvolutionSubmitter) SubmitEvolution(ctx context.Context, plannedGraph, executionGraph map[string]any, sessionID, _ string) error {
	channel := ""
	if s.channelID != nil {
		channel = s.channelID()
	}
	return s.service.SubmitEvolutionAndNotify(ctx, plannedGraph, executionGraph, sessionID, s.captureMode, channel)
}

// parseRecipeVersion 版本校验段（对齐 experience.py:66-72：version<1 或
// 空 id → invalid_recipe）。
func parseRecipeVersion(id string, version int) (string, int, error) {
	if id == "" || version < 1 {
		return "", 0, errInvalidRecipe()
	}
	return id, version, nil
}

// errInvalidRecipeVersion invalid_recipe_version 错误（experience.py:65）。
func errInvalidRecipeVersion() error {
	return errorString("invalid_recipe_version")
}

// errInvalidRecipe invalid_recipe 错误（experience.py:71）。
func errInvalidRecipe() error {
	return errorString("invalid_recipe")
}

// errorString 静态错误（本文件局部，Python ValueError 等价承载）。
type errorString string

// Error 实现 error。
func (e errorString) Error() string { return string(e) }

// pyIntOf 字符串→int（对齐 experience.py:67 int(raw_version)：
// Python int() 接受带空白/符号的十进制串；失败 ok=false）。
func pyIntOf(value string) (int, bool) {
	text := strings.TrimSpace(value)
	if text == "" {
		return 0, false
	}
	negative := false
	if text[0] == '+' || text[0] == '-' {
		negative = text[0] == '-'
		text = text[1:]
	}
	if text == "" {
		return 0, false
	}
	number := 0
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return 0, false
		}
		number = number*10 + int(text[i]-'0')
	}
	if negative {
		number = -number
	}
	return number, true
}
