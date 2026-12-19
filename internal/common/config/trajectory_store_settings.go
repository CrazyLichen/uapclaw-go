// Package config 的轨迹库（trajectory_ui 数据面）设置解析。
// Python: jiuwenswarm/observability/config.py:1-195 load_trajectory_store_settings
// 一比一：解析 trajectory_ui 块且不改用户配置；诊断开关按 OR 拉起数据面
// （诊断分析读轨迹，开启诊断即开启记录）；零保留天数即数据永不过期。
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
)

// ──────────────────────────── 常量 ────────────────────────────

// 轨迹库出厂默认（Python config.py:16-32 DEFAULT_*）
const (
	// DefaultTrajectoryQueueSize Agent 主线程非阻塞写入队列上限
	DefaultTrajectoryQueueSize = 4096
	// DefaultTrajectoryBatchSize 批量写入大小
	DefaultTrajectoryBatchSize = 64
	// DefaultTrajectoryFlushIntervalMs 快照合并的防抖窗口（存活的快照整份重写
	// payload，更宽的窗口近似线性削减写量；终态记录抢先，不受等待影响）
	DefaultTrajectoryFlushIntervalMs = 500
	// DefaultTrajectoryRetentionDays SQLite 保留天数；0 关闭过期与清扫
	DefaultTrajectoryRetentionDays = 7
	// DefaultTrajectoryDetailMaxBytes detail 字段长度上限
	DefaultTrajectoryDetailMaxBytes = 4 * 1024 * 1024
	// DefaultTrajectorySessionDatabaseDirectory 会话库根目录名
	DefaultTrajectorySessionDatabaseDirectory = "sessions"
	// DefaultTrajectoryDiscardFinalSpanFrames 终态 record 落库后丢弃流帧
	//（帧只在 span 仍写出时代替其输出；record 落库后 record 即权威）
	DefaultTrajectoryDiscardFinalSpanFrames = true
)

// ──────────────────────────── 结构体 ────────────────────────────

// TrajectoryStoreSettings 解析后的写/读设置（json tag 对应 yaml 键）。
// Python: config.py:36-46 TrajectoryStoreSettings dataclass
type TrajectoryStoreSettings struct {
	// Enabled 数据面开关（由 diagnosis_enabled 同步写入，勿单独依赖实验设置）
	Enabled bool `json:"enabled"`
	// DatabasePath 会话库根目录
	DatabasePath string `json:"db_path"`
	// RetentionDays SQLite 保留天数；0 禁用过期与库清扫
	RetentionDays int `json:"retention_days"`
	// QueueSize Agent 主线程非阻塞写入队列上限
	QueueSize int `json:"queue_size"`
	// BatchSize 批量写入大小
	BatchSize int `json:"batch_size"`
	// FlushIntervalMs 存活快照合并的防抖窗口
	FlushIntervalMs int `json:"flush_interval_ms"`
	// DetailMaxBytes detail 字段长度上限（minimum 64KiB）
	DetailMaxBytes int `json:"detail_max_bytes"`
	// DiscardFinalSpanFrames record 提交时丢弃流帧
	DiscardFinalSpanFrames bool `json:"discard_final_span_frames"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// LoadTrajectoryStoreSettings 解析 trajectory_ui 块，不改用户配置。
// 打包配置显式 opt-in；不带本节的旧配置保持附加数据面关闭。
// Python: config.py:117-166
func LoadTrajectoryStoreSettings(cfgData map[string]any) TrajectoryStoreSettings {
	section := trajectorySection(cfgData)
	return TrajectoryStoreSettings{
		// 打包配置显式 opt-in；旧配置无此节则附加数据面保持关闭。
		Enabled: asBool(section["enabled"], false) || diagnosisSwitch(section),
		// 诊断读已记录轨迹：开诊断即开数据面（即使轨迹视图本身关闭）。
		DatabasePath:           resolveTrajectoryDatabasePath(section["db_path"]),
		RetentionDays:          positiveInt(section["retention_days"], DefaultTrajectoryRetentionDays, 0),
		QueueSize:              positiveInt(section["queue_size"], DefaultTrajectoryQueueSize, 1),
		BatchSize:              positiveInt(section["batch_size"], DefaultTrajectoryBatchSize, 1),
		FlushIntervalMs:        positiveInt(section["flush_interval_ms"], DefaultTrajectoryFlushIntervalMs, 1),
		DetailMaxBytes:         positiveInt(section["detail_max_bytes"], DefaultTrajectoryDetailMaxBytes, 64*1024),
		DiscardFinalSpanFrames: asBool(section["discard_final_span_frames"], DefaultTrajectoryDiscardFinalSpanFrames),
	}
}

// IsTrajectoryDiagnosisEnabled 返回 trajectory_ui.diagnosis_enabled 原始开关。
// 这是用户可见的实验开关：驱动诊断 UI 并（经 update_trajectory_diagnosis_in_config）
// 写数据面 enabled 标志；独立聊天/轨迹页已移除。旧配置只设 enabled 的仍继续记录。
// Python: config.py:168-193 is_trajectory_diagnosis_enabled
func IsTrajectoryDiagnosisEnabled(cfgData map[string]any) bool {
	return diagnosisSwitch(trajectorySection(cfgData))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// trajectorySection 取 trajectory_ui 块（非 Mapping 形状按空节处理）。
func trajectorySection(cfgData map[string]any) map[string]any {
	if cfgData == nil {
		return map[string]any{}
	}
	section, ok := cfgData["trajectory_ui"].(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return section
}

// asBool 宽容布尔解析（None 回默认；bool/int/float 直接取真值；字符串
// 归一化后按 1/true/yes/on 与 0/false/no/off 判定；其余回默认）。
// Python: config.py:49-63 _as_bool
func asBool(value any, defaultValue bool) bool {
	if value == nil {
		return defaultValue
	}
	switch v := value.(type) {
	case bool:
		return v
	case int:
		return v != 0
	case float64:
		return v != 0
	case string:
		normalized := strings.ToLower(strings.TrimSpace(v))
		switch normalized {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	}
	return defaultValue
}

// diagnosisSwitch 原始 trajectory_ui.diagnosis_enabled 开关。
// Python: config.py:64-66 _diagnosis_switch
func diagnosisSwitch(section map[string]any) bool {
	return asBool(section["diagnosis_enabled"], false)
}

// positiveInt 宽容 int 解析；低于 minimum 回默认（float 按 Python int() 截断）。
// Python: config.py:68-76 _positive_int
func positiveInt(value any, defaultValue int, minimum int) int {
	switch v := value.(type) {
	case int:
		if v >= minimum {
			return v
		}
		return defaultValue
	case float64:
		parsed := int(v) // Python int() 截断语义
		if parsed >= minimum {
			return parsed
		}
		return defaultValue
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return defaultValue
		}
		if parsed >= minimum {
			return parsed
		}
		return defaultValue
	}
	return defaultValue
}

// resolveTrajectoryDatabasePath 解析库根目录：空值回用户工作区默认；
// 绝对路径直用；相对路径并入工作区根；~ 展开用户主目录。
// Python: config.py:78-82 _resolve_database_path
func resolveTrajectoryDatabasePath(value any) string {
	rawPath := strings.TrimSpace(asStringOrEmpty(value))
	if rawPath == "" {
		return filepath.Join(pathutil.WorkspaceDir(), ".trace", DefaultTrajectorySessionDatabaseDirectory)
	}
	if strings.HasPrefix(rawPath, "~") {
		if home, err := os.UserHomeDir(); err == nil {
			rawPath = filepath.Join(home, strings.TrimPrefix(rawPath, "~"))
		}
	}
	if filepath.IsAbs(rawPath) {
		return filepath.Clean(rawPath)
	}
	return filepath.Join(pathutil.WorkspaceDir(), rawPath)
}

// asStringOrEmpty 宽容字符串化（nil→""；其余 %v）。
func asStringOrEmpty(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return strings.TrimSpace(fmt.Sprintf("%v", value))
}
