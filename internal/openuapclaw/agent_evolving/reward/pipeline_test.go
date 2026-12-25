package reward

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// fakeModelClient 按脚本应答 JSON 的模型客户端（BaseModelClient 全方法桩）。
type fakeModelClient struct {
	script []string // 每次调用依次取一个应答（JSON 文本）
	called int
}

func (f *fakeModelClient) nextReply() string {
	if f.called < len(f.script) {
		reply := f.script[f.called]
		f.called++
		return reply
	}
	f.called++
	return `{"criteria": []}`
}

func (f *fakeModelClient) Invoke(ctx context.Context, messages model_clients.MessagesParam, opts ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
	message := &llmschema.AssistantMessage{}
	message.Content = llmschema.NewTextContent(f.nextReply())
	return message, nil
}

func (f *fakeModelClient) Stream(ctx context.Context, messages model_clients.MessagesParam, opts ...model_clients.StreamOption) (<-chan *llmschema.AssistantMessageChunk, error) {
	return nil, fmt.Errorf("not implemented")
}
func (f *fakeModelClient) GenerateImage(ctx context.Context, messages []*llmschema.UserMessage, opts ...model_clients.GenerateImageOption) (*llmschema.ImageGenerationResponse, error) {
	return nil, fmt.Errorf("not implemented")
}
func (f *fakeModelClient) GenerateSpeech(ctx context.Context, messages []*llmschema.UserMessage, opts ...model_clients.GenerateSpeechOption) (*llmschema.AudioGenerationResponse, error) {
	return nil, fmt.Errorf("not implemented")
}
func (f *fakeModelClient) GenerateVideo(ctx context.Context, messages []*llmschema.UserMessage, opts ...model_clients.GenerateVideoOption) (*llmschema.VideoGenerationResponse, error) {
	return nil, fmt.Errorf("not implemented")
}
func (f *fakeModelClient) Release(ctx context.Context, opts ...model_clients.ReleaseOption) (bool, error) {
	return false, nil
}
func (f *fakeModelClient) SupportsKVCacheRelease() bool  { return false }
func (f *fakeModelClient) SupportsKVCacheAffinity() bool { return false }
func (f *fakeModelClient) BuildKVCacheAffinityInvokeKwargs(sess any, sessionID, parentSessionID string, turnNum int) map[string]any {
	return nil
}

// fakeModel 直接构造带桩客户端的 Model（绕过 CreateModelClient 的 provider 分派）。
func fakeModel(name string, script ...string) *Model {
	return &Model{Name: name, BaseURL: "http://fake", client: &fakeModelClient{script: script}}
}

// noOpRunner 零检查取证 runner（agent 不做任何检查直接停）。
type noOpRunner struct{}

func (noOpRunner) RunRound(ctx context.Context, run *EvidenceRun, seed map[string]any, turns int, already []map[string]any, stop <-chan struct{}) string {
	return ""
}

// TestWriteCriteria_整形与visual维度 测试 write_criteria + ensure_visual
// （pipeline.py:282-329）。
func TestWriteCriteria_整形与visual维度(t *testing.T) {
	producer := fakeModel("producer", `{"criteria": [
		{"id": "core", "name": "核心功能", "scope": "terminal", "claims": [
			{"text": "实现加法", "level": "floor"},
			{"text": "", "level": "floor"},
			{"text": "交互流畅", "level": "challenge"}]},
		{"id": "core", "name": "重复ID", "scope": "terminal", "claims": [{"text": "再次出现", "level": "floor"}]},
		{"id": "visual", "name": "画面", "scope": "terminal", "kind": "visual", "claims": [{"text": "美术总监会认可", "level": "floor"}]}
	]}`)
	criteria, err := WriteCriteria(context.Background(), "做一个游戏 game", nil, &RewardOptions{}, "", producer, false, false)
	require.NoError(t, err)
	require.Len(t, criteria, 3, "空文本 claim 丢弃；无 claim 的维度丢弃")
	assert.Equal(t, "core", criteria[0]["id"])
	assert.Equal(t, "core-2", criteria[1]["id"], "重复 id 加后缀")
	// visual 维度保留且标准 claim 补齐、判定者措辞替换
	visual := criteria[2]
	assert.Equal(t, "visual", visual["kind"])
	claims := anyItems(visual["claims"])
	require.Len(t, claims, 1, "art director 措辞替换为标准 claim 且不重复追加（Python 同语义）")
	assert.Equal(t, lookClaim["en"], claims[0].(map[string]any)["text"])
}

// TestEnsureVisual_任务正则强制插入 测试任务带"看得见"关键词时补标准维度
// （pipeline.py:253-255）。
func TestEnsureVisual_任务正则强制插入(t *testing.T) {
	criteria := []map[string]any{{"id": "core", "scope": "terminal", "claims": []any{
		map[string]any{"text": "实现加法", "level": "floor"}}}}
	out := EnsureVisual(criteria, "做一个绘本页面", false)
	assert.Len(t, out, 2)
	assert.Equal(t, "visual", out[1]["id"])
	// 不支持画面的 visual 维度摘掉 kind
	bogus := []map[string]any{{"id": "clarity", "scope": "terminal", "kind": "visual",
		"claims": []any{map[string]any{"text": "表述清晰", "level": "floor"}}}}
	out = EnsureVisual(bogus, "写一份周报", false)
	assert.Empty(t, out[0]["kind"], "文本任务的 visual 维度摘掉 kind")
}

// TestOverallSummary 测试 overall_summary（pipeline.py:414-435）。
func TestOverallSummary(t *testing.T) {
	results := []map[string]any{
		{"id": "core", "name": "核心", "score": 80, "summary": "交互到位"},
		{"id": "visual", "name": "画面", "score": 40, "summary": ""},
	}
	assert.Equal(t, "最强的是「核心」（80），最弱的是「画面」（40）。", OverallSummary("任务", results, true))
	assert.Equal(t, "Strongest: 核心 (80); weakest: 画面 (40).", OverallSummary("task", results, false))
	same := []map[string]any{{"id": "a", "name": "A", "score": 70}, {"id": "b", "name": "B", "score": 70}}
	assert.Equal(t, "各维度得分均为 70。", OverallSummary("任务", same, true))
	assert.Equal(t, "", OverallSummary("任务", []map[string]any{{"score": nil, "scored": false}}, true))
}

// TestTextEvidence_索引形态 测试 inputs 超长时的索引（pipeline.py:51-65）。
func TestTextEvidence_索引形态(t *testing.T) {
	long := map[string]string{"big.txt": strings.Repeat("字", InputsInline+1)}
	evidence := TextEvidence("任务", map[string]string{"a.txt": "A"}, "回复", long)
	references := evidence["references"].(string)
	assert.Contains(t, references, "inputs_index")
	small := TextEvidence("任务", nil, "", map[string]string{"s.txt": "S"})
	assert.Contains(t, small["references"], "===== s.txt =====")
}

// TestCapByCritique 测试画面 major 缺陷封顶相关 challenge（pipeline.py:102-120）。
func TestCapByCritique(t *testing.T) {
	criterion := map[string]any{"id": "visual", "claims": []any{
		map[string]any{"text": "主体清晰", "level": "floor"},
		map[string]any{"text": "画风统一", "level": "challenge"}}}
	verdict := map[string]any{
		"critique": []any{map[string]any{"issue": "主体破碎", "severity": "major", "claims": []any{float64(1)}}},
		"claims":   []any{map[string]any{"index": 0, "status": "met"}, map[string]any{"index": 1, "status": "met"}}}
	out := CapByCritique(criterion, verdict)
	claims := anyItems(out["claims"])
	assert.Equal(t, "met", claims[0].(map[string]any)["status"], "floor 不受封顶")
	assert.Equal(t, "partial", claims[1].(map[string]any)["status"])
	assert.Contains(t, claims[1].(map[string]any)["reason"], "主要问题")
}

// TestMergeFeedback 测试 merge_feedback（pipeline.py:365-376）。
func TestMergeFeedback(t *testing.T) {
	criteria := []map[string]any{{"id": "quality", "claims": []any{}}}
	out := MergeFeedback(criteria, []map[string]any{
		{"criterion": "missing", "text": "标题要有", "from": "user_note"}})
	claims := anyItems(out[0]["claims"])
	require.Len(t, claims, 1)
	claim := claims[0].(map[string]any)
	assert.Equal(t, "floor", claim["level"])
	assert.Equal(t, "feedback", claim["source"])
	// 去重
	out = MergeFeedback(out, []map[string]any{{"criterion": "quality", "text": "标题要有"}})
	assert.Len(t, anyItems(out[0]["claims"]), 1)
}

// TestLoadSaveRubric 测试保留评分标准的读写与归档（pipeline.py:379-411）。
func TestLoadSaveRubric(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rubric", "reward_rubric.json")
	_, ok, err := LoadRubric(path)
	require.NoError(t, err)
	assert.False(t, ok)
	require.NoError(t, SaveRubric(path, []map[string]any{{"id": "core"}}))
	loaded, ok, err := LoadRubric(path)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Len(t, anyItems(loaded["criteria"]), 1)
	archived := ArchiveRubric(path)
	assert.NotEmpty(t, archived)
	assert.FileExists(t, archived)
	_, ok, _ = LoadRubric(path)
	assert.False(t, ok, "原文件已挪走")
}

// TestRubricFor_kept复用 测试保留标准复用与反馈并题（pipeline.py:453-485）。
func TestRubricFor_kept复用(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rubric.json")
	require.NoError(t, SaveRubric(path, []map[string]any{
		{"id": "quality", "scope": "terminal", "claims": []any{map[string]any{"text": "基础要求", "level": "floor"}}}}))
	options := &RewardOptions{RubricPath: path, UserNote: "标题要有"}
	modelFromRouteOverride = func(route any) (*Model, error) {
		return fakeModel("producer", `{"claims": [{"criterion": "quality", "text": "标题要有", "from": "user_note"}]}`), nil
	}
	defer func() { modelFromRouteOverride = nil }()
	criteria, _, _, err := RubricFor(context.Background(), "写报告", nil, options, nil, false, nil)
	require.NoError(t, err)
	claims := anyItems(criteria[0]["claims"])
	require.Len(t, claims, 2)
	assert.Equal(t, "标题要有", claims[1].(map[string]any)["text"])
	assert.Equal(t, "feedback", claims[1].(map[string]any)["source"])
}

// TestReward_全链文本作品 测试 reward() 五步编排（mock 模型 + 零检查 runner）。
func TestReward_全链文本作品(t *testing.T) {
	dir := t.TempDir()
	artifact := filepath.Join(dir, "report.md")
	require.NoError(t, os.WriteFile(artifact, []byte("# 报告\n内容"), 0o644))
	criteriaJSON := `{"criteria": [{"id": "quality", "name": "质量", "scope": "terminal",
		"goal": "基本质量", "claims": [
			{"text": "报告有标题", "level": "floor"},
			{"text": "自成体系", "level": "challenge"}]}]}`
	verdictJSON := `{"claims": [{"index": 0, "status": "met", "reason": "有标题"},
		{"index": 1, "status": "partial", "reason": "结构尚可"}], "summary": "总体可用"}`
	modelFromRouteOverride = func(route any) (*Model, error) {
		routeMap := route.(map[string]any)
		switch stringOf(routeMap["model"]) {
		case "producer":
			return fakeModel("producer", criteriaJSON), nil
		case "judge":
			return fakeModel("judge", verdictJSON), nil
		}
		return fakeModel(stringOf(routeMap["model"])), nil
	}
	defer func() { modelFromRouteOverride = nil }()
	config := map[string]any{
		"producer":        map[string]any{"model": "producer", "base_url": "http://fake", "api_key": "k"},
		"judge":           map[string]any{"model": "judge", "base_url": "http://fake", "api_key": "k"},
		"criteria_budget": 3}
	options := &RewardOptions{TxtResponse: "报告正文"}
	logs := []string{}
	options.Log = func(line string) { logs = append(logs, line) }
	result, err := Reward(context.Background(), "写一份报告", []string{artifact}, config, options, noOpRunner{})
	require.NoError(t, err)
	assert.Equal(t, SchemaVersion, result["schema_version"])
	items := anyItems(result["sub_category_items"])
	require.Len(t, items, 2)
	first := items[0].(map[string]any)
	assert.Equal(t, "met", first["status"])
	assert.Equal(t, 100, first["score"])
	total := result["total"].(map[string]any)
	assert.Equal(t, 75, total["score"], "met100/partial50 单维度均值")
	assert.NotEmpty(t, total["summary"])
	// model 名称进 meta
	models := result["meta"].(map[string]any)["models"].(map[string]any)
	assert.Equal(t, "producer", models["producer"])
	assert.Equal(t, "judge", models["judge"])
	assert.Contains(t, strings.Join(logs, "\n"), "done")
}

// TestAsk_失败带阶段 测试 ask 失败包装（pipeline.py:23-30）。
func TestAsk_失败带阶段(t *testing.T) {
	model := &Model{Name: "x", BaseURL: "http://fake", client: &errorClient{}}
	_, err := Ask(context.Background(), model, "p", "c", "criteria", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "criteria failed")
}

// TestOptional_失败转告警 测试 optional（pipeline.py:33-42）。
func TestOptional_失败转告警(t *testing.T) {
	model := &Model{Name: "x", BaseURL: "http://fake", client: &errorClient{}}
	options := &RewardOptions{}
	out := Optional(context.Background(), model, "p", "c", "落位意见", options)
	assert.Empty(t, out)
	require.Len(t, options.Warnings, 1)
}

// errorClient 恒错客户端。
type errorClient struct{ fakeModelClient }

func (e *errorClient) Invoke(ctx context.Context, messages model_clients.MessagesParam, opts ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
	return nil, fmt.Errorf("connection reset")
}

// TestDefaultWalk_纯文本作品无物可看 测试 default_walk 无页面无图片（pipeline.py:155-156）。
func TestDefaultWalk_纯文本作品无物可看(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o644))
	_, _, _, ok := DefaultWalk(context.Background(), root, nil, nil)
	assert.False(t, ok)
}

// TestTextReward_文本直评 测试 text_reward（pipeline.py:620-628）。
func TestTextReward_文本直评(t *testing.T) {
	modelFromRouteOverride = func(route any) (*Model, error) {
		routeMap := route.(map[string]any)
		if stringOf(routeMap["model"]) == "p" {
			return fakeModel("p", `{"criteria": [{"id": "quality", "name": "质量", "scope": "terminal", "claims": [
		{"text": "有标题", "level": "floor"}]}]}`), nil
		}
		return fakeModel("j", `{"claims": [{"index": 0, "status": "met", "reason": "ok"}], "summary": "达标"}`), nil
	}
	defer func() { modelFromRouteOverride = nil }()
	config := map[string]any{
		"producer": map[string]any{"model": "p", "base_url": "http://fake"},
		"judge":    map[string]any{"model": "j", "base_url": "http://fake"}}
	options := &RewardOptions{TxtResponse: "标题：报告"}
	result, err := TextReward(context.Background(), "写标题", map[string]string{"回复.md": "# 报告"}, config, options, noOpRunner{}, nil)
	require.NoError(t, err)
	total := result["total"].(map[string]any)
	assert.Equal(t, 100, total["score"])
	_ = json.Marshal
}
