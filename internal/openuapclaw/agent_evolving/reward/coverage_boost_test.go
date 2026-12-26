package reward

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	model_clients "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestModelJSON_围栏剥离与重试 测试 Model.JSON（models.py:303-329）。
func TestModelJSON_围栏剥离与重试(t *testing.T) {
	model := fakeModel("m", "```json\n{\"a\": 1}\n```", "not json", "{\"b\": 2}")
	answer, err := model.JSON(context.Background(), "sys", "user", nil)
	require.NoError(t, err)
	assert.Equal(t, float64(1), answer["a"])
	// 重试一次后成功
	answer, err = model.JSON(context.Background(), "sys", "user", nil)
	require.NoError(t, err)
	assert.Equal(t, float64(2), answer["b"])
	// 两次都失败
	failing := &Model{Name: "m", BaseURL: "http://fake", client: &errorClient{}}
	_, err = failing.JSON(context.Background(), "sys", "user", nil)
	require.Error(t, err)
}

// TestModelJSON_图片消息形态 测试 images 时的 content 块（models.py:304-316）。
func TestModelJSON_图片消息形态(t *testing.T) {
	model := fakeModel("m", `{"color": "红"}`)
	answer, err := model.JSON(context.Background(), "sys", "看图", []ImagePart{{Label: "图1", Data: VisionProbe}})
	require.NoError(t, err)
	assert.Equal(t, "红", answer["color"])
}

// TestSessionModel_无记录报错与命中 测试 session_model（models.py:18-27）。
func TestSessionModel_无记录报错与命中(t *testing.T) {
	home := t.TempDir()
	t.Setenv("JIUWENSWARM_HOME", home)
	_, err := SessionModel()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no JiuwenSwarm session history")
	// 造最近会话记录
	sess := filepath.Join(home, "agent", "sessions", "s1")
	require.NoError(t, os.MkdirAll(sess, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sess, "history.jsonl"),
		[]byte("{\"x\":1}\n{\"model\": \"glm-5-3-flash\", \"type\": \"context.usage\"}\n"), 0o644))
	name, err := SessionModel()
	require.NoError(t, err)
	assert.Equal(t, "glm-5-3-flash", name)
}

// TestJiuwenswarmModels_解析 测试 jiuwenswarm_models（models.py:30-47）。
func TestJiuwenswarmModels_解析(t *testing.T) {
	yamlText := `models:
  defaults:
    - model_name: glm
      model_client_config:
        model_name: glm-5-3-flash
        api_base: http://ark
        api_key: k
        supports_vision: true
`
	clients := JiuwenswarmModels(yamlText)
	require.Len(t, clients, 1)
	assert.Equal(t, "glm-5-3-flash", clients[0]["model_name"])
	assert.Equal(t, true, clients[0]["supports_vision"])
}

// TestModelConfig_session解析 测试 model_config "session"（models.py:81-100）。
func TestModelConfig_session解析(t *testing.T) {
	home := t.TempDir()
	t.Setenv("JIUWENSWARM_HOME", home)
	sess := filepath.Join(home, "agent", "sessions", "s1")
	require.NoError(t, os.MkdirAll(sess, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sess, "history.jsonl"),
		[]byte("{\"model\": \"glm-5-3-flash\", \"type\": \"context.usage\"}\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(home, "config"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(home, "config", "config.yaml"),
		[]byte("models:\n  defaults:\n    - model_client_config:\n        model_name: glm-5-3-flash\n        api_base: http://ark\n        api_key: k\n        supports_vision: true\n"), 0o644))
	route, err := ModelConfig("session")
	require.NoError(t, err)
	routeMap := route.(map[string]any)
	assert.Equal(t, "glm-5-3-flash", routeMap["model"])
	assert.Equal(t, true, routeMap["vision"])
	// 未知模型报错
	require.NoError(t, os.WriteFile(filepath.Join(sess, "history.jsonl"),
		[]byte("{\"model\": \"unknown-model\", \"type\": \"context.usage\"}\n"), 0o644))
	_, err = ModelConfig("session")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not in")
}

// TestCanSee_声明短路 测试 vision 声明（models.py:136-137）。
func TestCanSee_声明短路(t *testing.T) {
	yes := true
	model := &Model{Name: "m", Vision: &yes}
	seen, err := CanSee(context.Background(), model, nil, nil)
	require.NoError(t, err)
	assert.True(t, seen)
	no := false
	model.Vision = &no
	seen, _ = CanSee(context.Background(), model, nil, nil)
	assert.False(t, seen)
}

// TestCanSee_探测缓存 测试探针与 vision.json 缓存（models.py:138-175）。
func TestCanSee_探测缓存(t *testing.T) {
	home := t.TempDir()
	t.Setenv("REWARD_HOME", home)
	model := fakeModel("m", `{"color": "红色 (#FF0000)"}`)
	notes := []string{}
	seen, err := CanSee(context.Background(), model, nil, &notes)
	require.NoError(t, err)
	assert.True(t, seen)
	// 缓存写入
	assert.FileExists(t, filepath.Join(home, "vision.json"))
	// 二次调用命中缓存（换一个失败客户端也不影响）
	model2 := &Model{Name: "m", BaseURL: "http://fake", client: &errorClient{}}
	seen, err = CanSee(context.Background(), model2, nil, nil)
	require.NoError(t, err)
	assert.True(t, seen)
	// 不支持读图的报错 → cache false
	home2 := t.TempDir()
	t.Setenv("REWARD_HOME", home2)
	errorModel := &Model{Name: "m2", BaseURL: "http://fake", client: &visionErrorClient{}}
	seen, err = CanSee(context.Background(), errorModel, nil, nil)
	require.NoError(t, err)
	assert.False(t, seen)
}

// visionErrorClient 恒报"不支持图片"的客户端。
type visionErrorClient struct{ fakeModelClient }

func (v *visionErrorClient) Invoke(ctx context.Context, messages model_clients.MessagesParam, opts ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
	return nil, fmt.Errorf("the API does not support image input: vision unsupported")
}

// TestEvaluateTerminal_visual_blind 测试 visual 维度两态（pipeline.py:68-99）。
func TestEvaluateTerminal_visual_blind(t *testing.T) {
	criterion := map[string]any{"id": "visual", "kind": "visual", "claims": []any{
		map[string]any{"text": "主体清晰", "level": "floor"}}}
	runCtx := map[string]any{
		"evidence":     map[string]any{"task": "任务", "deliverable": "d", "final_reply": "r", "references": "x"},
		"judge_seeing": false, "art_seeing": false,
	}
	result := EvaluateTerminal(context.Background(), criterion, runCtx, fakeModel("judge"), EvidenceFor{}, nil)
	assert.Equal(t, "blind", result["unscored"])
	// 有图：走 art judge
	runCtx["art_seeing"] = true
	art := fakeModel("art", `{"critique": [], "claims": [{"index": 0, "status": "met", "reason": "清晰"}], "summary": "好"}`)
	result = EvaluateTerminal(context.Background(), criterion, runCtx, fakeModel("judge"),
		EvidenceFor{Images: [][2]string{{"check 1, loaded", "abc"}}}, nil)
	_ = art
	assert.Nil(t, result["unscored"], "有图正常判定")
}

// TestDefaultWalk_图片作品 测试 default_walk 图片分支（pipeline.py:155-165）。
func TestDefaultWalk_图片作品(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "p1.png"), makeTestPNG(20, 20), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "p2.png"), makeTestPNG(20, 20), 0o644))
	check, facts, shots, ok := DefaultWalk(context.Background(), root, nil, nil)
	require.True(t, ok)
	assert.Equal(t, "read", check["tool"])
	assert.Equal(t, "read", facts["tool"])
	assert.Len(t, shots, 2)
}

// TestInputsIndex 测试 inputs_index（pipeline.py:45-48）。
func TestInputsIndex(t *testing.T) {
	index := InputsIndex(map[string]string{"a.md": "正文", "long.md": string(make([]byte, 500))})
	require.Len(t, index, 2)
	first := index[0].(map[string]any)
	assert.Contains(t, first["path"], "_inputs/")
}

// TestEarlherRubric 测试 earlier_rubric（pipeline.py:258-269）。
func TestEarlherRubric(t *testing.T) {
	earlier := EarlierRubric(map[string]any{
		"categories": []any{map[string]any{"category_id": "c1", "category_name": "质量", "rubric": "目标"}},
		"sub_category_items": []any{map[string]any{
			"category_id": "c1", "rubric": "有标题", "type": "proactive_challenge", "status": "met"}}})
	require.Len(t, earlier, 1)
	entry := earlier[0].(map[string]any)
	assert.Equal(t, "质量", entry["name"])
	claims := anyItems(entry["claims"])
	require.Len(t, claims, 1)
	assert.Equal(t, "challenge", claims[0].(map[string]any)["level"])
}

// TestProgressForSession_有会话目录 测试 Progress.ForSession 命中（progress.py:26-34）。
func TestProgressForSession_有会话目录(t *testing.T) {
	home := t.TempDir()
	t.Setenv("JIUWENSWARM_HOME", home)
	sess := filepath.Join(home, "agent", "sessions", "s1")
	require.NoError(t, os.MkdirAll(sess, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sess, "history.jsonl"), []byte("{}\n"), 0o644))
	progress := ForSession("general")
	assert.NotEmpty(t, progress.Path())
	assert.Contains(t, progress.Path(), filepath.Join("s1", "reward"))
}

// TestConsoleLineWriter 测试 line_writer（console.py:13-20）。
func TestConsoleLineWriter(t *testing.T) {
	buffer := &testBuffer{}
	write := LineWriter(buffer)
	write("hello")
	assert.Equal(t, "hello\n", buffer.String())
}

// testBuffer 简单字节缓冲。
type testBuffer struct{ data []byte }

func (b *testBuffer) Write(p []byte) (int, error) { b.data = append(b.data, p...); return len(p), nil }
func (b *testBuffer) String() string              { return string(b.data) }

// TestNewModel_构造 测试 NewModel 客户端构造（models.py:293-301）。
// provider 注册表为进程级（model_clients_register init 面）；单测进程未注册时
// 跳过（生产路径经 swarm 装配注册，BuildModelFromEntry 同源）。
func TestNewModel_构造(t *testing.T) {
	model, err := NewModel(map[string]any{"model": "glm", "base_url": "http://127.0.0.1:9", "api_key": "k",
		"provider": "OpenAI", "extra_body": map[string]any{"temperature": 0.1}, "vision": true})
	if err != nil && strings.Contains(err.Error(), "不支持的 client_provider") {
		t.Skip("单测进程未注册 provider（生产路径经 swarm 装配注册）")
	}
	require.NoError(t, err)
	assert.Equal(t, "glm", model.Name)
	require.NotNil(t, model.Vision)
	assert.True(t, *model.Vision)
}

// TestPlainScanModels 测试无 yaml 兜底扫描（models.py:39-47 等价）。
func TestPlainScanModels(t *testing.T) {
	text := "model_client_config:\n  model_name: glm\n  api_base: http://ark\nmodel_config_obj: x\n" +
		"model_client_config:\n  model_name: qwen\n"
	clients := plainScanModels(text)
	require.Len(t, clients, 2)
	assert.Equal(t, "glm", clients[0]["model_name"])
}

// TestEvidenceToolSpecs_调用面 测试两工具 Invoke（evidence_agent.py:269-317）。
func TestEvidenceToolSpecs_调用面(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.txt"), []byte("data"), 0o644))
	run := NewEvidenceRun([]map[string]any{{"id": "quality"}},
		map[string]any{"root": root, "tools": []any{"read"}}, t.TempDir(), nil)
	specs := EvidenceToolSpecs(run)
	require.Len(t, specs, 2)
	out := specs[0].Invoke(map[string]any{"checks": []any{
		map[string]any{"tool": "read", "path": "a.txt", "criteria": []any{"quality"}}}})
	require.NotEmpty(t, out["results"])
	out2 := specs[1].Invoke(map[string]any{"id": "c1"})
	assert.Equal(t, "c1", out2["id"])
	// 非法 id → action_error
	out3 := specs[1].Invoke(map[string]any{"id": "bogus"})
	assert.Contains(t, out3["action_error"], "no saved result")
}

// TestQuiet入口 测试 Quiet 与 judgeFailedResult / firstOf / expandUser /
// openingPayload / boolPtrOf / maxInt / jsString / isTimeoutErr 小工具面。
func TestQuiet入口(t *testing.T) {
	Quiet("x")
	result := judgeFailedResult(map[string]any{"id": "c", "claims": []any{}}, nil, fmt.Errorf("judge down"))
	assert.Contains(t, result["judge_failed"], "judge down")
	assert.Equal(t, "（boom）", firstOf([]string{"boom"}))
	assert.Equal(t, "", firstOf(nil))
	expanded := expandUser("~/.reward")
	assert.NotContains(t, expanded, "~")
	assert.Equal(t, "/tmp/x", expandUser("/tmp/x"))
	assert.Equal(t, 1, len(openingPayload([]Guide{{Name: "n", Body: strings.Repeat("字", 500)}})))
	assert.True(t, *boolPtrOf(true))
	assert.Nil(t, boolPtrOf("no"))
	assert.Equal(t, 5, maxInt(3, 5))
	assert.Contains(t, jsString(`a"b`), `\"`)
	assert.True(t, isTimeoutErr(context.DeadlineExceeded))
	assert.False(t, isTimeoutErr(fmt.Errorf("x")))
}

// TestShrinkImage 测试缩图（checks.py:266-267 thumbnail 等价）。
func TestShrinkImage(t *testing.T) {
	big := makeTestPNG(PictureSide+100, 100)
	data, size, err := PictureData(writeTemp(t, big, ".png"))
	require.NoError(t, err)
	assert.NotEmpty(t, data)
	assert.Equal(t, "1700x100", size)
}

// TestIsTimeoutErr_分支 测试限时错误识别（与 withTimeout 同族；withTimeout
// 本体需 chromedp 动作，归 CI Chromium 用例覆盖）。
func TestIsTimeoutErr_分支(t *testing.T) {
	assert.True(t, isTimeoutErr(fmt.Errorf("context deadline exceeded")))
	assert.False(t, isTimeoutErr(fmt.Errorf("plain")))
	assert.Equal(t, 3.0, maxFloat(1, 3))
}

// TestRunBrowserCheck_无浏览器路径 测试 browser 检查在无浏览器下的拒评面
// （AvailableTools checks.py:302-306；runExperiment 本体归 CI Chromium 用例）。
func TestRunBrowserCheck_无浏览器路径(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "index.html"), []byte("<p>x</p>"), 0o644))
	t.Setenv("CHROME_PATH", filepath.Join(t.TempDir(), "nope"))
	if browserAvailable() {
		t.Skip("本机有真实浏览器")
	}
	_, err := AvailableTools(root, nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "judging them needs")
}

// TestReadAllBytes 测试字节读取。
func TestReadAllBytes(t *testing.T) {
	assert.Equal(t, []byte("abc"), readAllBytes(strings.NewReader("abc")))
}

// TestToAnySlice 测试转换。
func TestToAnySlice(t *testing.T) {
	assert.Len(t, anySliceOf([]string{"a", "b"}), 2)
}

// writeTemp 造临时文件返回路径。
func writeTemp(t *testing.T, data []byte, ext string) string {
	path := filepath.Join(t.TempDir(), "img"+ext)
	require.NoError(t, os.WriteFile(path, data, 0o644))
	return path
}
