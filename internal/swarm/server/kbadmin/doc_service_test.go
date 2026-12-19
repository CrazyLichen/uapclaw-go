package kbadmin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
)

// newDocSvcWithStore 测试助手：内存外真实 SQLite store + DocService + 临时目录
func newDocSvcWithStore(t *testing.T) (*DocService, *Store, string) {
	t.Helper()
	store, err := OpenStore(filepath.Join(t.TempDir(), "kbadmin.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	svc := NewDocService(store, nil)
	dir := t.TempDir()
	return svc, store, dir
}

// TestSubmitParseTask_建任务建文档 建任务链：kb_doc(pending) + kb_task(pending)
func TestSubmitParseTask_建任务建文档(t *testing.T) {
	svc, store, dir := newDocSvcWithStore(t)
	kb := &KBInfo{ID: "kb-1", Name: "n", Type: "document", CreatedAt: 1, UpdatedAt: 1}
	if err := store.KB().Create(kb); err != nil {
		t.Fatal(err)
	}
	fp := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(fp, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	task, doc, err := svc.SubmitParseTask("kb-1", "a.txt", fp, 5, "hash-a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != "pending" || doc.ParseStatus != "pending" {
		t.Fatalf("任务/文档应 pending: %+v %+v", task, doc)
	}
	if doc.ContentHash != "hash-a" || doc.KBID != "kb-1" {
		t.Fatalf("doc 字段不符: %+v", doc)
	}
	if task.DocID != doc.ID {
		t.Fatalf("task.DocID 应指向 doc: %+v", task)
	}
}

// TestSubmitParseTask_重复上传拒单 同 KB 同 hash 二次提交 → DOC_DUPLICATE
func TestSubmitParseTask_重复上传拒单(t *testing.T) {
	svc, store, dir := newDocSvcWithStore(t)
	_ = store.KB().Create(&KBInfo{ID: "kb-1", Name: "n", CreatedAt: 1, UpdatedAt: 1})
	fp := filepath.Join(dir, "a.txt")
	_ = os.WriteFile(fp, []byte("hello"), 0o644)
	_, _, err := svc.SubmitParseTask("kb-1", "a.txt", fp, 5, "dup-hash", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = svc.SubmitParseTask("kb-1", "other.txt", fp, 5, "dup-hash", nil)
	if !errors.Is(err, ErrDocDuplicate) {
		t.Fatalf("同 KB 同 hash 第二次应 DOC_DUPLICATE, got %v", err)
	}
}

// TestSubmitParseTask_failed文档放行重复 去重判据不含 failed/cancelled（可重传修复）
func TestSubmitParseTask_failed文档放行重复(t *testing.T) {
	svc, store, dir := newDocSvcWithStore(t)
	_ = store.KB().Create(&KBInfo{ID: "kb-1", Name: "n", CreatedAt: 1, UpdatedAt: 1})
	fp := filepath.Join(dir, "a.txt")
	_ = os.WriteFile(fp, []byte("hello"), 0o644)
	_, doc, err := svc.SubmitParseTask("kb-1", "a.txt", fp, 5, "dup-hash", nil)
	if err != nil {
		t.Fatal(err)
	}
	doc.ParseStatus = "failed"
	if err := store.Doc().Update(doc); err != nil {
		t.Fatal(err)
	}
	if _, _, err = svc.SubmitParseTask("kb-1", "a.txt", fp, 5, "dup-hash", nil); err != nil {
		t.Fatalf("failed 文档同 hash 应放行重建, got %v", err)
	}
}

// TestSubmitParseTask_kb不存在拒单
func TestSubmitParseTask_kb不存在拒单(t *testing.T) {
	svc, _, dir := newDocSvcWithStore(t)
	fp := filepath.Join(dir, "a.txt")
	_ = os.WriteFile(fp, []byte("hello"), 0o644)
	if _, _, err := svc.SubmitParseTask("no-such", "a.txt", fp, 5, "", nil); !errors.Is(err, ErrKBNotFound) {
		t.Fatalf("期望 ErrKBNotFound, got %v", err)
	}
}

// TestImportManual_落盘入队 30.6c：文本落盘 → 解析任务提交真链
func TestImportManual_落盘入队(t *testing.T) {
	svc, store, dir := newDocSvcWithStore(t)
	_ = store.KB().Create(&KBInfo{ID: "kb-im", Name: "n", Type: "document"})
	enqueue := make(chan string, 1)
	svc.SetEnqueue(func(id string) { enqueue <- id })
	svc.SetUploadsRoot(filepath.Join(dir, "kb_uploads"))

	task, doc, err := svc.ImportManual("kb-im", "手册.txt", "手动导入的正文内容", filepath.Join(dir, "kb_uploads"))
	if err != nil {
		t.Fatalf("ImportManual: %v", err)
	}
	if task.ID == "" || doc.ID == "" {
		t.Fatal("task/doc 应非空")
	}
	if _, err := os.Stat(doc.MetaJSON); err == nil {
		t.Fatal("MetaJSON 应为 JSON 串而非路径")
	}
	select {
	case id := <-enqueue:
		if id != task.ID {
			t.Fatalf("enqueue 任务不符: %s != %s", id, task.ID)
		}
	default:
		t.Fatal("应入队")
	}
	// KB 不存在
	if _, _, err := svc.ImportManual("nope", "x.txt", "c", dir); !errors.Is(err, ErrKBNotFound) {
		t.Fatalf("应 ErrKBNotFound, got %v", err)
	}
}

// TestImportURL_httptest 30.6c：httptest 边界替身拉取 → 落盘 → 任务提交
func TestImportURL_httptest(t *testing.T) {
	svc, store, dir := newDocSvcWithStore(t)
	_ = store.KB().Create(&KBInfo{ID: "kb-iu", Name: "n", Type: "document"})
	svc.SetUploadsRoot(filepath.Join(dir, "kb_uploads"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html><body>网页正文抓取测试</body></html>"))
	}))
	defer srv.Close()

	task, _, err := svc.ImportURL("kb-iu", srv.URL+"/page", filepath.Join(dir, "kb_uploads"))
	if err != nil {
		t.Fatalf("ImportURL: %v", err)
	}
	if task.ID == "" {
		t.Fatal("task 应非空")
	}
	// 非 http(s) 拒绝
	if _, _, err := svc.ImportURL("kb-iu", "ftp://x/y", dir); err == nil {
		t.Fatal("ftp 应拒绝")
	}
}

// TestDocService_Delete_上传源文件清理 磁盘半边回归（2026-12 实测：界面提示
// 删除成功但 kb_uploads/{upload_id}/ 目录滞留）。对齐 WeKnora
// knowledge_delete.go:626-635——台账行删完后清理上传源文件（失败仅日志，
// 只孤儿存储不孤儿行）；kb_uploads 外路径不清（防逃逸）。
func TestDocService_Delete_上传源文件清理(t *testing.T) {
	t.Setenv("UAPCLAW_DATA_DIR", t.TempDir())
	pathutil.ResetCache()
	t.Cleanup(pathutil.ResetCache)
	svc, store, _ := newDocSvcWithStore(t)
	require.NoError(t, store.KB().Create(&KBInfo{ID: "kb-rm", Name: "n", Type: "document", CreatedAt: 1, UpdatedAt: 1}))
	now := time.Now().Unix()
	workspace := pathutil.WorkspaceDir()
	uploadDir := filepath.Join(workspace, "kb_uploads", "rm-doc-upload-1")
	require.NoError(t, os.MkdirAll(uploadDir, 0o755))
	srcFile := filepath.Join(uploadDir, "a.txt")
	require.NoError(t, os.WriteFile(srcFile, []byte("x"), 0o644))
	require.NoError(t, store.Doc().Create(&KBDoc{ID: "doc-rm", KBID: "kb-rm", FileName: "a.txt",
		ParseStatus: "completed", MetaJSON: fmt.Sprintf(`{"final_path":%q}`, srcFile),
		LastActivityAt: now, CreatedAt: now, UpdatedAt: now}))
	// kb_uploads 外路径不清（防 MetaJSON 被改后的逃逸）
	escapeDir := filepath.Join(t.TempDir(), "escape")
	require.NoError(t, os.MkdirAll(escapeDir, 0o755))
	require.NoError(t, store.Doc().Create(&KBDoc{ID: "doc-escape", KBID: "kb-rm", FileName: "b.txt",
		ParseStatus: "completed", MetaJSON: fmt.Sprintf(`{"final_path":%q}`, filepath.Join(escapeDir, "b.txt")),
		LastActivityAt: now, CreatedAt: now, UpdatedAt: now}))

	require.NoError(t, svc.Delete(context.Background(), "doc-rm"))
	require.NoDirExists(t, uploadDir, "删除文档后上传源文件目录应清理")
	_, err := store.Doc().Get("doc-rm")
	require.Error(t, err, "台账行应删除")
	require.DirExists(t, escapeDir, "kb_uploads 外路径不应被清理")
}

// TestSubmitParseTask_Title默认与FileName同值_可被meta覆盖 file 上传 Title=FileName
// 双列同值（对齐 WeKnora knowledge_create.go:184-185）；meta.Title 显式覆盖（URL 抽取链）
func TestSubmitParseTask_Title默认与FileName同值_可被meta覆盖(t *testing.T) {
	svc, store, dir := newDocSvcWithStore(t)
	_ = store.KB().Create(&KBInfo{ID: "kb-t1", Name: "n", Type: "document"})
	fp := filepath.Join(dir, "ESA9100手册.pdf")
	if err := os.WriteFile(fp, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, doc, err := svc.SubmitParseTask("kb-t1", "ESA9100手册.pdf", fp, 5, "hash-t1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Title != "ESA9100手册.pdf" {
		t.Fatalf("Title 应默认与 FileName 同值，got %q", doc.Title)
	}
	if doc.FileName != "ESA9100手册.pdf" {
		t.Fatalf("FileName 应不变，got %q", doc.FileName)
	}
	// meta.Title 显式覆盖（URL 网页标题抽取链写入）
	fp2 := filepath.Join(dir, "url_abc.html")
	if err := os.WriteFile(fp2, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, doc2, err := svc.SubmitParseTask("kb-t1", "url_abc.html", fp2, 5, "hash-t2", nil,
		&DocUploadMeta{Title: "ESA9100xxx 安装指南"})
	if err != nil {
		t.Fatal(err)
	}
	if doc2.Title != "ESA9100xxx 安装指南" {
		t.Fatalf("meta.Title 应覆盖，got %q", doc2.Title)
	}
	if doc2.FileName != "url_abc.html" {
		t.Fatalf("FileName 应保持 URL 派生名，got %q", doc2.FileName)
	}
}

// TestImportURL_抽取网页标题写入DocTitle 对齐 WeKnora knowledge_process.go:4304-4306
// extractedTitle 语义：<title> 存在则写 KBDoc.Title；FileName 保持 URL 派生名；
// 无 <title> 时 Title 回退 FileName（WK :664-665 兜底）
func TestImportURL_抽取网页标题写入DocTitle(t *testing.T) {
	svc, store, dir := newDocSvcWithStore(t)
	_ = store.KB().Create(&KBInfo{ID: "kb-iu2", Name: "n", Type: "document"})
	svc.SetUploadsRoot(filepath.Join(dir, "kb_uploads"))
	body := "<html><head><title>ESA9100xxx 设备手册</title></head><body>正文</body></html>"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	_, doc, err := svc.ImportURL("kb-iu2", srv.URL+"/page", filepath.Join(dir, "kb_uploads"))
	if err != nil {
		t.Fatal(err)
	}
	if doc.Title != "ESA9100xxx 设备手册" {
		t.Fatalf("Title 应为网页抽取标题，got %q", doc.Title)
	}
	if doc.FileName == "ESA9100xxx 设备手册" {
		t.Fatalf("FileName 应保持 URL 派生名，got %q", doc.FileName)
	}

	// 无 <title>：Title 回退 FileName
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html><body>no title</body></html>"))
	}))
	defer srv2.Close()
	_, doc2, err := svc.ImportURL("kb-iu2", srv2.URL+"/plain", filepath.Join(dir, "kb_uploads"))
	if err != nil {
		t.Fatal(err)
	}
	if doc2.Title != doc2.FileName || doc2.Title == "" {
		t.Fatalf("无 <title> 应回退 FileName，got Title=%q FileName=%q", doc2.Title, doc2.FileName)
	}
	// HTML 实体解码
	srv3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<TITLE>A &amp; B</TITLE>"))
	}))
	defer srv3.Close()
	_, doc3, err := svc.ImportURL("kb-iu2", srv3.URL+"/ent", filepath.Join(dir, "kb_uploads"))
	if err != nil {
		t.Fatal(err)
	}
	if doc3.Title != "A & B" {
		t.Fatalf("应解码 HTML 实体，got %q", doc3.Title)
	}
}
