package reward

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// DefaultConfig 无配置文件时的缺省配置（config.py:14-18）。无时间上限：慢模型也等它跑完。
var DefaultConfig = map[string]any{
	"producer":        map[string]any{"model": "session"}, // 写评分标准并落用户意见/过程信号
	"judge":           map[string]any{"model": "session"}, // 判定 claim
	"criteria_budget": 3,                                  // "quality" 之外的终结维度数
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ConfigPath 配置文件路径：显式 path → $REWARD_CONFIG → $REWARD_HOME/config.json
// （缺省 ~/.reward/config.json）（config.py:21-23）。
func ConfigPath(path string) string {
	if path != "" {
		return path
	}
	if env := os.Getenv("REWARD_CONFIG"); env != "" {
		return env
	}
	return filepath.Join(rewardHome(), "config.json")
}

// LoadConfig 模型条目解析后的配置；无文件且未指名时用 DefaultConfig
// （config.py:26-35 load_config）。
func LoadConfig(path string) (map[string]any, error) {
	file := ConfigPath(path)
	data, err := os.ReadFile(file)
	named := path != "" || os.Getenv("REWARD_CONFIG") != ""
	if err != nil {
		if named && !os.IsNotExist(err) {
			return nil, err
		}
		if named {
			return nil, fmt.Errorf("config file not found: %s", file)
		}
		return ResolveModels(DefaultConfig)
	}
	var config map[string]any
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	return ResolveModels(config)
}

// ResolveModels 四个模型角色按 ModelConfig 解析（config.py:103-108 → models.py:103-108）。
func ResolveModels(config map[string]any) (map[string]any, error) {
	resolved := map[string]any{}
	for k, v := range config {
		resolved[k] = v
	}
	for _, role := range []string{"producer", "judge", "art_judge", "evidence_model"} {
		if value, ok := resolved[role]; ok && value != nil {
			model, err := ModelConfig(value)
			if err != nil {
				return nil, err
			}
			resolved[role] = model
		}
	}
	return resolved, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// rewardHome 资源缓存根（$REWARD_HOME 或 ~/.reward；models.py:128 同款）。
func rewardHome() string {
	if home := os.Getenv("REWARD_HOME"); home != "" {
		return home
	}
	userHome, _ := os.UserHomeDir()
	return filepath.Join(userHome, ".reward")
}
