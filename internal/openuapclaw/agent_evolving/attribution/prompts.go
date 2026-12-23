package attribution

import (
	"embed"
	"strings"
)

// promptFS 内嵌双语 prompt 资源（D-22.10-4：Python 按路径读 → //go:embed）。
//
//go:embed prompts/*.md
var promptFS embed.FS

// promptCache prompt 文件缓存（agent.py:347 _prompt_cache）。
var promptCache = map[string]string{}

// LoadPromptFile 读取并缓存 prompt 文件（agent.py:350 _load_prompt）。
func LoadPromptFile(filename string) (string, error) {
	if cached, ok := promptCache[filename]; ok {
		return cached, nil
	}
	data, err := promptFS.ReadFile("prompts/" + filename)
	if err != nil {
		return "", err
	}
	promptCache[filename] = string(data)
	return string(data), nil
}

// normalizeLanguage 语言归一（agent.py:344）。
func normalizeLanguage(language string) string {
	if strings.ToLower(strings.TrimSpace(language)) == "en" {
		return "en"
	}
	return "zh"
}
