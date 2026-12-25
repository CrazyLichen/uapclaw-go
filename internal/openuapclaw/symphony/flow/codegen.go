// Package flow 的 codegen 文件：skill pack（JGF）→ SwarmFlow 代码生成。
//
// 对齐 Python：openjiuwen/symphony/flow/codegen.py（133 行，一比一）。
// 偏差 D-16.8a-6：validate_generated_script 的 ast.parse 语法校验在 Go 侧
// 不可复刻——语法错误分支退化为不检测；导入与调用白名单以行级扫描等价实现。
package flow

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
)

// ──────────────────────────── 常量 ────────────────────────────

// metaNamePattern meta.name 允许形态（对齐 codegen.py:11）。
var metaNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// nonMetaNameChars 非法字符归一模式（对齐 codegen.py:21 re.sub）。
var nonMetaNameChars = regexp.MustCompile(`[^a-z0-9-]+`)

// allowedOperators 算子白名单（对齐 codegen.py:13）。
var allowedOperators = map[string]struct{}{"agent": {}}

// agentModule 算子模块（对齐 codegen.py:14）。
const agentModule = "swarmflow"

// ──────────────────────────── 导出函数 ────────────────────────────

// NormalizeMetaName 把任意名称规整为 meta.name 允许的 [a-z0-9][a-z0-9-]{0,63}（对齐 codegen.py:17）。
func NormalizeMetaName(raw string, fallback string) string {
	text := strings.ToLower(pyStrip(stringOrEmpty(raw)))
	text = strings.Trim(nonMetaNameChars.ReplaceAllString(text, "-"), "-")
	if text == "" {
		text = fallback
	}
	first := text[0]
	// 对齐 Python: not text[0].isdigit() and not ("a" <= text[0] <= "z") → fallback 前缀
	if !((first >= 'a' && first <= 'z') || (first >= '0' && first <= '9')) {
		text = fallback + "-" + text
	}
	if len(text) > 64 {
		text = text[:64]
	}
	return text
}

// SwarmflowIdentifier meta.name 派生：recipe 前缀 + 组合内容指纹（对齐 codegen.py:29）。
func SwarmflowIdentifier(skillPack map[string]any, recipeID string) string {
	fallback := strings.TrimPrefix(recipeID, "recipe_")
	if fallback == "" {
		fallback = "combo"
	}
	hash := ContentHash(skillPack)
	return NormalizeMetaName("combo-"+strings.TrimPrefix(hash, "sha256:")[:12], fallback)
}

// GenerateSwarmflowScript 把 skill pack 机械翻译为 SwarmFlow Python 脚本
// （对齐 codegen.py:48；仅允许白名单算子 from swarmflow import agent；
// 分支边在 v1 中按拓扑序线性化，多前驱用字符串拼接传递）。
func GenerateSwarmflowScript(
	skillPack map[string]any,
	recipeID string,
	name string,
	taskDescription string,
	memberDescriptions map[string]string,
) string {
	order := TopologicalOrder(skillPack)
	descriptions := memberDescriptions
	upstream := map[string][]string{}
	rawEdges, _ := skillPack["edges"].([]any)
	for _, rawEdge := range rawEdges {
		edge, ok := rawEdge.(map[string]any)
		if !ok {
			continue
		}
		source := stringOrEmpty(edge["source"])
		target := stringOrEmpty(edge["target"])
		sourceIn, targetIn := false, false
		for _, id := range order {
			if id == source {
				sourceIn = true
			}
			if id == target {
				targetIn = true
			}
		}
		if sourceIn && targetIn {
			upstream[target] = append(upstream[target], source)
		}
	}

	var metaName string
	if name != "" {
		metaName = NormalizeMetaName(name, "skill-pack")
	} else {
		metaName = SwarmflowIdentifier(skillPack, recipeID)
	}
	phases := make([]string, 0, len(order))
	for index := 1; index <= len(order); index++ {
		phases = append(phases, "step_"+itoa(index))
	}
	lines := []string{}
	lines = append(lines, `"""SwarmFlow script generated from recipe `+recipeID+`."""`)
	lines = append(lines, "")
	lines = append(lines, "from "+agentModule+" import agent")
	lines = append(lines, "")
	metaDict := map[string]any{"name": metaName, "phases": toAnySlice(phases)}
	lines = append(lines, "META = "+pythonsem.PyRepr(metaDict))
	lines = append(lines, "")
	if taskDescription != "" {
		lines = append(lines, "TASK = "+pythonsem.PyRepr(taskDescription))
		lines = append(lines, "")
	}
	lines = append(lines, "async def run(args):")
	if len(order) == 0 {
		lines = append(lines, "    return None")
		lines = append(lines, "")
		return strings.Join(lines, "\n")
	}
	lines = append(lines, `    """按 skill pack 拓扑序执行能力组合。"""`)
	for index, capabilityID := range order {
		// 对齐 dict.get(capability_id, "协作成员能力")：键缺失才用缺省，空串值保留
		memberDescription := "协作成员能力"
		if descriptions != nil {
			if desc, exists := descriptions[capabilityID]; exists {
				memberDescription = desc
			}
		}
		prompt := stepPrompt(capabilityID, memberDescription, upstream[capabilityID])
		labelRepr := pythonsem.PyRepr(capabilityID)
		lines = append(lines, "    step_"+itoa(index+1)+" = await agent("+
			pythonsem.PyRepr(prompt)+", label="+labelRepr+", phase='step_"+itoa(index+1)+"')")
	}
	lines = append(lines, "    return step_"+itoa(len(order)))
	lines = append(lines, "")
	return strings.Join(lines, "\n")
}

// ValidateMetaName meta.name 形态校验（对齐 codegen.py:105）。
func ValidateMetaName(name string) bool {
	return metaNamePattern.MatchString(stringOrEmpty(name))
}

// ValidateGeneratedScript 静态校验生成脚本：导入与调用白名单（对齐 codegen.py:109；
// 偏差 D-16.8a-6：ast.parse 语法校验退化——语法错误分支不检测）。
func ValidateGeneratedScript(source string) []string {
	problems := []string{}
	lines := strings.Split(source, "\n")
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "from ") {
			// from <module> import <names>
			rest := strings.TrimPrefix(trimmed, "from ")
			parts := strings.SplitN(rest, " import ", 2)
			if len(parts) != 2 {
				problems = append(problems, "script has syntax error: malformed import")
				continue
			}
			module := strings.TrimSpace(parts[0])
			if module != agentModule {
				problems = append(problems, "disallowed import from: "+module)
			}
			for _, alias := range strings.Split(strings.TrimSpace(parts[1]), ",") {
				aliasName := strings.TrimSpace(alias)
				if _, allowed := allowedOperators[aliasName]; !allowed {
					problems = append(problems, "disallowed operator import: "+aliasName)
				}
			}
		} else if strings.HasPrefix(trimmed, "import ") {
			problems = append(problems, "plain import statements are not allowed")
		}
	}
	// 调用白名单：形如 identifier( 的裸名调用（排除 await/属性调用）
	callRe := regexp.MustCompile(`(^|[^.\w])([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "async def ") || strings.HasPrefix(trimmed, "def ") ||
			strings.HasPrefix(trimmed, "TASK = ") || strings.HasPrefix(trimmed, "META = ") ||
			strings.HasPrefix(trimmed, "\"\"\"") || trimmed == "" {
			continue
		}
		matches := callRe.FindStringSubmatch(trimmed)
		if matches == nil {
			continue
		}
		callee := matches[2]
		if callee == "await" {
			continue
		}
		if _, allowed := allowedOperators[callee]; !allowed {
			problems = append(problems, "disallowed call: "+callee)
		}
	}
	return problems
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// stepPrompt 步骤提示词组装（对齐 codegen.py:38）。
func stepPrompt(capabilityID string, memberDescription string, inputRefs []string) string {
	upstream := "。输入来自任务参数"
	if len(inputRefs) > 0 {
		upstream = "。上一步产出：" + strings.Join(inputRefs, " + ")
	}
	return "使用能力 " + capabilityID + "（" + memberDescription + "）完成本阶段任务" + upstream + "。"
}

// itoa int→十进制字符串。
func itoa(value int) string {
	return strconv.Itoa(value)
}
