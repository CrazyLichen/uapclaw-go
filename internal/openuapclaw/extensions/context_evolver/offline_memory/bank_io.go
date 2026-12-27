package offlinememory

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// LoadText 读取文本文件并 TrimSpace；文件缺失返回空串。
// Python: bank_io.py:20 load_text
func LoadText(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// SaveText 写入文本：自动建父目录，TrimSpace 后补一个换行。
// Python: bank_io.py:26 save_text
func SaveText(path string, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(strings.TrimSpace(content)+"\n"), 0o644)
}

// LoadYAML 读取 YAML 映射；文件缺失或空内容返回空 map。
// Python: bank_io.py:32 load_yaml
func LoadYAML(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]any{}, nil
		}
		return nil, err
	}
	var data map[string]any
	if err := yaml.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	if data == nil {
		data = map[string]any{}
	}
	return data, nil
}

// SaveYAML 以 UTF-8（不转义 unicode）写入 YAML，键排序对齐 safe_dump。
// Python: bank_io.py:39 save_yaml
func SaveYAML(path string, data map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := yaml.Marshal(data)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

// LoadJSONL 逐行解析 JSON 对象文件；缺失返回空切片，忽略空行。
// Python: bank_io.py:52 load_jsonl
func LoadJSONL(path string) ([]map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []map[string]any{}, nil
		}
		return nil, err
	}
	rows := []map[string]any{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// AppendJSONL 追加 JSON 行（ensure_ascii=False）；rows 为空时不建文件。
// Python: bank_io.py:63 append_jsonl
func AppendJSONL(path string, rows []map[string]any) error {
	if len(rows) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	for _, row := range rows {
		line, err := marshalJSONNoEscape(row, "", "")
		if err != nil {
			return err
		}
		if _, err := f.Write(append(line, '\n')); err != nil {
			return err
		}
	}
	return nil
}

// LoadJSON 读取 JSON 对象；缺失返回空 map。
// Python: bank_io.py:77 load_json
func LoadJSON(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]any{}, nil
		}
		return nil, err
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	if data == nil {
		data = map[string]any{}
	}
	return data, nil
}

// SaveJSON 写入缩进 2 的 JSON（不转义 HTML/unicode）。
// Python: bank_io.py:84 save_json
func SaveJSON(path string, data map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := marshalJSONNoEscape(data, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

// NewItemID 生成 8 位 hex 短 ID，与 existing 冲突时重试。
// Python: bank_io.py:92 new_item_id
func NewItemID(existing map[string]any) string {
	for {
		b := make([]byte, 4)
		_, _ = rand.Read(b)
		candidate := hex.EncodeToString(b)
		if _, ok := existing[candidate]; !ok {
			return candidate
		}
	}
}

// LoadLedger 读取已处理样本 ledger 集合；缺失返回空集合。
// Python: bank_io.py:103 load_ledger
func LoadLedger(path string) (map[string]struct{}, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]struct{}{}, nil
		}
		return nil, err
	}
	var ids []string
	if err := json.Unmarshal(raw, &ids); err != nil {
		return nil, err
	}
	out := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out, nil
}

// SaveLedger 排序后写入 ledger 集合 JSON（缩进 2）。
// Python: bank_io.py:109 save_ledger
func SaveLedger(path string, sampleIDs map[string]struct{}) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	ids := make([]string, 0, len(sampleIDs))
	for id := range sampleIDs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(ids); err != nil {
		return err
	}
	raw := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	return os.WriteFile(path, raw, 0o644)
}

// MergeProfile 合并旧 profile 与新观测：列表字段去重合并并截断到 listCap，
// 标量字段由新值覆盖。不修改 old map。
// Python: bank_io.py:124 merge_profile
func MergeProfile(old map[string]any, new map[string]any, listCap ...int) map[string]any {
	capN := 5
	if len(listCap) > 0 {
		capN = listCap[0]
	}
	merged := make(map[string]any, len(old)+len(new))
	for k, v := range old {
		merged[k] = v
	}
	for key, value := range new {
		oldVal, hasOld := merged[key]
		oldList, oldIsList := asList(oldVal)
		newList, newIsList := asList(value)
		if hasOld && oldIsList && newIsList {
			combined := make([]any, 0, len(oldList)+len(newList))
			seen := make([]any, 0, len(oldList)+len(newList))
			for _, item := range oldList {
				combined = append(combined, item)
				seen = append(seen, item)
			}
			for _, item := range newList {
				if containsAny(seen, item) {
					continue
				}
				combined = append(combined, item)
				seen = append(seen, item)
			}
			if len(combined) > capN {
				combined = combined[:capN]
			}
			// 保持 []string 入参/返回的一致性（JSON/YAML 路径通常为 []any）
			oldStr, oldStrOK := oldVal.([]string)
			newStr, newStrOK := value.([]string)
			if oldStrOK && newStrOK {
				merged[key] = stringsFromAny(combined, oldStr, newStr)
				continue
			}
			merged[key] = combined
			continue
		}
		merged[key] = value
	}
	return merged
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// marshalJSONNoEscape 序列化 JSON，支持不转义 HTML 与可选缩进，结果不带尾换行。
func marshalJSONNoEscape(v any, prefix, indent string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent != "" {
		enc.SetIndent(prefix, indent)
	}
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// asList 将 []any 或 []string 统一视为列表。
func asList(v any) ([]any, bool) {
	switch x := v.(type) {
	case []any:
		return x, true
	case []string:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = item
		}
		return out, true
	default:
		return nil, false
	}
}

// containsAny 按 Python 列表成员相等的语义判断是否包含。
func containsAny(items []any, target any) bool {
	for _, item := range items {
		if reflect.DeepEqual(item, target) {
			return true
		}
	}
	return false
}

// stringsFromAny 将合并结果转回 []string（保留 []string 输入类型）。
func stringsFromAny(combined []any, oldStr, newStr []string) []string {
	out := make([]string, 0, len(combined))
	for _, item := range combined {
		out = append(out, fmt.Sprint(item))
	}
	return out
}
