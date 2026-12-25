package trajectory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"
)

// schemaDoc 懒加载已发布的 v2 payload schema（与 Python 侧同源拷贝）。
var schemaDoc map[string]any

// loadPublishedSchema 读 schema JSON 并返回顶层 map。
func loadPublishedSchema(t *testing.T) map[string]any {
	t.Helper()
	if schemaDoc != nil {
		return schemaDoc
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "schemas", "trajectory_v2_payloads.schema.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &schemaDoc))
	return schemaDoc
}

// compiledKindValidators 按 event_kind 缓存编译后的校验器。
// Python: Draft202012Validator({**schema, "$ref": pointer})——顶层 $ref 与其余
// 关键字并存（2020-12 允许 $ref 兄弟键），逐 kind 生成独立校验资源。
var compiledKindValidators = map[string]*jsonschema.Schema{}

// kindValidator 取一个 event_kind 的校验器（懒编译）。
func kindValidator(t *testing.T, kind string) *jsonschema.Schema {
	t.Helper()
	if v, ok := compiledKindValidators[kind]; ok {
		return v
	}
	doc := loadPublishedSchema(t)
	if _, ok := doc["eventKinds"].(map[string]any)[kind]; !ok {
		t.Fatalf("schema eventKinds 缺 kind %q", kind)
	}
	merged := map[string]any{}
	for k, v := range doc {
		merged[k] = v
	}
	// eventKinds 的值是 $ref 字符串（"#/$defs/..."）；v6 默认按 metaschema 校验
	// 资源（string 非法），包装成 {"$ref": <string>} 对象形态——语义等价且合法。
	// Python jsonschema 默认不校验 metaschema，故原字符串形态可跑。
	if kinds, ok := merged["eventKinds"].(map[string]any); ok {
		for name, ref := range kinds {
			if s, isStr := ref.(string); isStr {
				kinds[name] = map[string]any{"$ref": s}
			}
		}
	}
	merged["$ref"] = "#/eventKinds/" + kind

	url := "http://uapclaw.local/schemas/trajectory_v2_payloads_" + kind + ".json"
	compiler := jsonschema.NewCompiler()
	encoded, err := json.Marshal(merged)
	require.NoError(t, err)
	var doc2 any
	require.NoError(t, json.Unmarshal(encoded, &doc2))
	require.NoError(t, compiler.AddResource(url, doc2))
	sch, err := compiler.Compile(url)
	require.NoErrorf(t, err, "编译 kind %q 校验器失败", kind)
	compiledKindValidators[kind] = sch
	return sch
}

// TestVectorPayloads_FollowPublishedSchema 逐向量断言 payload 对已发布 schema
// 的校验结果与 payloads_conform_to_schema 声明一致，且事件数 == records 数。
// Python 对照: test_windows.py test_vector_payloads_follow_the_published_schema
// （pytest.importorskip("jsonschema")——Go 侧经 santhosh-tekuri/jsonschema v6
// 原生支持 2020-12，无环境缺口，终审裁决引入校验器补齐）。
func TestVectorPayloads_FollowPublishedSchema(t *testing.T) {
	vectors := []string{
		"missing_base_window.json", "delta_only_rebuild.json",
		"delta_checkpoint_mismatch.json", "gap_recovered_by_complete_checkpoint.json",
		"sequence_conflict.json", "compaction_correlation_conflict.json",
		"context_moves.json", "subject_and_epoch_isolation.json",
		"model_free_compaction_output.json",
	}
	for _, name := range vectors {
		t.Run(name, func(t *testing.T) {
			vector := loadVector(t, name)
			spans := vectorSpans(t, vector)

			// 事件数 == records 数（Python 同款隐含断言：乱序 records 全部成事件）
			events := IterTrajectoryEvents(spans)
			require.Len(t, events, len(spans), "%s 事件数应等于 records 数", name)

			// 逐事件校验 payload；errors == nil 应与 payloads_conform_to_schema 一致
			conform, hasFlag := vector["payloads_conform_to_schema"].(bool)
			if !hasFlag {
				conform = true
			}
			sawErrors := false
			for _, event := range events {
				validator := kindValidator(t, event.EventKind)
				if err := validator.Validate(event.Payload); err != nil {
					sawErrors = true
				}
			}
			require.Equalf(t, conform, !sawErrors,
				"%s schema 校验结果与 payloads_conform_to_schema 声明不符", name)
		})
	}
}
