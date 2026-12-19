package adapter

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	modelcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	schema "github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// isolationSessionsDir 隔离会话目录（UAPCLAW_DATA_DIR 指向临时目录），
// 使 model_selection_store 读写不落真实工作区。
func isolationSessionsDir(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	oldDataDir, hadDataDir := os.LookupEnv("UAPCLAW_DATA_DIR")
	_ = os.Setenv("UAPCLAW_DATA_DIR", dir)
	path.ResetCache()
	t.Cleanup(func() {
		if hadDataDir {
			_ = os.Setenv("UAPCLAW_DATA_DIR", oldDataDir)
		} else {
			_ = os.Unsetenv("UAPCLAW_DATA_DIR")
		}
		path.ResetCache()
	})
}

// selectionModelAdapter 构造双模型 adapter：m1 默认（mdl_m1）、m2 非默认（mdl_m2），
// 并发布 configBase 快照供 ModelCatalog 使用。
func selectionModelAdapter(t *testing.T) (*DeepAdapter, map[string]*llm.Model) {
	t.Helper()
	d := NewDeepAdapter()
	configBase := map[string]any{
		"models": map[string]any{
			"defaults": []any{
				modelEntryWithID("m1", "mdl_m1", true, ""),
				modelEntryWithID("m2", "mdl_m2", false, ""),
			},
		},
	}
	if model := d.createModel(configBase); model == nil {
		t.Fatal("模型构建失败")
	}
	d.SetConfigSnapshotsForTest(map[string]any{}, configBase)
	cache := d.ModelCache()
	return d, map[string]*llm.Model{
		"m1":      cache["m1"],
		"m2":      cache["m2#0"],
		"default": cache["m1"],
	}
}

// modelEntryWithID 构造带 model_id 的 models.defaults 条目（ModelCatalog 按 ID 索引依赖它）。
func modelEntryWithID(name, modelID string, isDefault bool, alias string) map[string]any {
	entry := modelEntry(name, 8000, isDefault, alias)
	entry["model_id"] = modelID
	return entry
}

// selectionRequest 构造带会话标识的请求。
func selectionRequest(t *testing.T, sessionID string, params map[string]any) *schema.AgentRequest {
	t.Helper()
	req := agentRequestWithParams(t, params)
	req.SessionID = &sessionID
	return req
}

// setSelection 写会话级模型选择。
func setSelection(t *testing.T, sessionID string, sel *modelcommon.ModelSelection) {
	t.Helper()
	if err := modelcommon.SetSessionModelSelection(sessionID, sel); err != nil {
		t.Fatalf("写入会话选择失败: %v", err)
	}
}

// TestResolveModelForRequest_会话选择生效 切换模型后每轮应使用会话选择的模型。
// 对齐 Python: interface_deep.py:8629-8646 个人版 get_session_model_selection 段。
func TestResolveModelForRequest_会话选择生效(t *testing.T) {
	isolationSessionsDir(t)
	d, models := selectionModelAdapter(t)
	setSelection(t, "sess_ok", &modelcommon.ModelSelection{Type: "model", ID: "mdl_m2"})
	got, _ := d.resolveModelForRequest(selectionRequest(t, "sess_ok", nil))
	if got == nil || got != models["m2"] {
		t.Fatalf("应解析到会话选择的 m2 模型，实际 %v", got)
	}
}

// TestResolveModelForRequest_会话选择优先于model_name 会话级选择覆盖 legacy model_name。
func TestResolveModelForRequest_会话选择优先于model_name(t *testing.T) {
	isolationSessionsDir(t)
	d, models := selectionModelAdapter(t)
	setSelection(t, "sess_prio", &modelcommon.ModelSelection{Type: "model", ID: "mdl_m2"})
	params := map[string]any{"model_name": "m1"}
	got, _ := d.resolveModelForRequest(selectionRequest(t, "sess_prio", params))
	if got == nil || got != models["m2"] {
		t.Fatalf("会话选择应优先于 params.model_name，实际 %v", got)
	}
}

// TestResolveModelForRequest_会话选择已删除回退默认 选中模型被删除时回退当前默认。
// 对齐 Python: "session %s selects deleted %s %s; using current default"。
func TestResolveModelForRequest_会话选择已删除回退默认(t *testing.T) {
	isolationSessionsDir(t)
	d, models := selectionModelAdapter(t)
	setSelection(t, "sess_gone", &modelcommon.ModelSelection{Type: "model", ID: "mdl_gone"})
	got, _ := d.resolveModelForRequest(selectionRequest(t, "sess_gone", nil))
	if got == nil || got != models["default"] {
		t.Fatalf("已删除的选择应回退默认模型，实际 %v", got)
	}
}

// TestResolveModelForRequest_无会话选择保持legacy 未设置选择时 legacy 路径不变。
func TestResolveModelForRequest_无会话选择保持legacy(t *testing.T) {
	isolationSessionsDir(t)
	d, models := selectionModelAdapter(t)
	params := map[string]any{"model_name": "m2"}
	got, _ := d.resolveModelForRequest(selectionRequest(t, "sess_legacy", params))
	if got == nil || got != models["m2"] {
		t.Fatalf("无会话选择时应走 legacy model_name 匹配，实际 %v", got)
	}
}

// TestResolveModelForRequest_空请求回退默认 无选择且无 model_name 时回退默认模型。
func TestResolveModelForRequest_空请求回退默认(t *testing.T) {
	isolationSessionsDir(t)
	d, models := selectionModelAdapter(t)
	got, _ := d.resolveModelForRequest(selectionRequest(t, "sess_empty", nil))
	if got == nil || got != models["default"] {
		t.Fatalf("应回退默认模型，实际 %v", got)
	}
}

// TestResolveModelForRequest_默认标志在非首条 偏差 D-23.4d-18：显式默认落库在
// 列表第二条时，运行时默认应取它而非列表首位（上游推断语义下会退化成首位）。
func TestResolveModelForRequest_默认标志在非首条(t *testing.T) {
	isolationSessionsDir(t)
	d := NewDeepAdapter()
	configBase := map[string]any{
		"models": map[string]any{
			"defaults": []any{
				modelEntryWithID("m1", "mdl_m1", false, ""),
				modelEntryWithID("m2", "mdl_m2", true, ""),
			},
		},
	}
	if model := d.createModel(configBase); model == nil {
		t.Fatal("模型构建失败")
	}
	d.SetConfigSnapshotsForTest(map[string]any{}, configBase)
	cache := d.ModelCache()
	got, _ := d.resolveModelForRequest(selectionRequest(t, "sess_second_default", nil))
	if got == nil || got != cache["m2#0"] {
		t.Fatalf("运行时默认应取落库 is_default=true 的 m2，实际 %v", got)
	}
	// 非默认模型 legacy model_name 解析仍可用（纯名 key 回退注册组内首条）
	params := map[string]any{"model_name": "m1"}
	legacy, _ := d.resolveModelForRequest(selectionRequest(t, "sess_second_legacy", params))
	if legacy == nil || legacy != cache["m1#0"] {
		t.Fatalf("非默认 m1 的 legacy model_name 解析应仍可用，实际 %v", legacy)
	}
}

// TestResolveModelForRequest_模型组选择挂账回退 model_group 引用路由挂账，降级回退默认。
func TestResolveModelForRequest_模型组选择挂账回退(t *testing.T) {
	isolationSessionsDir(t)
	d, models := selectionModelAdapter(t)
	setSelection(t, "sess_group", &modelcommon.ModelSelection{Type: "model_group", ID: "grp_1"})
	got, _ := d.resolveModelForRequest(selectionRequest(t, "sess_group", nil))
	if got == nil || got != models["default"] {
		t.Fatalf("model_group 选择挂账期应回退默认模型，实际 %v", got)
	}
}

// TestResolveSessionSelectionModel_非法会话ID告警回退 非法 session_id 走告警并回退 nil。
func TestResolveSessionSelectionModel_非法会话ID告警回退(t *testing.T) {
	isolationSessionsDir(t)
	d, _ := selectionModelAdapter(t)
	if got := d.resolveSessionSelectionModel("bad id!"); got != nil {
		t.Fatalf("非法 session_id 应返回 nil 回退，实际 %v", got)
	}
}

// TestResolveModelForRequest_请求序列化契约 保证 params/SessionID 的 JSON 形态
// 与前端契约一致（回归护栏）。
func TestResolveModelForRequest_请求序列化契约(t *testing.T) {
	req := selectionRequest(t, "sess_wire", map[string]any{"model_name": "m1"})
	var wire map[string]any
	if err := json.Unmarshal(req.Params, &wire); err != nil {
		t.Fatalf("params 应为合法 JSON: %v", err)
	}
	if _, ok := wire["model_name"]; !ok {
		t.Fatal("params 应携带 model_name 键")
	}
	if req.SessionID == nil || *req.SessionID != "sess_wire" {
		t.Fatal("session_id 应透传")
	}
}

// TestResolveModelForRequest_params校验失败上抛 params.model_selection 非法时
// 应返回错误而非静默回退。对齐 Python: interface_deep.py:8626-8627
// ValidationError → raise ValueError(f"invalid model_selection: ...")；
// 校验规则对齐 gateway/common/model_selection.py:12-40。
func TestResolveModelForRequest_params校验失败上抛(t *testing.T) {
	isolationSessionsDir(t)
	d, _ := selectionModelAdapter(t)
	cases := []struct {
		name string
		raw  map[string]any
	}{
		{"type非法", map[string]any{"type": "agent", "id": "mdl_m2"}},
		{"id为空", map[string]any{"type": "model", "id": "  "}},
		{"model携带route_id", map[string]any{"type": "model", "id": "mdl_m2", "route_id": "r1"}},
	}
	for _, tc := range cases {
		_, err := d.resolveModelForRequest(selectionRequest(t, "sess_bad", map[string]any{"model_selection": tc.raw}))
		if err == nil {
			t.Fatalf("%s: 非法 model_selection 应上抛错误", tc.name)
		}
		if !strings.Contains(err.Error(), "invalid model_selection") {
			t.Fatalf("%s: 错误文案应对齐 Python ValueError: %v", tc.name, err)
		}
	}
}

// TestResolveModelForRequest_params选择生效 params.model_selection 为最高优先。
// 对齐 Python: interface_deep.py:8614-8627 个人版分支步骤①。
func TestResolveModelForRequest_params选择生效(t *testing.T) {
	isolationSessionsDir(t)
	d, models := selectionModelAdapter(t)
	// 会话 store 与 params.model_name 同时存在，params.model_selection 应最优先
	setSelection(t, "sess_param", &modelcommon.ModelSelection{Type: "model", ID: "mdl_m1"})
	params := map[string]any{
		"model_name":      "m1",
		"model_selection": map[string]any{"type": "model", "id": "mdl_m2"},
	}
	got, _ := d.resolveModelForRequest(selectionRequest(t, "sess_param", params))
	if got == nil || got != models["m2"] {
		t.Fatalf("params.model_selection 应最优先解析到 m2，实际 %v", got)
	}
}
