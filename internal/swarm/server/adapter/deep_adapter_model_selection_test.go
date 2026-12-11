package adapter

import (
	"encoding/json"
	"os"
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
	got := d.resolveModelForRequest(selectionRequest(t, "sess_ok", nil))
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
	got := d.resolveModelForRequest(selectionRequest(t, "sess_prio", params))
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
	got := d.resolveModelForRequest(selectionRequest(t, "sess_gone", nil))
	if got == nil || got != models["default"] {
		t.Fatalf("已删除的选择应回退默认模型，实际 %v", got)
	}
}

// TestResolveModelForRequest_无会话选择保持legacy 未设置选择时 legacy 路径不变。
func TestResolveModelForRequest_无会话选择保持legacy(t *testing.T) {
	isolationSessionsDir(t)
	d, models := selectionModelAdapter(t)
	params := map[string]any{"model_name": "m2"}
	got := d.resolveModelForRequest(selectionRequest(t, "sess_legacy", params))
	if got == nil || got != models["m2"] {
		t.Fatalf("无会话选择时应走 legacy model_name 匹配，实际 %v", got)
	}
}

// TestResolveModelForRequest_空请求回退默认 无选择且无 model_name 时回退默认模型。
func TestResolveModelForRequest_空请求回退默认(t *testing.T) {
	isolationSessionsDir(t)
	d, models := selectionModelAdapter(t)
	got := d.resolveModelForRequest(selectionRequest(t, "sess_empty", nil))
	if got == nil || got != models["default"] {
		t.Fatalf("应回退默认模型，实际 %v", got)
	}
}

// TestResolveModelForRequest_模型组选择挂账回退 model_group 引用路由挂账，降级回退默认。
func TestResolveModelForRequest_模型组选择挂账回退(t *testing.T) {
	isolationSessionsDir(t)
	d, models := selectionModelAdapter(t)
	setSelection(t, "sess_group", &modelcommon.ModelSelection{Type: "model_group", ID: "grp_1"})
	got := d.resolveModelForRequest(selectionRequest(t, "sess_group", nil))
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
