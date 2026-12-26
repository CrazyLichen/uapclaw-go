//go:build integration

// PersonalContext agent_use 集成测试（24.3c Task 9）。
// 链路：E2A 信封 → AgentServer.handleMessage → personal_context Host → Core pipeline
// agent 档 → runPersonalContextAgent 真 DeepAgent 会话（假 OpenAI 端点脚本化模型）→
// 发布 → stream_graph / 磁盘产物断言。

package personalcontext_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 结构体 ────────────────────────────

type fakeAgentLLMScript func(call int, body map[string]any) map[string]any

type fakeAgentLLM struct {
	server *httptest.Server
	mu     sync.Mutex
	call   int
	script fakeAgentLLMScript
	trace  []string
}

type AgentUseSuite struct {
	isuite.BaseIntegrationSuite
	env        *testhelpers.ServerEnv
	fake       *fakeAgentLLM
	fixtureDir string
}

// ──────────────────────────── 导出函数 ────────────────────────────

func TestAgentUseSuite(t *testing.T) {
	suite.Run(t, new(AgentUseSuite))
}

func (s *AgentUseSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	dataDir := s.T().TempDir()
	s.T().Setenv(pathutil.EnvDataDir, dataDir)
	pathutil.ResetCache()
	s.T().Cleanup(pathutil.ResetCache)
	adapter.ResetPersistentCheckpointer()
	s.fake = newFakeAgentLLM(s.T())
	configPath := pathutil.ConfigFile()
	s.Require().NoError(os.MkdirAll(filepath.Dir(configPath), 0o755))
	yamlContent := fmt.Sprintf(`models:
  defaults:
    - model_client_config:
        client_id: pc-agent-model
        client_provider: OpenAI
        model_name: fake-model
        api_key: test-key
        api_base: %s
        timeout: 30
        max_retries: 1
      model_config_obj:
        model: fake-model
      is_default: true
`, s.fake.server.URL)
	s.Require().NoError(os.WriteFile(configPath, []byte(yamlContent), 0o644))
	s.fixtureDir = s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(s.fixtureDir, "note.md"),
		[]byte("# 来源文档\n\n零信任网关部署与证书轮换说明。\n"), 0o644))
	cfg, err := config.New("")
	s.Require().NoError(err)
	s.env = testhelpers.NewServerEnv(s.T(), cfg, nil)
}

func (s *AgentUseSuite) sendUnary(method schema.ReqMethod, params map[string]any) *schema.AgentResponse {
	s.T().Helper()
	rid := s.env.Send(string(method), params, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().NotNil(resp, "%s 应有响应", method)
	return resp
}

func (s *AgentUseSuite) waitRunTerminal(serviceID string, timeoutSeconds int) map[string]any {
	s.T().Helper()
	deadline := time.Now().Add(time.Duration(timeoutSeconds) * time.Second)
	for time.Now().Before(deadline) {
		resp := s.sendUnary(schema.ReqMethodPersonalContextFetchGetRunStatus, map[string]any{})
		if resp.OK {
			groups, _ := resp.Payload["services"].([]any)
			for _, groupAny := range groups {
				group, ok := groupAny.(map[string]any)
				if !ok || group["service_id"] != serviceID {
					continue
				}
				runs, _ := group["runs"].([]any)
				if len(runs) == 0 {
					continue
				}
				latest, _ := runs[0].(map[string]any)
				switch latest["run_state"] {
				case "succeeded", "partial_succeeded", "failed", "cancelled":
					return latest
				}
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	s.T().Fatalf("run %s 未在 %ds 内到达终态", serviceID, timeoutSeconds)
	return nil
}

func (s *AgentUseSuite) createLocalService(serviceID string) {
	s.T().Helper()
	master := s.sendUnary(schema.ReqMethodPersonalContextRuntimeSetMasterEnabled, map[string]any{"enabled": true})
	s.Require().True(master.OK, "set_master_enabled: %v", master.Payload)
	patch := s.sendUnary(schema.ReqMethodPersonalContextRuntimePatchConfig,
		map[string]any{"patch": map[string]any{"strategy_profile": "agent"}})
	s.Require().True(patch.OK, "patch_config: %v", patch.Payload)
	s.Require().Equal("agent", patch.Payload["strategy_profile"], "配置了可用模型不应回落 rules")
	create := s.sendUnary(schema.ReqMethodPersonalContextFetchCreateService, map[string]any{"service": map[string]any{
		"service_id": serviceID, "provider": "local_files", "enabled": true,
		"time_range": map[string]any{"mode": "all"},
		"source":     map[string]any{"root_dir": s.fixtureDir},
	}})
	s.Require().True(create.OK, "create_service: %v", create.Payload)
}

func (s *AgentUseSuite) Test01_AgentProfile_写页并发布() {
	s.createLocalService("agent-local-1")
	s.fake.reset(func(call int, body map[string]any) map[string]any {
		switch call {
		case 1:
			return fakeToolCallResponse("call-1", "write_file", map[string]any{
				"file_path": "context/安全/description.md",
				"content":   "# 安全\n\n- [零信任网关](零信任.md)\n",
			})
		case 2:
			return fakeToolCallResponse("call-2", "write_file", map[string]any{
				"file_path": "context/安全/零信任.md",
				"content":   "# 零信任网关\n\n零信任网关部署与证书轮换说明。[[ref:0]]\n",
			})
		case 3:
			return fakeToolCallResponse("call-3", "read_file", map[string]any{
				"file_path": "context/description.md",
			})
		case 4:
			return fakeToolCallResponse("call-4", "edit_file", map[string]any{
				"file_path":  "context/description.md",
				"old_string": "# PersonalContext",
				"new_string": "# PersonalContext\n\n- [安全](安全/description.md)",
			})
		default:
			return fakeTextResponse("已完成")
		}
	})
	runResp := s.sendUnary(schema.ReqMethodPersonalContextFetchRunOne, map[string]any{"service_id": "agent-local-1"})
	require := s.Require()
	require.True(runResp.OK, "run_one: %v", runResp.Payload)
	record := s.waitRunTerminal("agent-local-1", 90)
	s.fake.mu.Lock()
	fakeCalls := s.fake.call
	s.fake.mu.Unlock()
	s.T().Logf("fake LLM calls=%d", fakeCalls)
	require.Equal("succeeded", record["run_state"], "run 应成功: %v", record)
	contextRoot := filepath.Join(pathutil.WorkspaceDir(), ".personal_context", "workspace", "context")
	raw, err := os.ReadFile(filepath.Join(contextRoot, "安全", "零信任.md"))
	if err != nil {
		s.T().Logf("record=%#v", record)
		_ = filepath.WalkDir(contextRoot, func(p string, d os.DirEntry, e error) error {
			s.T().Logf("FILE %s err=%v", p, e)
			return nil
		})
	}
	require.NoError(err)
	require.Contains(string(raw), "零信任网关")
	graphResp := s.sendUnary(schema.ReqMethodPersonalContextContextSearchPages,
		map[string]any{"query": "零信任网关"})
	require.True(graphResp.OK, "search_pages: %v", graphResp.Payload)
	require.NotEmpty(graphResp.Payload["results"])
}

func newFakeAgentLLM(t *testing.T) *fakeAgentLLM {
	f := &fakeAgentLLM{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyRaw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(bodyRaw, &body)
		f.mu.Lock()
		f.call++
		call := f.call
		script := f.script
		f.mu.Unlock()
		var response map[string]any
		if script != nil {
			response = script(call, body)
		} else {
			response = fakeTextResponse("no script")
		}
		summary := fmt.Sprintf("call=%d", call)
		if msgs, ok := body["messages"].([]any); ok && len(msgs) > 0 {
			if last, ok := msgs[len(msgs)-1].(map[string]any); ok {
				content, _ := last["content"].(string)
				if len([]rune(content)) > 400 {
					content = string([]rune(content)[:400])
				}
				summary += fmt.Sprintf(" lastRole=%v lastContent=%q", last["role"], content)
			}
		}
		if choices, ok := response["choices"].([]any); ok && len(choices) > 0 {
			if choice, ok := choices[0].(map[string]any); ok {
				if msg, ok := choice["message"].(map[string]any); ok {
					if tcs, ok := msg["tool_calls"].([]any); ok {
						for _, tcRaw := range tcs {
							if tc, ok := tcRaw.(map[string]any); ok {
								if fn, ok := tc["function"].(map[string]any); ok {
									summary += fmt.Sprintf(" tool=%v", fn["name"])
								}
							}
						}
					} else if c, ok := msg["content"].(string); ok {
						summary += fmt.Sprintf(" text=%q", c)
					}
				}
			}
		}
		f.mu.Lock()
		f.trace = append(f.trace, summary)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(response)
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeAgentLLM) reset(script fakeAgentLLMScript) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call = 0
	f.script = script
	f.trace = nil
}

func fakeTextResponse(content string) map[string]any {
	return map[string]any{
		"id": "chatcmpl-test", "object": "chat.completion", "created": 1, "model": "fake-model",
		"choices": []any{map[string]any{
			"index": 0, "finish_reason": "stop",
			"message": map[string]any{"role": "assistant", "content": content},
		}},
		"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 2, "total_tokens": 12},
	}
}

func fakeToolCallResponse(callID, toolName string, args map[string]any) map[string]any {
	encoded, _ := json.Marshal(args)
	return map[string]any{
		"id": "chatcmpl-test", "object": "chat.completion", "created": 1, "model": "fake-model",
		"choices": []any{map[string]any{
			"index": 0, "finish_reason": "tool_calls",
			"message": map[string]any{
				"role": "assistant", "content": "",
				"tool_calls": []any{map[string]any{
					"id": callID, "type": "function",
					"function": map[string]any{"name": toolName, "arguments": string(encoded)},
				}},
			},
		}},
		"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 2, "total_tokens": 12},
	}
}

// Test02_AgentProfile_Repair原地修复 验证 pipeline 校验失败后 repair 消息在同一会话追加并最终通过。
func (s *AgentUseSuite) Test02_AgentProfile_Repair原地修复() {
	s.createLocalService("agent-local-2")
	repairStep := 0
	inRepair := false
	s.fake.reset(func(call int, body map[string]any) map[string]any {
		last := lastMessageText(body)
		if strings.HasPrefix(last, "上一次输出未通过验证") {
			inRepair = true
		}
		if !inRepair {
			return fakeTextResponse("首次未写页")
		}
		repairStep++
		switch repairStep {
		case 1:
			return fakeToolCallResponse("repair-1", "write_file", map[string]any{
				"file_path": "context/修复/description.md",
				"content":   "# 修复\n\n- [修复页](修复页.md)\n",
			})
		case 2:
			return fakeToolCallResponse("repair-2", "write_file", map[string]any{
				"file_path": "context/修复/修复页.md",
				"content":   "# 修复页\n\n修复正文。[[ref:0]]\n",
			})
		case 3:
			return fakeToolCallResponse("repair-3", "read_file", map[string]any{
				"file_path": "context/description.md",
			})
		case 4:
			return fakeToolCallResponse("repair-4", "edit_file", map[string]any{
				"file_path":  "context/description.md",
				"old_string": "# PersonalContext",
				"new_string": "# PersonalContext\n\n- [修复](修复/description.md)",
			})
		default:
			return fakeTextResponse("已修复")
		}
	})
	runResp := s.sendUnary(schema.ReqMethodPersonalContextFetchRunOne, map[string]any{"service_id": "agent-local-2"})
	s.Require().True(runResp.OK, "run_one: %v", runResp.Payload)
	record := s.waitRunTerminal("agent-local-2", 90)
	s.Require().Equal("succeeded", record["run_state"], "run 应成功: %v", record)
	s.Require().Equal("agent", record["actual_profile"], "repair 后应以 agent 档发布")
	contextRoot := filepath.Join(pathutil.WorkspaceDir(), ".personal_context", "workspace", "context")
	raw, err := os.ReadFile(filepath.Join(contextRoot, "修复", "修复页.md"))
	s.Require().NoError(err)
	s.Require().Contains(string(raw), "修复正文")
}

// Test03_AgentProfile_CleanRedo基线恢复 验证 repair 也失败后恢复基线、新会话重做并清理脏页。
func (s *AgentUseSuite) Test03_AgentProfile_CleanRedo基线恢复() {
	s.createLocalService("agent-local-3")
	phase := "initial"
	step := 0
	repairSeen := false
	redoSeen := false
	s.fake.reset(func(call int, body map[string]any) map[string]any {
		last := lastMessageText(body)
		if strings.HasPrefix(last, "上一次输出未通过验证") {
			phase, step = "repair", 0
			repairSeen = true
		} else if strings.HasPrefix(last, "请从全新的 sandbox 重新完成原始任务") {
			phase, step = "redo", 0
			redoSeen = true
		}
		step++
		switch phase {
		case "initial":
			if step == 1 {
				return fakeToolCallResponse("dirty-1", "write_file", map[string]any{
					"file_path": "context/脏页/脏页.md",
					"content":   "# 脏页\n\n无原子来源引用的页面。\n",
				})
			}
			return fakeTextResponse("首次输出")
		case "repair":
			if step == 1 {
				return fakeToolCallResponse("dirty-2", "write_file", map[string]any{
					"file_path": "context/脏页2/脏页2.md",
					"content":   "# 脏页2\n\n仍未引用来源的页面。\n",
				})
			}
			return fakeTextResponse("修复失败")
		default:
			switch step {
			case 1:
				return fakeToolCallResponse("redo-1", "write_file", map[string]any{
					"file_path": "context/重做/description.md",
					"content":   "# 重做\n\n- [重做页](重做页.md)\n",
				})
			case 2:
				return fakeToolCallResponse("redo-2", "write_file", map[string]any{
					"file_path": "context/重做/重做页.md",
					"content":   "# 重做页\n\n重做正文。[[ref:0]]\n",
				})
			case 3:
				return fakeToolCallResponse("redo-3", "read_file", map[string]any{
					"file_path": "context/description.md",
				})
			case 4:
				return fakeToolCallResponse("redo-4", "edit_file", map[string]any{
					"file_path":  "context/description.md",
					"old_string": "# PersonalContext",
					"new_string": "# PersonalContext\n\n- [重做](重做/description.md)",
				})
			default:
				return fakeTextResponse("已完成重做")
			}
		}
	})
	runResp := s.sendUnary(schema.ReqMethodPersonalContextFetchRunOne, map[string]any{"service_id": "agent-local-3"})
	s.Require().True(runResp.OK, "run_one: %v", runResp.Payload)
	record := s.waitRunTerminal("agent-local-3", 90)
	s.Require().Equal("succeeded", record["run_state"], "run 应成功: %v", record)
	s.Require().Equal("agent", record["actual_profile"], "redo 后应以 agent 档发布")
	s.Require().True(repairSeen, "应进入原地修复阶段")
	s.Require().True(redoSeen, "应进入干净重做阶段")
	contextRoot := filepath.Join(pathutil.WorkspaceDir(), ".personal_context", "workspace", "context")
	_, err := os.Stat(filepath.Join(contextRoot, "脏页"))
	s.Require().True(os.IsNotExist(err), "基线恢复应清理首次脏页目录")
	_, err = os.Stat(filepath.Join(contextRoot, "脏页2"))
	s.Require().True(os.IsNotExist(err), "基线恢复应清理修复阶段脏页目录")
	raw, err := os.ReadFile(filepath.Join(contextRoot, "重做", "重做页.md"))
	s.Require().NoError(err)
	s.Require().Contains(string(raw), "重做正文")
	s.assertNoAgentResidue()
}

// Test04_AgentProfile_Rail挂载与recluster工具 验证 agent 工具面与 recluster_context 重组落盘。
func (s *AgentUseSuite) Test04_AgentProfile_Rail挂载与recluster工具() {
	s.createLocalService("agent-local-4")
	var toolNames []string
	s.fake.reset(func(call int, body map[string]any) map[string]any {
		if call == 1 {
			toolNames = extractToolNames(body)
		}
		switch call {
		case 1:
			return fakeToolCallResponse("rc-1", "write_file", map[string]any{
				"file_path": "context/归档/description.md",
				"content":   "# 归档\n\n- [页](页.md)\n",
			})
		case 2:
			return fakeToolCallResponse("rc-2", "write_file", map[string]any{
				"file_path": "context/归档/页.md",
				"content":   "# 页\n\n归档正文。[[ref:0]]\n",
			})
		case 3:
			return fakeToolCallResponse("rc-3", "read_file", map[string]any{
				"file_path": "context/description.md",
			})
		case 4:
			return fakeToolCallResponse("rc-4", "edit_file", map[string]any{
				"file_path":  "context/description.md",
				"old_string": "# PersonalContext",
				"new_string": "# PersonalContext\n\n- [归档](归档/description.md)",
			})
		case 5:
			return fakeToolCallResponse("rc-5", "recluster_context", map[string]any{
				"mapping": map[string]any{"归档": "迁移/归档"},
			})
		default:
			return fakeTextResponse("已完成整理")
		}
	})
	runResp := s.sendUnary(schema.ReqMethodPersonalContextFetchRunOne, map[string]any{"service_id": "agent-local-4"})
	s.Require().True(runResp.OK, "run_one: %v", runResp.Payload)
	record := s.waitRunTerminal("agent-local-4", 90)
	s.Require().Equal("succeeded", record["run_state"], "run 应成功: %v", record)
	s.Require().Equal("agent", record["actual_profile"], "整理后应以 agent 档发布")
	contextRoot := filepath.Join(pathutil.WorkspaceDir(), ".personal_context", "workspace", "context")
	for _, name := range []string{"read_file", "write_file", "edit_file", "glob", "list_files", "grep", "move_path", "recluster_context"} {
		s.Require().Contains(toolNames, name, "agent 工具面应暴露 %s", name)
	}
	_, err := os.Stat(filepath.Join(contextRoot, "归档"))
	s.Require().True(os.IsNotExist(err), "recluster 应移走旧目录")
	moved, err := os.ReadFile(filepath.Join(contextRoot, "迁移", "归档", "页.md"))
	s.Require().NoError(err)
	s.Require().Contains(string(moved), "归档正文")
	s.assertNoAgentResidue()
}

// lastMessageText 读取请求消息列表中最后一条消息的文本内容。
func lastMessageText(body map[string]any) string {
	messages, _ := body["messages"].([]any)
	if len(messages) == 0 {
		return ""
	}
	last, _ := messages[len(messages)-1].(map[string]any)
	if last == nil {
		return ""
	}
	content, _ := last["content"].(string)
	return content
}

// extractToolNames 从 OpenAI 请求体提取工具名列表。
func extractToolNames(body map[string]any) []string {
	toolsRaw, _ := body["tools"].([]any)
	names := make([]string, 0, len(toolsRaw))
	for _, item := range toolsRaw {
		toolMap, _ := item.(map[string]any)
		if fn, ok := toolMap["function"].(map[string]any); ok {
			if name, ok := fn["name"].(string); ok {
				names = append(names, name)
			}
		}
	}
	return names
}

// assertNoAgentResidue 断言 sandboxes 下无 agent-baseline 或 sandbox 残留。
func (s *AgentUseSuite) assertNoAgentResidue() {
	s.T().Helper()
	sandboxesRoot := filepath.Join(pathutil.WorkspaceDir(), ".personal_context", "workspace", "sandboxes")
	if _, err := os.Stat(sandboxesRoot); os.IsNotExist(err) {
		return
	}
	err := filepath.WalkDir(sandboxesRoot, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() && strings.HasPrefix(d.Name(), "agent-baseline-") {
			s.T().Errorf("残留 agent baseline 目录: %s", p)
		}
		return nil
	})
	s.Require().NoError(err)
}
