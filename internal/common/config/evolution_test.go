package config

import "testing"

func TestMetisEvolutionConfig_默认值与解析(t *testing.T) {
	def := MetisEvolutionConfig(nil)
	if def.Enabled || def.PersistDir != "./memories/metis" || def.Threshold != 3 ||
		!def.InjectMemories || !def.AutoEvolve || def.UserID != "default" || !def.AsyncEvolution {
		t.Fatalf("默认值不符: %+v", def)
	}
	cfg := map[string]any{"react": map[string]any{"evolution": map[string]any{"metis": map[string]any{
		"enabled": true, "persist_dir": "/tmp/metis", "threshold": 5,
		"inject_memories": false, "auto_evolve": false, "user_id": "u9", "async_evolution": false,
	}}}}
	got := MetisEvolutionConfig(cfg)
	if !got.Enabled || got.PersistDir != "/tmp/metis" || got.Threshold != 5 ||
		got.InjectMemories || got.AutoEvolve || got.UserID != "u9" || got.AsyncEvolution {
		t.Fatalf("解析不符: %+v", got)
	}
	if !MetisEvolutionEnabled(cfg) {
		t.Fatal("enabled 应为 true")
	}
	if MetisEvolutionEnabled(nil) {
		t.Fatal("缺省应为 false")
	}
}
