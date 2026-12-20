package symphony

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// jsonfs.go JSON 文件读写（spec D7：Python 本两份、无跨模块复用——
// core artifacts.py 内联 read/write_text + _write_json_atomic 临时文件原子替换；
// jiuwenswarm build.py 自有 _write_json_artifact 直写。本文件承载两形态：
// ReadJSONFile/WriteJSONFileAtomic 对齐 core 原子语义，WriteJSONFile 对齐
// jiuwenswarm 直写形态）。

// ReadJSONFile 读 JSON 文件为对象（对齐 artifacts.py:354-358 内联：
// 非对象报 ValueError 文案；缺失文件错误透传）。
func ReadJSONFile(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, err
	}
	if payload == nil {
		return nil, fmt.Errorf("Symphony graph artifact must be an object: %s", path)
	}
	return payload, nil
}

// ReadJSONFileInto 读 JSON 文件进任意目标（jiuwenswarm 内联 json.loads 泛化形态，
// 供 checkpoint/state 等非对象约束场景）。
func ReadJSONFileInto(path string, out any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

// WriteJSONFileAtomic 原子写（对齐 artifacts.py:360 _write_json_atomic：
// 同目录隐藏临时文件 + os.replace；ensure_ascii=False/indent=2 →
// SetEscapeHTML(false)+两空格缩进）。
func WriteJSONFileAtomic(path string, payload any) error {
	encoded, err := marshalIndentNoEscape(payload)
	if err != nil {
		return err
	}
	temporary := filepath.Join(filepath.Dir(path), fmt.Sprintf(".%s.%s.tmp", filepath.Base(path), hexToken()))
	if err := os.WriteFile(temporary, encoded, 0o644); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

// WriteJSONFile 直写（对齐 build.py:648 _write_json_artifact：直接 write_text）。
func WriteJSONFile(path string, payload any) error {
	encoded, err := marshalIndentNoEscape(payload)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, encoded, 0o644)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// marshalIndentNoEscape 等价 json.dumps(ensure_ascii=False, indent=2)。
func marshalIndentNoEscape(payload any) ([]byte, error) {
	buf := &bytes.Buffer{}
	encoder := json.NewEncoder(buf)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(payload); err != nil {
		return nil, err
	}
	// Encode 尾部带换行，write_text(dumps) 无换行——TrimRight 对齐
	return trimTrailingNewline(buf.Bytes()), nil
}

// trimTrailingNewline 去尾部单个换行。
func trimTrailingNewline(data []byte) []byte {
	if n := len(data); n > 0 && data[n-1] == '\n' {
		return data[:n-1]
	}
	return data
}

// hexToken 临时文件随机后缀（等价 uuid4().hex）。
func hexToken() string {
	var buf [16]byte
	for i := range buf {
		buf[i] = hexRandByte()
	}
	return fmt.Sprintf("%x", buf[:])
}
