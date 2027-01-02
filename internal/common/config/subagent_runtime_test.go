package config

import "testing"

// TestIsSubagentRuntimeEnabled 测试 react.subagent_runtime.enabled 配置解析。
// Python: is_subagent_runtime_enabled (config.py:425-431)
func TestIsSubagentRuntimeEnabled(t *testing.T) {
	tests := []struct {
		name string
		cfg  map[string]any
		want bool
	}{
		{name: "nil配置", cfg: nil, want: false},
		{name: "空配置", cfg: map[string]any{}, want: false},
		{name: "react非dict", cfg: map[string]any{"react": "invalid"}, want: false},
		{name: "缺少subagent_runtime", cfg: map[string]any{"react": map[string]any{}}, want: false},
		{name: "subagent_runtime非dict", cfg: map[string]any{
			"react": map[string]any{"subagent_runtime": true},
		}, want: false},
		{name: "缺少enabled", cfg: map[string]any{
			"react": map[string]any{"subagent_runtime": map[string]any{}},
		}, want: false},
		{name: "enabled=false", cfg: map[string]any{
			"react": map[string]any{"subagent_runtime": map[string]any{"enabled": false}},
		}, want: false},
		{name: "enabled=true", cfg: map[string]any{
			"react": map[string]any{"subagent_runtime": map[string]any{"enabled": true}},
		}, want: true},
		{name: "enabled=0", cfg: map[string]any{
			"react": map[string]any{"subagent_runtime": map[string]any{"enabled": 0}},
		}, want: false},
		{name: "enabled=1", cfg: map[string]any{
			"react": map[string]any{"subagent_runtime": map[string]any{"enabled": 1}},
		}, want: true},
		{name: "enabled=空字符串", cfg: map[string]any{
			"react": map[string]any{"subagent_runtime": map[string]any{"enabled": ""}},
		}, want: false},
		{name: "enabled=非空字符串", cfg: map[string]any{
			"react": map[string]any{"subagent_runtime": map[string]any{"enabled": "yes"}},
		}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsSubagentRuntimeEnabled(tt.cfg); got != tt.want {
				t.Errorf("IsSubagentRuntimeEnabled() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestIsTruthyValue 测试 Python bool() 语义转换辅助函数。
func TestIsTruthyValue(t *testing.T) {
	cases := []struct {
		name  string
		value any
		want  bool
	}{
		{name: "nil", value: nil, want: false},
		{name: "true", value: true, want: true},
		{name: "false", value: false, want: false},
		{name: "int零", value: 0, want: false},
		{name: "int非零", value: 3, want: true},
		{name: "int64零", value: int64(0), want: false},
		{name: "float零", value: float64(0), want: false},
		{name: "float非零", value: 1.5, want: true},
		{name: "空字符串", value: "", want: false},
		{name: "非空字符串", value: "x", want: true},
		{name: "空切片", value: []any{}, want: false},
		{name: "非空切片", value: []any{1}, want: true},
		{name: "空map", value: map[string]any{}, want: false},
		{name: "非空map", value: map[string]any{"k": 1}, want: true},
		{name: "其他类型", value: struct{}{}, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isTruthyValue(tc.value); got != tc.want {
				t.Errorf("isTruthyValue(%v) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}
