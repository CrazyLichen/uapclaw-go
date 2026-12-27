package symphony

// experience.go 接线残余段（一比一对齐 jiuwenswarm runtime/symphony/
// experience.py:61-73；_build_graph_evolution_rail 不落——16.7 装配真身
// 已覆盖（D-16.7-5 形态），偏差 D-16.8a-5）。

import (
	"math"
	"strings"
)

// ParseRecipeReference 归一候选 recipe 引用（对齐 experience.py:61
// _parse_recipe_reference：保留 Host 错误原因——invalid_recipe_version/
// invalid_recipe 文案逐字）。
func ParseRecipeReference(recipeID, rawVersion any) (string, int, error) {
	id := strings.TrimSpace(pyStrOf(recipeID))
	switch v := rawVersion.(type) {
	case bool:
		return "", 0, errInvalidRecipeVersion()
	case int:
		return parseRecipeVersion(id, v)
	case float64:
		// Go encoding/json 统一把 JSON 数字解为 float64（Python 为 int/float 区分；
		// JSON 整数字面量在 Go 到达此处为整值 float64——整值接受、非整值拒绝，
		// 对应 Python int 接受 / float 拒绝；登记偏差 D-16.11-1）。
		if math.IsNaN(v) || math.IsInf(v, 0) || v != math.Trunc(v) {
			return "", 0, errInvalidRecipeVersion()
		}
		return parseRecipeVersion(id, int(v))
	case string:
		version, ok := pyIntOf(v)
		if !ok {
			return "", 0, errInvalidRecipeVersion()
		}
		return parseRecipeVersion(id, version)
	default:
		return "", 0, errInvalidRecipeVersion()
	}
}

// parseRecipeVersion 版本校验段（对齐 experience.py:66-72：version<1 或
// 空 id → invalid_recipe）。
func parseRecipeVersion(id string, version int) (string, int, error) {
	if id == "" || version < 1 {
		return "", 0, errInvalidRecipe()
	}
	return id, version, nil
}

// errInvalidRecipeVersion invalid_recipe_version 错误（experience.py:65）。
func errInvalidRecipeVersion() error {
	return errorString("invalid_recipe_version")
}

// errInvalidRecipe invalid_recipe 错误（experience.py:71）。
func errInvalidRecipe() error {
	return errorString("invalid_recipe")
}

// errorString 静态错误（本文件局部，Python ValueError 等价承载）。
type errorString string

// Error 实现 error。
func (e errorString) Error() string { return string(e) }

// pyIntOf 字符串→int（对齐 experience.py:67 int(raw_version)：
// Python int() 接受带空白/符号的十进制串；失败 ok=false）。
func pyIntOf(value string) (int, bool) {
	text := strings.TrimSpace(value)
	if text == "" {
		return 0, false
	}
	negative := false
	if text[0] == '+' || text[0] == '-' {
		negative = text[0] == '-'
		text = text[1:]
	}
	if text == "" {
		return 0, false
	}
	number := 0
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return 0, false
		}
		number = number*10 + int(text[i]-'0')
	}
	if negative {
		number = -number
	}
	return number, true
}
