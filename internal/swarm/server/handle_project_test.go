package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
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
