package diagnosis

import (
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/common"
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
func (r *ResolvedDiagnosisModel) Build() (*llmModel, error) {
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

// llmModel 模型客户端载体别名（编译面占位，22.10a 引擎批接线）。
type llmModel = struct{}

// buildModelFromSelection 编译占位（D-22.10-13：模型编译随引擎批接线）。
func buildModelFromSelection(resolved common.ResolvedSelection) (*llmModel, error) {
	if resolved == nil {
		return nil, fmt.Errorf("no resolved model")
	}
	return &llmModel{}, nil
}
