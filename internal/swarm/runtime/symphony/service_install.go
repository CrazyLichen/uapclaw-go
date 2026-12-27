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

type codedInstallError interface {
	error
	ErrorCode() string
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
) map[string]any {
	_ = ctx
	expectedRequestID := ExperienceRequestID(recipeID, recipeVersion)
	if requestID != expectedRequestID {
		return map[string]any{"installed": false, "reason": "invalid_request_id"}
	}
	config, err := s.LoadServiceConfig()
	if err != nil {
		return map[string]any{"installed": false, "reason": "flow_disabled", "detail": err.Error()}
	}
	if !config.Enabled || !swarmcommon.EvolutionFlowEnabled(config) {
		return map[string]any{"installed": false, "reason": "flow_disabled"}
	}

	s.installMu.Lock()
	defer s.installMu.Unlock()

	if previous, ok := s.installReceipts[requestID]; ok && previous != nil {
		if installed, _ := previous["installed"].(bool); installed {
			runtime, runtimeErr := s.runtimeFor(config, nil)
			if runtimeErr == nil && runtime != nil && runtime.FlowEngine != nil {
				acknowledgeCandidate(runtime.FlowEngine, recipeID, recipeVersion)
			}
			replay := copyReceiptMap(previous)
			replay["newly_installed"] = false
			replay["replayed"] = true
			return replay
		}
	}
	delete(s.installReceipts, requestID)
	runtime, runtimeErr := s.runtimeFor(config, nil)
	if runtimeErr != nil || runtime == nil {
		return map[string]any{"installed": false, "reason": "flow_disabled"}
	}
	flowEngine := runtime.FlowEngine
	if flowEngine == nil {
		return map[string]any{"installed": false, "reason": "flow_disabled"}
	}
	flowRoot, errRoot := resolveFlowRoot(flowEngine)
	if errRoot != nil {
		return map[string]any{"installed": false, "reason": "flow_disabled"}
	}
	if persisted := readInstallReceipt(flowRoot, requestID); persisted != nil {
		if installed, _ := persisted["installed"].(bool); installed {
			s.installReceipts[requestID] = copyReceiptMap(persisted)
			acknowledgeCandidate(flowEngine, recipeID, recipeVersion)
			replay := copyReceiptMap(persisted)
			replay["newly_installed"] = false
			replay["replayed"] = true
			return replay
		}
	}
	preparation := flowEngine.ReviewAndPrepareInstall(recipeID, recipeVersion, flow.TargetKindSkill)
	if preparation == nil {
		return map[string]any{
			"installed": false, "newly_installed": false, "replayed": false,
			"reason": "rejected", "details": []string{},
			"recipe_id": recipeID, "recipe_version": recipeVersion, "request_id": requestID,
		}
	}
	pkg := preparation.Package
	actualPackageID := mapStringValue(pkg, "package_id")
	actualIntegrity := mapStringValue(pkg, "integrity")
	if preparation.Verdict != flow.VerdictApproved {
		return map[string]any{
			"installed": false, "newly_installed": false, "replayed": false,
			"reason": preparation.Verdict, "details": preparation.Reasons,
			"recipe_id": recipeID, "recipe_version": recipeVersion, "request_id": requestID,
		}
	}
	if strings.TrimSpace(packageID) != "" && strings.TrimSpace(packageID) != actualPackageID {
		return map[string]any{"installed": false, "reason": "package_id_mismatch"}
	}
	if strings.TrimSpace(integrity) != "" && strings.TrimSpace(integrity) != actualIntegrity {
		return map[string]any{"installed": false, "reason": "integrity_mismatch"}
	}
	packager := &flow.CapabilityPackager{}
	if !packager.VerifyPackageIntegrity(pkg) {
		return map[string]any{"installed": false, "reason": "invalid_integrity"}
	}
	if strings.TrimSpace(preparation.ArtifactDir) == "" {
		return map[string]any{"installed": false, "reason": "missing_artifact"}
	}
	artifactAbs, errAbs := filepath.Abs(preparation.ArtifactDir)
	if errAbs != nil {
		return map[string]any{"installed": false, "reason": "invalid_artifact"}
	}
	expectedArtifactDir, errExpected := filepath.Abs(filepath.Join(flowRoot, "packages", actualPackageID, flow.TargetKindSkill))
	if errExpected != nil || filepath.Clean(artifactAbs) != filepath.Clean(expectedArtifactDir) {
		return map[string]any{"installed": false, "reason": "invalid_artifact"}
	}
	info, errStat := os.Lstat(artifactAbs)
	if errStat != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return map[string]any{"installed": false, "reason": "invalid_artifact"}
	}

	var installed map[string]any
	if skillManager != nil {
		recovered, recoverErr := skillManager.RecoverSymphonySkillInstall(artifactAbs, actualPackageID, actualIntegrity)
		if recoverErr != nil {
			mapped := mapInstallError(recoverErr)
			if mapped != nil {
				return mapped
			}
		}
		if recovered != nil {
			installed = recovered
		}
	}
	if installed == nil {
		if skillManager == nil {
			return map[string]any{"installed": false, "reason": "install_failed"}
		}
		result, installErr := skillManager.InstallSymphonySkillArtifact(artifactAbs, flowRoot, actualPackageID, actualIntegrity)
		if installErr != nil {
			if mapped := mapInstallError(installErr); mapped != nil {
				return mapped
			}
			logger.Warn(logger.ComponentAgentCore).Err(installErr).Msg("Symphony Skill install failed")
			return map[string]any{"installed": false, "reason": "install_failed"}
		}
		installed = result
	}
	success := false
	if installed != nil {
		if value, ok := installed["success"].(bool); ok {
			success = value
		}
	}
	receipt := map[string]any{
		"installed":       success,
		"newly_installed": success,
		"replayed":        false,
		"recipe_id":       recipeID,
		"recipe_version":  recipeVersion,
		"package_id":      actualPackageID,
		"integrity":       actualIntegrity,
		"request_id":      requestID,
		"skill":           installedSkill(installed),
	}
	if success {
		if saveErr := saveInstallReceipt(flowRoot, receipt); saveErr != nil {
			logger.Warn(logger.ComponentAgentCore).Err(saveErr).Msg("Symphony install receipt save failed")
		}
		s.installReceipts[requestID] = copyReceiptMap(receipt)
		acknowledgeCandidate(flowEngine, recipeID, recipeVersion)
	}
	return receipt
}

// ──────────────────────────── 非导出函数 ────────────────────────────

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

func installReceiptPath(flowRoot string, requestID string) string {
	return filepath.Join(flowRoot, "install_receipts", requestID+".json")
}

func readInstallReceipt(flowRoot string, requestID string) map[string]any {
	path := installReceiptPath(flowRoot, requestID)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil
	}
	payload, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	if value, ok := payload["request_id"].(string); !ok || value != requestID {
		return nil
	}
	if _, ok := payload["installed"].(bool); !ok {
		return nil
	}
	return payload
}

func saveInstallReceipt(flowRoot string, receipt map[string]any) error {
	requestID := mapStringValue(receipt, "request_id")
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

func mapInstallError(err error) map[string]any {
	var coded codedInstallError
	if errors.As(err, &coded) {
		code := coded.ErrorCode()
		if code == "SKILL_INVALID_METADATA" || code == "SKILL_INVALID_PACKAGE" {
			return map[string]any{
				"installed": false,
				"reason":    "not_installable",
				"details":   []string{coded.Error()},
			}
		}
	}
	var codedGeneric interface{ ErrorCode() string }
	if errors.As(err, &codedGeneric) {
		code := codedGeneric.ErrorCode()
		if code == "SKILL_INVALID_METADATA" || code == "SKILL_INVALID_PACKAGE" {
			return map[string]any{
				"installed": false,
				"reason":    "not_installable",
				"details":   []string{err.Error()},
			}
		}
		return map[string]any{"installed": false, "reason": "install_failed"}
	}
	return nil
}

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

func copyReceiptMap(source map[string]any) map[string]any {
	if source == nil {
		return map[string]any{}
	}
	copied := make(map[string]any, len(source))
	for key, value := range source {
		copied[key] = value
	}
	return copied
}

func mapStringValue(values map[string]any, key string) string {
	if values == nil {
		return ""
	}
	if value, ok := values[key].(string); ok {
		return value
	}
	return ""
}

func installedSkill(installed map[string]any) any {
	if installed == nil {
		return nil
	}
	return installed["skill"]
}
