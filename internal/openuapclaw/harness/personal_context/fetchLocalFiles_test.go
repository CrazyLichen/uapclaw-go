package personal_context

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ──────────────────────────── 测试助手 ────────────────────────────

// mustWrite 写入文件并断言成功。
func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// mustMkdir 创建目录并断言成功。
func mustMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

// mustSymlink 创建符号链接并断言成功。
func mustSymlink(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// newTestLocalFilesService 构造指向临时根目录的服务。
func newTestLocalFilesService(t *testing.T, root string) *LocalFilesFetchService {
	t.Helper()
	return newTestLocalFilesServiceWithMax(t, root, nil)
}

// newTestLocalFilesServiceWithMax 构造带 max_items_per_run 的服务。
func newTestLocalFilesServiceWithMax(t *testing.T, root string, maxItems *int) *LocalFilesFetchService {
	t.Helper()
	svc, err := NewLocalFilesFetchService(&PersonalContextFetchServiceConfig{
		ServiceID:      "svc-local",
		Provider:       "local_files",
		Enabled:        true,
		MaxItemsPerRun: maxItems,
		TimeRange:      map[string]any{"mode": "all"},
		Source:         map[string]any{"root_dir": root},
	}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return svc.(*LocalFilesFetchService)
}

// ──────────────────────────── 扫描 ────────────────────────────

// TestLocalFilesScanFiles_过滤与排序 测试扩展名/跳过目录/symlink 过滤与 casefold 排序。
func TestLocalFilesScanFiles_过滤与排序(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "b.md"), "# b")
	mustWrite(t, filepath.Join(root, "a.txt"), "a")
	mustWrite(t, filepath.Join(root, "skip.exe"), "x")
	mustMkdir(t, filepath.Join(root, "node_modules"))
	mustWrite(t, filepath.Join(root, "node_modules", "dep.md"), "dep")
	mustMkdir(t, filepath.Join(root, ".git"))
	mustWrite(t, filepath.Join(root, ".git", "config.md"), "git")
	mustSymlink(t, filepath.Join(root, "link.md"), filepath.Join(root, "b.md"))

	items, err := localFilesScanFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("期望 2 个候选（.exe/跳过目录/symlink 过滤），got %d: %+v", len(items), items)
	}
	// 排序：文件名 casefold 排序，a 在 b 前
	if items[0]["relative_path"] != "a.txt" || items[1]["relative_path"] != "b.md" {
		t.Fatalf("顺序错误: %v %v", items[0]["relative_path"], items[1]["relative_path"])
	}
	if _, ok := items[0]["mtime_ns"].(int64); !ok {
		t.Fatalf("mtime_ns 应为 int64: %T", items[0]["mtime_ns"])
	}
	if _, ok := items[0]["size"].(int64); !ok {
		t.Fatalf("size 应为 int64: %T", items[0]["size"])
	}
	if items[0]["extension"] != ".txt" {
		t.Fatalf("extension 错误: %v", items[0]["extension"])
	}
}

// TestLocalFilesScanFiles_跳过目录保留真子目录 测试被跳过目录名只过滤同名。
func TestLocalFilesScanFiles_嵌套遍历(t *testing.T) {
	root := t.TempDir()
	mustMkdir(t, filepath.Join(root, "sub"))
	mustWrite(t, filepath.Join(root, "sub", "deep.json"), "{}")
	items, err := localFilesScanFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0]["relative_path"] != "sub/deep.json" {
		t.Fatalf("嵌套遍历错误: %+v", items)
	}
}

// TestLocalFilesRootDir_校验 测试 root_dir 缺失与不可用。
func TestLocalFilesRootDir_校验(t *testing.T) {
	if _, err := localFilesRootDir(&PersonalContextFetchServiceConfig{Source: map[string]any{}}); err == nil {
		t.Fatal("root_dir 缺失应报错")
	}
	if _, err := localFilesRootDir(&PersonalContextFetchServiceConfig{
		Source: map[string]any{"root_dir": t.TempDir() + "/nonexistent"}}); err == nil {
		t.Fatal("不存在的目录应报错")
	}
	if _, err := localFilesRootDir(&PersonalContextFetchServiceConfig{
		Source: map[string]any{"root_dir": "~~~/"}}); err == nil {
		t.Fatal("无效值应报错")
	}
}

// ──────────────────────────── PrepareRun ────────────────────────────

// TestLocalFilesPrepareRun_候选形状与选择 测试候选 dict 形状与 all 时间档。
func TestLocalFilesPrepareRun_候选形状与选择(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "note.md"), "# note")
	older := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(root, "note.md"), older, older); err != nil {
		t.Fatal(err)
	}
	svc := newTestLocalFilesService(t, root)
	candidates, err := svc.PrepareRun(context.Background(), "run-1", time.Now(), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 {
		t.Fatalf("got %d", len(candidates))
	}
	c := candidates[0]
	if c["resource_lane"] != "file" || c["locator"] == "" || c["root_dir"] != root {
		t.Fatalf("候选形状错误: %+v", c)
	}
	if c["stable_id"] != c["locator"] {
		t.Fatalf("stable_id 应为 normcase 绝对路径: %v", c["stable_id"])
	}
	if _, ok := c["revision_id"].(string); !ok {
		t.Fatalf("revision_id 应为字符串: %T", c["revision_id"])
	}
	if _, ok := c["candidate_time"].(string); !ok {
		t.Fatalf("candidate_time 应为字符串: %T", c["candidate_time"])
	}
}

// TestLocalFilesPrepareRun_游标字段校验 测试非法游标字段报错。
func TestLocalFilesPrepareRun_游标字段校验(t *testing.T) {
	svc := newTestLocalFilesService(t, t.TempDir())
	if _, err := svc.PrepareRun(context.Background(), "run-1", time.Now(),
		map[string]any{"bogus": 1}, false); err == nil {
		t.Fatal("非法游标字段应报错")
	}
}

// TestLocalFilesPrepareRun_时间档过滤 测试 recent 时间档把旧文件挡在候选外。
func TestLocalFilesPrepareRun_时间档过滤(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "old.md"), "old")
	stale := time.Now().AddDate(0, 0, -30)
	if err := os.Chtimes(filepath.Join(root, "old.md"), stale, stale); err != nil {
		t.Fatal(err)
	}
	svc, err := NewLocalFilesFetchService(&PersonalContextFetchServiceConfig{
		ServiceID: "svc", Provider: "local_files", Enabled: true,
		TimeRange: map[string]any{"mode": "recent", "recent_days": 7},
		Source:    map[string]any{"root_dir": root},
	}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	candidates, err := svc.(*LocalFilesFetchService).PrepareRun(context.Background(), "run-1", time.Now(), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 0 {
		t.Fatalf("30 天前文件应被 recent 7 天档过滤: %d", len(candidates))
	}
}

// TestLocalFilesPrepareRun_上限截断 测试 max_items_per_run 与缺省 100。
func TestLocalFilesPrepareRun_上限截断(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 3; i++ {
		mustWrite(t, filepath.Join(root, timeSortName(i)+".txt"), "x")
	}
	limit := 2
	svc := newTestLocalFilesServiceWithMax(t, root, &limit)
	candidates, err := svc.PrepareRun(context.Background(), "run-1", time.Now(), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 2 {
		t.Fatalf("limit=2 应截断到 2: %d", len(candidates))
	}
}

// timeSortName 生成 f00/f01 形态的稳定文件名。
func timeSortName(i int) string {
	return string(rune('a'+i)) + "-" + time.Now().Format("150405") + "-" + string(rune('a'+i))
}

// ──────────────────────────── Fetch 半边 ────────────────────────────

// TestLocalFilesFetch_空候选单批 测试空候选产出 batch-0。
func TestLocalFilesFetch_空候选单批(t *testing.T) {
	svc := newTestLocalFilesService(t, t.TempDir())
	var batches []*FetchBatch
	err := svc.Fetch(context.Background(), "run-1", nil, nil, func(b *FetchBatch) error {
		batches = append(batches, b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || batches[0].BatchID != "batch-0" || len(batches[0].Items) != 0 {
		t.Fatalf("空候选应产出 batch-0: %+v", batches)
	}
}

// TestLocalFilesFetch_分批与偏移记账 测试 20/批切分与 skipped 记账。
func TestLocalFilesFetch_分批与偏移记账(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 22; i++ {
		mustWrite(t, filepath.Join(root, fmt.Sprintf("f%02d.txt", i)), strings.Repeat("x", i+1))
	}
	mustWrite(t, filepath.Join(root, "empty.txt"), "  ")
	svc := newTestLocalFilesService(t, root)
	candidates, err := svc.PrepareRun(context.Background(), "run-1", time.Now(), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	var batches []*FetchBatch
	err = svc.Fetch(context.Background(), "run-1", nil, candidates, func(b *FetchBatch) error {
		batches = append(batches, b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) != 2 {
		t.Fatalf("期望 2 批（20+2），got %d", len(batches))
	}
	if batches[0].BatchID != "batch-0" || batches[1].BatchID != "batch-1" {
		t.Fatalf("批次 ID 错误: %s %s", batches[0].BatchID, batches[1].BatchID)
	}
	if batches[0].AttemptedCount != 20 || batches[1].AttemptedCount != 3 {
		t.Fatalf("attempted_count 错误: %d %d", batches[0].AttemptedCount, batches[1].AttemptedCount)
	}
	if len(batches[0].SkippedOffsets) != 1 {
		t.Fatalf("empty.txt 应记 skipped（casefold 排序后位于批0 offset 0）: %v", batches[0].SkippedOffsets)
	}
	if len(batches[0].SuccessOffsets) != 19 || len(batches[1].SuccessOffsets) != 3 {
		t.Fatalf("成功偏移记账错误: %v %v", batches[0].SuccessOffsets, batches[1].SuccessOffsets)
	}
}

// TestLocalFilesMaterialize_超限守卫 测试文件大小上限。
func TestLocalFilesMaterialize_超限守卫(t *testing.T) {
	root := t.TempDir()
	big := filepath.Join(root, "big.txt")
	mustWrite(t, big, strings.Repeat("x", localFilesTextMaxSize+1))
	_, err := localFilesMaterializeCandidate(map[string]any{
		"path": big, "extension": ".txt", "mtime_ns": int64(0), "size": int64(0),
	})
	if err == nil {
		t.Fatal("超限应报错")
	}
}

// TestLocalFilesMaterialize_并发修改守卫 测试读前后 mtime/size 比对。
func TestLocalFilesMaterialize_并发修改守卫(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "changing.txt")
	mustWrite(t, path, "hello")
	info, _ := os.Stat(path)
	_, err := localFilesMaterializeCandidate(map[string]any{
		"path": path, "extension": ".txt",
		"mtime_ns": info.ModTime().UnixNano() + 1, "size": info.Size(),
	})
	if err == nil {
		t.Fatal("候选指纹与现状不一致应报错")
	}
}

// TestLocalFilesChangeItem_形状 测试变更项 metadata 形状与 logical_id。
func TestLocalFilesChangeItem_形状(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "note.md")
	mustWrite(t, path, "# hello")
	info, _ := os.Stat(path)
	item, err := localFilesChangeItem(root, map[string]any{
		"relative_path":       "note.md",
		"path":                path,
		"size":                info.Size(),
		"mtime_ns":            info.ModTime().UnixNano(),
		"content_revision_id": "abc123",
		"content":             "# hello",
		"raw_snapshot":        []byte("# hello"),
		"content_truncated":   false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if item.LogicalID != localFilesLogicalID(root, "note.md") {
		t.Fatalf("logical_id 错误: %s", item.LogicalID)
	}
	if item.Operation != "upsert" || item.Title == nil || *item.Title != "note.md" {
		t.Fatalf("title/operation 错误: %+v", item)
	}
	if item.Metadata["raw_snapshot_available"] != true {
		t.Fatalf("raw_snapshot_available 错误: %v", item.Metadata["raw_snapshot_available"])
	}
}

// TestLocalFilesRevisionID_与LogicalID 测试摘要函数。
func TestLocalFilesRevisionID_与LogicalID(t *testing.T) {
	if got := localFilesRevisionID([]byte("x")); len(got) != 64 {
		t.Fatalf("sha256 hex 长度: %s", got)
	}
	digest := sha256.Sum256([]byte("/root"))
	if got, want := localFilesLogicalID("/root", "a.md"),
		"local_files:"+hex.EncodeToString(digest[:])+":a.md"; got != want {
		t.Fatalf("logical_id: %s != %s", got, want)
	}
}
