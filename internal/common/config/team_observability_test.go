package config

import "testing"

// TestTeamObservabilityConfig_节读取 team_observability 节读取与兜底。
func TestTeamObservabilityConfig_节读取(t *testing.T) {
	if got := TeamObservabilityConfig(nil); len(got) != 0 {
		t.Fatalf("nil 配置应得空 map: %v", got)
	}
	if got := TeamObservabilityConfig(map[string]any{"team_observability": "bad"}); len(got) != 0 {
		t.Fatalf("非 dict 节应得空 map: %v", got)
	}
	got := TeamObservabilityConfig(map[string]any{
		"team_observability": map[string]any{"enabled": true, "exporter": "file"},
	})
	if got["exporter"] != "file" {
		t.Fatalf("节内容应透传: %v", got)
	}
}

// TestTeamObservabilityEnabled_开关判定 enabled 缺省/非 true 均关闭。
func TestTeamObservabilityEnabled_开关判定(t *testing.T) {
	if TeamObservabilityEnabled(nil) {
		t.Fatal("缺省应 false")
	}
	if TeamObservabilityEnabled(map[string]any{"team_observability": "bad"}) {
		t.Fatal("非 dict 节应 false")
	}
	if TeamObservabilityEnabled(map[string]any{"team_observability": map[string]any{}}) {
		t.Fatal("空节应 false")
	}
	if TeamObservabilityEnabled(map[string]any{
		"team_observability": map[string]any{"enabled": false},
	}) {
		t.Fatal("enabled=false 应 false")
	}
	if !TeamObservabilityEnabled(map[string]any{
		"team_observability": map[string]any{"enabled": true},
	}) {
		t.Fatal("enabled=true 应 true")
	}
}
