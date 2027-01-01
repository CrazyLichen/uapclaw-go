package rsi

// 内置 native Agent 基线 Harness 解析（无已装/激活 Harness 时的兜底）。
// 对应 Python：jiuwenswarm/agents/harness/common/rsi/harness_activation.py
// resolve_native_harness_baseline（157-166）+ harness_config.yaml 包内资产。
//
// Python 直接返回包目录内的 harness_config.yaml 路径；Go 二进制内资产
// 用嵌入指令承载，首次解析时落到工作区稳定路径后再交给物化器复制进任务目录。

import (
	_ "embed"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 全局变量 ────────────────────────────
// nativeHarnessBaselineConfig 内置基线 Harness 配置原文（与 Python 包内文件逐字一致）。
//
//go:embed harness_config.yaml
var nativeHarnessBaselineConfig []byte

// baselineCacheMu 保护物化路径缓存；按 target 路径键控，避免每次调用重复读盘与整文件比较。
// 之所以按 target 键控而非裸 sync.Once：HOME 可随环境或测试变化，裸 Once 会让后续调用拿到旧路径。
var (
	baselineCacheMu    sync.Mutex
	baselineCachedPath = make(map[string]string)
)

// ──────────────────────────── 导出函数 ────────────────────────────
// ResolveNativeHarnessBaseline 返回内置基线 Harness 配置文件路径；不可用返回空串。
// 路径形如 <workspace>/rsi/harness/native_baseline/harness_config.yaml。
// 首次物化后缓存路径；仅当目标不存在时写入，目标已存在但与嵌入内容不一致时按
// Python resolve_native_harness_baseline 语义视为不可用返回空串，不静默覆盖用户改动。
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
	baselineCacheMu.Lock()
	defer baselineCacheMu.Unlock()
	if cached := baselineCachedPath[target]; cached != "" {
		return cached
	}
	existing, err := os.ReadFile(target)
	if err == nil {
		// 目标已存在：与嵌入内容不一致视为被用户改坏，按 Python「校验不过返回 None」
		// 语义不可用返回空串，不静默覆盖。
		if string(existing) != string(nativeHarnessBaselineConfig) {
			logger.Warn(logComponent).Str("path", target).Msg("RSI native harness baseline drifted from embedded config")
			return ""
		}
	} else {
		if !os.IsNotExist(err) {
			logger.Warn(logComponent).Err(err).Str("path", target).Msg("RSI native harness baseline read failed")
			return ""
		}
		// 仅目标不存在时物化（临时文件 + rename 原子落盘）。
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			logger.Warn(logComponent).Err(err).Str("path", target).Msg("RSI native harness baseline dir failed")
			return ""
		}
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
		abs = target
	}
	baselineCachedPath[target] = abs
	return abs
}
