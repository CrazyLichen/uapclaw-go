package kbadmin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	llm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"time"

	"github.com/stretchr/testify/require"

	fembedding "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/indexer"
)

// newTestService 构造真实链 Service（真实 SQLite + 真实 retrieval Chroma
// 本地持久化向量库，与 13.27 simple_kb 真链同款组件，禁替身）
func newTestService(t *testing.T) *KBService {
	t.Helper()
	st := newTestStore(t)
	svc, err := NewKBService(st, NewRetrievalKBFactory(t.TempDir()))
	require.NoError(t, err)
	return svc
}

// TestKBService_Create_真实编排 测试 create 写 DAO 并经 retrieval 建 collection
func TestKBService_Create_真实编排(t *testing.T) {
	svc := newTestService(t)
	kb, err := svc.Create(context.Background(), "kb1", "测试库", "document", "{}", "/")
	require.NoError(t, err)
	require.Equal(t, "kb1", kb.ID)

	// DAO 侧已落
	got, err := svc.store.KB().Get("kb1")
	require.NoError(t, err)
	require.Equal(t, "测试库", got.Name)

	// 向量库侧 collection 已建（工厂登记在册，本地 chroma 持久目录存在）
	require.True(t, svc.kbFactory.Has("kb1"))
}

// TestKBService_Create_向量库失败回滚 测试 collection 创建失败时 DAO 行回滚
func TestKBService_Create_向量库失败回滚(t *testing.T) {
	st := newTestStore(t)
	// 空数据目录路径 → chroma 构造期真实失败
	svc, err := NewKBService(st, NewRetrievalKBFactory(""))
	require.NoError(t, err)
	_, err = svc.Create(context.Background(), "kb1", "测试库", "document", "{}", "/")
	require.Error(t, err)
	_, err = st.KB().Get("kb1")
	require.ErrorIs(t, err, ErrKBNotFound)
}

// TestKBService_Delete_双向清理 测试 delete 同时清 collection 与 DAO
func TestKBService_Delete_双向清理(t *testing.T) {
	svc := newTestService(t)
	_, err := svc.Create(context.Background(), "kb1", "测试库", "document", "{}", "/")
	require.NoError(t, err)
	require.NoError(t, svc.Delete(context.Background(), "kb1"))
	_, err = svc.store.KB().Get("kb1")
	require.ErrorIs(t, err, ErrKBNotFound)
	require.False(t, svc.kbFactory.Has("kb1"))
}

// TestKBService_UpdateAndList 测试 update/list 纯 DAO
func TestKBService_UpdateAndList(t *testing.T) {
	svc := newTestService(t)
	_, err := svc.Create(context.Background(), "kb1", "测试库", "document", "{}", "/")
	require.NoError(t, err)
	kb, err := svc.Get("kb1")
	require.NoError(t, err)
	kb.Pinned = true
	updated, err := svc.Update(kb)
	require.NoError(t, err)
	require.True(t, updated.Pinned)
	list, err := svc.List()
	require.NoError(t, err)
	require.Len(t, list, 1)
}

// TestKBService_GetNotFound 测试不存在返回 ErrKBNotFound
func TestKBService_GetNotFound(t *testing.T) {
	svc := newTestService(t)
	_, err := svc.Get("nope")
	require.ErrorIs(t, err, ErrKBNotFound)
}

// TestKBService_Create_graph类型 graph 库同源建 collection（triple 索引在解析期建）
func TestKBService_Create_graph类型(t *testing.T) {
	svc := newTestService(t)
	kb, err := svc.Create(context.Background(), "kg-1", "图库", "graph", "{}", "/")
	require.NoError(t, err)
	require.Equal(t, "graph", kb.Type)
	require.True(t, svc.kbFactory.Has("kg-1"))
}

// TestKBService_Create_未知类型拒单 30.2 只收 document/graph/multi
func TestKBService_Create_未知类型拒单(t *testing.T) {
	svc := newTestService(t)
	_, err := svc.Create(context.Background(), "x", "n", "faq", "{}", "/")
	require.Error(t, err)
	_, err = svc.store.KB().Get("x")
	require.ErrorIs(t, err, ErrKBNotFound)
}

// TestKBService_Create_MultiKB聚合配置 multi 只落库不建 collection，config 须可解析
func TestKBService_Create_MultiKB聚合配置(t *testing.T) {
	svc := newTestService(t)
	_, err := svc.Create(context.Background(), "multi-1", "聚合", "multi", `{"sub_kb_ids":["sub-1"]}`, "/")
	require.NoError(t, err)
	require.False(t, svc.kbFactory.Has("multi-1"))
	// 坏 JSON 拒单
	_, err = svc.Create(context.Background(), "multi-2", "聚合", "multi", "{bad", "/")
	require.Error(t, err)
}

// TestKBService_Delete_MultiKB级联引用检查 被聚合引用的子库不得直接删除
func TestKBService_Delete_MultiKB级联引用检查(t *testing.T) {
	svc := newTestService(t)
	_, err := svc.Create(context.Background(), "sub-1", "子库", "document", "{}", "/")
	require.NoError(t, err)
	_, err = svc.Create(context.Background(), "multi-1", "聚合", "multi", `{"sub_kb_ids":["sub-1"]}`, "/")
	require.NoError(t, err)
	// 引用中 → 拒删
	require.Error(t, svc.Delete(context.Background(), "sub-1"))
	// 聚合库可删
	require.NoError(t, svc.Delete(context.Background(), "multi-1"))
	// 引用解除后子库可删
	require.NoError(t, svc.Delete(context.Background(), "sub-1"))
}

// TestCloseAll_缓存逐出后可重建 域停机清理链回归：CloseAll 后同 kbID 可重新
// CreateIndexer（新 client），且旧实例已 Close
func TestCloseAll_缓存逐出后可重建(t *testing.T) {
	dir := t.TempDir()
	f := NewRetrievalKBFactory(dir)
	if err := f.CreateCollection(context.Background(), "kb-ca", "{}"); err != nil {
		t.Fatal(err)
	}
	idx1, err := f.CreateIndexer(context.Background(), "kb-ca")
	if err != nil {
		t.Fatal(err)
	}
	f.CloseAll()
	f.mu.Lock()
	n := len(f.indexers)
	f.mu.Unlock()
	if n != 0 {
		t.Fatalf("CloseAll 后缓存应空, got %d", n)
	}
	idx2, err := f.CreateIndexer(context.Background(), "kb-ca")
	if err != nil {
		t.Fatal(err)
	}
	if idx1 == idx2 {
		t.Fatal("CloseAll 后应构造新实例")
	}
	_ = idx2.Close()
}

// TestCreateCollection_sqliteProvider sqlite provider 分派（spec §9）：
// collection 登记 + CreateIndexer 返回 SQLiteIndexer（真构造，vec 缺失时该分支
// 由 SQLiteVectorStore 构造期报错——用 unknown provider 分支兜覆盖）。
func TestCreateCollection_sqliteProvider(t *testing.T) {
	dir := t.TempDir()
	f := NewRetrievalKBFactory(dir)
	if err := f.CreateCollection(context.Background(), "kb-sq",
		`{"store":{"provider":"sqlite"}}`); err != nil {
		t.Fatal(err)
	}
	idx, err := f.CreateIndexer(context.Background(), "kb-sq")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := idx.(interface {
		GetIndexInfo(context.Context, string) (map[string]any, error)
	}); !ok {
		t.Fatal("indexer 应具备 GetIndexInfo 契约")
	}
	info, err := idx.GetIndexInfo(context.Background(), "kb_sq_chunks")
	if err != nil {
		t.Fatal(err)
	}
	if info["provider"] != "sqlite" {
		t.Fatalf("provider 应 sqlite: %v", info["provider"])
	}
	_ = idx.Close()
}

// TestCreateCollection_未知Provider拒单 未支持 provider 建库拒单（DAO 回滚）。
func TestCreateCollection_未知Provider拒单(t *testing.T) {
	f := NewRetrievalKBFactory(t.TempDir())
	if err := f.CreateCollection(context.Background(), "kb-bad",
		`{"store":{"provider":"pgvector"}}`); err == nil {
		t.Fatal("pgvector 未实现入库面，应拒单")
	}
	if f.Has("kb-bad") {
		t.Fatal("拒单后不得登记 store")
	}
}

// TestCreateIndexer_缺省回退chroma 未登记 config 时 provider 缺省回退 chroma
// （域重建后直接 reparse 场景）。
func TestCreateIndexer_缺省回退chroma(t *testing.T) {
	f := NewRetrievalKBFactory(t.TempDir())
	idx, err := f.CreateIndexer(context.Background(), "kb-fallback")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := idx.(*indexer.ChromaBleveIndexer); !ok {
		t.Fatalf("缺省应回退 ChromaBleveIndexer（spec §10 组合 store）, got %T", idx)
	}
}

// TestCreateKnowledgeBase_检索真链 30.6b T2：构造 KB 实例后 Retrieve 真链命中
func TestCreateKnowledgeBase_检索真链(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "kbadmin.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	factory := NewRetrievalKBFactory(dir)
	require.NoError(t, factory.CreateCollection(context.Background(), "kbs1", "{}"))

	// 灌语料（与解析链 embedStep 同款 BuildIndex 路径）
	orig := chunkEmbedFactory
	chunkEmbedFactory = func(KBConfig) (fembedding.BaseEmbedding, error) { return &fakeSvcEmbed{}, nil }
	kbOrig := kbEmbedFactory
	kbEmbedFactory = func(KBConfig) (fembedding.BaseEmbedding, error) { return &fakeSvcEmbed{}, nil }
	t.Cleanup(func() { chunkEmbedFactory = orig; kbEmbedFactory = kbOrig })
	idx, err := factory.CreateIndexer(context.Background(), "kbs1")
	require.NoError(t, err)
	chunks := []common.TextChunk{
		{ID: "sc1", Text: "退款政策说明", DocID: "d1", Metadata: map[string]any{"kb_id": "kbs1"}},
		{ID: "sc2", Text: "发货时效说明", DocID: "d1", Metadata: map[string]any{"kb_id": "kbs1"}},
	}
	ok, err := idx.BuildIndex(context.Background(), chunks,
		common.IndexConfig{IndexName: "kb_kbs1_chunks", IndexType: "vector"}, &fakeSvcEmbed{})
	require.NoError(t, err)
	require.True(t, ok)

	// 构造检索实例并真链检索
	kb, err := factory.CreateKnowledgeBase(context.Background(), "kbs1", "document")
	require.NoError(t, err)
	results, err := kb.Retrieve(context.Background(), "退款政策", &common.RetrievalConfig{TopK: 3})
	require.NoError(t, err)
	require.NotEmpty(t, results)
	require.Contains(t, results[0].Text, "退款")

	// 未登记 config 的 kbID 报错
	_, err = factory.CreateKnowledgeBase(context.Background(), "nope", "document")
	require.Error(t, err)
}

// TestKBService_Pin 置顶翻转：true→false，UpdatedAt 单调不回退
func TestKBService_Pin(t *testing.T) {
	svc := newTestService(t)
	kb, err := svc.Create(context.Background(), "kb-pin", "测试库", "document", "{}", "/")
	require.NoError(t, err)
	updated, err := svc.Pin("kb-pin", true)
	require.NoError(t, err)
	require.True(t, updated.Pinned)
	require.GreaterOrEqual(t, updated.UpdatedAt, kb.CreatedAt)
	updated, err = svc.Pin("kb-pin", false)
	require.NoError(t, err)
	require.False(t, updated.Pinned)
}

// TestKBService_Pin_库不存在 测试不存在返回 ErrKBNotFound
func TestKBService_Pin_库不存在(t *testing.T) {
	svc := newTestService(t)
	_, err := svc.Pin("nope", true)
	require.ErrorIs(t, err, ErrKBNotFound)
}

// TestKBService_Statistics 按 KB 聚合文档/分块计数（无文档 KB 也出零值条目）
func TestKBService_Statistics(t *testing.T) {
	st := newTestStore(t)
	svc, err := NewKBService(st, NewRetrievalKBFactory(t.TempDir()))
	require.NoError(t, err)
	_, err = svc.Create(context.Background(), "kb-s1", "A", "document", "{}", "/")
	require.NoError(t, err)
	_, err = svc.Create(context.Background(), "kb-s2", "B", "document", "{}", "/")
	require.NoError(t, err)
	now := time.Now().Unix()
	require.NoError(t, st.Doc().Create(&KBDoc{ID: "d1", KBID: "kb-s1", FileName: "a.txt", ParseStatus: "completed", CreatedAt: now, UpdatedAt: now}))
	require.NoError(t, st.Doc().Create(&KBDoc{ID: "d2", KBID: "kb-s1", FileName: "b.txt", ParseStatus: "pending", CreatedAt: now, UpdatedAt: now}))
	require.NoError(t, st.Chunk().CreateMeta(&KBChunkMeta{ID: "c1", DocID: "d1", KBID: "kb-s1", ChunkType: "text", Enabled: true, Revision: 1}))
	stats, err := svc.Statistics()
	require.NoError(t, err)
	require.Len(t, stats, 2)
	byID := map[string]KBStatistics{}
	for _, s := range stats {
		byID[s.KBID] = s
	}
	require.Equal(t, int64(2), byID["kb-s1"].DocCount)
	require.Equal(t, int64(1), byID["kb-s1"].ChunkCount)
	require.Equal(t, int64(0), byID["kb-s2"].DocCount)
	require.Equal(t, int64(0), byID["kb-s2"].ChunkCount)
}

// TestKBMove_SetConfig_30.6c 移动 + 配置变更触发全库重解析
func TestKBMove_SetConfig_配置变更重解析(t *testing.T) {
	svc := newTestService(t)
	_, err := svc.Create(context.Background(), "kb-mv", "n", "document", "{}", "/")
	require.NoError(t, err)

	// move：folder_path 更新
	kb, err := svc.Move("kb-mv", "/新目录")
	require.NoError(t, err)
	require.Equal(t, "/新目录", kb.FolderPath)

	// setConfig：坏 provider 拒绝
	_, _, err = svc.SetConfig(context.Background(), "kb-mv",
		`{"store":{"provider":"bad"}}`, nil)
	require.Error(t, err)

	// setConfig：合法配置 → DAO 更新 + factory 登记 + 全库重解析编排
	reparsed := []string{}
	_, items, err := svc.SetConfig(context.Background(), "kb-mv",
		`{"chunker":{"chunk_size":200}}`, func(docID string) (*KBTask, error) {
			reparsed = append(reparsed, docID)
			return &KBTask{ID: "tk-" + docID}, nil
		})
	require.NoError(t, err)
	got, err := svc.store.KB().Get("kb-mv")
	require.NoError(t, err)
	require.Contains(t, got.ConfigJSON, "chunk_size")
	require.Len(t, items, 0, "无文档 KB 重解析列表为空")
	if cfg, ok := svc.kbFactory.Config("kb-mv"); !ok || cfg.Chunker.ChunkSize != 200 {
		t.Fatalf("factory 配置应刷新: %+v", cfg)
	}
	_ = reparsed
}

// TestGenerateProfile_无LLM报错 30.6c：LLM 未装配时明确报错
func TestGenerateProfile_无LLM报错(t *testing.T) {
	svc := newTestService(t)
	_, err := svc.Create(context.Background(), "kb-gp", "n", "document", "{}", "/")
	require.NoError(t, err)
	orig := enhanceLLMHook
	enhanceLLMHook = func(string) (*llm.Model, string) { return nil, "" }
	t.Cleanup(func() { enhanceLLMHook = orig })
	_, err = svc.GenerateProfile(context.Background(), "kb-gp")
	require.Error(t, err)
}

// TestKBService_Delete_落盘目录与上传源文件清理 残留修复回归（2026-12 实测）：
// 删库须同步清理 ①collection 落盘目录（<dataDir>/<kbID>/，chroma/sqlite 残留）
// ②上传源文件目录（kb_uploads/{upload_id}/，路径登记在 doc.MetaJSON.final_path）。
func TestKBService_Delete_落盘目录与上传源文件清理(t *testing.T) {
	st := newTestStore(t)
	dataDir := t.TempDir()
	svc, err := NewKBService(st, NewRetrievalKBFactory(dataDir))
	require.NoError(t, err)
	_, err = svc.Create(context.Background(), "kb-rm", "残留清理库", "document", "{}", "/")
	require.NoError(t, err)

	// ① collection 落盘目录（CreateCollection 已建 <dataDir>/kb-rm/chroma）
	colDir := filepath.Join(dataDir, "kb-rm")
	require.DirExists(t, colDir, "create 后 collection 目录应存在")

	// ② 上传源文件：预置 doc 行（MetaJSON.final_path 指向 kb_uploads 子目录）+ 文件
	workspace := pathutil.WorkspaceDir()
	uploadDir := filepath.Join(workspace, "kb_uploads", "rm-upload-1")
	require.NoError(t, os.MkdirAll(uploadDir, 0o755))
	srcFile := filepath.Join(uploadDir, "a.txt")
	require.NoError(t, os.WriteFile(srcFile, []byte("x"), 0o644))
	now := time.Now().Unix()
	require.NoError(t, st.Doc().Create(&KBDoc{ID: "doc-rm", KBID: "kb-rm", FileName: "a.txt",
		ParseStatus: "completed", MetaJSON: fmt.Sprintf(`{"final_path":%q}`, srcFile),
		LastActivityAt: now, CreatedAt: now, UpdatedAt: now}))
	// 路径逃逸防护：MetaJSON 指向 kb_uploads 外的目录不应被清
	escapeDir := filepath.Join(t.TempDir(), "escape")
	require.NoError(t, os.MkdirAll(escapeDir, 0o755))
	require.NoError(t, st.Doc().Create(&KBDoc{ID: "doc-escape", KBID: "kb-rm", FileName: "b.txt",
		ParseStatus: "completed", MetaJSON: fmt.Sprintf(`{"final_path":%q}`, filepath.Join(escapeDir, "b.txt")),
		LastActivityAt: now, CreatedAt: now, UpdatedAt: now}))
	// ③ 台账预置（chunk meta + revision + task 行；30.10 孤儿行缺陷修复回归）
	require.NoError(t, st.Chunk().CreateMeta(&KBChunkMeta{ID: "ck-rm", DocID: "doc-rm", KBID: "kb-rm", Enabled: true, Revision: 1}))
	require.NoError(t, st.Chunk().CreateRevision(&KBChunkRevision{ID: "rev-1", ChunkID: "ck-rm", Revision: 1, ContentJSON: "{}", CreatedAt: now}))
	require.NoError(t, st.Task().Create(&KBTask{ID: "task-rm", DocID: "doc-rm", KBID: "kb-rm",
		Status: "completed", CreatedAt: now}))
	cancelled := []string{}
	svc.cancelTask = func(taskID string) bool { cancelled = append(cancelled, taskID); return true }

	require.NoError(t, svc.Delete(context.Background(), "kb-rm"))
	require.NoDirExists(t, colDir, "删库后 collection 目录应清理")
	require.NoDirExists(t, uploadDir, "删库后上传源文件目录应清理")
	require.DirExists(t, escapeDir, "kb_uploads 外路径不应被清理")
	// ④ 台账行全清（孤儿行缺陷回归：task/chunk/revision/doc 四表）
	_, docErr := st.Doc().Get("doc-rm")
	require.Error(t, docErr, "doc 行应删除")
	_, ckErr := st.Chunk().GetMeta("ck-rm")
	require.Error(t, ckErr, "chunk meta 行应删除")
	_, revErr := st.Chunk().GetRevision("ck-rm", 1)
	require.Error(t, revErr, "chunk revision 行应删除")
	_, taskErr := st.Task().Get("task-rm")
	require.Error(t, taskErr, "task 行应删除")
	require.Empty(t, cancelled, "completed 任务不在途不应触发取消")
}

// TestEnrichChunks_Title优先于FileName rerank passage 标题源对齐 WeKnora
// ModelPassage 的 KnowledgeTitle（Title 空回退 FileName）——ChunkEnrich.FileName
// 承载 passage 标题槽位，赋值优先 Doc.Title
func TestEnrichChunks_Title优先于FileName(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "kbadmin.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	require.NoError(t, store.Doc().Create(&KBDoc{ID: "doc-t", KBID: "kb-t",
		FileName: "esa9100.pdf", Title: "ESA9100设备手册", CreatedAt: 1, UpdatedAt: 1}))
	require.NoError(t, store.Doc().Create(&KBDoc{ID: "doc-fb", KBID: "kb-t",
		FileName: "fallback.pdf", CreatedAt: 1, UpdatedAt: 1}))
	require.NoError(t, store.Chunk().CreateMeta(&KBChunkMeta{ID: "c1", DocID: "doc-t",
		KBID: "kb-t", ChunkType: "text", Enabled: true, Revision: 1, Content: "正文"}))
	require.NoError(t, store.Chunk().CreateMeta(&KBChunkMeta{ID: "c2", DocID: "doc-fb",
		KBID: "kb-t", ChunkType: "text", Enabled: true, Revision: 1, Content: "正文"}))

	p := chunkMetaEnrichProvider{store: store}
	out := p.EnrichChunks(context.Background(), []string{"c1", "c2", "missing"})
	require.Equal(t, "ESA9100设备手册", out["c1"].FileName, "Title 非空应优先")
	require.Equal(t, "fallback.pdf", out["c2"].FileName, "Title 空应回退 FileName")
	require.Equal(t, "正文", out["c1"].Content)
	_, found := out["missing"]
	require.False(t, found, "缺失 ID 不产出条目（Found false 由 enrich 层语义处理）")
}
