package fingerprint

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
)

// maxFiniteFloat 有限浮点上限判定阈值（NaN/Inf 拒绝用）
const maxFiniteFloat = 1.7976931348623157e308

// ──────────────────────────── 导出函数 ────────────────────────────

// AtomicWriteJSON 原子写 JSON（同目录临时文件 + fsync + rename）。
// 对齐 _io.py:14 atomic_write_json：ensure_ascii=False + indent=2 + allow_nan=False + 尾换行。
func AtomicWriteJSON(path string, payload map[string]any) error {
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	// allow_nan=False：拒绝非有限数（NaN/Inf）
	if err := rejectNonFinite(payload); err != nil {
		return err
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(parent, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	// finally 语义：失败时清理临时文件
	defer func() {
		if tmpName != "" {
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
	tmpName = "" // 所有权转移成功，清理钩子不再删除
	return fsyncDirectory(parent)
}

// ReadJSON 读取 JSON 对象（顶层非对象拒绝；对齐 _io.py:52 read_json）。
// 偏差说明：Python json.load 默认接受 NaN/Infinity（parse_constant 钩子拒绝），
// Go encoding/json 对 NaN/Infinity 直接解析报错，语义等价（更严格）。
func ReadJSON(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, err
	}
	if payload == nil {
		return nil, exception.BuildError(exception.StatusComponentSymphonySchemaInvalid,
			exception.WithParam("reason", "JSON payload must be an object"))
	}
	return payload, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// rejectNonFinite 递归拒绝 NaN/Inf（对齐 parse_constant=_reject_non_finite）
func rejectNonFinite(value any) error {
	switch v := value.(type) {
	case float64:
		if v != v || v > maxFiniteFloat || v < -maxFiniteFloat {
			return fmt.Errorf("non-finite JSON number is not supported: %v", v)
		}
	case map[string]any:
		for _, item := range v {
			if err := rejectNonFinite(item); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range v {
			if err := rejectNonFinite(item); err != nil {
				return err
			}
		}
	}
	return nil
}

// fsyncDirectory 目录 fsync（对齐 _fsync_directory：不支持时静默返回）
func fsyncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return nil // 对齐 except OSError: return
	}
	defer func() { _ = dir.Close() }()
	if err := dir.Sync(); err != nil {
		// 对齐 except OSError: pass——文件本身已 flush 并原子替换
		return nil
	}
	return nil
}
