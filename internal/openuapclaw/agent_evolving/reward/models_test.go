package reward

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestConfigPath_优先级 测试 config_path（config.py:21-23）。
func TestConfigPath_优先级(t *testing.T) {
	t.Setenv("REWARD_CONFIG", "/tmp/explicit.json")
	assert.Equal(t, "/tmp/explicit.json", ConfigPath(""))
	t.Setenv("REWARD_CONFIG", "")
	t.Setenv("REWARD_HOME", "/tmp/rewardhome")
	assert.Equal(t, filepath.Join("/tmp/rewardhome", "config.json"), ConfigPath(""))
	t.Setenv("REWARD_HOME", "")
	home, _ := os.UserHomeDir()
	assert.Equal(t, filepath.Join(home, ".reward", "config.json"), ConfigPath(""))
}

// TestLoadConfig_显式路径缺失报错 测试 FileNotFoundError（config.py:31-32）。
func TestLoadConfig_显式路径缺失报错(t *testing.T) {
	t.Setenv("REWARD_CONFIG", "")
	t.Setenv("REWARD_HOME", t.TempDir())
	_, err := LoadConfig(filepath.Join(t.TempDir(), "missing.json"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "config file not found")
}

// TestLoadConfig_缺省配置需会话 测试 DEFAULT_CONFIG（config.py:14-18, 33-34）：
// 无文件无会话记录时按 Python 语义报错（session_model 无记录即抛）。
func TestLoadConfig_缺省配置需会话(t *testing.T) {
	t.Setenv("REWARD_CONFIG", "")
	t.Setenv("REWARD_HOME", t.TempDir())
	t.Setenv("JIUWENSWARM_HOME", filepath.Join(t.TempDir(), "none"))
	_, err := LoadConfig("")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no JiuwenSwarm session history")
}

// TestResolveModels_显式路由透传 测试 model_config 非 session 分支
// （models.py:86-88）。
func TestResolveModels_显式路由透传(t *testing.T) {
	route := map[string]any{"model": "glm", "base_url": "https://x", "api_key": "k"}
	config, err := ResolveModels(map[string]any{"producer": route})
	require.NoError(t, err)
	assert.Equal(t, route, config["producer"])
}

// TestExpand_环境变量填充与缺省 测试 expand（models.py:62-78）。
func TestExpand_环境变量填充与缺省(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), ".env")
	require.NoError(t, os.WriteFile(envFile, []byte("BAPIAN_KEY=from-file\n# 注释\n"), 0o644))
	t.Setenv("OS_KEY", "from-env")
	got, err := Expand("${OS_KEY}", envFile)
	require.NoError(t, err)
	assert.Equal(t, "from-env", got)
	got, err = Expand("${BAPIAN_KEY}", envFile)
	require.NoError(t, err)
	assert.Equal(t, "from-file", got)
	got, err = Expand("${MISSING:-fallback}", envFile)
	require.NoError(t, err)
	assert.Equal(t, "fallback", got)
	got, err = Expand("plain", envFile)
	require.NoError(t, err)
	assert.Equal(t, "plain", got)
	_, err = Expand("${REALLY_MISSING}", envFile)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not set")
}

// TestEnvFileValues_去引号 测试 env_file_values（models.py:50-59）。
func TestEnvFileValues_去引号(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), ".env")
	require.NoError(t, os.WriteFile(envFile, []byte("export A=\"quoted\"\nB = 'single'\n# c\n\nC=raw\n"), 0o644))
	values := EnvFileValues(envFile)
	assert.Equal(t, "quoted", values["A"])
	assert.Equal(t, "single", values["B"])
	assert.Equal(t, "raw", values["C"])
}

// TestDataURL_图片类型识别 测试 data_url（models.py:185-188）。
func TestDataURL_图片类型识别(t *testing.T) {
	assert.Contains(t, DataURL("iVBORw0KGgoXXX"), "image/png")
	assert.Contains(t, DataURL("/9j/XXX"), "image/jpeg")
	assert.Contains(t, DataURL("R0lGODXXX"), "image/gif")
	assert.Contains(t, DataURL("UklGRXXX"), "image/webp")
	assert.Contains(t, DataURL("unknownXXX"), "image/jpeg")
}

// TestItemsOf_多种回复形态 测试 items（models.py:191-201）。
func TestItemsOf_多种回复形态(t *testing.T) {
	assert.Equal(t, []any{"a"}, ItemsOf([]any{"a"}, "items"))
	assert.Equal(t, []any{float64(1)}, ItemsOf(map[string]any{"items": []any{float64(1)}}, "items", "list"))
	assert.Equal(t, []any{float64(2)}, ItemsOf(map[string]any{"list": []any{float64(2)}}, "items", "list"))
	assert.Empty(t, ItemsOf(map[string]any{}, "items"))
}

// TestIsChinese 测试 is_chinese（models.py:204-205）。
func TestIsChinese(t *testing.T) {
	assert.True(t, IsChinese("你好"))
	assert.False(t, IsChinese("hello"))
	assert.False(t, IsChinese(""))
}

// TestRequestedLanguage 测试 set_requested_language 语义（models.py:208-216）。
func TestRequestedLanguage(t *testing.T) {
	assert.Equal(t, "Chinese (简体中文)", RequestedLanguageOf("zh"))
	assert.Equal(t, "Chinese (简体中文)", RequestedLanguageOf("CN"))
	assert.Equal(t, "English", RequestedLanguageOf("en"))
	assert.Equal(t, "English", RequestedLanguageOf(""))
}

// TestIsChineseAnswer_请求语言优先 测试 is_chinese_answer（models.py:224-229）。
func TestIsChineseAnswer_请求语言优先(t *testing.T) {
	assert.True(t, IsChineseAnswer("english task", "Chinese (简体中文)"))
	assert.False(t, IsChineseAnswer("english task", "English"))
	assert.True(t, IsChineseAnswer("中文任务", ""))
	assert.False(t, IsChineseAnswer("english task", ""))
}

// TestAnswerLanguageOf 测试 set_language 语义（models.py:232-237）。
func TestAnswerLanguageOf(t *testing.T) {
	assert.Equal(t, "English", AnswerLanguageOf("english task", "English"))
	assert.Equal(t, "Chinese (简体中文)", AnswerLanguageOf("english task", "Chinese (简体中文)"))
	assert.Equal(t, "Chinese (简体中文)", AnswerLanguageOf("中文任务", ""))
	assert.Equal(t, "English", AnswerLanguageOf("english", ""))
}
