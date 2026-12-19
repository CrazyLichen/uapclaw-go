package config

import (
	"testing"
)

// TestLoadTrajectoryStoreSettings_默认值 空/nil 配置回填出厂默认。
// Python: jiuwenswarm/observability/config.py:117-166 load_trajectory_store_settings
func TestLoadTrajectoryStoreSettings_默认值(t *testing.T) {
	for _, cfgData := range []map[string]any{nil, {}} {
		settings := LoadTrajectoryStoreSettings(cfgData)
		if settings.Enabled {
			t.Fatal("出厂默认 enabled=false（对齐 Python _as_bool 默认）")
		}
		if settings.RetentionDays != 7 {
			t.Fatalf("retention_days 默认 7，实际 %d", settings.RetentionDays)
		}
		if settings.QueueSize != 4096 {
			t.Fatalf("queue_size 默认 4096，实际 %d", settings.QueueSize)
		}
		if settings.BatchSize != 64 {
			t.Fatalf("batch_size 默认 64，实际 %d", settings.BatchSize)
		}
		if settings.FlushIntervalMs != 500 {
			t.Fatalf("flush_interval_ms 默认 500，实际 %d", settings.FlushIntervalMs)
		}
		if settings.DetailMaxBytes != 4*1024*1024 {
			t.Fatalf("detail_max_bytes 默认 4MiB，实际 %d", settings.DetailMaxBytes)
		}
		if !settings.DiscardFinalSpanFrames {
			t.Fatal("discard_final_span_frames 默认 true")
		}
		if settings.DatabasePath == "" {
			t.Fatal("db_path 空串应解析到用户工作区默认")
		}
	}
}

// TestLoadTrajectoryStoreSettings_diagnosis_OR_enabled diagnosis_enabled=true
// 单独拉起数据面（config.py:140 OR 语义；诊断分析读轨迹，开诊断即开数据面）。
func TestLoadTrajectoryStoreSettings_diagnosis_OR_enabled(t *testing.T) {
	settings := LoadTrajectoryStoreSettings(map[string]any{
		"trajectory_ui": map[string]any{"enabled": false, "diagnosis_enabled": true},
	})
	if !settings.Enabled {
		t.Fatal("diagnosis_enabled=true 应拉起 enabled")
	}
	settings = LoadTrajectoryStoreSettings(map[string]any{
		"trajectory_ui": map[string]any{"enabled": true, "diagnosis_enabled": false},
	})
	if !settings.Enabled {
		t.Fatal("enabled=true 应生效")
	}
}

// TestLoadTrajectoryStoreSettings_非法值钳制 非法 int 回落默认；
// retention_days=0 合法（0 禁用过期，minimum=0 与其余字段不同）。
// Python: _positive_int minimum 语义
func TestLoadTrajectoryStoreSettings_非法值钳制(t *testing.T) {
	settings := LoadTrajectoryStoreSettings(map[string]any{
		"trajectory_ui": map[string]any{
			"retention_days":    "not-a-number",
			"queue_size":        -1,
			"batch_size":        0,
			"flush_interval_ms": 1.5, // float 可 int() 化→1（Python int() 截断）
		},
	})
	if settings.RetentionDays != 7 {
		t.Fatalf("非法 retention_days 回落 7，实际 %d", settings.RetentionDays)
	}
	if settings.QueueSize != 4096 {
		t.Fatalf("负 queue_size 回落 4096，实际 %d", settings.QueueSize)
	}
	if settings.BatchSize != 64 {
		t.Fatalf("0 batch_size 低于 minimum=1 回落 64，实际 %d", settings.BatchSize)
	}
	if settings.FlushIntervalMs != 1 {
		t.Fatalf("float 1.5 截断为 1（Python int()），实际 %d", settings.FlushIntervalMs)
	}

	zero := LoadTrajectoryStoreSettings(map[string]any{
		"trajectory_ui": map[string]any{"retention_days": 0},
	})
	if zero.RetentionDays != 0 {
		t.Fatalf("retention_days=0 合法（永不过期），实际 %d", zero.RetentionDays)
	}
}

// TestLoadTrajectoryStoreSettings_dbPath_显式与相对 显式绝对路径直用；
// 相对路径并入工作区根；空串回默认。Python: _resolve_database_path
func TestLoadTrajectoryStoreSettings_dbPath_显式与相对(t *testing.T) {
	absolute := LoadTrajectoryStoreSettings(map[string]any{
		"trajectory_ui": map[string]any{"db_path": "/tmp/sessions"},
	})
	if absolute.DatabasePath != "/tmp/sessions" {
		t.Fatalf("绝对路径直用，实际 %q", absolute.DatabasePath)
	}
	relative := LoadTrajectoryStoreSettings(map[string]any{
		"trajectory_ui": map[string]any{"db_path": "custom"},
	})
	if !endsWith(relative.DatabasePath, "custom") {
		t.Fatalf("相对路径应并入工作区根，实际 %q", relative.DatabasePath)
	}
	tilde := LoadTrajectoryStoreSettings(map[string]any{
		"trajectory_ui": map[string]any{"db_path": "~/mine"},
	})
	if !endsWith(tilde.DatabasePath, "mine") || tilde.DatabasePath == "~/mine" {
		t.Fatalf("~ 应展开为用户主目录，实际 %q", tilde.DatabasePath)
	}
}

func endsWith(s, suffix string) bool {
	return len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix
}
