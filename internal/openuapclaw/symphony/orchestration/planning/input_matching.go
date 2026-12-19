package planning

// input_matching.go 输入产出匹配助手（一比一对齐 input_matching.py）。

// MissingInputs 计算技能当前缺失的 required 输入（对齐 input_matching.py:8
// missing_inputs；available 为可用产物 (name,type) 集）。
func MissingInputs(skill map[string]any, available map[[2]string]bool) []map[string]any {
	missing := make([]map[string]any, 0)
	inputs, _ := skill["inputs"].([]any)
	for _, item := range inputs {
		input, ok := item.(map[string]any)
		if !ok {
			continue
		}
		// required 默认 True（Python item.get("required", True)）；非 required 跳过
		if !pyBool(input["required"], true) {
			continue
		}
		name := pyString(input["name"])
		type_ := pyString(orDefault(input["type"], "unknown"))
		expected := [2]string{name, type_}
		if !ArtifactMatches(expected, available) {
			missing = append(missing, map[string]any{"name": name, "type": type_})
		}
	}
	return missing
}

// ArtifactMatches 判定期望产物是否可用（对齐 input_matching.py:23）：
// 精确 (name,type) 命中，或同名且任一侧为 unknown。
func ArtifactMatches(expected [2]string, available map[[2]string]bool) bool {
	if available[expected] {
		return true
	}
	for candidate, ok := range available {
		if !ok || candidate[0] != expected[0] {
			continue
		}
		if candidate[1] == "unknown" || expected[1] == "unknown" {
			return true
		}
	}
	return false
}

// OutputKeys 提取技能产出 (name,type) 集（对齐 input_matching.py:36 output_keys；
// 空名剔除，缺 type 默认 unknown）。
func OutputKeys(skill map[string]any) map[[2]string]bool {
	out := make(map[[2]string]bool)
	outputs, _ := skill["outputs"].([]any)
	for _, item := range outputs {
		output, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := pyString(output["name"])
		if name == "" {
			continue
		}
		out[[2]string{name, pyString(orDefault(output["type"], "unknown"))}] = true
	}
	return out
}
