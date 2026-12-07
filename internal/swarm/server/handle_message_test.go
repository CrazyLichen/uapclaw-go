package server

import (
	"context"
	"encoding/json"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	"github.com/uapclaw/uapclaw-go/internal/swarm/e2a"
	"github.com/uapclaw/uapclaw-go/internal/swarm/extensions"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ──────────────────────────── 枚举 ────────────────────────────

// ──────────────────────────── 常量 ────────────────────────────

// ──────────────────────────── 全局变量 ────────────────────────────

// ──────────────────────────── 导出函数 ────────────────────────────

// ──────────────────────────── 非导出函数 ────────────────────────────

// isolateTestDataDir 测试数据目录隔离：UAPCLAW_DATA_DIR 指向独立临时目录并
// 重置路径缓存。根因：bbolt（bleve 底层 KV）flock Timeout=0 无限等待——共享
// 机器上常驻 uapclaw 应用进程持有真实工作区 ~/.uapclaw/kbadmin/**/root.bolt
// 写锁，未隔离的测试在 Start()/getKBDomain 装配 kbadmin 域时打开同一批 bolt
// 文件即永久挂死（TestAgentServer_ConsumeEnvelope/TestHandleMessage_KB* 等）。
// 注意 Setenv 后必须 ResetCache，否则 WorkspaceDir 缓存仍指旧路径（潜伏坑）。
func isolateTestDataDir(t *testing.T) {
	t.Helper()
	// 用例/helper 已显式隔离（SetupTestSessionsDir 等先 Setenv 再建 server）
	// 时不覆盖——尊重其自备的目录与缓存顺序
	if os.Getenv(pathutil.EnvDataDir) != "" {
		return
	}
	dataDir, err := os.MkdirTemp("", "server-test-data-*")
	if err != nil {
		t.Fatalf("创建临时数据目录失败: %v", err)
	}
	// UAPCLAW_HOME 一并隔离：ConfigDir 是 HOME 基路径（~/.uapclaw/config），
	// 不隔离会让测试读到真实机器配置（模型目录等）——结果随机器状态翻转
	t.Setenv(pathutil.EnvHome, dataDir)
	t.Setenv(pathutil.EnvDataDir, dataDir)
	pathutil.ResetCache()
	t.Cleanup(func() {
		pathutil.ResetCache()
		_ = os.RemoveAll(dataDir)
	})
}

// newTestServer 创建测试用 AgentServer（含 AgentManager + mock Agent 工厂）；
// 附带测试数据目录隔离（bleve/bbolt flock 竞争根因修复，见 isolateTestDataDir）。
func newTestServer(t *testing.T) (*AgentServer, *transport.ChannelTransport) {
	// 数据目录隔离必须在 config.New 之前——config 解析可能首次触发路径缓存
	isolateTestDataDir(t)
	cfg, _ := config.New("")
	transport := transport.NewChannelTransportWithBuffer(16, 128)
	server := NewAgentServer(cfg, transport)
	// 手动初始化 AgentManager，跳过 Start() 的阻塞循环
	am := runtime.NewAgentManager()
	// 注入 mock Agent 工厂，避免 createAgent → CreateInstance → LLM nil panic
	// mock 工厂创建一个未初始化的 UapClawSwarm（adapter 为 nil），ProcessMessage 会走 sessionManager 队列路径
	am.SetAgentFactory(func(config map[string]any, mode, subMode string, _ map[string]any) (*runtime.UapClawSwarm, error) {
		return runtime.NewUapClaw(), nil
	})
	server.agentManager = am
	return server, transport
}

// makeTestEnvelope 构造测试用 E2AEnvelope。
func makeTestEnvelope(method string, isStream bool) *e2a.E2AEnvelope {
	env := e2a.NewE2AEnvelope()
	env.RequestID = "test-req-1"
	env.Channel = "web"
	env.Method = method
	env.IsStream = isStream
	env.Params = map[string]any{}
	env.EnsureTimestamp()
	return env
}

// TestHandleMessage_UnknownMethod_Unary 验证未命中 switch + IsStream=false → 走 handleUnary。
func TestHandleMessage_UnknownMethod_Unary(t *testing.T) {
	s, transport := newTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// chat.send 不在显式 switch 中，走 default → handleUnary
	env := makeTestEnvelope("chat.send", false)

	// 获取响应读取端
	recvCh, err := transport.Recv()
	if err != nil {
		t.Fatalf("获取接收通道失败: %v", err)
	}

	// 在 goroutine 中调用 handleMessage
	go s.handleMessage(ctx, env)

	// 从 RecvCh 读取响应
	select {
	case data := <-recvCh:
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatalf("响应 JSON 解码失败: %v", err)
		}
		resp := e2a.ResponseFromMap(m)
		if resp.RequestID != "test-req-1" {
			t.Errorf("RequestID = %q, 期望 %q", resp.RequestID, "test-req-1")
		}
		if resp.IsFinal != true {
			t.Errorf("IsFinal = %v, 期望 true", resp.IsFinal)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("超时：未收到响应")
	}
}

// TestHandleMessage_UnknownMethod_Stream 验证未命中 switch + IsStream=true → 走 handleStream。
func TestHandleMessage_UnknownMethod_Stream(t *testing.T) {
	s, transport := newTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// chat.send + IsStream=true，走 default → handleStream
	env := makeTestEnvelope("chat.send", true)

	recvCh, err := transport.Recv()
	if err != nil {
		t.Fatalf("获取接收通道失败: %v", err)
	}

	go s.handleMessage(ctx, env)

	// 从 RecvCh 读取流式响应（至少收到 stub chunk + terminal chunk）
	chunkCount := 0
	timeout := time.After(3 * time.Second)
	for {
		select {
		case <-recvCh:
			chunkCount++
			if chunkCount >= 2 {
				// 至少收到 stub chunk + terminal chunk
				return
			}
		case <-timeout:
			t.Fatalf("超时：仅收到 %d 个流式块，期望至少 2 个", chunkCount)
		}
	}
}

// TestHandleMessage_SessionList 验证命中 switch → handleSessionList。
func TestHandleMessage_SessionList(t *testing.T) {
	s, transport := newTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	env := makeTestEnvelope("session.list", false)

	recvCh, err := transport.Recv()
	if err != nil {
		t.Fatalf("获取接收通道失败: %v", err)
	}

	go s.handleMessage(ctx, env)

	select {
	case data := <-recvCh:
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatalf("响应 JSON 解码失败: %v", err)
		}
		resp := e2a.ResponseFromMap(m)
		if resp.RequestID != "test-req-1" {
			t.Errorf("RequestID = %q, 期望 %q", resp.RequestID, "test-req-1")
		}
		// handleSessionList 是 stub，返回 NOT_IMPLEMENTED（ok=false）
		// 验证收到了响应即可
		if resp.ResponseKind == "" {
			t.Error("ResponseKind 不应为空")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("超时：未收到响应")
	}
}

// TestHandleMessage_ChatCancel 验证 chat.interrupt → handleCancel。
func TestHandleMessage_ChatCancel(t *testing.T) {
	s, transport := newTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	env := makeTestEnvelope("chat.interrupt", false)

	recvCh, err := transport.Recv()
	if err != nil {
		t.Fatalf("获取接收通道失败: %v", err)
	}

	go s.handleMessage(ctx, env)

	select {
	case data := <-recvCh:
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatalf("响应 JSON 解码失败: %v", err)
		}
		resp := e2a.ResponseFromMap(m)
		if resp.RequestID != "test-req-1" {
			t.Errorf("RequestID = %q, 期望 %q", resp.RequestID, "test-req-1")
		}
		// handleCancel 返回 ok=true
		if resp.IsFinal != true {
			t.Errorf("IsFinal = %v, 期望 true", resp.IsFinal)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("超时：未收到响应")
	}
}

// TestWriteErrorResponse 验证错误响应写入 RecvCh。
func TestWriteErrorResponse(t *testing.T) {
	s, transport := newTestServer(t)

	recvCh, err := transport.Recv()
	if err != nil {
		t.Fatalf("获取接收通道失败: %v", err)
	}

	s.writeErrorResponse("req-err-1", "web", "测试错误", "TEST_ERROR")

	select {
	case data := <-recvCh:
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatalf("响应 JSON 解码失败: %v", err)
		}
		resp := e2a.ResponseFromMap(m)
		if resp.RequestID != "req-err-1" {
			t.Errorf("RequestID = %q, 期望 %q", resp.RequestID, "req-err-1")
		}
	case <-time.After(time.Second):
		t.Fatal("超时：未收到错误响应")
	}
}

// TestInjectACPCapabilities 验证 ACP 通道注入 acp_client_capabilities。
// Python agent_ws_server.py L803-810: setdefault("acp_client_capabilities", ...)。
func TestInjectACPCapabilities(t *testing.T) {
	s, _ := newTestServer(t)
	request := schema.NewAgentRequest("req-1", "acp", schema.ReqMethodInitialize, json.RawMessage(`{}`))
	envelope := e2a.NewE2AEnvelope()
	envelope.Params = map[string]any{
		"client_capabilities": map[string]any{"tools": true},
	}

	s.injectACPCapabilities(request, envelope)

	if request.Metadata == nil {
		t.Fatal("metadata 不应为 nil")
	}
	caps, ok := request.Metadata["acp_client_capabilities"]
	if !ok {
		t.Fatal("metadata 中应包含 acp_client_capabilities")
	}
	capsMap, ok := caps.(map[string]any)
	if !ok {
		t.Fatal("acp_client_capabilities 应为 map[string]any")
	}
	if tools, ok := capsMap["tools"]; !ok || tools != true {
		t.Error("acp_client_capabilities.tools 应为 true")
	}
}

// TestInjectACPCapabilities_setdefault不覆盖 已有 acp_client_capabilities 时不覆盖。
func TestInjectACPCapabilities_setdefault不覆盖(t *testing.T) {
	s, _ := newTestServer(t)
	request := schema.NewAgentRequest("req-1", "acp", schema.ReqMethodChatSend, json.RawMessage(`{}`))
	request.Metadata = map[string]any{
		"acp_client_capabilities": map[string]any{"tools": "preset"},
	}
	envelope := e2a.NewE2AEnvelope()
	envelope.Params = map[string]any{
		"client_capabilities": map[string]any{"tools": true},
	}

	s.injectACPCapabilities(request, envelope)

	caps := request.Metadata["acp_client_capabilities"].(map[string]any)
	if caps["tools"] != "preset" {
		t.Errorf("setdefault 应保留原值, got %v", caps["tools"])
	}
}

// TestInjectACPCapabilities_无params回退manager params 无能力时回退 GetClientCapabilities。
func TestInjectACPCapabilities_无params回退manager(t *testing.T) {
	s, _ := newTestServer(t)
	// manager 记录能力
	if _, err := s.agentManager.Initialize(context.Background(), "acp", map[string]any{
		"client_capabilities": map[string]any{"fs": true},
	}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	request := schema.NewAgentRequest("req-1", "acp", schema.ReqMethodChatSend, json.RawMessage(`{}`))
	envelope := e2a.NewE2AEnvelope()
	envelope.Params = map[string]any{}

	s.injectACPCapabilities(request, envelope)

	caps, ok := request.Metadata["acp_client_capabilities"]
	if !ok {
		t.Fatal("应回退注入 manager 能力")
	}
	capsMap := caps.(map[string]any)
	if capsMap["fs"] != true {
		t.Errorf("fs = %v", capsMap["fs"])
	}
}

// TestInjectACPCapabilities_无来源不注入 params 与 manager 均无能力。
func TestInjectACPCapabilities_无来源不注入(t *testing.T) {
	s, _ := newTestServer(t)
	request := schema.NewAgentRequest("req-1", "acp", schema.ReqMethodChatSend, json.RawMessage(`{}`))
	envelope := e2a.NewE2AEnvelope()

	s.injectACPCapabilities(request, envelope)

	if _, exists := request.Metadata["acp_client_capabilities"]; exists {
		t.Error("无来源时不应注入")
	}
}

// TestHandleMessage_BeforeChatHookParams回写 测试扩展修改 params 写回 request.Params
// （对齐 Python agent_ws_server.py _trigger_before_chat_request_hook：params 非 dict 归一化 + ctx 触发）
func TestHandleMessage_BeforeChatHookParams回写(t *testing.T) {
	// 注册扩展回调：验证钩子被触发且拿到 params map
	extensions.ResetInstance()
	fw := callback.NewCallbackFramework()
	reg, _ := extensions.CreateInstance(fw, map[string]any{}, nil)
	defer extensions.ResetInstance()

	gotParams := make(chan map[string]any, 1)
	reg.Register(extensions.AgentServerBeforeChatRequest, func(ctx context.Context, data map[string]any) any {
		if p, ok := data["params"].(map[string]any); ok {
			p["injected"] = true
			gotParams <- p
		}
		return nil
	}, 100)

	s, transport := newTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	env := e2a.NewE2AEnvelope()
	env.RequestID = "test-req-hook"
	env.Channel = "web"
	env.Method = "chat.send"
	env.IsStream = false
	env.Params = map[string]any{"query": "原始"}
	env.EnsureTimestamp()

	recvCh, err := transport.Recv()
	if err != nil {
		t.Fatalf("获取接收通道失败: %v", err)
	}

	go s.handleMessage(ctx, env)

	// 钩子应被触发（chat.send 命中门控）
	select {
	case p := <-gotParams:
		if p["injected"] != true || p["query"] != "原始" {
			t.Errorf("钩子收到的 params 不符: %v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("超时：before_chat_request 钩子未被触发")
	}

	// 响应正常返回（后续 handleUnary 正常分发）
	select {
	case <-recvCh:
	case <-time.After(2 * time.Second):
		t.Fatal("超时：未收到响应")
	}
}

// TestHandleMessage_BeforeChatHook_非聊天方法不触发 验证门控（session.list 不触发钩子）
func TestHandleMessage_BeforeChatHook_非聊天方法不触发(t *testing.T) {
	extensions.ResetInstance()
	fw := callback.NewCallbackFramework()
	reg, _ := extensions.CreateInstance(fw, map[string]any{}, nil)
	defer extensions.ResetInstance()

	var triggered atomic.Bool
	reg.Register(extensions.AgentServerBeforeChatRequest, func(ctx context.Context, data map[string]any) any {
		triggered.Store(true)
		return nil
	}, 100)

	s, transport := newTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	env := makeTestEnvelope("session.list", false)
	recvCh, err := transport.Recv()
	if err != nil {
		t.Fatalf("获取接收通道失败: %v", err)
	}
	go s.handleMessage(ctx, env)
	select {
	case <-recvCh:
	case <-time.After(2 * time.Second):
		t.Fatal("超时：未收到响应")
	}
	// session.list 不在 CHAT_SEND/RESUME/ANSWER 门控内，钩子不应被触发
	if triggered.Load() {
		t.Error("session.list 不应触发 before_chat_request 钩子")
	}
}

// TestHandleMessage_BeforeChatHook_Params非对象清洗 测试 params 为 JSON 数组时归一化为空 map
// （对齐 Python agent_ws_server.py L1044-1046：非 dict 时 request.params = {}）
func TestHandleMessage_BeforeChatHook_Params非对象清洗(t *testing.T) {
	extensions.ResetInstance()
	fw := callback.NewCallbackFramework()
	reg, _ := extensions.CreateInstance(fw, map[string]any{}, nil)
	defer extensions.ResetInstance()

	gotParams := make(chan map[string]any, 1)
	reg.Register(extensions.AgentServerBeforeChatRequest, func(ctx context.Context, data map[string]any) any {
		if p, ok := data["params"].(map[string]any); ok {
			gotParams <- p
		}
		return nil
	}, 100)

	s, transport := newTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	env := e2a.NewE2AEnvelope()
	env.RequestID = "test-req-arr"
	env.Channel = "web"
	env.Method = "chat.send"
	env.IsStream = false
	// params 为 nil（对应 Python params=None，非 dict）——
	// Go wire 层 E2AEnvelope.Params 为强类型 map，数组在 JSON 解码时已被拦截，
	// 可达的非 dict 路径即空 params：request.Params 为空 → params==nil → 归一化为 {}
	env.Params = nil
	env.EnsureTimestamp()

	recvCh, err := transport.Recv()
	if err != nil {
		t.Fatalf("获取接收通道失败: %v", err)
	}
	go s.handleMessage(ctx, env)

	// 钩子应收到清洗后的空 map（而非数组）
	select {
	case p := <-gotParams:
		if len(p) != 0 {
			t.Errorf("非对象 params 应被清洗为空 map, 实际: %v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("超时：before_chat_request 钩子未被触发")
	}

	select {
	case <-recvCh:
	case <-time.After(2 * time.Second):
		t.Fatal("超时：未收到响应")
	}
}

// TestHandleMessage_AgentRef回带 验证出站响应回填请求的 agent_ref
// （对齐 Python agent_ws_server.py:2611-2612 `if response.agent_ref is None:
// response.agent_ref = request.agent_ref` 全局语义；V2 设计 §6.3）。
func TestHandleMessage_AgentRef回带(t *testing.T) {
	s, transport := newTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	env := makeTestEnvelope("models.get", false)
	env.AgentRef = map[string]any{"id": "agent-x"}

	recvCh, err := transport.Recv()
	if err != nil {
		t.Fatalf("获取接收通道失败: %v", err)
	}

	go s.handleMessage(ctx, env)

	select {
	case data := <-recvCh:
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatalf("响应 JSON 解码失败: %v", err)
		}
		if m["agent_ref"] == nil {
			t.Fatalf("出站 wire 应携带回填的 agent_ref")
		}
		ref, ok := m["agent_ref"].(map[string]any)
		if !ok || ref["id"] != "agent-x" {
			t.Errorf("agent_ref = %v, 期望 id=agent-x", m["agent_ref"])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("超时：未收到响应")
	}
}
