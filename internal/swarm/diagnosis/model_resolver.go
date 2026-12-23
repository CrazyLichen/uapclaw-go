package diagnosis

import (
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/swarm/common"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
)

// logComponentResolver 模型选型日志组件常量。
const logComponentResolver = logger.ComponentAgentServer

// ResolvedDiagnosisModel 可按需编译的已解析模型选择（model_resolver.py:58）。
type ResolvedDiagnosisModel struct {
	// Info 凭据无关的描述
	Info ModelInfo
	// resolved 已解析选择（ModelSelectionResolver 产物，按需编译）
	resolved common.ResolvedSelection
}

// Build 把选择编译为模型客户端对象（model_resolver.py:65 build）；
// 调用方持有其生命周期。
func (r *ResolvedDiagnosisModel) Build() (*llm.Model, error) {
	return buildModelFromSelection(r.resolved)
}

// modelInfoOf 从已解析选择提取凭据无关描述（model_resolver.py:96）。
func modelInfoOf(resolved common.ResolvedSelection) ModelInfo {
	switch typed := resolved.(type) {
	case *common.ResolvedModelGroup:
		firstName := ""
		if len(typed.Routes) > 0 && typed.Routes[0].Model.ModelName != "" {
			firstName = typed.Routes[0].Model.ModelName
		}
		display := firstName
		if display == "" {
			display = typed.ModelGroupID
		}
		return ModelInfo{Type: "model_group", ID: typed.ModelGroupID, DisplayName: &display}
	case *common.ResolvedModel:
		var display *string
		if typed.ModelName != "" {
			display = &typed.ModelName
		}
		return ModelInfo{Type: "model", ID: typed.ModelID, DisplayName: display}
	default:
		return ModelInfo{Type: "model", ID: ""}
	}
}

// ResolveDiagnosisModel 解析 session_id 诊断复用的模型选择
// （model_resolver.py:113）。team_name 给定且团队绑定选择存在时其优先
// （团队绑定 store 未移植——偏差 D-22.10-13，本实现回落会话选择）。
// 无法解析时抛 DiagnosisHostError MODEL_UNAVAILABLE。
func ResolveDiagnosisModel(sessionID string, teamName *string) (*ResolvedDiagnosisModel, error) {
	selection, err := common.GetSessionModelSelection(sessionID)
	if err != nil || selection == nil {
		logger.Warn(logComponentResolver).
			Str("session_id", sessionID).
			Msg("model resolution failed")
		return nil, &DiagnosisHostError{Code: "MODEL_UNAVAILABLE", Message: "no model is available for this session", Status: 503}
	}
	resolved, err := (&common.ModelSelectionResolver{}).Resolve(selection, nil)
	if err != nil {
		logger.Warn(logComponentResolver).
			Str("session_id", sessionID).
			Msg("model resolution failed")
		return nil, &DiagnosisHostError{Code: "MODEL_UNAVAILABLE", Message: "no model is available for this session", Status: 503}
	}
	return &ResolvedDiagnosisModel{Info: modelInfoOf(resolved), resolved: resolved}, nil
}

// buildModelFromSelection 把已解析选择编译为 *llm.Model（model_resolver.py:65
// build；ResolvedModel/ResolvedModelGroup → BuildModelFromEntry 条目形态；
// 组选择取首路由——偏差 D-22.10-16：组级路由编译随 22.10a）。
func buildModelFromSelection(resolved common.ResolvedSelection) (*llm.Model, error) {
	switch typed := resolved.(type) {
	case *common.ResolvedModel:
		return adapter.BuildModelFromEntry(modelClientConfigOf(typed), typed.RequestDefaults)
	case *common.ResolvedModelGroup:
		for index := range typed.Routes {
			route := &typed.Routes[index]
			if !route.Enabled {
				continue
			}
			return adapter.BuildModelFromEntry(modelClientConfigOf(&route.Model), mergeMaps(typed.RequestConfig, route.RequestOverrides))
		}
		return nil, fmt.Errorf("no enabled route in model group")
	default:
		return nil, fmt.Errorf("no resolved model")
	}
}

// modelClientConfigOf ResolvedModel → model_client_config 条目映射。
func modelClientConfigOf(model *common.ResolvedModel) map[string]any {
	return map[string]any{
		"model_name":      model.ModelName,
		"client_provider": model.Provider,
		"api_base":        model.APIBase,
		"api_key":         model.APIKey,
		"client_options":  model.ClientOptions,
	}
}

// mergeMaps 合并组级配置与路由覆盖（覆盖优先）。
func mergeMaps(base, overrides map[string]any) map[string]any {
	merged := map[string]any{}
	for key, value := range base {
		merged[key] = value
	}
	for key, value := range overrides {
		merged[key] = value
	}
	return merged
}
