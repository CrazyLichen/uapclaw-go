package agents

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	contextengine "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine"
	ceiface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/schema"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
)

// TestBuildPostCompactUsageSnapshot_归属与形态 D-8 回收：手动压缩快照带归属，
// request 段标记 manual_context_operation（Python build_context_usage_snapshot
// react_agent.py:1619-1714 + :1560）。
func TestBuildPostCompactUsageSnapshot_归属与形态(t *testing.T) {
	a := newEmitAgent(t)
	sess := &emitCaptureSession{testSessionFacade: &testSessionFacade{id: "sess-1"}}
	modelCtx := newTestModelCtx(t)

	attribution := map[string]any{
		"team_id":       "team-1",
		"member_name":   "coder-A",
		"agent_path":    []string{"main", "members", "coder-A"},
		"invocation_id": "inv-1",
	}
	payload, err := a.BuildPostCompactUsageSnapshot(context.Background(), sess, modelCtx,
		"sess-1-compact-1", attribution)
	require.NoError(t, err)
	require.NotNil(t, payload)

	// 阶段与归属
	assert.Equal(t, "post_compact", payload["phase"])
	// 归属字段齐套（attribution 注入 → 快照逐字段携带）
	assert.Equal(t, "team-1", payload["team_id"])
	assert.Equal(t, "coder-A", payload["member_name"])
	assert.Equal(t, []any{"main", "members", "coder-A"}, payload["agent_path"])
	assert.Equal(t, "inv-1", payload["invocation_id"])
	assert.Equal(t, "emit-agent", payload["agent_id"], "agent_id 兜底 card.ID")

	// kv_cache.request 段：post_compact 形态（Python :1560 manual_context_operation）
	kvCache, ok := payload["kv_cache"].(map[string]any)
	require.True(t, ok, "kv_cache 四段应在案")
	request, ok := kvCache["request"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "not_reported", request["status"])
	assert.Equal(t, "manual_context_operation", request["source"])

	// request_id 覆盖为命令 request id（Python :1672-1678）
	assert.Equal(t, "sess-1-compact-1", payload["request_id"])
}

// TestBuildPostCompactUsageSnapshot_NilModelContext 无上下文返回 nil（Python context None → None）
func TestBuildPostCompactUsageSnapshot_NilModelContext(t *testing.T) {
	a := newEmitAgent(t)
	sess := &emitCaptureSession{testSessionFacade: &testSessionFacade{id: "sess-1"}}
	payload, err := a.BuildPostCompactUsageSnapshot(context.Background(), sess, nil, "r", nil)
	require.NoError(t, err)
	assert.Nil(t, payload)
}

// TestBuildPostCompactUsageSnapshot_不写流 手动路径不发流帧、不记会话聚合
// （Python emit_stream=False + record_session_usage=False）。
func TestBuildPostCompactUsageSnapshot_不写流(t *testing.T) {
	a := newEmitAgent(t)
	sess := &emitCaptureSession{testSessionFacade: &testSessionFacade{id: "sess-1"}}
	modelCtx := newTestModelCtx(t)
	_, err := a.BuildPostCompactUsageSnapshot(context.Background(), sess, modelCtx, "r", nil)
	require.NoError(t, err)
	assert.Empty(t, sess.written, "手动路径不应写流帧")
}

// newTestModelCtx 构造真实上下文引擎的 ModelContext（含 TokenCounter 能力面）。
func newTestModelCtx(t *testing.T) ceiface.ModelContext {
	t.Helper()
	engine := contextengine.NewContextEngine(schema.NewContextEngineConfig())
	sess := &emitCaptureSession{testSessionFacade: &testSessionFacade{id: "sess-1"}}
	modelCtx, err := engine.CreateContext(context.Background(), "default_context_id", sess)
	require.NoError(t, err)
	require.NotNil(t, modelCtx)
	require.NotNil(t, modelCtx)
	return modelCtx
}

// 编译期断言：ReActAgent 满足 adapter 侧窄接口签名（D-8 能力探测前提；
// adapter 包不能反向 import agents，此处以同形状接口保证签名一致）。
type postCompactUsageSnapshotterShape interface {
	BuildPostCompactUsageSnapshot(ctx context.Context, session sessioninterfaces.SessionFacade,
		modelCtx ceiface.ModelContext, requestID string, attribution map[string]any) (map[string]any, error)
}

var _ postCompactUsageSnapshotterShape = (*ReActAgent)(nil)
