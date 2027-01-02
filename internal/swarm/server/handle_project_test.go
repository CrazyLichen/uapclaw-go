package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	swarmsession "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// TestHandleProjectMethods_枚举合法 验证五个 project 写方法已登记 schema 合法集合。
func TestHandleProjectMethods_枚举合法(t *testing.T) {
	cases := map[string]schema.ReqMethod{
		"project.create":  schema.ReqMethodProjectCreate,
		"project.rename":  schema.ReqMethodProjectRename,
		"project.pin":     schema.ReqMethodProjectPin,
		"project.remove":  schema.ReqMethodProjectRemove,
		"project.restore": schema.ReqMethodProjectRestore,
	}
	for raw, want := range cases {
		if !schema.IsValid(raw) {
			t.Errorf("IsValid(%q) = false, want true", raw)
		}
		got, err := schema.ParseReqMethod(raw)
		if err != nil || got != want {
			t.Errorf("ParseReqMethod(%q) = (%q, %v), want (%q, nil)", raw, got, err, want)
		}
	}
}

// TestHandleProjectDispatch_路由命中 验证 handleMessage 将五个 project 写方法
// 分派到执行平面 handler（而非落入 unknown/unsupported 路径）。
func TestHandleProjectDispatch_路由命中(t *testing.T) {
	methods := []schema.ReqMethod{
		schema.ReqMethodProjectCreate,
		schema.ReqMethodProjectRename,
		schema.ReqMethodProjectPin,
		schema.ReqMethodProjectRemove,
		schema.ReqMethodProjectRestore,
	}
	for _, method := range methods {
		t.Run(string(method), func(t *testing.T) {
			s, transport := newTestServer(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			env := makeTestEnvelope(string(method), false)
			recvCh, err := transport.Recv()
			if err != nil {
				t.Fatalf("获取接收通道失败: %v", err)
			}
			go s.handleMessage(ctx, env)

			select {
			case data := <-recvCh:
				raw := string(data)
				var m map[string]any
				if err := json.Unmarshal(data, &m); err != nil {
					t.Fatalf("响应 JSON 解码失败: %v", err)
				}
				resp := decodeProjectTestResponse(m)
				if resp.code == "METHOD_NOT_FOUND" || strings.Contains(resp.errText, "unsupported") {
					t.Fatalf("请求未分发到 project handler: %s", raw)
				}
				if resp.errText == "" {
					t.Fatalf("空参数应返回业务错误，实际响应: %s", raw)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("超时：未收到响应")
			}
		})
	}
}

// projectTestResp 解析测试响应中的核心字段。
type projectTestResp struct {
	ok      bool
	errText string
	code    string
}

// decodeProjectTestResponse 从 E2A wire map 提取 ok/payload.error/payload.code。
// wire 结构：{"type":"response","payload":{"ok":..., "payload":{...}}} 或扁平结构，
// 两种形态都按字段存在性兼容提取。
func decodeProjectTestResponse(m map[string]any) projectTestResp {
	var out projectTestResp
	if ok, okSet := m["ok"].(bool); okSet {
		out.ok = ok
	}
	candidates := []map[string]any{}
	if payload, ok := m["payload"].(map[string]any); ok {
		candidates = append(candidates, payload)
		if nested, ok := payload["payload"].(map[string]any); ok {
			candidates = append(candidates, nested)
		}
	}
	if body, ok := m["body"].(map[string]any); ok {
		if details, ok := body["details"].(map[string]any); ok {
			candidates = append(candidates, details)
		}
	}
	candidates = append(candidates, m)
	for _, c := range candidates {
		if errText, _ := c["error"].(string); errText != "" && out.errText == "" {
			out.errText = errText
		}
		if code, _ := c["code"].(string); code != "" && out.code == "" {
			out.code = code
		}
	}
	return out
}

// projectReq 构造 project 域测试请求（params 序列化为 JSON）。
func projectReq(method schema.ReqMethod, params map[string]any) *schema.AgentRequest {
	raw, _ := json.Marshal(params)
	return schema.NewAgentRequest("req-project-1", "web", method, raw)
}

// TestHandleProjectRename_参数与错误分支 验证 project.rename 的参数校验、默认项目
// 拒绝、非法名、不存在、重名（含隐藏项目）冲突。
func TestHandleProjectRename_参数与错误分支(t *testing.T) {
	_, s := setupRebindTestEnv(t)

	t.Run("缺 project_id", func(t *testing.T) {
		resp, err := s.handleProjectRename(context.Background(), projectReq(schema.ReqMethodProjectRename, map[string]any{"name": "x"}))
		require.NoError(t, err)
		require.False(t, resp.OK)
		require.Equal(t, "BAD_REQUEST", resp.Payload["code"])
		require.Equal(t, "project_id is required", resp.Payload["error"])
	})
	t.Run("缺 name", func(t *testing.T) {
		resp, err := s.handleProjectRename(context.Background(), projectReq(schema.ReqMethodProjectRename, map[string]any{"project_id": "proj_x"}))
		require.NoError(t, err)
		require.False(t, resp.OK)
		require.Equal(t, "BAD_REQUEST", resp.Payload["code"])
		require.Equal(t, "name is required", resp.Payload["error"])
	})
	for _, defaultID := range []string{"default", "default_code"} {
		t.Run("默认项目-"+defaultID, func(t *testing.T) {
			resp, err := s.handleProjectRename(context.Background(), projectReq(schema.ReqMethodProjectRename, map[string]any{"project_id": defaultID, "name": "x"}))
			require.NoError(t, err)
			require.False(t, resp.OK)
			require.Equal(t, "FORBIDDEN", resp.Payload["code"])
			require.Equal(t, "default project cannot be renamed", resp.Payload["error"])
		})
	}
	t.Run("不存在", func(t *testing.T) {
		resp, err := s.handleProjectRename(context.Background(), projectReq(schema.ReqMethodProjectRename, map[string]any{"project_id": "proj_missing", "name": "x"}))
		require.NoError(t, err)
		require.False(t, resp.OK)
		require.Equal(t, "NOT_FOUND", resp.Payload["code"])
		require.Equal(t, "project not found", resp.Payload["error"])
	})
	t.Run("非法名", func(t *testing.T) {
		p, _, err := swarmsession.CreateProjectChecked("合法名", "/tmp/rename-badname", swarmsession.WorkModeWeb)
		require.NoError(t, err)
		resp, err := s.handleProjectRename(context.Background(), projectReq(schema.ReqMethodProjectRename, map[string]any{"project_id": p.ProjectID, "name": "bad/name"}))
		require.NoError(t, err)
		require.False(t, resp.OK)
		require.Equal(t, "BAD_REQUEST", resp.Payload["code"])
		require.Contains(t, resp.Payload["error"], "illegal characters")
	})
	t.Run("重名含隐藏项目", func(t *testing.T) {
		pA, _, err := swarmsession.CreateProjectChecked("甲项目", "/tmp/rename-a", swarmsession.WorkModeWeb)
		require.NoError(t, err)
		pB, _, err := swarmsession.CreateProjectChecked("乙项目", "/tmp/rename-b", swarmsession.WorkModeWeb)
		require.NoError(t, err)
		// 隐藏 pB 后，其名称仍保留，重命名 pA 为 "乙项目" 应冲突。
		_, err = swarmsession.HideProject(pB.ProjectID)
		require.NoError(t, err)
		resp, err := s.handleProjectRename(context.Background(), projectReq(schema.ReqMethodProjectRename, map[string]any{"project_id": pA.ProjectID, "name": "乙项目"}))
		require.NoError(t, err)
		require.False(t, resp.OK)
		require.Equal(t, "CONFLICT", resp.Payload["code"])
		require.Equal(t, "project name already exists", resp.Payload["error"])
	})
}

// TestHandleProjectRename_成功 验证 project.rename 成功响应字段与 list 可见性。
func TestHandleProjectRename_成功(t *testing.T) {
	_, s := setupRebindTestEnv(t)
	p, _, err := swarmsession.CreateProjectChecked("旧名字", "/tmp/rename-ok", swarmsession.WorkModeWeb)
	require.NoError(t, err)
	req := projectReq(schema.ReqMethodProjectRename, map[string]any{"project_id": p.ProjectID, "name": "  新名字  "})
	req.Metadata = map[string]any{"trace": "tr"}
	resp, err := s.handleProjectRename(context.Background(), req)
	require.NoError(t, err)
	require.True(t, resp.OK)
	require.Equal(t, p.ProjectID, resp.Payload["project_id"])
	require.Equal(t, "新名字", resp.Payload["name"])
	require.Equal(t, swarmsession.WorkModeWeb, resp.Payload["work_mode"])
	require.Equal(t, "tr", resp.Metadata["trace"])

	listed := swarmsession.ListProjects(true, true)
	found := false
	for _, item := range listed {
		if item.ProjectID == p.ProjectID {
			found = true
			require.Equal(t, "新名字", item.Name)
		}
	}
	require.True(t, found)
}

// TestHandleProjectPin_参数与错误分支 验证 project.pin 的参数校验、bool 校验、
// 默认项目拒绝、不存在与隐藏项目 NOT_FOUND。
func TestHandleProjectPin_参数与错误分支(t *testing.T) {
	_, s := setupRebindTestEnv(t)

	t.Run("缺 project_id", func(t *testing.T) {
		resp, err := s.handleProjectPin(context.Background(), projectReq(schema.ReqMethodProjectPin, map[string]any{"pinned": true}))
		require.NoError(t, err)
		require.False(t, resp.OK)
		require.Equal(t, "BAD_REQUEST", resp.Payload["code"])
		require.Equal(t, "project_id is required", resp.Payload["error"])
	})
	t.Run("pinned 非 bool", func(t *testing.T) {
		resp, err := s.handleProjectPin(context.Background(), projectReq(schema.ReqMethodProjectPin, map[string]any{"project_id": "proj_x", "pinned": "true"}))
		require.NoError(t, err)
		require.False(t, resp.OK)
		require.Equal(t, "BAD_REQUEST", resp.Payload["code"])
		require.Equal(t, "pinned must be boolean", resp.Payload["error"])
	})
	t.Run("缺 pinned", func(t *testing.T) {
		resp, err := s.handleProjectPin(context.Background(), projectReq(schema.ReqMethodProjectPin, map[string]any{"project_id": "proj_x"}))
		require.NoError(t, err)
		require.False(t, resp.OK)
		require.Equal(t, "BAD_REQUEST", resp.Payload["code"])
		require.Equal(t, "pinned must be boolean", resp.Payload["error"])
	})
	for _, defaultID := range []string{"default", "default_code"} {
		t.Run("默认项目-"+defaultID, func(t *testing.T) {
			resp, err := s.handleProjectPin(context.Background(), projectReq(schema.ReqMethodProjectPin, map[string]any{"project_id": defaultID, "pinned": true}))
			require.NoError(t, err)
			require.False(t, resp.OK)
			require.Equal(t, "FORBIDDEN", resp.Payload["code"])
			require.Equal(t, "default project cannot be pinned", resp.Payload["error"])
		})
	}
	t.Run("不存在", func(t *testing.T) {
		resp, err := s.handleProjectPin(context.Background(), projectReq(schema.ReqMethodProjectPin, map[string]any{"project_id": "proj_missing", "pinned": true}))
		require.NoError(t, err)
		require.False(t, resp.OK)
		require.Equal(t, "NOT_FOUND", resp.Payload["code"])
		require.Equal(t, "project not found", resp.Payload["error"])
	})
	t.Run("隐藏项目", func(t *testing.T) {
		p, _, err := swarmsession.CreateProjectChecked("隐藏置顶", "/tmp/pin-hidden", swarmsession.WorkModeWeb)
		require.NoError(t, err)
		_, err = swarmsession.HideProject(p.ProjectID)
		require.NoError(t, err)
		resp, err := s.handleProjectPin(context.Background(), projectReq(schema.ReqMethodProjectPin, map[string]any{"project_id": p.ProjectID, "pinned": true}))
		require.NoError(t, err)
		require.False(t, resp.OK)
		require.Equal(t, "NOT_FOUND", resp.Payload["code"])
	})
}

// TestHandleProjectPin_置顶重排与取消 验证置顶/取消后 pin_order 重排 1..N。
func TestHandleProjectPin_置顶重排与取消(t *testing.T) {
	_, s := setupRebindTestEnv(t)
	p1, _, err := swarmsession.CreateProjectChecked("置顶一", "/tmp/pin-1", swarmsession.WorkModeWeb)
	require.NoError(t, err)
	p2, _, err := swarmsession.CreateProjectChecked("置顶二", "/tmp/pin-2", swarmsession.WorkModeWeb)
	require.NoError(t, err)

	pin := func(id string, value bool) map[string]any {
		resp, err := s.handleProjectPin(context.Background(), projectReq(schema.ReqMethodProjectPin, map[string]any{"project_id": id, "pinned": value}))
		require.NoError(t, err)
		require.True(t, resp.OK, "payload=%v", resp.Payload)
		return resp.Payload
	}
	payload1 := pin(p1.ProjectID, true)
	require.Equal(t, true, payload1["pinned"])
	require.Equal(t, 1, payload1["pin_order"])
	// 新置顶项 pin_order=0 经稳定升序重排后占 1，原置顶项顺延为 2。
	payload2 := pin(p2.ProjectID, true)
	require.Equal(t, 1, payload2["pin_order"])
	gotP1 := swarmsession.GetProjectByID(p1.ProjectID, true)
	require.NotNil(t, gotP1)
	require.Equal(t, 2, gotP1.PinOrder)
	gotP2 := swarmsession.GetProjectByID(p2.ProjectID, true)
	require.NotNil(t, gotP2)
	require.Equal(t, 1, gotP2.PinOrder)

	payloadUnpin := pin(p1.ProjectID, false)
	require.Equal(t, false, payloadUnpin["pinned"])
	require.Equal(t, 0, payloadUnpin["pin_order"])
	gotP1 = swarmsession.GetProjectByID(p1.ProjectID, true)
	require.NotNil(t, gotP1)
	require.Equal(t, 0, gotP1.PinOrder)
	gotP2 = swarmsession.GetProjectByID(p2.ProjectID, true)
	require.NotNil(t, gotP2)
	require.Equal(t, 1, gotP2.PinOrder)
}
