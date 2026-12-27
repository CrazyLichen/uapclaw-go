package ttse

import (
	"context"
	"regexp"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 结构体 ────────────────────────────

// CapabilityInfo 能力条目（技能或工具的名称与描述）。
// Python: capabilities.py _name_desc 返回 (name, desc)
type CapabilityInfo struct {
	// Name 能力名称
	Name string
	// Description 描述（展示时截断 130 字符）
	Description string
}

// CapabilitySource agent 能力枚举窄接口（Go 不具鸭子类型，D-24.5a-1）。
// 由 24.5b adapter 包装真实 BaseAgent + SkillManager；为空/枚举失败时退化 BASIC_TOOLS。
type CapabilitySource interface {
	// ToolInfos 返回当前注册工具列表（对应 AbilityManager.list_tool_info）。
	ToolInfos(ctx context.Context) ([]CapabilityInfo, error)
	// Skills 返回当前技能列表（对应 SkillManager.get_all）。
	Skills(ctx context.Context) ([]CapabilityInfo, error)
}

// ──────────────────────────── 全局变量 ────────────────────────────

// capNameRe 提取反引号包裹的能力名称。
// Python: capabilities.py _CAP_NAME_RE
var capNameRe = regexp.MustCompile("`([^`]+)`")

// BasicTools agent 无法内省时的兜底工具列表（镜像 jiuwen 内置编码工具）。
// Python: capabilities.py BASIC_TOOLS
var BasicTools = []CapabilityInfo{
	{Name: "bash", Description: "run shell commands in the workspace"},
	{Name: "read_file", Description: "read a file's contents"},
	{Name: "write_file", Description: "write or overwrite a file"},
	{Name: "edit_file", Description: "targeted string replacement inside a file"},
	{Name: "grep", Description: "search file contents"},
	{Name: "python_exec", Description: "run python for computation, parsing, or data processing"},
	{Name: "web_search", Description: "search the web and read results"},
}

// ──────────────────────────── 导出函数 ────────────────────────────

// RenderCapabilities 渲染 Available Capabilities 区块（喂给诱导 prompt）。
// 兼容 nil agent/空能力：任一路枚举失败仅告警；两路皆空退化 BASIC_TOOLS。
// Python: capabilities.py:102-118 render_capabilities
func RenderCapabilities(ctx context.Context, source CapabilitySource) string {
	skills, tools := enumerateCapabilities(ctx, source)
	return renderCapabilitiesLines(skills, tools)
}

// ListCapabilityNames 返回实时技能/工具名集合。
// Python: capabilities.py:121-124 list_capability_names
func ListCapabilityNames(ctx context.Context, source CapabilitySource) map[string]bool {
	skills, tools := enumerateCapabilities(ctx, source)
	names := make(map[string]bool, len(skills)+len(tools))
	for _, item := range skills {
		if item.Name != "" {
			names[item.Name] = true
		}
	}
	for _, item := range tools {
		if item.Name != "" {
			names[item.Name] = true
		}
	}
	return names
}

// ParseCapabilityNamesFromText 从渲染后的能力文本中提取反引号名称。
// 空文本/无反引号名称回落 BASIC_TOOLS 名称集合。
// Python: capabilities.py:127-142 parse_capability_names_from_text
func ParseCapabilityNamesFromText(capabilities string) map[string]bool {
	if capabilities == "" {
		logger.Warn(logComponent).
			Int("count", len(BasicTools)).
			Str("reason", "empty text").
			Msg("[TTSERail] capability parse fallback to BASIC_TOOLS")
		return basicToolNameSet()
	}
	found := capNameRe.FindAllStringSubmatch(capabilities, -1)
	if len(found) == 0 {
		logger.Warn(logComponent).
			Int("count", len(BasicTools)).
			Str("reason", "no backtick names").
			Msg("[TTSERail] capability parse fallback to BASIC_TOOLS")
		return basicToolNameSet()
	}
	names := make(map[string]bool, len(found))
	for _, match := range found {
		if len(match) > 1 && match[1] != "" {
			names[match[1]] = true
		}
	}
	return names
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// enumerateCapabilities 枚举技能与工具；两路皆空时退化 BASIC_TOOLS。
// Python: capabilities.py:82-99 _enumerate_capabilities
func enumerateCapabilities(ctx context.Context, source CapabilitySource) ([]CapabilityInfo, []CapabilityInfo) {
	var skills, tools []CapabilityInfo
	if source != nil {
		if items, err := source.Skills(ctx); err != nil {
			logger.Warn(logComponent).
				Err(err).
				Msg("[TTSERail] capability enumerate skills failed")
		} else {
			for _, item := range items {
				name := strings.TrimSpace(item.Name)
				if name == "" {
					continue
				}
				skills = append(skills, CapabilityInfo{Name: name, Description: truncateRunes(item.Description, 130)})
			}
		}
		if items, err := source.ToolInfos(ctx); err != nil {
			logger.Warn(logComponent).
				Err(err).
				Msg("[TTSERail] capability enumerate tools failed")
		} else {
			for _, item := range items {
				name := strings.TrimSpace(item.Name)
				if name == "" {
					continue
				}
				tools = append(tools, CapabilityInfo{Name: name, Description: truncateRunes(item.Description, 130)})
			}
		}
	}
	if len(skills) == 0 && len(tools) == 0 {
		reason := "agent is None"
		if source != nil {
			reason = "agent exposed no tools/skills"
		}
		logger.Warn(logComponent).
			Int("count", len(BasicTools)).
			Str("reason", reason).
			Msg("[TTSERail] capability fallback to BASIC_TOOLS")
		tools = append([]CapabilityInfo(nil), BasicTools...)
	}
	return skills, tools
}

// renderCapabilitiesLines 按 Python lines 构造格式渲染能力文本。
func renderCapabilitiesLines(skills, tools []CapabilityInfo) string {
	lines := []string{"BUILT-IN SKILLS (load a skill's SKILL.md with the read tool when its description matches your task):"}
	for _, item := range skills {
		lines = append(lines, "- skill `"+item.Name+"`: "+item.Description)
	}
	lines = append(lines, "")
	lines = append(lines, "BASIC TOOLS (always available, no loading needed):")
	for _, item := range tools {
		lines = append(lines, "- tool `"+item.Name+"`: "+item.Description)
	}
	return strings.Join(lines, "\n")
}

// basicToolNameSet BASIC_TOOLS 名称集合。
func basicToolNameSet() map[string]bool {
	names := make(map[string]bool, len(BasicTools))
	for _, item := range BasicTools {
		names[item.Name] = true
	}
	return names
}
