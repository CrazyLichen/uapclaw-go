package offlinememory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBankIO_TextRoundTrip 验证文本缺失返回空与保存后的 trim/换行/建目录。
func TestBankIO_TextRoundTrip(t *testing.T) {
	dir := t.TempDir()
	assert.Equal(t, "", LoadText(filepath.Join(dir, "missing.md")))

	path := filepath.Join(dir, "sub", "notes.md")
	require.NoError(t, SaveText(path, "  hello world  "))
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "hello world\n", string(raw))
	assert.Equal(t, "hello world", LoadText(path))
}

// TestBankIO_YamlRoundTrip 验证 YAML 缺失空 map、unicode 不转义、键排序与往返。
func TestBankIO_YamlRoundTrip(t *testing.T) {
	dir := t.TempDir()
	missing, err := LoadYAML(filepath.Join(dir, "missing.yaml"))
	require.NoError(t, err)
	assert.Empty(t, missing)

	path := filepath.Join(dir, "sub", "profile.yaml")
	data := map[string]any{
		"zebra":       "斑马",
		"reliability": "high",
		"strengths":   []any{"fast", "thorough"},
	}
	require.NoError(t, SaveYAML(path, data))
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	text := string(raw)
	assert.Contains(t, text, "斑马")
	assert.Contains(t, text, "reliability: high")
	assert.Less(t, strings.Index(text, "reliability"), strings.Index(text, "strengths"))

	loaded, err := LoadYAML(path)
	require.NoError(t, err)
	assert.Equal(t, "high", loaded["reliability"])
	assert.Equal(t, "斑马", loaded["zebra"])
	assert.Equal(t, []any{"fast", "thorough"}, loaded["strengths"])

	// 空文件返回空 map
	emptyPath := filepath.Join(dir, "empty.yaml")
	require.NoError(t, os.WriteFile(emptyPath, []byte(""), 0o644))
	loaded, err = LoadYAML(emptyPath)
	require.NoError(t, err)
	assert.Empty(t, loaded)

	// 非法 YAML 返回错误
	badPath := filepath.Join(dir, "bad.yaml")
	require.NoError(t, os.WriteFile(badPath, []byte(": bad: ["), 0o644))
	_, err = LoadYAML(badPath)
	require.Error(t, err)

	// 读取目录路径报错（非 NotExist）
	_, err = LoadYAML(dir)
	require.Error(t, err)
}

// TestBankIO_JSONLRoundTrip 验证 JSONL 追加顺序、空行跳过、空 rows noop、非 ASCII 不转义。
func TestBankIO_JSONLRoundTrip(t *testing.T) {
	dir := t.TempDir()
	missing, err := LoadJSONL(filepath.Join(dir, "missing.jsonl"))
	require.NoError(t, err)
	assert.Empty(t, missing)

	path := filepath.Join(dir, "compositions.jsonl")
	require.NoError(t, AppendJSONL(path, nil))
	_, statErr := os.Stat(path)
	assert.True(t, os.IsNotExist(statErr), "空 rows 不应创建文件")

	require.NoError(t, AppendJSONL(path, []map[string]any{
		{"sample_id": "a", "note": "中文"},
		{"sample_id": "b"},
	}))
	require.NoError(t, AppendJSONL(path, []map[string]any{{"sample_id": "c"}}))
	rows, err := LoadJSONL(path)
	require.NoError(t, err)
	require.Len(t, rows, 3)
	assert.Equal(t, "a", rows[0]["sample_id"])
	assert.Equal(t, "中文", rows[0]["note"])
	assert.Equal(t, "b", rows[1]["sample_id"])
	assert.Equal(t, "c", rows[2]["sample_id"])

	// 原始文件 unicode 不转义
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "中文")
	assert.NotContains(t, string(raw), `\u4e2d`)

	// 空行跳过
	blankPath := filepath.Join(dir, "blank.jsonl")
	require.NoError(t, os.WriteFile(blankPath, []byte("\n{\"x\":1}\n\n{\"x\":2}\n"), 0o644))
	rows, err = LoadJSONL(blankPath)
	require.NoError(t, err)
	require.Len(t, rows, 2)

	// 非法行返回错误
	badPath := filepath.Join(dir, "bad.jsonl")
	require.NoError(t, os.WriteFile(badPath, []byte("{bad}\n"), 0o644))
	_, err = LoadJSONL(badPath)
	require.Error(t, err)

	// 读取目录报错
	_, err = LoadJSONL(dir)
	require.Error(t, err)

	// 序列化失败（func 不可编码）返回错误
	require.Error(t, AppendJSONL(filepath.Join(dir, "err.jsonl"), []map[string]any{{"fn": func() {}}}))
}

// TestBankIO_JSONRoundTrip 验证 JSON 缺失空 map、缩进、unicode 往返与错误分支。
func TestBankIO_JSONRoundTrip(t *testing.T) {
	dir := t.TempDir()
	missing, err := LoadJSON(filepath.Join(dir, "missing.json"))
	require.NoError(t, err)
	assert.Empty(t, missing)

	path := filepath.Join(dir, "outcome_stats_general.json")
	data := map[string]any{"window": []any{0.5, 0.8}, "window_size": 20, "label": "中文"}
	require.NoError(t, SaveJSON(path, data))
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "\n  ")
	assert.Contains(t, string(raw), "中文")
	assert.False(t, strings.HasSuffix(string(raw), "\n"))

	loaded, err := LoadJSON(path)
	require.NoError(t, err)
	assert.Equal(t, float64(20), loaded["window_size"])
	assert.Equal(t, "中文", loaded["label"])

	// null JSON -> 空 map
	nullPath := filepath.Join(dir, "null.json")
	require.NoError(t, os.WriteFile(nullPath, []byte("null"), 0o644))
	loaded, err = LoadJSON(nullPath)
	require.NoError(t, err)
	assert.Empty(t, loaded)

	// 非法 JSON 返回错误
	badPath := filepath.Join(dir, "bad.json")
	require.NoError(t, os.WriteFile(badPath, []byte("{bad"), 0o644))
	_, err = LoadJSON(badPath)
	require.Error(t, err)

	// 不可序列化返回错误
	require.Error(t, SaveJSON(filepath.Join(dir, "err.json"), map[string]any{"fn": func() {}}))
}

// TestBankIO_NewItemID 验证 8 位 hex 格式、唯一性与避开已有 key。
func TestBankIO_NewItemID(t *testing.T) {
	id := NewItemID(nil)
	assert.Len(t, id, 8)
	_, err := checkHex(id)
	assert.NoError(t, err)

	existing := map[string]any{"aaaaaaaa": map[string]any{}}
	got := NewItemID(existing)
	assert.Len(t, got, 8)
	assert.NotEqual(t, "aaaaaaaa", got)

	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		newID := NewItemID(existing)
		assert.False(t, seen[newID], "ID 不应重复")
		seen[newID] = true
	}
}

// checkHex 校验字符串是否为合法 hex。
func checkHex(s string) (bool, error) {
	_, err := filepath.Match("[0-9a-f]*", s)
	if err != nil {
		return false, err
	}
	if strings.Trim(s, "0123456789abcdef") != "" {
		return false, os.ErrInvalid
	}
	return true, nil
}

// TestBankIO_LedgerRoundTrip 验证 ledger 缺失空集合、排序去重写出与往返。
func TestBankIO_LedgerRoundTrip(t *testing.T) {
	dir := t.TempDir()
	missing, err := LoadLedger(filepath.Join(dir, "missing.json"))
	require.NoError(t, err)
	assert.Empty(t, missing)

	path := filepath.Join(dir, "sub", ".processed_l2.json")
	require.NoError(t, SaveLedger(path, map[string]struct{}{"b": {}, "a": {}}))
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "[\n  \"a\",\n  \"b\"\n]", string(raw))

	loaded, err := LoadLedger(path)
	require.NoError(t, err)
	assert.Len(t, loaded, 2)
	_, hasA := loaded["a"]
	_, hasB := loaded["b"]
	assert.True(t, hasA && hasB)

	// 空集合写出空数组
	emptyPath := filepath.Join(dir, "empty_set.json")
	require.NoError(t, SaveLedger(emptyPath, map[string]struct{}{}))
	raw, err = os.ReadFile(emptyPath)
	require.NoError(t, err)
	assert.Equal(t, "[]", string(raw))

	// 非法 JSON 返回错误
	badPath := filepath.Join(dir, "bad_ledger.json")
	require.NoError(t, os.WriteFile(badPath, []byte(`{"a":1}`), 0o644))
	_, err = LoadLedger(badPath)
	require.Error(t, err)

	// 缺失目录读取错误
	_, err = LoadLedger(dir)
	require.Error(t, err)
}

// TestBankIO_MergeProfile 验证 merge_profile 的标量覆盖、列表去重截断、新键与不修改旧 map。
func TestBankIO_MergeProfile(t *testing.T) {
	// 标量覆盖
	merged := MergeProfile(map[string]any{"reliability": "medium"}, map[string]any{"reliability": "high"})
	assert.Equal(t, "high", merged["reliability"])

	// 列表去重合并 + 截断（保持插入顺序）
	old := map[string]any{"strengths": []any{"fast", "thorough"}}
	reqCap := MergeProfile(old, map[string]any{
		"strengths": []any{"thorough", "careful", "clear", "concise", "proactive"},
	}, 3)
	assert.Equal(t, []any{"fast", "thorough", "careful"}, reqCap["strengths"])
	// old 不被修改
	assert.Equal(t, []any{"fast", "thorough"}, old["strengths"])

	// 新字段添加
	added := MergeProfile(map[string]any{}, map[string]any{"communication_style": "terse"})
	assert.Equal(t, "terse", added["communication_style"])

	// 旧键保留
	kept := MergeProfile(map[string]any{"notes": []any{"old"}, "reliability": "low"},
		map[string]any{"communication_style": "terse"})
	assert.Equal(t, []any{"old"}, kept["notes"])
	assert.Equal(t, "low", kept["reliability"])

	// 默认 cap=5
	longOld := map[string]any{"items": []any{"1", "2", "3", "4"}}
	longNew := map[string]any{"items": []any{"5", "6", "7"}}
	capped := MergeProfile(longOld, longNew)
	assert.Equal(t, []any{"1", "2", "3", "4", "5"}, capped["items"])

	// 旧值非 list 直接覆盖
	overwritten := MergeProfile(map[string]any{"x": "scalar"}, map[string]any{"x": []any{"a"}})
	assert.Equal(t, []any{"a"}, overwritten["x"])

	// 旧 list 新标量直接覆盖
	overwritten2 := MergeProfile(map[string]any{"x": []any{"a"}}, map[string]any{"x": "scalar"})
	assert.Equal(t, "scalar", overwritten2["x"])

	// []string 类型保持
	strMerged := MergeProfile(
		map[string]any{"tags": []string{"a", "b"}},
		map[string]any{"tags": []string{"b", "c"}},
	)
	assert.Equal(t, []string{"a", "b", "c"}, strMerged["tags"])

	// 混合类型返回 []any
	mixed := MergeProfile(
		map[string]any{"tags": []string{"a"}},
		map[string]any{"tags": []any{"b"}},
	)
	assert.Equal(t, []any{"a", "b"}, mixed["tags"])

	// nil 输入
	assert.Empty(t, MergeProfile(nil, nil))
}
