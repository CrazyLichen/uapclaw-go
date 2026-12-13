package prompts

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"gopkg.in/yaml.v3"
)

// ──────────────────────────── 常量 ────────────────────────────

// 规范文件名常量——消费方引用这些常量而非硬编码（对齐 INDEXING_YAML 等）。
const (
	// IndexingYAML 建树提示词文件名
	IndexingYAML = "indexing.yaml"
	// RetrievalDisclosureYAML 检索披露文件名
	RetrievalDisclosureYAML = "retrieval_disclosure.yaml"
	// AgenticRetrievalYAML Agentic 检索文件名
	AgenticRetrievalYAML = "agentic_retrieval.yaml"
)

const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 全局变量 ────────────────────────────

//go:embed indexing.yaml retrieval_disclosure.yaml agentic_retrieval.yaml
var builtinPromptFS embed.FS

// yamlCache 装载缓存（对齐 lru_cache(maxsize=8) 命中语义；容量差异登记偏差）
var (
	yamlCacheMu sync.RWMutex
	yamlCache   = map[string]map[string]any{}
)

// formatPlaceholderRE 匹配 {variable_name} 格式占位符
var formatPlaceholderRE = regexp.MustCompile(`\{([a-zA-Z_][a-zA-Z0-9_]*)\}`)

// sentinelFmt 占位哨兵模板
const sentinelFmt = "__PROMPT_PH_%d__"

// ──────────────────────────── 导出函数 ────────────────────────────

// PromptOverrideDir 读取 SYMPHONY_PROMPT_DIR 覆盖目录（strip 后判空）。
// 对齐 _prompt_override_dir。
func PromptOverrideDir() string {
	return strings.TrimSpace(os.Getenv("SYMPHONY_PROMPT_DIR"))
}

// GetPromptDir 返回提示词目录：env 覆盖目录优先，否则内置资源（对齐 get_prompt_dir）。
func GetPromptDir() string {
	if env := PromptOverrideDir(); env != "" {
		return env
	}
	return "<builtin>"
}

// LoadPromptYaml 装载并缓存 yaml 文件，两级查找：覆盖目录 → 内置资源。
// 对齐 load_prompt_yaml（文件名校验/查找记录/非 dict 拒绝/未找到报错）。
func LoadPromptYaml(filename string) (map[string]any, error) {
	if filename == "" || filepath.Base(filename) != filename {
		return nil, fmt.Errorf("invalid prompt filename: %q", filename)
	}
	yamlCacheMu.RLock()
	cached, ok := yamlCache[filename]
	yamlCacheMu.RUnlock()
	if ok {
		return cached, nil
	}

	var searched []string
	envDir := PromptOverrideDir()
	if envDir != "" {
		path := filepath.Join(envDir, filename)
		searched = append(searched, path)
		logger.Info(logComponent).Str("path", path).Msg("loading prompt file")
		if raw, err := os.ReadFile(path); err == nil {
			logger.Info(logComponent).Str("path", path).Msg("prompt file loaded")
			data, err := unmarshalPromptYaml(raw, path)
			if err != nil {
				return nil, err
			}
			cacheYaml(filename, data)
			return data, nil
		}
	}

	searched = append(searched, "<builtin>:"+filename)
	logger.Info(logComponent).Str("resource", filename).Msg("loading built-in prompt resource")
	raw, err := builtinPromptFS.ReadFile(filename)
	if err != nil {
		return nil, fmt.Errorf("prompt file %q not found in: %s", filename, strings.Join(searched, ", "))
	}
	data, err := unmarshalPromptYaml(raw, "<builtin>:"+filename)
	if err != nil {
		return nil, err
	}
	cacheYaml(filename, data)
	return data, nil
}

// GetPrompt 按 key 链导航 yaml 取单个提示词字符串，返回可直接填充占位符的
// 模板（字面花括号已加倍、{variable} 占位保留）。对齐 get_prompt。
func GetPrompt(filename string, keys ...string) (string, error) {
	data, err := LoadPromptYaml(filename)
	if err != nil {
		return "", err
	}
	node := any(data)
	for _, key := range keys {
		m, ok := node.(map[string]any)
		if !ok {
			return "", fmt.Errorf("missing key %q in %s", key, filename)
		}
		next, ok := m[key]
		if !ok {
			return "", fmt.Errorf("missing key %q in %s", key, filename)
		}
		node = next
	}
	result := strings.TrimRight(fmt.Sprintf("%v", node), "\n")
	if result == "" {
		return "", fmt.Errorf("empty prompt at %s in %s", strings.Join(keys, "."), filename)
	}
	return prepareFormatTemplate(result)
}

// ClearCache 清空 yaml 装载缓存（对齐 clear_cache，测试/热重载用）。
func ClearCache() {
	yamlCacheMu.Lock()
	yamlCache = map[string]map[string]any{}
	yamlCacheMu.Unlock()
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// unmarshalPromptYaml 解析并校验顶层必须是 dict（对齐 isinstance(raw, dict) 分支）。
func unmarshalPromptYaml(raw []byte, source string) (map[string]any, error) {
	var data map[string]any
	if err := yaml.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("invalid prompt yaml: %s: %w", source, err)
	}
	if data == nil {
		return nil, fmt.Errorf("invalid prompt yaml: %s", source)
	}
	return data, nil
}

// cacheYaml 写缓存。
func cacheYaml(filename string, data map[string]any) {
	yamlCacheMu.Lock()
	yamlCache[filename] = data
	yamlCacheMu.Unlock()
}

// prepareFormatTemplate 把 yaml 原文转成 str.format 模板：{variable} 占位保留、
// 其余字面花括号加倍。对齐 _prepare_format_template 三步流程。
func prepareFormatTemplate(raw string) (string, error) {
	// 1. 临时替换格式占位符为哨兵标记。
	var placeholders []string
	interim := formatPlaceholderRE.ReplaceAllStringFunc(raw, func(m string) string {
		placeholders = append(placeholders, m)
		return fmt.Sprintf(sentinelFmt, len(placeholders)-1)
	})

	// 2. 其余花括号加倍（输出中的字面花括号）。
	interim = strings.ReplaceAll(interim, "{", "{{")
	interim = strings.ReplaceAll(interim, "}", "}}")

	// 3. 还原格式占位符。
	for i, ph := range placeholders {
		interim = strings.ReplaceAll(interim, fmt.Sprintf(sentinelFmt, i), ph)
	}
	return interim, nil
}
