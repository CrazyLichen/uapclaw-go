package config

import "testing"

func TestAgentObservabilityConfig_节读取(t *testing.T) {
	if got := AgentObservabilityConfig(nil); len(got) != 0 {
		t.Fatalf("nil 配置应得空 map: %v", got)
	}
	if got := AgentObservabilityConfig(map[string]any{"agent_observability": "bad"}); len(got) != 0 {
		t.Fatalf("非 dict 节应得空 map: %v", got)
	}
	section := map[string]any{"enabled": true, "exporter": "file"}
	got := AgentObservabilityConfig(map[string]any{"agent_observability": section})
	if got["exporter"] != "file" {
		t.Fatalf("节内容应透传: %v", got)
	}
}

func TestAgentObservabilityEnabled_缺省关(t *testing.T) {
	if AgentObservabilityEnabled(nil) {
		t.Fatal("缺省应 false（出厂关）")
	}
	if AgentObservabilityEnabled(map[string]any{"agent_observability": map[string]any{}}) {
		t.Fatal("空节应 false")
	}
	if !AgentObservabilityEnabled(map[string]any{
		"agent_observability": map[string]any{"enabled": true},
	}) {
		t.Fatal("enabled=true 应 true")
	}
}

func TestTtseEnabled_嵌套与回落(t *testing.T) {
	if TtseEnabled(nil) {
		t.Fatal("缺省应 false（opt-in）")
	}
	reactNested := map[string]any{"react": map[string]any{
		"ttse": map[string]any{"enabled": true},
	}}
	if !TtseEnabled(reactNested) {
		t.Fatal("react.ttse.enabled=true 应 true")
	}
	顶层 := map[string]any{"ttse": map[string]any{"enabled": true}}
	if !TtseEnabled(顶层) {
		t.Fatal("顶层 ttse.enabled=true 应 true")
	}
	// react 优先于顶层
	both := map[string]any{
		"react": map[string]any{"ttse": map[string]any{"enabled": false}},
		"ttse":  map[string]any{"enabled": true},
	}
	if TtseEnabled(both) {
		t.Fatal("react.ttse 优先，false 应 false")
	}
}
