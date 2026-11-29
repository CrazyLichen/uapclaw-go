package kbadmin

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	fembedding "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// newTestDomain 构造真实链 Domain（真实 SQLite + 真实 Chroma 本地向量库）
func newTestDomain(t *testing.T) *Domain {
	t.Helper()
	st := newTestStore(t)
	d, err := NewDomain(st, NewRetrievalKBFactory(t.TempDir()))
	require.NoError(t, err)
	return d
}

// TestIsKBMethod 测试方法族前缀判定
func TestIsKBMethod(t *testing.T) {
	require.True(t, IsKBMethod("kb.kb.list"))
	require.True(t, IsKBMethod("kb.search.test"))
	require.False(t, IsKBMethod("session.list"))
	require.False(t, IsKBMethod(""))
}

// TestHandleKBRequest_KBCreateGetListDelete 测试 kb.kb 五个已实现方法全链
func TestHandleKBRequest_KBCreateGetListDelete(t *testing.T) {
	d := newTestDomain(t)
	// create
	resp := HandleKBRequest(d, &schema.AgentRequest{
		RequestID: "r1", ChannelID: "c1",
		ReqMethod: schema.ReqMethodKBKBCreate,
		Params:    []byte(`{"id":"kb1","name":"测试库"}`),
	})
	require.True(t, resp.OK)
	require.Equal(t, "测试库", resp.Payload["kb"].(map[string]any)["name"])
	// get
	resp = HandleKBRequest(d, &schema.AgentRequest{
		RequestID: "r2", ReqMethod: schema.ReqMethodKBKBGet,
		Params: []byte(`{"id":"kb1"}`),
	})
	require.True(t, resp.OK)
	// list
	resp = HandleKBRequest(d, &schema.AgentRequest{
		RequestID: "r3", ReqMethod: schema.ReqMethodKBKBList, Params: []byte(`{}`),
	})
	require.True(t, resp.OK)
	require.Len(t, resp.Payload["kbs"].([]any), 1)
	// update
	resp = HandleKBRequest(d, &schema.AgentRequest{
		RequestID: "r4", ReqMethod: schema.ReqMethodKBKBUpdate,
		Params: []byte(`{"id":"kb1","name":"改名","pinned":true}`),
	})
	require.True(t, resp.OK)
	// delete
	resp = HandleKBRequest(d, &schema.AgentRequest{
		RequestID: "r5", ReqMethod: schema.ReqMethodKBKBDelete,
		Params: []byte(`{"id":"kb1"}`),
	})
	require.True(t, resp.OK)
}

// TestHandleKBRequest_GetNotFound 测试 get 不存在返回 KB_NOT_FOUND
func TestHandleKBRequest_GetNotFound(t *testing.T) {
	d := newTestDomain(t)
	resp := HandleKBRequest(d, &schema.AgentRequest{
		RequestID: "r1", ReqMethod: schema.ReqMethodKBKBGet,
		Params: []byte(`{"id":"nope"}`),
	})
	require.False(t, resp.OK)
	require.Equal(t, ErrCodeKBNotFound, resp.Payload["error_code"])
}

// TestHandleKBRequest_未实现方法 测试剩余未实现方法返回 KB_NOT_IMPLEMENTED
// （30.5 已实现 kb.doc.upload；30.6c 已摘除 doc.delete/batch/update/batch_reparse/
// import_manual/import_url，本用例改用 preview 承载）
func TestHandleKBRequest_未实现方法(t *testing.T) {
	d := newTestDomain(t)
	resp := HandleKBRequest(d, &schema.AgentRequest{
		RequestID: "r1", ReqMethod: schema.ReqMethodKBDocPreview, Params: []byte(`{}`),
	})
	require.False(t, resp.OK)
	require.Equal(t, ErrCodeKBNotImplemented, resp.Payload["error_code"])
}

// TestHandleKBRequest_未实现全族覆盖 测试剩余未实现方法逐一返回 KB_NOT_IMPLEMENTED
// （30.2 已摘除：kb.doc.list/get/reparse/cancel_parse、kb.task.progress/subscribe；
// 30.6a 已摘除 chunk 族六端点与 chunker.preview；30.7 已摘除 kb.kb.pin/statistics）
func TestHandleKBRequest_未实现全族覆盖(t *testing.T) {
	d := newTestDomain(t)
	t.Cleanup(d.Stop)
	methods := []schema.ReqMethod{
		schema.ReqMethodKBDocPreview,
	}
	for _, m := range methods {
		resp := HandleKBRequest(d, &schema.AgentRequest{RequestID: "r", ReqMethod: m, Params: []byte(`{}`)})
		require.False(t, resp.OK, "method %s 应未实现", m)
		require.Equal(t, ErrCodeKBNotImplemented, resp.Payload["error_code"], "method %s", m)
	}
}

// TestHandleKBRequest_DocListGet 文档列表与详情
func TestHandleKBRequest_DocListGet(t *testing.T) {
	d := newTestDomain(t)
	t.Cleanup(d.Stop)
	_ = d.KB.store.KB().Create(&KBInfo{ID: "kb-1", Name: "n", Type: "document", CreatedAt: 1, UpdatedAt: 1})
	_ = d.KB.store.Doc().Create(&KBDoc{ID: "d1", KBID: "kb-1", FileName: "a.txt", ParseStatus: "completed", CreatedAt: 1, UpdatedAt: 1})
	resp := HandleKBRequest(d, &schema.AgentRequest{RequestID: "r",
		ReqMethod: schema.ReqMethodKBDocList, Params: []byte(`{"kb_id":"kb-1"}`)})
	require.True(t, resp.OK, "%v", resp.Payload)
	resp = HandleKBRequest(d, &schema.AgentRequest{RequestID: "r",
		ReqMethod: schema.ReqMethodKBDocGet, Params: []byte(`{"id":"d1"}`)})
	require.True(t, resp.OK, "%v", resp.Payload)
	resp = HandleKBRequest(d, &schema.AgentRequest{RequestID: "r",
		ReqMethod: schema.ReqMethodKBDocGet, Params: []byte(`{"id":"nope"}`)})
	require.False(t, resp.OK)
	require.Equal(t, ErrCodeKBNotFound, resp.Payload["error_code"])
}

// TestHandleKBRequest_ReparseCancelParse 重解析与取消分发
func TestHandleKBRequest_ReparseCancelParse(t *testing.T) {
	d := newTestDomain(t)
	t.Cleanup(d.Stop)
	_ = d.KB.store.KB().Create(&KBInfo{ID: "kb-1", Name: "n", Type: "document", CreatedAt: 1, UpdatedAt: 1})
	_ = d.KB.store.Doc().Create(&KBDoc{ID: "d1", KBID: "kb-1", FileName: "a.txt", ParseStatus: "failed", CreatedAt: 1, UpdatedAt: 1})
	resp := HandleKBRequest(d, &schema.AgentRequest{RequestID: "r",
		ReqMethod: schema.ReqMethodKBDocReparse, Params: []byte(`{"doc_id":"d1"}`)})
	require.True(t, resp.OK, "%v", resp.Payload)
	// 处理中的任务可取消（无 worker 注册取消 → DAO 直接标 cancelled）
	_ = d.KB.store.Task().Create(&KBTask{ID: "t1", DocID: "d1", KBID: "kb-1", Status: "pending", CreatedAt: 1})
	resp = HandleKBRequest(d, &schema.AgentRequest{RequestID: "r",
		ReqMethod: schema.ReqMethodKBDocCancelParse, Params: []byte(`{"task_id":"t1"}`)})
	require.True(t, resp.OK, "%v", resp.Payload)
}

// TestHandleKBRequest_TaskProgressFanout kb.task.progress 全量对齐 + 提交渠道
// 自动登记扇出（30.8 偏差：kb.task.subscribe 显式注册已摘除）
func TestHandleKBRequest_TaskProgressFanout(t *testing.T) {
	d := newTestDomain(t)
	t.Cleanup(d.Stop)
	_ = d.KB.store.Task().Create(&KBTask{ID: "t1", DocID: "d1", KBID: "kb-1",
		Status: "completed", Progress: 100, CreatedAt: 1, FinishedAt: 2})
	resp := HandleKBRequest(d, &schema.AgentRequest{RequestID: "r",
		ReqMethod: schema.ReqMethodKBTaskProgress, Params: []byte(`{"task_ids":["t1"]}`)})
	require.True(t, resp.OK, "%v", resp.Payload)
	// kb.* 请求入口统一触达刷新（D-30-8-5）：上面 progress 请求的 ChannelID
	// 已自动登记；换一个渠道直调等价入口验证扇出可达
	d.registerTaskChannel("ch-1")
	// 登记后事件扇出经注入的 push 函数可达（入口 progress 请求的空串渠道
	// 也已登记，两个渠道各收一条；此处只断言 ch-1 的那条）
	var got []TaskEvent
	d.SetPushFunc(func(channelID string, e TaskEvent) {
		if channelID == "ch-1" {
			got = append(got, e)
		}
	})
	d.Sink.EmitStatus(&ParseJob{TaskID: "t1", DocID: "d1", KBID: "kb-1"}, "completed", "")
	require.Len(t, got, 1)
	require.Equal(t, "t1", got[0].TaskID)
}

// TestRegisterTaskChannel_触达刷新与TTL清理 D-30-8-5：入口请求刷新 lastSeen；
// cleanupStaleTaskChannels 剔除超龄渠道，刷新后渠道保留
func TestRegisterTaskChannel_触达刷新与TTL清理(t *testing.T) {
	d := newTestDomain(t)
	t.Cleanup(d.Stop)
	// kb.* 请求入口统一触达刷新
	resp := HandleKBRequest(d, &schema.AgentRequest{RequestID: "r",
		ReqMethod: schema.ReqMethodKBTaskProgress, Params: []byte(`{}`)})
	require.True(t, resp.OK)
	d.subMu.Lock()
	fresh := d.subscribers[""] // AgentRequest 无 ChannelID → 空串渠道
	require.Contains(t, d.subscribers, "")
	d.subMu.Unlock()
	require.Greater(t, fresh, int64(0))

	// 手工注入两个渠道：一个超龄、一个新鲜
	d.subMu.Lock()
	d.subscribers["stale"] = time.Now().Add(-taskChannelTTL - time.Minute).Unix()
	d.subscribers["live"] = time.Now().Unix()
	d.subMu.Unlock()
	d.cleanupStaleTaskChannels(taskChannelTTL)
	d.subMu.Lock()
	require.NotContains(t, d.subscribers, "stale")
	require.Contains(t, d.subscribers, "live")
	require.Contains(t, d.subscribers, "")
	d.subMu.Unlock()

	// 剔除后该渠道不再收到扇出
	var targets []string
	d.SetPushFunc(func(channelID string, e TaskEvent) { targets = append(targets, channelID) })
	d.Sink.EmitStatus(&ParseJob{TaskID: "t1", DocID: "d1", KBID: "kb-1"}, "completed", "")
	require.NotContains(t, targets, "stale")
}

// TestHandleKBRequest_未知方法 测试分发 default 分支
func TestHandleKBRequest_未知方法(t *testing.T) {
	d := newTestDomain(t)
	resp := HandleKBRequest(d, &schema.AgentRequest{
		RequestID: "r1", ReqMethod: "kb.unknown.x", Params: []byte(`{}`),
	})
	require.False(t, resp.OK)
	require.Equal(t, ErrCodeKBInternal, resp.Payload["error_code"])
}

// 编译期引用守卫（context 导入占位，后续批次 respond 助手使用）
var _ = context.Background

// TestBootstrapErrorResponse 测试装配失败响应构造
func TestBootstrapErrorResponse(t *testing.T) {
	resp := BootstrapErrorResponse(&schema.AgentRequest{RequestID: "r1", ChannelID: "c1"})
	require.False(t, resp.OK)
	require.Equal(t, ErrCodeKBInternal, resp.Payload["error_code"])
	require.Equal(t, "r1", resp.RequestID)
}

// TestHandleKBRequest_Chunk族真链 chunk 族端点经分发真链可用
// （冲突码附 latest_revision / 成功链 / list / preview / delete）
func TestHandleKBRequest_Chunk族真链(t *testing.T) {
	d := newTestDomain(t)
	t.Cleanup(d.Stop)
	ctx := context.Background()
	// 建 KB（登记 factory config，默认 chroma provider）
	resp := HandleKBRequest(d, &schema.AgentRequest{
		RequestID: "r0", ReqMethod: schema.ReqMethodKBKBCreate,
		Params: []byte(`{"id":"kbc","name":"分块测试库","config_json":"{}"}`),
	})
	require.True(t, resp.OK, "create: %v", resp.Payload)

	// 嵌入替身装配（外部 LLM API 边界）
	orig := chunkEmbedFactory
	chunkEmbedFactory = func(KBConfig) (fembedding.BaseEmbedding, error) { return &fakeSvcEmbed{}, nil }
	t.Cleanup(func() { chunkEmbedFactory = orig })

	// 种子 chunk（台账 + 向量库）
	require.NoError(t, d.Chunk.store.Chunk().CreateMeta(&KBChunkMeta{
		ID: "hc1", DocID: "d1", KBID: "kbc", ChunkType: "text", Enabled: true, Revision: 1}))
	idx, err := d.Chunk.kbFactory.CreateIndexer(ctx, "kbc")
	require.NoError(t, err)
	ok, err := idx.BuildIndex(ctx,
		[]common.TextChunk{{ID: "hc1", Text: "原始正文", DocID: "d1",
			Metadata: map[string]any{"kb_id": "kbc", "enabled": true}}},
		common.IndexConfig{IndexName: "kb_kbc_chunks", IndexType: "vector"},
		&fakeSvcEmbed{})
	require.NoError(t, err)
	require.True(t, ok)

	// update 冲突：附 latest_revision
	resp = HandleKBRequest(d, &schema.AgentRequest{
		RequestID: "r1", ReqMethod: schema.ReqMethodKBChunkUpdate,
		Params: []byte(`{"chunk_id":"hc1","text":"x","revision":99,"kb_id":"kbc"}`),
	})
	require.False(t, resp.OK)
	require.Equal(t, ErrCodeChunkRevisionConflict, resp.Payload["error_code"])
	require.EqualValues(t, 1, resp.Payload["latest_revision"])

	// update 成功：revision+1
	resp = HandleKBRequest(d, &schema.AgentRequest{
		RequestID: "r2", ReqMethod: schema.ReqMethodKBChunkUpdate,
		Params: []byte(`{"chunk_id":"hc1","text":"分发层新文","revision":1,"kb_id":"kbc"}`),
	})
	require.True(t, resp.OK, "update: %v", resp.Payload)
	chunk := resp.Payload["chunk"].(map[string]any)
	require.EqualValues(t, 2, chunk["revision"])

	// list：正文回查为编辑后文本
	resp = HandleKBRequest(d, &schema.AgentRequest{
		RequestID: "r3", ReqMethod: schema.ReqMethodKBChunkList,
		Params: []byte(`{"kb_id":"kbc","doc_id":"d1"}`),
	})
	require.True(t, resp.OK)
	chunks := resp.Payload["chunks"].([]any)
	require.Len(t, chunks, 1)
	require.Equal(t, "分发层新文", chunks[0].(map[string]any)["text"])

	// revisions：编辑前快照在列
	resp = HandleKBRequest(d, &schema.AgentRequest{
		RequestID: "r4", ReqMethod: schema.ReqMethodKBChunkRevisions,
		Params: []byte(`{"chunk_id":"hc1"}`),
	})
	require.True(t, resp.OK)
	require.Len(t, resp.Payload["revisions"].([]any), 1)

	// preview：无状态试切
	resp = HandleKBRequest(d, &schema.AgentRequest{
		RequestID: "r5", ReqMethod: schema.ReqMethodKBChunkerPreview,
		Params: []byte(`{"text":"一二三四五六七八九十重复内容重复内容重复内容","chunk_size":10,"chunk_overlap":2}`),
	})
	require.True(t, resp.OK, "preview: %v", resp.Payload)

	// delete：向量库 + 台账双删
	resp = HandleKBRequest(d, &schema.AgentRequest{
		RequestID: "r6", ReqMethod: schema.ReqMethodKBChunkDelete,
		Params: []byte(`{"chunk_id":"hc1"}`),
	})
	require.True(t, resp.OK)
	_, err = d.Chunk.store.Chunk().GetMeta("hc1")
	require.ErrorIs(t, err, ErrChunkNotFound)
}

// TestHandleKBRequest_ChunkNotFound 不存在 chunk → CHUNK_NOT_FOUND
func TestHandleKBRequest_ChunkNotFound(t *testing.T) {
	d := newTestDomain(t)
	t.Cleanup(d.Stop)
	resp := HandleKBRequest(d, &schema.AgentRequest{
		RequestID: "r1", ReqMethod: schema.ReqMethodKBChunkDelete,
		Params: []byte(`{"chunk_id":"ghost"}`),
	})
	require.False(t, resp.OK)
	require.Equal(t, ErrCodeChunkNotFound, resp.Payload["error_code"])
}

// TestHandleKBRequest_SearchTest 30.6b：kb.search.test 分发全链
func TestHandleKBRequest_SearchTest(t *testing.T) {
	d := newTestDomain(t)
	t.Cleanup(d.Stop)
	// 种库 + 语料（真实 chroma collection）
	require.NoError(t, d.KB.store.KB().Create(&KBInfo{ID: "kbc", Name: "n", Type: "document"}))
	require.NoError(t, d.KB.kbFactory.CreateCollection(context.Background(), "kbc", "{}"))
	origC, origK := chunkEmbedFactory, kbEmbedFactory
	chunkEmbedFactory = func(KBConfig) (fembedding.BaseEmbedding, error) { return &fakeSvcEmbed{}, nil }
	kbEmbedFactory = func(KBConfig) (fembedding.BaseEmbedding, error) { return &fakeSvcEmbed{}, nil }
	t.Cleanup(func() { chunkEmbedFactory = origC; kbEmbedFactory = origK })
	idx, err := d.KB.kbFactory.CreateIndexer(context.Background(), "kbc")
	require.NoError(t, err)
	ok, err := idx.BuildIndex(context.Background(), []common.TextChunk{
		{ID: "hc1", Text: "检索测试语料退款", DocID: "d1",
			Metadata: map[string]any{"kb_id": "kbc", "chunk_id": "hc1", "doc_id": "d1"}},
	}, common.IndexConfig{IndexName: "kb_kbc_chunks", IndexType: "vector"}, &fakeSvcEmbed{})
	require.NoError(t, err)
	require.True(t, ok)

	// OK 路径
	resp := HandleKBRequest(d, &schema.AgentRequest{RequestID: "r1",
		ReqMethod: schema.ReqMethodKBSearchTest,
		Params:    []byte(`{"kb_id":"kbc","query":"检索测试语料退款","top_k":3}`)})
	require.True(t, resp.OK, "%v", resp.Payload)
	hits := resp.Payload["hits"].([]any)
	require.NotEmpty(t, hits)

	// KB 不存在
	resp = HandleKBRequest(d, &schema.AgentRequest{RequestID: "r2",
		ReqMethod: schema.ReqMethodKBSearchTest,
		Params:    []byte(`{"kb_id":"nope","query":"x","top_k":3}`)})
	require.False(t, resp.OK)
	require.Equal(t, ErrCodeKBNotFound, resp.Payload["error_code"])
}
