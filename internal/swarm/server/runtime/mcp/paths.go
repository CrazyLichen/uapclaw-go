package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// logComponent 本包日志组件（规则 3：config 例外外一律组件级）。
const logComponent = logger.ComponentAgentServer

// LoadJson 读 JSON 文件为 dict，读取/解析失败返回 nil。
// 调用方把缺失/畸形文件当"无数据"处理而非硬失败（如无 mcp.json 的 MCP）。
// Python: load_json（paths.py:16-28）——错误以 debug 级记录。
func LoadJson(path string) map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil {
		logger.Debug(logComponent).Err(err).Str("path", path).
			Msg("[mcp.paths] failed to read")
		return nil
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		logger.Debug(logComponent).Err(err).Str("path", path).
			Msg("[mcp.paths] failed to read")
		return nil
	}
	return data
}

// HasSkillFile 判断目录是否持有一个技能条目（SKILL.md）。
// Python: has_skill_file（paths.py:31-33）。
func HasSkillFile(directory string) bool {
	info, err := os.Stat(filepath.Join(directory, "SKILL.md"))
	return err == nil && !info.IsDir()
}
