package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// setupWorkflowDispatchConfig 临时数据目录 + config.yaml embed 段 + httptest 假
// embedding 端点（诊断装配真实链前提，31.9 套件同款形态）。
func setupWorkflowDispatchConfig(t *testing.T) {
	t.Helper()
	embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		data := make([]map[string]any, len(req.Input))
		for i := range req.Input {
			data[i] = map[string]any{"index": i, "embedding": []float64{0.1, 0.2, 0.3, 0.4}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "model": "test-embed"})
	}))
	t.Cleanup(embedSrv.Close)

	// 非登记临时目录（TempDir RemoveAll 与 chroma/sqlite 异步落盘竞速——
	// kbadmin 分块套件同款已知坑）
	dataDir, err := os.MkdirTemp("", "wf-dispatch-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dataDir) })
	require.NoError(t, os.MkdirAll(filepath.Join(dataDir, "config"), 0o755))
	yaml := "workspace:\n  path: " + dataDir + "\nembed:\n  embed_api_key: k\n  embed_base_url: " +
		embedSrv.URL + "\n  embed_model: test-embed\nmodels:\n  defaults: []\n"
	require.NoError(t, os.WriteFile(filepath.Join(dataDir, "config", "config.yaml"), []byte(yaml), 0o644))
	t.Setenv("UAPCLAW_DATA_DIR", dataDir)
	// Setenv 后必须重置路径缓存，否则 WorkspaceDir() 仍返回缓存旧路径
	// （曾指向共享 ~/.uapclaw——常驻应用持 bleve bolt 锁时装配永久挂死）
	pathutil.ResetCache()
	t.Cleanup(pathutil.ResetCache)
}

// TestIsWorkflowModeChatSend 分流判据表驱动：mode 命中/未命中/无会话/非 chat.send。
func TestIsWorkflowModeChatSend(t *testing.T) {
	setupWorkflowDispatchConfig(t)
	sid := "wf-mode-sess-1"
	mode := "agent.workflow.diagnosis"
	session.UpdateSessionMetadata(session.SessionMetadataUpdate{SessionID: sid, Mode: &mode})

	wfReq := &schema.AgentRequest{ReqMethod: schema.ReqMethodChatSend, SessionID: &sid}
	assert.True(t, isWorkflowModeChatSend(wfReq))

	normal := "normal-sess-1"
	nmode := "agent.single_agent.chat"
	session.UpdateSessionMetadata(session.SessionMetadataUpdate{SessionID: normal, Mode: &nmode})
	normalReq := &schema.AgentRequest{ReqMethod: schema.ReqMethodChatSend, SessionID: &normal}
	assert.False(t, isWorkflowModeChatSend(normalReq), "普通模式不走 runner")

	noSess := &schema.AgentRequest{ReqMethod: schema.ReqMethodChatSend}
	assert.False(t, isWorkflowModeChatSend(noSess), "无 SessionID 不走 runner")

	other := "other-sess-1"
	histReq := &schema.AgentRequest{ReqMethod: schema.ReqMethodHistoryGet, SessionID: &other}
	_ = histReq
	assert.False(t, isWorkflowModeChatSend(&schema.AgentRequest{ReqMethod: schema.ReqMethodHistoryGet, SessionID: &other}),
		"非 chat.send 不走 runner")
}

// TestHandleWorkflowChatSend_分流不进普通对话链 workflow mode chat.send 经 runner
// 执行：系统库就绪（装配期 upsert）+ 交互卡下行；用户消息按普通机制落盘
// （role=user + AutoTitle 联动），runner 白名单外的 assistant 帧不落。
func TestHandleWorkflowChatSend_分流不进普通对话链(t *testing.T) {
	setupWorkflowDispatchConfig(t)
	ResetKBDomainForTest()
	ResetDiagnosisRunnerForTest()
	t.Cleanup(func() { ResetKBDomainForTest(); ResetDiagnosisRunnerForTest() })

	sid := "wf-dispatch-sess"
	mode := "agent.workflow.diagnosis"
	session.UpdateSessionMetadata(session.SessionMetadataUpdate{SessionID: sid, Mode: &mode})
	// UpdateSessionMetadata 异步写盘：等 metadata.json 落盘后再触发分流，
	// 否则 SyncSessionRequestMetadata 读盘 nil 走兜底新建（生产路径元数据
	// 建会话时同步落盘，无此窗口）
	require.Eventually(t, func() bool {
		return session.ReadSessionMetadata(session.GetSessionsDir(), sid) != nil
	}, 3*time.Second, 20*time.Millisecond, "setup 元数据应落盘")

	// 真实 AgentServer 最小形态（writeChunk/sendToGateway 经 test transport；
	// 既有 server 测试同款构造助手，若无需则用空 AgentServer——下行经 writeChunk
	// 需要 transport，测试断言以历史/系统库为准，chunk 断言在 runtime 层已覆盖）
	s := &AgentServer{}
	req := &schema.AgentRequest{
		RequestID: "req-wf-1", ChannelID: "web", SessionID: &sid,
		ReqMethod: schema.ReqMethodChatSend,
		Params:    []byte(`{"title":"收不到消息","query":"发送后无响应"}`),
		Metadata:  map[string]any{"user_id": "iwo-user"},
		IsStream:  true,
	}
	s.HandleWorkflowChatSend(context.Background(), req)

	// 系统库就绪断言（装配期 upsert 生效——触发权在诊断域的核心证据）
	d := getKBDomain()
	require.NotNil(t, d)
	_, err := d.KB.Get(kbadmin.SystemHistoryKBID)
	require.NoError(t, err, "诊断装配应已驱动系统库创建")

	// 用户消息按普通机制落盘：等异步 history/metadata worker 刷盘后读 history.json
	require.True(t, session.FlushHistoryQueue(5), "history 队列应刷盘")
	require.True(t, session.FlushMetadataQueue(5), "metadata 队列应刷盘")
	hist, err := session.ReadHistoryRecords(sid)
	require.NoError(t, err)
	var userRec map[string]any
	for _, item := range hist {
		if item["role"] == "user" && item["content"] == "发送后无响应" {
			userRec = item
		}
	}
	require.NotNil(t, userRec, "用户消息应落 history.json（role=user, content=query）")
	assert.Equal(t, "agent.workflow.diagnosis", userRec["mode"], "user 记录携带诊断模式")

	// AutoTitle 联动：会话标题应从首条用户消息自动生成
	meta := session.ReadSessionMetadata(session.GetSessionsDir(), sid)
	require.NotNil(t, meta)
	assert.Equal(t, session.AutoTitle("发送后无响应"), meta["title"],
		"AutoTitle 应随 user 记录落盘联动触发（不再未命名）")

	// 请求级元数据同步（2026-12 勘误二）：channel_id 首次锁定 + chat 轮次
	// 时间戳刷新——否则被侧栏 project.get_sessions 的 channel_id!="web"
	// 硬过滤排除（任务列表看不到诊断会话）
	assert.Equal(t, "web", meta["channel_id"], "channel_id 应随分流同步首次锁定")
	assert.Equal(t, "iwo-user", meta["user_id"], "user_id 应随分流同步首次锁定")
	_, hasLastUserMsgAt := meta["last_user_message_at"]
	assert.True(t, hasLastUserMsgAt, "last_user_message_at 应随 chat 轮次刷新")
	assert.GreaterOrEqual(t, meta["last_message_at"], meta["created_at"],
		"IsChatTurn 应刷新 last_message_at")

	// 空载荷 send → 提示帧不 panic
	req2 := &schema.AgentRequest{RequestID: "req-wf-2", ChannelID: "web", SessionID: &sid,
		ReqMethod: schema.ReqMethodChatSend, Params: []byte(`{}`)}
	s.HandleWorkflowChatSend(context.Background(), req2)
}
