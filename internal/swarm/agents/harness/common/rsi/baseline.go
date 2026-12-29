package rsi

// 内置 native Agent 基线 Harness 解析（无已装/激活 Harness 时的兜底）。
// 对应 Python：jiuwenswarm/agents/harness/common/rsi/harness_activation.py
// resolve_native_harness_baseline（157-166）+ harness_config.yaml 包内资产。
//
// Python 直接返回包目录内的 harness_config.yaml 路径；Go 二进制内资产经
// go:embed 承载，首次解析时落到工作区稳定路径后再交给物化器复制进任务目录。

import (
	_ "embed"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 全局变量 ────────────────────────────
// nativeHarnessBaselineConfig 内置基线 Harness 配置原文（与 Python 包内文件逐字一致）。
//
//go:embed harness_config.yaml
var nativeHarnessBaselineConfig []byte

// ──────────────────────────── 导出函数 ────────────────────────────
// ResolveNativeHarnessBaseline 返回内置基线 Harness 配置文件路径；不可用返回空串。
// 路径形如 <workspace>/rsi/harness/native_baseline/harness_config.yaml。
func ResolveNativeHarnessBaseline() string {
	base := strings.TrimSpace(string(nativeHarnessBaselineConfig))
	if base == "" {
		return ""
	}
	// 与 Python _validate_engine_manifest 等价的结构校验：配置必须可解析为
	// mapping 且带基线 id。
	var payload map[string]any
	if err := yaml.Unmarshal(nativeHarnessBaselineConfig, &payload); err != nil || payload == nil {
		logger.Warn(logComponent).Err(err).Msg("RSI native harness baseline config invalid")
		return ""
	}
	if id, _ := payload["id"].(string); strings.TrimSpace(id) != "rsi-native-agent-baseline" {
		logger.Warn(logComponent).Str("id", id).Msg("RSI native harness baseline id invalid")
		return ""
	}
	target := filepath.Join(workspaceRoot(), "rsi", "harness", "native_baseline", "harness_config.yaml")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		logger.Warn(logComponent).Err(err).Str("path", target).Msg("RSI native harness baseline dir failed")
		return ""
	}
	existing, err := os.ReadFile(target)
	if err != nil || string(existing) != string(nativeHarnessBaselineConfig) {
		tmpFile, tmpErr := os.CreateTemp(filepath.Dir(target), ".harness_config.yaml.tmp-*")
		if tmpErr != nil {
			logger.Warn(logComponent).Err(tmpErr).Str("path", target).Msg("RSI native harness baseline temp failed")
			return ""
		}
		tmp := tmpFile.Name()
		_, writeErr := tmpFile.Write(nativeHarnessBaselineConfig)
		closeErr := tmpFile.Close()
		if writeErr != nil || closeErr != nil {
			_ = os.Remove(tmp)
			logger.Warn(logComponent).Err(writeErr).Str("path", target).Msg("RSI native harness baseline write failed")
			return ""
		}
		if renameErr := os.Rename(tmp, target); renameErr != nil {
			_ = os.Remove(tmp)
			logger.Warn(logComponent).Err(renameErr).Str("path", target).Msg("RSI native harness baseline rename failed")
			return ""
		}
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		return target
	}
	return abs
}
