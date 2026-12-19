package kbadmin

// image_evidence_test.go 图片证据链单测（2026-12-14 批，对齐 WeKnora
// searchutil/image_evidence_test.go 形状）。

import (
	"os"
	"path/filepath"
	"testing"

	wspath "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
)

// mkImageHit 测试助手：构造图片证据型命中
func mkImageHit(chunkID, imagePath string, vector bool, evidence bool) SearchHit {
	h := SearchHit{
		ChunkID: chunkID,
		KBIDs:   []string{"kb-1"},
		Metadata: map[string]any{
			"image_path": imagePath,
		},
	}
	if vector {
		h.Metadata["source_type"] = "image_vector"
	}
	if evidence {
		h.Metadata["kb_image_evidence"] = true
	}
	return h
}

// TestIsImageEvidence 证据判定：kb_image_evidence / image_vector 型命中
func TestIsImageEvidence(t *testing.T) {
	if !IsImageEvidence(mkImageHit("c1", "/x/images/a.png", true, false)) {
		t.Fatal("image_vector 型应判证据")
	}
	if !IsImageEvidence(mkImageHit("c1", "/x/images/a.png", false, true)) {
		t.Fatal("kb_image_evidence 标记应判证据")
	}
	if IsImageEvidence(SearchHit{}) {
		t.Fatal("空命中不判证据")
	}
	if IsImageEvidence(mkImageHit("c1", "/x/images/a.png", false, false)) {
		t.Fatal("普通文本命中不判证据")
	}
}

// TestCaptureImageEvidence 从 metadata image_path 冻结 MatchedImages；
// 非证据型不冻结；已冻结不重复
func TestCaptureImageEvidence(t *testing.T) {
	h := mkImageHit("c1", "doc1/images/a.png", true, false)
	CaptureImageEvidence(&h)
	if len(h.MatchedImages) != 1 || h.MatchedImages[0].Path != "doc1/images/a.png" {
		t.Fatalf("冻结失败: %+v", h.MatchedImages)
	}
	if h.MatchedImages[0].ChunkID != "c1" || h.MatchedImages[0].KBID != "kb-1" {
		t.Fatalf("证据字段不符: %+v", h.MatchedImages[0])
	}
	first := h.MatchedImages
	CaptureImageEvidence(&h)
	if len(h.MatchedImages) != 1 || &h.MatchedImages[0] != &first[0] {
		t.Fatal("重复冻结应幂等")
	}
	plain := mkImageHit("c2", "doc1/images/a.png", false, false)
	CaptureImageEvidence(&plain)
	if len(plain.MatchedImages) != 0 {
		t.Fatal("非证据型不冻结")
	}
}

// TestInheritImageEvidence 被弃副本证据继承（防证据随去重丢失）
func TestInheritImageEvidence(t *testing.T) {
	kept := mkImageHit("text-hit", "doc1/images/a.png", false, false)
	dropped := mkImageHit("vector-hit", "doc1/images/a.png", true, false)
	InheritImageEvidence(&kept, &dropped)
	if len(kept.MatchedImages) != 1 {
		t.Fatalf("保留方应继承证据: %+v", kept.MatchedImages)
	}
	if v, _ := kept.Metadata["kb_image_evidence"].(bool); !v {
		t.Fatal("保留方应打 kb_image_evidence 标记")
	}
}

// TestContextImages 上限去重与读图（真文件：临时目录伪造 kb_uploads 根）
func TestContextImages(t *testing.T) {
	// 伪造 kb_uploads/doc1/images/a.png（1x1 PNG）
	// WorkspaceDir = {home}/.uapclaw（UAPCLAW_DATA_DIR 缺省时）——伪造
	// home 使 workspace 指向临时目录；SetUserHome 重置包级缓存（restore 还原）
	fakeHome := t.TempDir()
	root := filepath.Join(fakeHome, ".uapclaw")
	imgDir := filepath.Join(root, "kb_uploads", "doc1", "images")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	png := []byte{
		0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
		0, 0, 0, 13, 'I', 'H', 'D', 'R',
		0, 0, 0, 1, 0, 0, 0, 1, 8, 6, 0, 0, 0,
		0x1f, 0x15, 0xc4, 0x89,
		0, 0, 0, 10, 'I', 'D', 'A', 'T', 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00, 0x05, 0x00, 0x01, 0x0d,
		0x0a, 0x2d, 0xb4,
		0, 0, 0, 0, 'I', 'E', 'N', 'D',
	}
	if err := os.WriteFile(filepath.Join(imgDir, "a.png"), png, 0o644); err != nil {
		t.Fatal(err)
	}
	origHome := os.Getenv("HOME")
	wspath.SetUserHome(fakeHome)
	defer func() { wspath.SetUserHome(origHome) }()

	hits := []SearchHit{
		mkImageHit("c1", "doc1/images/a.png", true, false),
		mkImageHit("c2", "doc1/images/a.png", false, false), // 同图去重
	}
	images, positions := ContextImages(hits, MaxContextImages)
	if len(images) != 1 || len(positions) != 1 || positions[0] != 0 {
		t.Fatalf("同图应去重为一张: %v %v", images, positions)
	}
	if images[0].ChunkID != "c1" {
		t.Fatalf("证据应挂首个命中: %+v", images[0])
	}
	if len(images[0].DataURI) == 0 || !strings_Contains(images[0].DataURI, "data:image/png;base64,") {
		t.Fatalf("data URI 形态不符: %s", images[0].DataURI[:60])
	}

	// 越界路径拒绝
	hits2 := []SearchHit{mkImageHit("c3", "../../etc/passwd", true, false)}
	images2, _ := ContextImages(hits2, MaxContextImages)
	if len(images2) != 0 {
		t.Fatal("路径逃逸应拒绝")
	}
}

// strings_Contains 测试助手（避免 import 冲突的简写）
func strings_Contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}

// TestImageSourcesNote 说明文字渲染
func TestImageSourcesNote(t *testing.T) {
	if ImageSourcesNote(nil) != "" {
		t.Fatal("无图返回空串")
	}
	note := ImageSourcesNote([]ContextImage{{ChunkID: "c1", Path: "doc1/images/a.png"}})
	if note == "" || !strings_Contains(note, "doc1/images/a.png") {
		t.Fatalf("说明文字应含图片路径: %s", note)
	}
}

// TestContextImages_正文命中不附图 2026-12-30 回退（D-KB-T-3 反转）：正文
// chunk 命中含 kbimg:// 占位但无 image_vector 标记 → 不产生图片证据
// （对齐 WeKnora IsImageEvidence :27-36 口径）
func TestContextImages_正文命中不附图(t *testing.T) {
	hits := []SearchHit{
		{ChunkID: "t1", Text: "看图 ![x](kbimg://doc1/images/a.png)", Metadata: map[string]any{"source_type": "text"}},
	}
	images, positions := ContextImages(hits, MaxContextImages)
	if len(images) != 0 || len(positions) != 0 {
		t.Fatalf("正文命中不应产生图片证据: %v %v", images, positions)
	}
}
