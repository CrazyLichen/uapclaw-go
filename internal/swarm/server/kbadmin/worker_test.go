package kbadmin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	llm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/processor/extractor"
)

// newFixedEmbeddingServer httptest 起 OpenAI 兼容 /embeddings 端点（固定向量返回）。
// 网络边界替身——真实链路纪律允许的 mock 边界。150ms 固定延迟拉长 processing
// 窗口（管线全链仅数十 ms 时轮询可能整窗错过，取消类用例会 flake）
func newFixedEmbeddingServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(150 * time.Millisecond)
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
	t.Cleanup(srv.Close)
	return srv.URL
}

// newTestWorkerEnv 测试环境：真实 SQLite + 真 Chroma 工厂 + httptest embedding 端点
func newTestWorkerEnv(t *testing.T) (*Store, *RetrievalKBFactory, string) {
	t.Helper()
	store, err := OpenStore(filepath.Join(t.TempDir(), "kbadmin.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	factory := NewRetrievalKBFactory(t.TempDir())
	return store, factory, newFixedEmbeddingServer(t)
}

// TestWorker_全链完成 建任务→worker 认领→真 parser/chunker→embedding(httptest)→completed
func TestWorker_全链完成(t *testing.T) {
	store, factory, embedURL := newTestWorkerEnv(t)
	_ = store.KB().Create(&KBInfo{ID: "kb-1", Type: "document",
		ConfigJSON: `{"embedding":{"provider":"openai","model_name":"m","base_url":"` + embedURL + `","api_key":"k"}}`,
		CreatedAt:  1, UpdatedAt: 1})
	if err := factory.CreateCollection(context.Background(), "kb-1", ""); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fp := filepath.Join(dir, "a.txt")
	_ = os.WriteFile(fp, []byte("第一段内容，用于解析测试。\n\n第二段内容足够长以触发切分行为，产生至少一个分块。"), 0o644)
	svc := NewDocService(store, nil)
	w := NewParseWorker(store, factory, 2)
	sink := NewProgressSink(store)
	w.SetSink(sink)
	svc.SetEnqueue(w.Enqueue)
	task, doc, err := svc.SubmitParseTask("kb-1", "a.txt", fp, 10, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	t.Cleanup(w.Stop)
	waitTaskStatus(t, store, task.ID, "completed", 15*time.Second)
	waitDocCompleted(t, store, doc.ID, "doc", 15*time.Second)
	chunks, _ := store.Chunk().ListByDoc(doc.ID)
	if len(chunks) == 0 {
		t.Fatal("chunk 台账应有行")
	}
	for _, ch := range chunks {
		if !ch.Enabled || ch.Revision != 1 {
			t.Fatalf("chunk 台账默认字段不符: %+v", ch)
		}
		// 步骤标记（2026-12-11 用户拍板）：全链成功后非空正文块应记 embed
		if strings.TrimSpace(ch.Content) != "" && !strings.Contains(ch.StepsJSON, "embed") {
			t.Fatalf("非空正文块 steps_json 应含 embed: %+v", ch)
		}
	}
}

// TestWorker_CAS单认领 并发认领同一 pending 任务仅一次成功
func TestWorker_CAS单认领(t *testing.T) {
	store, _, _ := newTestWorkerEnv(t)
	_ = store.KB().Create(&KBInfo{ID: "kb-1", CreatedAt: 1, UpdatedAt: 1})
	_ = store.Doc().Create(&KBDoc{ID: "d1", KBID: "kb-1", ParseStatus: "pending", CreatedAt: 1, UpdatedAt: 1})
	_ = store.Task().Create(&KBTask{ID: "t1", DocID: "d1", KBID: "kb-1", Status: "pending", CreatedAt: 1})
	w := NewParseWorker(store, nil, 1)
	ok1 := w.claimTask("t1")
	ok2 := w.claimTask("t1")
	if !ok1 || ok2 {
		t.Fatalf("CAS 认领应恰一次成功: %v %v", ok1, ok2)
	}
}

// TestWorker_重启孤儿恢复 processing→cancelled(server_restart)；pending→重新入队
func TestWorker_重启孤儿恢复(t *testing.T) {
	store, factory, _ := newTestWorkerEnv(t)
	now := time.Now().Unix()
	_ = store.KB().Create(&KBInfo{ID: "kb-1", CreatedAt: now, UpdatedAt: now})
	_ = store.Doc().Create(&KBDoc{ID: "d1", KBID: "kb-1", ParseStatus: "processing", CreatedAt: now, UpdatedAt: now})
	_ = store.Task().Create(&KBTask{ID: "t-orphan", DocID: "d1", KBID: "kb-1", Status: "processing", CreatedAt: now})
	_ = store.Task().Create(&KBTask{ID: "t-pending", DocID: "d1", KBID: "kb-1", Status: "pending", CreatedAt: now})
	w := NewParseWorker(store, factory, 1)
	w.recoverOrphans()
	t1, _ := store.Task().Get("t-orphan")
	if t1.Status != "cancelled" || t1.CancelReason != "server_restart" {
		t.Fatalf("孤儿应 cancelled(server_restart): %+v", t1)
	}
	d1, _ := store.Doc().Get("d1")
	if d1.ParseStatus != "cancelled" {
		t.Fatalf("孤儿文档状态应跟随 cancelled, got %s", d1.ParseStatus)
	}
	select {
	case id := <-w.wake:
		if id != "t-pending" {
			t.Fatalf("应唤醒 pending 行, got %s", id)
		}
	default:
		t.Fatal("pending 行未入队")
	}
}

// TestWorker_取消中途退出 embedding 阶段挂起时 cancel → cancelled 终态
func TestWorker_取消中途退出(t *testing.T) {
	store, factory, embedURL := newTestWorkerEnv(t)
	_ = store.KB().Create(&KBInfo{ID: "kb-1", Type: "document",
		ConfigJSON: `{"embedding":{"provider":"openai","model_name":"m","base_url":"` + embedURL + `","api_key":"k"}}`,
		CreatedAt:  1, UpdatedAt: 1})
	if err := factory.CreateCollection(context.Background(), "kb-1", ""); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fp := filepath.Join(dir, "a.txt")
	_ = os.WriteFile(fp, []byte("cancel test content"), 0o644)
	svc := NewDocService(store, nil)
	w := NewParseWorker(store, factory, 1)
	sink := NewProgressSink(store)
	w.SetSink(sink)
	svc.SetEnqueue(w.Enqueue)
	svc.SetCancelFn(w.CancelTask)
	task, _, err := svc.SubmitParseTask("kb-1", "a.txt", fp, 10, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	t.Cleanup(w.Stop)
	// 等任务进入 processing 后取消
	waitTaskStatus(t, store, task.ID, "processing", 5*time.Second)
	if err := svc.CancelParse(task.ID); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, store, task.ID, "cancelled", 10*time.Second)
	if t.Failed() {
		docAll, _ := store.Doc().ListByKB("kb-1")
		for _, d := range docAll {
			t.Logf("doc %s status=%s err=%s stages=%s", d.ID, d.ParseStatus, d.ErrorMsg, d.StagesJSON)
		}
	}
}

// waitDocStatus 轮询等待文档进入期望状态（doc 行更新与 task 终态异步，
// CI 慢机器上 task completed 后 doc 仍 pending 的竞态需等待收口）。
func waitDocStatus(t *testing.T, store *Store, docID, status string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		doc, err := store.Doc().Get(docID)
		if err == nil && doc.ParseStatus == status {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	doc, _ := store.Doc().Get(docID)
	t.Fatalf("doc 未在 %v 内进入 %s: err=%s status=%s", timeout, status, doc.ErrorMsg, doc.ParseStatus)
}

// waitTaskStatus 轮询等待任务进入期望状态
func waitTaskStatus(t *testing.T, store *Store, taskID, status string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		task, err := store.Task().Get(taskID)
		if err == nil && task.Status == status {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	task, _ := store.Task().Get(taskID)
	t.Errorf("任务未在 %v 内进入 %s: %+v", timeout, status, task)
	if docs, err := store.Doc().ListByKB(task.KBID); err == nil {
		for _, d := range docs {
			t.Logf("doc %s status=%s err=%s stages=%s", d.ID, d.ParseStatus, d.ErrorMsg, d.StagesJSON)
		}
	} else {
		t.Logf("ListByKB err: %v", err)
	}
	t.FailNow()
}

// fakeTripleExtractor 测试用三元组抽取器（实现 extractor.Extractor 接口）
type fakeTripleExtractor struct{}

func (f *fakeTripleExtractor) Extract(_ context.Context, chunks []common.TextChunk,
	_ ...extractor.ExtractOption) ([]common.Triple, error) {
	if len(chunks) == 0 {
		return nil, nil
	}
	return []common.Triple{{
		Subject: "主题A", Predicate: "包含", Object: "对象B",
		Metadata: map[string]any{"chunk_id": chunks[0].ID, "doc_id": chunks[0].DocID},
	}}, nil
}

func (f *fakeTripleExtractor) Process(ctx context.Context, chunks []common.TextChunk,
	opts ...extractor.ExtractOption) ([]common.Triple, error) {
	return f.Extract(ctx, chunks, opts...)
}

// TestWorker_graph类型_triple索引 graph 库全链：解析→切分→向量→triple 索引→completed
// waitDocCompleted 轮询等待文档解析完成（doc 状态与 task 完成非同一事务，
// worker 异步推进；CI 高负载下 task 完成瞬间 doc 可能仍 pending）。
func waitDocCompleted(t *testing.T, store *Store, docID, msg string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		gotDoc, _ := store.Doc().Get(docID)
		if gotDoc != nil && gotDoc.ParseStatus == "completed" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	gotDoc, _ := store.Doc().Get(docID)
	if gotDoc == nil {
		t.Fatalf("%s: 文档不存在", msg)
	}
	t.Fatalf("%s: 应 completed, got %s (%s)", msg, gotDoc.ParseStatus, gotDoc.ErrorMsg)
}

func TestWorker_graph类型_triple索引(t *testing.T) {
	store, factory, embedURL := newTestWorkerEnv(t)
	_ = store.KB().Create(&KBInfo{ID: "kg-1", Type: "graph",
		ConfigJSON: `{"embedding":{"provider":"openai","model_name":"m","base_url":"` + embedURL + `","api_key":"k"}}`,
		CreatedAt:  1, UpdatedAt: 1})
	if err := factory.CreateCollection(context.Background(), "kg-1", ""); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fp := filepath.Join(dir, "g.txt")
	_ = os.WriteFile(fp, []byte("graph kb triple extraction test content for pipeline."), 0o644)
	svc := NewDocService(store, nil)
	w := NewParseWorker(store, factory, 1)
	w.SetSink(NewProgressSink(store))
	w.SetTripleExtractor(&fakeTripleExtractor{})
	svc.SetEnqueue(w.Enqueue)
	task, doc, err := svc.SubmitParseTask("kg-1", "g.txt", fp, 10, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	t.Cleanup(w.Stop)
	waitTaskStatus(t, store, task.ID, "completed", 15*time.Second)
	waitDocCompleted(t, store, doc.ID, "graph doc", 15*time.Second)
}

// TestWorker_graph类型_无抽取器跳过triple 未装配抽取器 = 跳过 triple 步不失败
func TestWorker_graph类型_无抽取器跳过triple(t *testing.T) {
	store, factory, embedURL := newTestWorkerEnv(t)
	_ = store.KB().Create(&KBInfo{ID: "kg-2", Type: "graph",
		ConfigJSON: `{"embedding":{"provider":"openai","model_name":"m","base_url":"` + embedURL + `","api_key":"k"}}`,
		CreatedAt:  1, UpdatedAt: 1})
	if err := factory.CreateCollection(context.Background(), "kg-2", ""); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fp := filepath.Join(dir, "g2.txt")
	_ = os.WriteFile(fp, []byte("graph kb without extractor content."), 0o644)
	svc := NewDocService(store, nil)
	w := NewParseWorker(store, factory, 1)
	w.SetSink(NewProgressSink(store))
	svc.SetEnqueue(w.Enqueue)
	task, doc, err := svc.SubmitParseTask("kg-2", "g2.txt", fp, 10, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	t.Cleanup(w.Stop)
	waitTaskStatus(t, store, task.ID, "completed", 15*time.Second)
	waitDocCompleted(t, store, doc.ID, "无抽取器 graph doc", 15*time.Second)
}

// TestWorker_ConfigAccessor 工厂 config 登记访问器
func TestWorker_ConfigAccessor(t *testing.T) {
	f := NewRetrievalKBFactory(t.TempDir())
	if _, ok := f.Config("nope"); ok {
		t.Fatal("未登记应 false")
	}
	_ = f.CreateCollection(context.Background(), "kb-c", `{"max_file_mb":7}`)
	cfg, ok := f.Config("kb-c")
	if !ok || cfg.MaxFileMB != 7 {
		t.Fatalf("config 登记不符: %+v ok=%v", cfg, ok)
	}
}

// TestDocErrCode 错误哨兵映射
func TestDocErrCode(t *testing.T) {
	if docErrCode(ErrDocDuplicate) != "DOC_DUPLICATE" {
		t.Fatal("DOC_DUPLICATE 映射不符")
	}
	if docErrCode(ErrDocParseActive) != "TASK_ACTIVE" {
		t.Fatal("TASK_ACTIVE 映射不符")
	}
	if docErrCode(ErrDocNotFound) != ErrCodeKBNotFound {
		t.Fatal("NotFound 映射不符")
	}
	if docErrCode(errors.New("x")) != ErrCodeKBInternal {
		t.Fatal("默认映射不符")
	}
}

// ──────────────────────────── 30.4 enhance 后处理接线 ────────────────────────────

// setEnhanceHook 注入 enhance LLM 装配钩子（返回恢复函数）
func setEnhanceHook(t *testing.T, fn func(prompt string) (string, error)) {
	t.Helper()
	old := enhanceLLMHook
	enhanceLLMHook = func(string) (*llm.Model, string) {
		return newTestModel(t, fn), "alias"
	}
	t.Cleanup(func() { enhanceLLMHook = old })
}

// TestRunOne_Enhance后处理终态 30.4：主链成功 → enhance → completed + 三状态 succeeded
func TestRunOne_Enhance后处理终态(t *testing.T) {
	store, factory, embedURL := newTestWorkerEnv(t)
	setEnhanceHook(t, func(prompt string) (string, error) {
		if strings.Contains(prompt, "question generation assistant") {
			return "问题一\n问题二", nil
		}
		return `{"summary":"文档摘要","topics":["标签A"]}`, nil
	})
	_ = store.KB().Create(&KBInfo{ID: "kb-1", Type: "document",
		ConfigJSON: `{"embedding":{"provider":"openai","model_name":"m","base_url":"` + embedURL + `","api_key":"k"}}`,
		CreatedAt:  1, UpdatedAt: 1})
	if err := factory.CreateCollection(context.Background(), "kb-1", ""); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fp := filepath.Join(dir, "a.txt")
	_ = os.WriteFile(fp, []byte("第一段内容，用于解析测试。\n\n第二段内容足够长以触发切分行为，产生至少一个分块。"), 0o644)
	svc := NewDocService(store, nil)
	w := NewParseWorker(store, factory, 2)
	w.SetSink(NewProgressSink(store))
	svc.SetEnqueue(w.Enqueue)
	task, doc, err := svc.SubmitParseTask("kb-1", "a.txt", fp, 10, "", &DocParseOverride{Enhance: &DocEnhanceOverride{Enabled: true, QuestionCount: 3}})
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	t.Cleanup(w.Stop)
	waitTaskStatus(t, store, task.ID, "completed", 15*time.Second)
	waitDocStatus(t, store, doc.ID, "completed", 15*time.Second)
	gotDoc, _ := store.Doc().Get(doc.ID)
	if gotDoc.SummaryState != "succeeded" || gotDoc.TagsState != "succeeded" || gotDoc.QuestionsState != "succeeded" {
		t.Fatalf("三状态应 succeeded: %s/%s/%s", gotDoc.SummaryState, gotDoc.TagsState, gotDoc.QuestionsState)
	}
	if gotDoc.Summary != "文档摘要" {
		t.Fatalf("摘要未落库: %s", gotDoc.Summary)
	}
	var stages []stageRecord
	if err := json.Unmarshal([]byte(gotDoc.StagesJSON), &stages); err != nil {
		t.Fatalf("stages_json 解析: %v", err)
	}
	var ext *stageRecord
	for i := range stages {
		if stages[i].Stage == "extracting" {
			ext = &stages[i]
		}
	}
	if ext == nil || ext.StartedAt == 0 || ext.FinishedAt == 0 {
		t.Fatalf("extracting 时间线缺失: %+v", stages)
	}
}

// TestRunOne_Enhance失败任务仍completed 30.4：子项全失败不回退 failed
func TestRunOne_Enhance失败任务仍completed(t *testing.T) {
	store, factory, embedURL := newTestWorkerEnv(t)
	setEnhanceHook(t, func(string) (string, error) {
		return "", errors.New("llm down")
	})
	_ = store.KB().Create(&KBInfo{ID: "kb-1", Type: "document",
		ConfigJSON: `{"embedding":{"provider":"openai","model_name":"m","base_url":"` + embedURL + `","api_key":"k"}}`,
		CreatedAt:  1, UpdatedAt: 1})
	if err := factory.CreateCollection(context.Background(), "kb-1", ""); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fp := filepath.Join(dir, "a.txt")
	_ = os.WriteFile(fp, []byte("第一段内容，用于解析测试。\n\n第二段内容足够长以触发切分行为。"), 0o644)
	svc := NewDocService(store, nil)
	w := NewParseWorker(store, factory, 2)
	w.SetSink(NewProgressSink(store))
	svc.SetEnqueue(w.Enqueue)
	task, doc, err := svc.SubmitParseTask("kb-1", "a.txt", fp, 10, "", &DocParseOverride{Enhance: &DocEnhanceOverride{Enabled: true, QuestionCount: 3}})
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	t.Cleanup(w.Stop)
	waitTaskStatus(t, store, task.ID, "completed", 15*time.Second)
	gotDoc, _ := store.Doc().Get(doc.ID)
	if gotDoc.ParseStatus != "completed" {
		t.Fatalf("enhance 失败任务应仍 completed, got %s", gotDoc.ParseStatus)
	}
	if gotDoc.SummaryState != "failed" || gotDoc.TagsState != "failed" || gotDoc.QuestionsState != "failed" {
		t.Fatalf("三状态应 failed: %s/%s/%s", gotDoc.SummaryState, gotDoc.TagsState, gotDoc.QuestionsState)
	}
	if !strings.Contains(gotDoc.StagesJSON, "enhance failed subtasks") {
		t.Fatalf("extracting 阶段应记失败摘要: %s", gotDoc.StagesJSON)
	}
}

// TestRunOne_取消不进enhance 30.4：主链失败（embedding 端点不可用）→
// 任务 failed，三状态维持 none（enhance 不触发）
func TestRunOne_取消不进enhance(t *testing.T) {
	store, factory, _ := newTestWorkerEnv(t)
	_ = store.KB().Create(&KBInfo{ID: "kb-1", Type: "document",
		ConfigJSON: `{"embedding":{"provider":"openai","model_name":"m","base_url":"http://127.0.0.1:1","api_key":"k"}}`,
		CreatedAt:  1, UpdatedAt: 1})
	if err := factory.CreateCollection(context.Background(), "kb-1", ""); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fp := filepath.Join(dir, "a.txt")
	_ = os.WriteFile(fp, []byte("第一段内容。"), 0o644)
	svc := NewDocService(store, nil)
	w := NewParseWorker(store, factory, 2)
	w.SetSink(NewProgressSink(store))
	svc.SetEnqueue(w.Enqueue)
	task, doc, err := svc.SubmitParseTask("kb-1", "a.txt", fp, 10, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	t.Cleanup(w.Stop)
	waitTaskStatus(t, store, task.ID, "failed", 15*time.Second)
	gotDoc, _ := store.Doc().Get(doc.ID)
	if gotDoc.SummaryState != "none" || gotDoc.TagsState != "none" || gotDoc.QuestionsState != "none" {
		t.Fatalf("主链失败 enhance 不触发，三状态应 none: %s/%s/%s",
			gotDoc.SummaryState, gotDoc.TagsState, gotDoc.QuestionsState)
	}
}

// TestRunOne_失败回收中间产物 31.5v 修复②：主链失败（embedding 端点不可用，
// chunkStep 已成功写台账）→ 任务 failed 且 chunk 台账行被回滚清空——失败路径
// 与取消路径同回收半写入残留（doc 行保留 failed 态供列表展示）
func TestRunOne_失败回收中间产物(t *testing.T) {
	store, factory, _ := newTestWorkerEnv(t)
	_ = store.KB().Create(&KBInfo{ID: "kb-1", Type: "document",
		ConfigJSON: `{"embedding":{"provider":"openai","model_name":"m","base_url":"http://127.0.0.1:1","api_key":"k"}}`,
		CreatedAt:  1, UpdatedAt: 1})
	if err := factory.CreateCollection(context.Background(), "kb-1", ""); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fp := filepath.Join(dir, "a.txt")
	// 文本足够长触发切分出多块——chunkStep 先写台账，随后 embedStep 失败
	_ = os.WriteFile(fp, []byte(strings.Repeat("第一段解析测试内容，足够长以触发切分行为。\n\n", 30)), 0o644)
	svc := NewDocService(store, nil)
	w := NewParseWorker(store, factory, 2)
	w.SetSink(NewProgressSink(store))
	svc.SetEnqueue(w.Enqueue)
	task, doc, err := svc.SubmitParseTask("kb-1", "a.txt", fp, 10, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	t.Cleanup(w.Stop)
	waitTaskStatus(t, store, task.ID, "failed", 15*time.Second)
	metas, merr := store.Chunk().ListByDoc(doc.ID)
	if merr != nil {
		t.Fatal(merr)
	}
	if len(metas) != 0 {
		t.Fatalf("失败路径应回滚 chunk 台账行，残留 %d 条", len(metas))
	}
	gotDoc, _ := store.Doc().Get(doc.ID)
	if gotDoc.ParseStatus != "failed" || gotDoc.ErrorMsg == "" {
		t.Fatalf("doc 行应保留 failed 态与错误信息: %s/%s", gotDoc.ParseStatus, gotDoc.ErrorMsg)
	}
}

// TestWorker_Reparse关闭开关清理问句向量 30.4 stale 清理（spec §7，WK #3867 规避）
func TestWorker_Reparse关闭开关清理问句向量(t *testing.T) {
	store, factory, embedURL := newTestWorkerEnv(t)
	setEnhanceHook(t, func(prompt string) (string, error) {
		if strings.Contains(prompt, "question generation assistant") {
			return "问题一\n问题二", nil
		}
		return `{"summary":"s","topics":[]}`, nil
	})
	cfgOn := `{"embedding":{"provider":"openai","model_name":"m","base_url":"` + embedURL + `","api_key":"k"},"enhance":{"enabled":true,"question_count":3}}`
	_ = store.KB().Create(&KBInfo{ID: "kb-1", Type: "document", ConfigJSON: cfgOn,
		CreatedAt: 1, UpdatedAt: 1})
	if err := factory.CreateCollection(context.Background(), "kb-1", cfgOn); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fp := filepath.Join(dir, "a.txt")
	_ = os.WriteFile(fp, []byte("第一段内容，用于解析测试。\n\n第二段内容足够长以触发切分行为。"), 0o644)
	svc := NewDocService(store, nil)
	w := NewParseWorker(store, factory, 2)
	w.SetSink(NewProgressSink(store))
	svc.SetEnqueue(w.Enqueue)
	task, doc, err := svc.SubmitParseTask("kb-1", "a.txt", fp, 10, "", &DocParseOverride{Enhance: &DocEnhanceOverride{Enabled: true, QuestionCount: 3}})
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	t.Cleanup(w.Stop)
	waitTaskStatus(t, store, task.ID, "completed", 15*time.Second)
	waitDocStatus(t, store, doc.ID, "completed", 15*time.Second) // Reparse 前须等 doc 行收口（否则 doc parse in progress 拒绝，CI 慢机器竞态）

	// 首轮解析后应有问句向量（Bleve 稀疏半边，本地 chroma 向量查询受 EF 限制）
	sto := factory.stores["kb-1"]
	if sto == nil {
		t.Fatal("collection 未登记")
	}
	res, err := sto.SparseSearch(context.Background(), "问题", 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	gqCount := 0
	for _, r := range res {
		if strings.Contains(r.ID, "-gq") {
			gqCount++
		}
	}
	if gqCount == 0 {
		t.Fatal("首轮解析应产出问句向量")
	}

	// 关闭生成问题开关（2026-12-10 两级合并：文档级显式 Enabled=false 整体
	// 覆盖库级 enabled=true → reparse → 问句向量应清零，正文 chunk 条目不受
	// 影响；同时验证 DeleteIndex stale 清理——删除旧 gq 行不再重生）
	gotDoc0, err := store.Doc().Get(doc.ID)
	if err != nil {
		t.Fatal(err)
	}
	var metaMap map[string]any
	if err := json.Unmarshal([]byte(gotDoc0.MetaJSON), &metaMap); err != nil {
		t.Fatal(err)
	}
	metaMap["enhance"] = map[string]any{"enabled": false, "question_count": 3}
	metaBytes, _ := json.Marshal(metaMap)
	gotDoc0.MetaJSON = string(metaBytes)
	if err := store.Doc().Update(gotDoc0); err != nil {
		t.Fatal(err)
	}
	task2, err := svc.Reparse(doc.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, store, task2.ID, "completed", 15*time.Second)
	res2, err := sto.SparseSearch(context.Background(), "问题", 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res2 {
		if strings.Contains(r.ID, "-gq") {
			t.Fatalf("关闭开关重解析后问句向量应清零，仍见 %s", r.ID)
		}
	}
	gotDoc, _ := store.Doc().Get(doc.ID)
	if gotDoc.QuestionsState != "none" {
		t.Fatalf("关闭开关 questions_state 应维持 none, got %s", gotDoc.QuestionsState)
	}
}
