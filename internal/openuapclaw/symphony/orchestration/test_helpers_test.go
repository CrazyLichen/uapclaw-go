package orchestration

// writeTempGraph 写一个最小合法工件 payload（测试共用；与 artifacts 子包测试同款）。
func minimalGraphPayload(version string) map[string]any {
	return map[string]any{
		"schema_version":        "1.0",
		"version":               version,
		"generated_at":          "2026-12-12T00:00:00Z",
		"capabilities":          []any{map[string]any{"capability_id": "s1", "capability_type": "skill", "name": "skill_one"}},
		"nodes":                 []any{map[string]any{"id": "skill:s1", "type": "skill"}},
		"edges":                 []any{},
		"lookup":                map[string]any{"by_output": map[string]any{"out1": []any{"skill:s1"}}, "by_text_term": map[string]any{"foo": []any{"skill:s1", "skill:s2"}}},
		"config":                map[string]any{"thresholds": map[string]any{}},
		"source_snapshot":       map[string]any{"snapshot_id": "snap1"},
		"capability_hashes":     map[string]any{"skill:s1": "h1"},
		"graph_identity_hashes": map[string]any{"skill:s1": "g1"},
		"build_protocol_hash":   "p1",
	}
}
