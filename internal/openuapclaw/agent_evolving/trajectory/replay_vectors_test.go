package trajectory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// loadVector 读取一个向量文件并解析。
func loadVector(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "v2", name))
	require.NoError(t, err)
	var vector map[string]any
	require.NoError(t, json.Unmarshal(raw, &vector))
	return vector
}

// vectorSpans 把向量的 records（span 列表）转成 IterTrajectoryEvents 直吃的形态。
// 向量采数来自 Python（openjiuwen.trajectory.* 键前缀）；Go 侧 22.3 批品牌改名
// 为 uapclaw.trajectory.*，键前缀差异属既定品牌偏差，此处归一后再回放——
// 对拍目标是回放语义，不是键前缀。
func vectorSpans(t *testing.T, vector map[string]any) []map[string]any {
	t.Helper()
	list, ok := vector["records"].([]any)
	require.True(t, ok, "records 必须是 span 列表")
	spans := make([]map[string]any, 0, len(list))
	for _, item := range list {
		obj, ok := item.(map[string]any)
		require.True(t, ok)
		normalizeBrandKeys(obj)
		spans = append(spans, obj)
	}
	return spans
}

// normalizeBrandKeys 递归把 openjiuwen. 前缀改写为 uapclaw.。OTLP 属性键以
// 字典值承载（{"key": "openjiuwen.x", "value": ...}），同时兼容裸 map 键形态。
func normalizeBrandKeys(node any) {
	switch typed := node.(type) {
	case map[string]any:
		// 属性字典形态：key 字段是字符串值
		if rawKey, hasKey := typed["key"].(string); hasKey && brandPrefixed(rawKey) {
			typed["key"] = brandRenamed(rawKey)
		}
		for key, value := range typed {
			if brandPrefixed(key) {
				delete(typed, key)
				typed[brandRenamed(key)] = value
			}
			normalizeBrandKeys(value)
		}
	case []any:
		for _, item := range typed {
			normalizeBrandKeys(item)
		}
	}
}

func brandPrefixed(key string) bool {
	return len(key) > len("openjiuwen.") && key[:len("openjiuwen.")] == "openjiuwen."
}

func brandRenamed(key string) string {
	return "uapclaw." + key[len("openjiuwen."):]
}

// windowMessageIDs 抽一个窗口消息列表的 message_id 序列。
func windowMessageIDs(t *testing.T, window []map[string]any) []string {
	t.Helper()
	ids := make([]string, 0, len(window))
	for _, msg := range window {
		ids = append(ids, msg["message_id"].(string))
	}
	return ids
}

// TestReplayVectors_九向量对拍 逐向量断言 windows/by_inference/issue_codes 与
// 期望一致。向量源：openjiuwen fixtures/v2（testdata/v2/README.md 同步义务）。
func TestReplayVectors_九向量对拍(t *testing.T) {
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
			replay := ReplayWindows(vectorSpans(t, vector))
			expected, ok := vector["expected"].(map[string]any)
			require.True(t, ok)

			// windows：per subject → per window → message id 序列
			expectedWindows, ok := expected["windows"].(map[string]any)
			require.True(t, ok)
			for subjectID, expWins := range expectedWindows {
				gotWins := replay.Windows[subjectID]
				require.NotNil(t, gotWins, "subject %s 缺失", subjectID)
				expWinMap, ok := expWins.(map[string]any)
				require.True(t, ok)
				for winID, expMsgs := range expWinMap {
					got := gotWins[winID]
					require.NotNil(t, got, "subject %s window %s 缺失", subjectID, winID)
					expIDs := make([]string, 0, len(expMsgs.([]any)))
					for _, id := range expMsgs.([]any) {
						expIDs = append(expIDs, id.(string))
					}
					require.Equal(t, expIDs, windowMessageIDs(t, got),
						"subject %s window %s 消息序列漂移", subjectID, winID)
				}
			}

			// by_inference：inference spanID → message id 序列
			expectedByInference, ok := expected["by_inference"].(map[string]any)
			require.True(t, ok)
			for spanID, expMsgs := range expectedByInference {
				got := WindowForInference(replay, map[string]any{"spanId": spanID})
				require.NotNil(t, got, "inference %s 无窗口", spanID)
				expIDs := make([]string, 0, len(expMsgs.([]any)))
				for _, id := range expMsgs.([]any) {
					expIDs = append(expIDs, id.(string))
				}
				require.Equal(t, expIDs, windowMessageIDs(t, got),
					"inference %s 读窗漂移", spanID)
			}

			// issue_codes：回放序
			var gotCodes []string
			for _, issue := range replay.Issues {
				code, _ := issue["code"].(string)
				gotCodes = append(gotCodes, code)
			}
			var expCodes []string
			for _, c := range expected["issue_codes"].([]any) {
				expCodes = append(expCodes, c.(string))
			}
			require.Equal(t, expCodes, gotCodes, "%s issue 码或顺序漂移", name)

			// window_contents（可选）：指定窗口的消息 content 序列。
			// Python: test_windows.py test_replay_matches_shared_vector 同款子断言。
			if rawContents, ok := expected["window_contents"].(map[string]any); ok {
				for winID, expContents := range rawContents {
					var winWindow []map[string]any
					for _, subjectWindows := range replay.Windows {
						if w, ok := subjectWindows[winID]; ok {
							winWindow = w
							break
						}
					}
					require.NotNil(t, winWindow, "%s 窗口 %s 缺失", name, winID)
					var gotContents []string
					for _, msg := range winWindow {
						gotContents = append(gotContents, msg["content"].(string))
					}
					var expList []string
					for _, c := range expContents.([]any) {
						expList = append(expList, c.(string))
					}
					require.Equal(t, expList, gotContents,
						"%s 窗口 %s 的消息 content 序列漂移", name, winID)
				}
			}
		})
	}
}
