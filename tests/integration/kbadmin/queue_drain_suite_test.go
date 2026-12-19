//go:build integration

// queue_drain_suite_test.go 批量上传队列消化 + 排队取消 + 重启续跑集成测试
// （2026-12-16 批量上传卡死回归）。
//
// 背景：ParseWorker 旧实现的 wake 通道为非阻塞投递（缓冲=池大小），批量上传
// 任务数超缓冲时唤醒被静默丢弃，worker 处理完在途任务后永久空转——队列断粮、
// 任务永远 pending；仅进程重启 recoverOrphans 可续命。修复：loop 加 ticker
// 周期 requeuePending 兜底 + 池扩到 4。
//
// 跨子系统：swarm/server（E2A 信封分发 + kb.* 分支）+ swarm/server/kbadmin
// （upload 挂点 + ParseWorker 池 + kb_task 台账 + DocService.CancelParse）+
// core/retrieval（AutoFileParser/TextChunker/Indexer 真链）+ foundation/store
// （embedding HTTP 端点）。embedding 用 httptest 本地端点（网络边界替身）。
// store 用 sqlite provider——不依赖 chroma 运行库，任何机器可复现。
// 禁替身：不 mock 被测子系统。
package kbadmin

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	kbadminserver "github.com/uapclaw/uapclaw-go/internal/swarm/server"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 结构体 ────────────────────────────

// KBQueueDrainSuite 批量上传队列消化套件（断粮修复回归）。
type KBQueueDrainSuite struct {
	isuite.BaseIntegrationSuite
	env      *testhelpers.ServerEnv
	embedURL string
	// embedDelayMs embedding 端点延迟（毫秒；排队取消用例拉长 processing 窗口）
	embedDelayMs int64
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestKBQueueDrainSuite 套件入口。
func TestKBQueueDrainSuite(t *testing.T) {
	suite.Run(t, new(KBQueueDrainSuite))
}

// SetupSuite 隔离数据目录、启动 embedding 端点与 AgentServer、建 sqlite KB。
func (s *KBQueueDrainSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d := s.embedDelayMs; d > 0 {
			time.Sleep(time.Duration(d) * time.Millisecond)
		}
		var req struct {
			Input []string `json:"input"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &req)
		data := make([]map[string]any, len(req.Input))
		for i := range req.Input {
			data[i] = map[string]any{"index": i, "embedding": []float64{0.1, 0.2, 0.3, 0.4}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "model": "test-embed"})
	}))
	s.T().Cleanup(srv.Close)
	s.embedURL = srv.URL

	s.T().Setenv(pathutil.EnvDataDir, s.T().TempDir())
	pathutil.ResetCache()
	kbadminserver.ResetKBDomainForTest()
	s.ensureVec0ForQueueSuite()
	cfg, err := config.New("")
	s.Require().NoError(err)
	s.env = testhelpers.NewServerEnv(s.T(), cfg, nil)

	// sqlite provider KB：不依赖 chroma 运行库，CI 稳定（队列消化/取消用例）
	rid := s.env.Send("kb.kb.create", map[string]any{
		"id": "it-queue-kb", "name": "队列消化集成库", "type": "document",
		"config_json": fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"},"store":{"provider":"sqlite"}}`, s.embedURL),
	}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "create 应成功: %v", resp.Payload)

	// chroma provider KB：检索断言用（sqlite provider 无检索腿）
	rid = s.env.Send("kb.kb.create", map[string]any{
		"id": "it-queue-chroma-kb", "name": "队列检索集成库", "type": "document",
		"config_json": fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"},"retrieval":{"index_type":"hybrid"}}`, s.embedURL),
	}, "", false)
	resp = s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "create(chroma) 应成功: %v", resp.Payload)
}

// TearDownSuite 还原路径缓存与域单例。
func (s *KBQueueDrainSuite) TearDownSuite() {
	pathutil.ResetCache()
	kbadminserver.ResetKBDomainForTest()
}

// TestBatchUploadQueueDrain_批量消化 批量上传 > 唤醒缓冲的任务数，全部消化到
// completed 且无永久 pending（断粮修复核心断言：修复前 worker 处理完在途任务
// 后断粮，多余任务永远 pending）。
func (s *KBQueueDrainSuite) TestBatchUploadQueueDrain_批量消化() {
	const batch = 8
	taskIDs := s.uploadBatch("it-queue-kb", "drain", batch, []byte("batch drain payload for queue starvation regression"))

	// 全部到终态：修复后 ticker 兜底扫描保证断粮不会发生
	s.awaitAllTaskTerminal(taskIDs, itDeadline(60*time.Second))

	// 台账直查：全部 completed（无残留 pending/processing）
	store := s.openQueueKbadminStore()
	for _, id := range taskIDs {
		t, err := store.Task().Get(id)
		s.Require().NoError(err)
		s.Require().Equal("completed", t.Status, "任务 %s 应 completed", id)
	}
}

// TestPendingCancel_排队中取消 批量上传后立即取消一个未完成任务：无论该任务
// 处于 pending（DB 直接标 cancelled）还是 processing（worker ctx 取消收尾），
// 终态必须为 cancelled 且不影响其余任务消化。
func (s *KBQueueDrainSuite) TestPendingCancel_排队中取消() {
	// 拉长 embedding 窗口，保证取消时多数任务尚未完成
	s.embedDelayMs = 800
	defer func() { s.embedDelayMs = 0 }()

	const batch = 6
	taskIDs := s.uploadBatch("it-queue-kb", "cancel", batch, []byte("pending cancel payload"))

	victim := taskIDs[batch-1]
	rid := s.env.Send("kb.doc.cancel_parse", map[string]any{"task_id": victim}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "cancel_parse 应成功: %v", resp.Payload)

	// victim 终态 cancelled；其余全部消化到 completed
	s.awaitTaskStatusIn(victim, "cancelled", itDeadline(30*time.Second))
	others := taskIDs[:batch-1]
	s.awaitAllTaskTerminal(others, itDeadline(60*time.Second))
	store := s.openQueueKbadminStore()
	t, err := store.Task().Get(victim)
	s.Require().NoError(err)
	s.Require().Equal("cancelled", t.Status)
	s.Require().Equal("user_cancel", t.CancelReason)
	for _, id := range others {
		t, err := store.Task().Get(id)
		s.Require().NoError(err)
		s.Require().Equal("completed", t.Status, "任务 %s 不应被取消波及", id)
	}
}

// TestRestart_队列续跑与数据可检索 进程重启等价验证：先消化一文档，域重建
// （ResetKBDomainForTest = NewDomain 重装配 + worker recoverOrphans，与进程重启
// 的台账语义一致）后——①已完成任务状态保留（数据不丢）②预置 pending 任务被
// 新 worker 接管跑到终态（队列续跑，不再断粮）③检索命中（能检索）。
func (s *KBQueueDrainSuite) TestRestart_队列续跑与数据可检索() {
	// ① 正常消化一文档（chroma 库：检索断言用）
	done := s.uploadBatch("it-queue-chroma-kb", "restart-done", 1, []byte("restart retained document payload for retrieval"))
	s.awaitAllTaskTerminal(done, itDeadline(60*time.Second))

	// ② 预置一个 pending 任务（模拟重启遗留：直写台账，绑定新文档行；
	// 无落盘文件 → 被接管后解析失败落 failed，同样证明队列续跑）
	store := s.openQueueKbadminStore()
	now := time.Now().Unix()
	pendingTaskID, pendingDocID := "it-restart-pending-task", "it-restart-pending-doc"
	s.Require().NoError(store.DB().Exec(
		`INSERT INTO kb_doc (id, kb_id, file_name, parse_status, last_activity_at, stall_state, created_at, updated_at)
		 VALUES (?, 'it-queue-kb', 'restart-pending.txt', 'pending', ?, 'normal', ?, ?)`,
		pendingDocID, now, now, now).Error)
	s.Require().NoError(store.DB().Exec(
		`INSERT INTO kb_task (id, doc_id, kb_id, status, progress, created_at, finished_at)
		 VALUES (?, ?, 'it-queue-kb', 'pending', 0, ?, 0)`,
		pendingTaskID, pendingDocID, now).Error)

	// ③ 域重建（进程重启模拟，对齐 TestOrphanRecovery 模式）
	kbadminserver.ResetKBDomainForTest()

	// 已完成任务状态保留（数据不丢）
	kept, err := store.Task().Get(done[0])
	s.Require().NoError(err)
	s.Require().Equal("completed", kept.Status, "重启后已完成任务状态应保留")

	// 预置 pending 任务被新 worker 接管进入终态（修复前永远停在 pending）
	s.Require().True(s.awaitTaskAnyTerminal(pendingTaskID, itDeadline(30*time.Second)),
		"重启后 pending 任务应被 worker 接管进入终态（不再断粮）")

	// ④ 检索命中：已完成文档可检索（数据不丢 + 检索可用）
	s.Require().True(s.searchHasHits("it-queue-chroma-kb", "restart retained document"),
		"重启后已完成文档应可检索命中")
}

// TestUpload100MB_默认上限内可用 真实 100MiB 文件上传全链（2026-12-16 默认上限
// 50→256MiB 后用户实测诉求）：100MiB > 旧默认 50MiB、< 新默认 256MiB——验证
// 默认配置下大文件分帧上传 + sha256 复算收尾可用（上传走 file.upload_chunk
// 分帧，单帧 4MiB 远小于 150MiB WS 帧上限）。收尾后取消解析任务（本用例验证
// 上传半链，不做全量 embedding）。
func (s *KBQueueDrainSuite) TestUpload100MB_默认上限内可用() {
	const size = 100 << 20 // 100MiB
	data := make([]byte, size)
	// 填充可重复文本避免全零（sha256 任意内容均可，但保持与真实文件形态接近）
	for i := 0; i < len(data); i += len("upload-100mb-payload\n") {
		copy(data[i:], "upload-100mb-payload\n")
	}

	rid := s.env.Send("kb.doc.upload", map[string]any{
		"kb_id": "it-queue-kb", "file_name": "big-100mb.txt",
		"size": size, "file_hash": kbSha256Hex(data),
	}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "100MiB 文件 upload 发起应成功（默认 256MiB 内）: %v", resp.Payload)
	upload := resp.Payload["upload"].(map[string]any)
	uploadID := upload["upload_id"].(string)
	resolved := upload["resolved_path"].(string)

	// 4MiB 分帧上传（25 帧）
	const frame = 4 << 20
	for off := 0; off < size; off += frame {
		end := off + frame
		if end > size {
			end = size
		}
		final := end >= size
		rid = s.env.Send("file.upload_chunk", map[string]any{
			"upload_id": uploadID, "resolved_path": resolved,
			"target_rel_path": "kb_queue_tmp/big-100mb.txt",
			"data":            kbB64(data[off:end]), "final": final,
		}, "", false)
		resp = s.env.AwaitUnary(rid)
		s.Require().True(resp.OK, "分帧 %d 落盘失败: %v", off, resp.Payload)
	}

	// 收尾：sha256 复算一致
	rid = s.env.Send("kb.file.upload_complete", map[string]any{"upload_id": uploadID}, "", false)
	resp = s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "upload_complete 应成功: %v", resp.Payload)

	// 落盘体积核对（真实文件 100MiB）
	fi, err := os.Stat(resolved)
	s.Require().NoError(err)
	s.Require().Equal(int64(size), fi.Size(), "落盘文件应 100MiB")

	// 取消解析（上传半链验证边界；终态 cancelled 即可）
	task := s.queueTaskByDoc("it-queue-kb", "big-100mb.txt")
	rid = s.env.Send("kb.doc.cancel_parse", map[string]any{"task_id": task["id"].(string)}, "", false)
	resp = s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "cancel_parse 应成功: %v", resp.Payload)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// uploadBatch 连续上传 batch 份文档并触发 upload_complete 建任务，返回任务 ID 列表。
// 连续建任务（不等待完成）模拟用户批量上传——任务堆积超过唤醒缓冲。
func (s *KBQueueDrainSuite) uploadBatch(kbID, prefix string, batch int, data []byte) []string {
	s.T().Helper()
	taskIDs := make([]string, 0, batch)
	for i := 0; i < batch; i++ {
		fileName := fmt.Sprintf("%s-%02d.txt", prefix, i)
		// 每份内容唯一：同 KB 内容哈希去重（DOC_DUPLICATE）会拒绝相同负载
		payload := append([]byte(fmt.Sprintf("%s doc %02d\n", prefix, i)), data...)
		uploadID := s.queueUploadFile(kbID, fileName, payload)
		rid := s.env.Send("kb.file.upload_complete", map[string]any{"upload_id": uploadID}, "", false)
		resp := s.env.AwaitUnary(rid)
		s.Require().True(resp.OK, "upload_complete(%s) 应成功: %v", fileName, resp.Payload)
		task := s.queueTaskByDoc(kbID, fileName)
		taskIDs = append(taskIDs, task["id"].(string))
	}
	return taskIDs
}

// queueUploadFile 分帧上传（大帧减少往返），返回 upload_id。
func (s *KBQueueDrainSuite) queueUploadFile(kbID, fileName string, data []byte) string {
	s.T().Helper()
	hash := kbSha256Hex(data)
	rid := s.env.Send("kb.doc.upload", map[string]any{
		"kb_id": kbID, "file_name": fileName,
		"size": len(data), "file_hash": hash,
	}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "upload 发起失败: %v", resp.Payload)
	upload := resp.Payload["upload"].(map[string]any)
	uploadID := upload["upload_id"].(string)
	resolved := upload["resolved_path"].(string)
	for off := 0; off < len(data); off += 256 {
		end := off + 256
		if end > len(data) {
			end = len(data)
		}
		final := end >= len(data)
		rid = s.env.Send("file.upload_chunk", map[string]any{
			"upload_id": uploadID, "resolved_path": resolved,
			"target_rel_path": "kb_queue_tmp/" + fileName,
			"data":            kbB64(data[off:end]), "final": final,
		}, "", false)
		resp = s.env.AwaitUnary(rid)
		s.Require().True(resp.OK, "分帧 %d 落盘失败: %v", off, resp.Payload)
	}
	return uploadID
}

// queueTaskByDoc 按文件名定位任务行（kb.doc.list → kb.task.progress，同
// parse_pipeline taskByDoc 形态；排除孤儿预置行）。
func (s *KBQueueDrainSuite) queueTaskByDoc(kbID, fileName string) map[string]any {
	s.T().Helper()
	rid := s.env.Send("kb.doc.list", map[string]any{"kb_id": kbID}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "%v", resp.Payload)
	var docID string
	for _, d := range resp.Payload["docs"].([]any) {
		dm := d.(map[string]any)
		if dm["file_name"] == fileName {
			docID, _ = dm["id"].(string)
		}
	}
	s.Require().NotEmpty(docID, "kb %s 无文件 %s", kbID, fileName)
	rid = s.env.Send("kb.task.progress", map[string]any{"kb_id": kbID}, "", false)
	resp = s.env.AwaitUnary(rid)
	s.Require().True(resp.OK, "%v", resp.Payload)
	for _, t := range resp.Payload["tasks"].([]any) {
		tm := t.(map[string]any)
		if tm["doc_id"] != docID {
			continue
		}
		if id, _ := tm["id"].(string); id == "it-restart-pending-task" {
			continue
		}
		return tm
	}
	s.T().Fatalf("kb %s doc %s(%s) 无任务行", kbID, fileName, docID)
	return nil
}

// taskByID 按任务 ID 查视图（kb.task.progress 直查），查不到返回 nil。
func (s *KBQueueDrainSuite) taskByID(taskID string) map[string]any {
	s.T().Helper()
	rid := s.env.Send("kb.task.progress", map[string]any{"task_ids": []string{taskID}}, "", false)
	resp := s.env.AwaitUnary(rid)
	if !resp.OK {
		return nil
	}
	tasks, _ := resp.Payload["tasks"].([]any)
	if len(tasks) == 0 {
		return nil
	}
	tm, _ := tasks[0].(map[string]any)
	return tm
}

// awaitAllTaskTerminal 等待全部任务进入终态（completed/cancelled/failed），
// 超时 fail 并 dump 诊断。
func (s *KBQueueDrainSuite) awaitAllTaskTerminal(taskIDs []string, timeout time.Duration) {
	s.T().Helper()
	deadline := time.Now().Add(timeout)
	remaining := map[string]bool{}
	for _, id := range taskIDs {
		remaining[id] = true
	}
	for time.Now().Before(deadline) && len(remaining) > 0 {
		for id := range remaining {
			t := s.taskByID(id)
			if t == nil {
				continue
			}
			if st, _ := t["status"].(string); st == "completed" || st == "cancelled" || st == "failed" {
				delete(remaining, id)
			}
		}
		if len(remaining) > 0 {
			time.Sleep(150 * time.Millisecond)
		}
	}
	if len(remaining) > 0 {
		s.dumpQueueTasks()
		keys := make([]string, 0, len(remaining))
		for id := range remaining {
			keys = append(keys, id)
		}
		s.T().Fatalf("任务未在期限内到终态（断粮?）: %v", keys)
	}
}

// awaitTaskStatusIn 等待任务到达指定状态。
func (s *KBQueueDrainSuite) awaitTaskStatusIn(taskID, status string, timeout time.Duration) {
	s.T().Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if t := s.taskByID(taskID); t != nil && t["status"] == status {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	s.dumpQueueTasks()
	s.T().Fatalf("任务 %s 未在期限内到达 %s", taskID, status)
}

// awaitTaskAnyTerminal 等待任务进入任意终态（completed/cancelled/failed）。
func (s *KBQueueDrainSuite) awaitTaskAnyTerminal(taskID string, timeout time.Duration) bool {
	s.T().Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if t := s.taskByID(taskID); t != nil {
			if st, _ := t["status"].(string); st == "completed" || st == "cancelled" || st == "failed" {
				return true
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	return false
}

// searchHasHits 走 kb.search.stream（with_answer=false，0 命中不调 LLM），
// 复用 ServerEnv.AwaitSearchStream 断言 hits 非空。
func (s *KBQueueDrainSuite) searchHasHits(kbID, query string) bool {
	s.T().Helper()
	rid := s.env.Send("kb.search.stream", map[string]any{
		"kb_id": kbID, "query": query, "top_k": 5, "with_answer": false,
	}, "", false)
	hits, _, errCode, errMsg := s.env.AwaitSearchStream(rid)
	if errCode != "" {
		s.T().Logf("search 错误: %s %s", errCode, errMsg)
		return false
	}
	return len(hits) > 0
}

// openQueueKbadminStore 打开台账 SQLite 直查（终态断言）。
func (s *KBQueueDrainSuite) openQueueKbadminStore() *kbadmin.Store {
	s.T().Helper()
	store, err := kbadmin.OpenStore(filepath.Join(pathutil.WorkspaceDir(), "kbadmin", "kbadmin.db"))
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = store.Close() })
	return store
}

// ensureVec0ForQueueSuite sqlite provider 需要 vec0 扩展落在测试二进制旁
// （dlopen 路径；同 parse_pipeline 套件 ensureVec0ForTestBinary）。
func (s *KBQueueDrainSuite) ensureVec0ForQueueSuite() {
	s.T().Helper()
	ext := ".so"
	switch runtime.GOOS {
	case "darwin":
		ext = ".dylib"
	case "windows":
		ext = ".dll"
	}
	rel := filepath.Join("third_party", "sqlite-vec", runtime.GOOS+"-"+runtime.GOARCH, "vec0"+ext)
	src := filepath.Join("..", "..", "..", rel)
	if _, err := os.Stat(src); err != nil {
		s.T().Skipf("仓库缺 vec0 扩展（%s），sqlite 全链用例跳过", src)
	}
	exe, err := os.Executable()
	s.Require().NoError(err)
	dst := filepath.Join(filepath.Dir(exe), rel)
	if _, err := os.Stat(dst); err == nil {
		return // 已就位：覆写会改写进程内已 dlopen 的同一 inode 页 → 随机 SIGSEGV
	}
	s.Require().NoError(os.MkdirAll(filepath.Dir(dst), 0o755))
	data, err := os.ReadFile(src)
	s.Require().NoError(err)
	s.Require().NoError(os.WriteFile(dst, data, 0o755))
}

// dumpQueueTasks 失败诊断：dump 本库全部任务行。
func (s *KBQueueDrainSuite) dumpQueueTasks() {
	s.T().Helper()
	rid := s.env.Send("kb.task.progress", map[string]any{"kb_id": "it-queue-kb"}, "", false)
	resp := s.env.AwaitUnary(rid)
	if resp.OK {
		s.T().Logf("tasks: %v", resp.Payload["tasks"])
	}
}
