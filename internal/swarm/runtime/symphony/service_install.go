package symphony

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/flow"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

// ──────────────────────────── 接口 ────────────────────────────

// SkillInstallManager 协作方技能安装能力（由 *skill.SkillManager 实现，DeepAdapter 注入；
// 避免 runtime/symphony → server/runtime/skill 包环，D-16.11-6）。
type SkillInstallManager interface {
	// RecoverSymphonySkillInstall 识别已完整复制但回执未写入的安装
	RecoverSymphonySkillInstall(artifactDir string, packageID string, integrity string) (map[string]any, error)
	// InstallSymphonySkillArtifact 安装经评审的 Symphony SkillPack 产物
	InstallSymphonySkillArtifact(artifactDir string, expectedRoot string, packageID string, integrity string) (map[string]any, error)
}

// codedInstallError 带业务错误码的安装错误（可取出码值返回给调用方）。
type codedInstallError interface {
	error
	ErrorCode() string
}

// InstalledSkill 已安装技能摘要（回执 skill 字段）
type InstalledSkill struct {
	// Name 技能名称
	Name string `json:"name"`
	// Description 描述
	Description string `json:"description"`
	// Version 当前版本（可为 nil）
	Version *string `json:"version"`
	// SkillType 技能类型
	SkillType string `json:"skill_type"`
	// Source 来源
	Source string `json:"source"`
	// WorkspacePath 工作区目录
	WorkspacePath string `json:"workspace_path"`
}

// InstallReceipt 安装回执（对应 Python install_receipts/<request_id>.json）
type InstallReceipt struct {
	// Installed 是否安装成功
	Installed bool `json:"installed"`
	// NewlyInstalled 是否本次新安装
	NewlyInstalled bool `json:"newly_installed"`
	// Replayed 是否幂等重放
	Replayed bool `json:"replayed"`
	// RecipeID 配方标识
	RecipeID string `json:"recipe_id"`
	// RecipeVersion 配方版本
	RecipeVersion int `json:"recipe_version"`
	// PackageID 能力包标识
	PackageID string `json:"package_id"`
	// Integrity 包完整性值
	Integrity string `json:"integrity"`
	// RequestID 体验请求标识
	RequestID string `json:"request_id"`
	// Skill 安装结果摘要（失败时可为 nil）
	Skill *InstalledSkill `json:"skill"`
}

// InstallCandidateResult 候选安装结果（替代 map[string]any，JSON 形状与 Python dict 兼容）
type InstallCandidateResult struct {
	// Installed 是否安装成功
	Installed bool `json:"installed"`
	// NewlyInstalled 是否本次新安装（nil 表示响应不携带该字段）
	NewlyInstalled *bool `json:"newly_installed,omitempty"`
	// Replayed 是否幂等重放（nil 表示响应不携带该字段）
	Replayed *bool `json:"replayed,omitempty"`
	// Reason 失败/跳过原因
	Reason string `json:"reason,omitempty"`
	// Detail 失败详情
	Detail string `json:"detail,omitempty"`
	// Details 校验失败明细（非 nil 时即使空切片也输出）
	Details []string `json:"details,omitempty"`
	// RecipeID 配方标识
	RecipeID string `json:"recipe_id,omitempty"`
	// RecipeVersion 配方版本
	RecipeVersion int `json:"recipe_version,omitempty"`
	// PackageID 能力包标识
	PackageID string `json:"package_id,omitempty"`
	// Integrity 包完整性值
	Integrity string `json:"integrity,omitempty"`
	// RequestID 体验请求标识
	RequestID string `json:"request_id,omitempty"`
	// Skill 安装结果摘要
	Skill *InstalledSkill `json:"skill,omitempty"`
}

// NewlyInstalledValue 返回 newly_installed 布尔值（缺省 false）
func (r InstallCandidateResult) NewlyInstalledValue() bool {
	return r.NewlyInstalled != nil && *r.NewlyInstalled
}

// ReplayedValue 返回 replayed 布尔值（缺省 false）
func (r InstallCandidateResult) ReplayedValue() bool {
	return r.Replayed != nil && *r.Replayed
}

// ToMap 转为 RPC 兼容的 map（按 Python dict 字段存在性输出）
func (r InstallCandidateResult) ToMap() map[string]any {
	out := map[string]any{"installed": r.Installed}
	if r.NewlyInstalled != nil {
		out["newly_installed"] = *r.NewlyInstalled
	}
	if r.Replayed != nil {
		out["replayed"] = *r.Replayed
	}
	if r.Reason != "" {
		out["reason"] = r.Reason
	}
	if r.Detail != "" {
		out["detail"] = r.Detail
	}
	if r.Details != nil {
		out["details"] = r.Details
	}
	if r.RecipeID != "" {
		out["recipe_id"] = r.RecipeID
	}
	if r.RecipeVersion != 0 {
		out["recipe_version"] = r.RecipeVersion
	}
	if r.PackageID != "" {
		out["package_id"] = r.PackageID
	}
	if r.Integrity != "" {
		out["integrity"] = r.Integrity
	}
	if r.RequestID != "" {
		out["request_id"] = r.RequestID
	}
	if r.Skill != nil {
		out["skill"] = r.Skill.ToMap()
	}
	return out
}

// MarshalJSON 按兼容字段集合序列化结果
func (r InstallCandidateResult) MarshalJSON() ([]byte, error) {
	return json.Marshal(r.ToMap())
}

// ToMap 转为兼容 map
func (s InstalledSkill) ToMap() map[string]any {
	var version any = nil
	if s.Version != nil {
		version = *s.Version
	}
	return map[string]any{
		"name":           s.Name,
		"description":    s.Description,
		"version":        version,
		"skill_type":     s.SkillType,
		"source":         s.Source,
		"workspace_path": s.WorkspacePath,
	}
}

// toResult 将持久化回执转为候选安装结果
func (r InstallReceipt) toResult() InstallCandidateResult {
	newly := r.NewlyInstalled
	replayed := r.Replayed
	return InstallCandidateResult{
		Installed:      r.Installed,
		NewlyInstalled: &newly,
		Replayed:       &replayed,
		RecipeID:       r.RecipeID,
		RecipeVersion:  r.RecipeVersion,
		PackageID:      r.PackageID,
		Integrity:      r.Integrity,
		RequestID:      r.RequestID,
		Skill:          r.Skill,
	}
}

// ──────────────────────────── 导出函数 ────────────────────────────

// InstallCandidate 评审并安装一个 Symphony 经验候选为 SkillPack（对齐 service.py:1027 install_candidate）。
func (s *SwarmSymphonyService) InstallCandidate(
	ctx context.Context,
	requestID string,
	recipeID string,
	recipeVersion int,
	packageID string,
	integrity string,
	skillManager SkillInstallManager,
) InstallCandidateResult {
	// 校验请求 ID 与服务配置，关闭演进流程时直接拒绝。
	_ = ctx
	expectedRequestID := ExperienceRequestID(recipeID, recipeVersion)
	if requestID != expectedRequestID {
		return InstallCandidateResult{Installed: false, Reason: "invalid_request_id"}
	}
	config, err := s.LoadServiceConfig()
	if err != nil {
		return InstallCandidateResult{Installed: false, Reason: "flow_disabled", Detail: err.Error()}
	}
	if !config.Enabled || !swarmcommon.EvolutionFlowEnabled(config) {
		return InstallCandidateResult{Installed: false, Reason: "flow_disabled"}
	}

	s.installMu.Lock()
	defer s.installMu.Unlock()

	// 已安装过的请求直接重放结果（内存回执优先，其次读盘上的持久化回执）。
	if previous, ok := s.installReceipts[requestID]; ok {
		if previous.Installed {
			runtime, runtimeErr := s.runtimeFor(config, nil)
			if runtimeErr == nil && runtime != nil && runtime.FlowEngine != nil {
				acknowledgeCandidate(runtime.FlowEngine, recipeID, recipeVersion)
			}
			replay := previous
			replay.NewlyInstalled = false
			replay.Replayed = true
			return replay.toResult()
		}
	}
	delete(s.installReceipts, requestID)
	// 取得运行时与流程根目录，准备安装技能包。
	runtime, runtimeErr := s.runtimeFor(config, nil)
	if runtimeErr != nil || runtime == nil {
		return InstallCandidateResult{Installed: false, Reason: "flow_disabled"}
	}
	flowEngine := runtime.FlowEngine
	if flowEngine == nil {
		return InstallCandidateResult{Installed: false, Reason: "flow_disabled"}
	}
	flowRoot, errRoot := resolveFlowRoot(flowEngine)
	if errRoot != nil {
		return InstallCandidateResult{Installed: false, Reason: "flow_disabled"}
	}
	if persisted := readInstallReceipt(flowRoot, requestID); persisted != nil {
		if persisted.Installed {
			s.installReceipts[requestID] = *persisted
			acknowledgeCandidate(flowEngine, recipeID, recipeVersion)
			replay := *persisted
			replay.NewlyInstalled = false
			replay.Replayed = true
			return replay.toResult()
		}
	}
	// 让流程引擎评审并准备安装，拒绝或未通过时返回对应原因。
	preparation := flowEngine.ReviewAndPrepareInstall(recipeID, recipeVersion, flow.TargetKindSkill)
	if preparation == nil {
		newly, replayed := false, false
		return InstallCandidateResult{
			Installed: false, NewlyInstalled: &newly, Replayed: &replayed,
			Reason: "rejected", Details: []string{},
			RecipeID: recipeID, RecipeVersion: recipeVersion, RequestID: requestID,
		}
	}
	pkg := preparation.Package
	actualPackageID := mapStringValue(pkg, "package_id")
	actualIntegrity := mapStringValue(pkg, "integrity")
	if preparation.Verdict != flow.VerdictApproved {
		newly, replayed := false, false
		return InstallCandidateResult{
			Installed: false, NewlyInstalled: &newly, Replayed: &replayed,
			Reason: preparation.Verdict, Details: preparation.Reasons,
			RecipeID: recipeID, RecipeVersion: recipeVersion, RequestID: requestID,
		}
	}
	// 校验包 ID 与完整性，确认安装产物目录位于流程包目录内。
	if strings.TrimSpace(packageID) != "" && strings.TrimSpace(packageID) != actualPackageID {
		return InstallCandidateResult{Installed: false, Reason: "package_id_mismatch"}
	}
	if strings.TrimSpace(integrity) != "" && strings.TrimSpace(integrity) != actualIntegrity {
		return InstallCandidateResult{Installed: false, Reason: "integrity_mismatch"}
	}
	packager := &flow.CapabilityPackager{}
	if !packager.VerifyPackageIntegrity(pkg) {
		return InstallCandidateResult{Installed: false, Reason: "invalid_integrity"}
	}
	if strings.TrimSpace(preparation.ArtifactDir) == "" {
		return InstallCandidateResult{Installed: false, Reason: "missing_artifact"}
	}
	artifactAbs, errAbs := filepath.Abs(preparation.ArtifactDir)
	if errAbs != nil {
		return InstallCandidateResult{Installed: false, Reason: "invalid_artifact"}
	}
	expectedArtifactDir, errExpected := filepath.Abs(filepath.Join(flowRoot, "packages", actualPackageID, flow.TargetKindSkill))
	if errExpected != nil || filepath.Clean(artifactAbs) != filepath.Clean(expectedArtifactDir) {
		return InstallCandidateResult{Installed: false, Reason: "invalid_artifact"}
	}
	info, errStat := os.Lstat(artifactAbs)
	if errStat != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return InstallCandidateResult{Installed: false, Reason: "invalid_artifact"}
	}

	// 先尝试恢复上次安装产物，恢复失败再走正常安装流程。
	var installed map[string]any
	if skillManager != nil {
		recovered, recoverErr := skillManager.RecoverSymphonySkillInstall(artifactAbs, actualPackageID, actualIntegrity)
		if recoverErr != nil {
			mapped := mapInstallError(recoverErr)
			if mapped != nil {
				return *mapped
			}
		}
		if recovered != nil {
			installed = recovered
		}
	}
	if installed == nil {
		if skillManager == nil {
			return InstallCandidateResult{Installed: false, Reason: "install_failed"}
		}
		result, installErr := skillManager.InstallSymphonySkillArtifact(artifactAbs, flowRoot, actualPackageID, actualIntegrity)
		if installErr != nil {
			if mapped := mapInstallError(installErr); mapped != nil {
				return *mapped
			}
			logger.Warn(logger.ComponentAgentCore).Err(installErr).Msg("Symphony Skill install failed")
			return InstallCandidateResult{Installed: false, Reason: "install_failed"}
		}
		installed = result
	}
	success := false
	if installed != nil {
		if value, ok := installed["success"].(bool); ok {
			success = value
		}
	}
	// 写入安装回执，记录成功状态并推进流程候选。
	receipt := InstallReceipt{
		Installed:      success,
		NewlyInstalled: success,
		Replayed:       false,
		RecipeID:       recipeID,
		RecipeVersion:  recipeVersion,
		PackageID:      actualPackageID,
		Integrity:      actualIntegrity,
		RequestID:      requestID,
		Skill:          installedSkillFromMap(installed),
	}
	if success {
		if saveErr := saveInstallReceipt(flowRoot, receipt); saveErr != nil {
			logger.Warn(logger.ComponentAgentCore).Err(saveErr).Msg("Symphony install receipt save failed")
		}
		s.installReceipts[requestID] = receipt
		acknowledgeCandidate(flowEngine, recipeID, recipeVersion)
	}
	return receipt.toResult()
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// resolveFlowRoot 取流程引擎的存储根目录绝对路径，并解析符号链接。
func resolveFlowRoot(flowEngine *flow.SymphonyFlowEngine) (string, error) {
	if flowEngine == nil || flowEngine.Store == nil {
		return "", errors.New("flow store missing")
	}
	root := flowEngine.Store.Root
	if root == "" {
		return "", errors.New("flow store root missing")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if resolved, errEval := filepath.EvalSymlinks(abs); errEval == nil {
		return resolved, nil
	}
	return abs, nil
}

// installReceiptPath 返回安装回执文件路径。
func installReceiptPath(flowRoot string, requestID string) string {
	return filepath.Join(flowRoot, "install_receipts", requestID+".json")
}

// readInstallReceipt 读取并校验安装回执（缺失或不合法返回 nil）。
func readInstallReceipt(flowRoot string, requestID string) *InstallReceipt {
	path := installReceiptPath(flowRoot, requestID)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil || raw == nil {
		return nil
	}
	requestRaw, hasRequest := raw["request_id"]
	if !hasRequest {
		return nil
	}
	var requestValue string
	if json.Unmarshal(requestRaw, &requestValue) != nil || requestValue != requestID {
		return nil
	}
	installedRaw, hasInstalled := raw["installed"]
	if !hasInstalled {
		return nil
	}
	var installedValue bool
	if json.Unmarshal(installedRaw, &installedValue) != nil {
		return nil
	}
	var receipt InstallReceipt
	if json.Unmarshal(data, &receipt) != nil {
		return nil
	}
	return &receipt
}

// saveInstallReceipt 原子写入安装回执。
func saveInstallReceipt(flowRoot string, receipt InstallReceipt) error {
	requestID := receipt.RequestID
	if requestID == "" {
		return fmt.Errorf("install receipt missing request_id")
	}
	directory := filepath.Join(flowRoot, "install_receipts")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	path := installReceiptPath(flowRoot, requestID)
	data, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(directory, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// mapInstallError 把安装错误映射为候选安装结果（不可安装/失败/未命中返回 nil）。
func mapInstallError(err error) *InstallCandidateResult {
	var coded codedInstallError
	if errors.As(err, &coded) {
		code := coded.ErrorCode()
		if code == "SKILL_INVALID_METADATA" || code == "SKILL_INVALID_PACKAGE" {
			return &InstallCandidateResult{
				Installed: false,
				Reason:    "not_installable",
				Details:   []string{coded.Error()},
			}
		}
	}
	var codedGeneric interface{ ErrorCode() string }
	if errors.As(err, &codedGeneric) {
		code := codedGeneric.ErrorCode()
		if code == "SKILL_INVALID_METADATA" || code == "SKILL_INVALID_PACKAGE" {
			return &InstallCandidateResult{
				Installed: false,
				Reason:    "not_installable",
				Details:   []string{err.Error()},
			}
		}
		return &InstallCandidateResult{Installed: false, Reason: "install_failed"}
	}
	return nil
}

// acknowledgeCandidate 向流程引擎确认候选已安装（失败仅记调试日志）。
func acknowledgeCandidate(flowEngine *flow.SymphonyFlowEngine, recipeID string, version int) {
	if flowEngine == nil {
		return
	}
	if ok := flowEngine.AcknowledgeCandidate(recipeID, version); !ok {
		logger.Debug(logger.ComponentAgentCore).
			Str("recipe_id", recipeID).
			Int("recipe_version", version).
			Msg("Symphony candidate acknowledgement returned false")
	}
}

// mapStringValue 取 map 中指定键的字符串值。
func mapStringValue(values map[string]any, key string) string {
	if values == nil {
		return ""
	}
	if value, ok := values[key].(string); ok {
		return value
	}
	return ""
}

// installedSkillFromMap 从 map 形态还原已安装技能。
func installedSkillFromMap(installed map[string]any) *InstalledSkill {
	if installed == nil {
		return nil
	}
	raw, ok := installed["skill"].(map[string]any)
	if !ok || raw == nil {
		return nil
	}
	name, _ := raw["name"].(string)
	description, _ := raw["description"].(string)
	skillType, _ := raw["skill_type"].(string)
	source, _ := raw["source"].(string)
	workspacePath, _ := raw["workspace_path"].(string)
	var version *string
	if text, ok := raw["version"].(string); ok {
		version = &text
	}
	return &InstalledSkill{
		Name:          name,
		Description:   description,
		Version:       version,
		SkillType:     skillType,
		Source:        source,
		WorkspacePath: workspacePath,
	}
}
