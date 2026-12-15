package kbadmin

// image_evidence.go 检索面图片证据链（2026-12-14 批，对齐 WeKnora
// searchutil/image_evidence.go 一比一）。
// 语义：命中正文/图片 chunk 携带的原图证据（kb_image_evidence / image_vector
// 命中）经 CaptureImageEvidence 冻结为 MatchedImages；vision 回答模型经
// ContextImages 读取原图字节附进对话消息（上限 MaxContextImages，字节/格式
// 受 VisionImageLimits 约束）；去重继承路径经 InheritImageEvidence 防证据
// 随被弃副本丢失。
// 对应 WeKnora 代码：internal/searchutil/image_evidence.go。
// 包归属偏差（spec D3）：WK 的 searchutil 在本仓消费方全部落在 kbadmin，
// 归入 kbadmin 避免单文件包。

import (
	"encoding/base64"
	"fmt"
	"os"
	"regexp"
	"path"
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	wspath "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
)

// ──────────────────────────── 结构体 ────────────────────────────

// MatchedImage 冻结的原图证据（对齐 WeKnora MatchedImage{ChunkID, URL}；
// 单机形态 URL → kb_uploads 相对路径 Path）
type MatchedImage struct {
	// ChunkID 证据所属 chunk
	ChunkID string
	// KBID 证据所属知识库
	KBID string
	// Path kb_uploads 相对路径（kbimg:// 占位符的路径段）
	Path string
}

// ContextImage 读取出的原图（对齐 WeKnora ContextImages 返回 data URI）
type ContextImage struct {
	// ChunkID 对应命中 chunk（供 ImageSourcesNote 关联）
	ChunkID string
	// DataURI data:image/<mime>;base64,...（直附对话消息）
	DataURI string
	// Path kb_uploads 相对路径
	Path string
}

// ──────────────────────────── 常量 ────────────────────────────

// MaxContextImages 单次回答附给 vision 模型的原图上限（WeKnora 同名常量：
// 每张图的上下文成本≈一条长 passage）
const MaxContextImages = 3

// VisionImageLimits vision 聊天 API 的图片格式/大小约束（对齐 WeKnora：
// 各家最小公共集 PNG/JPEG/WebP/GIF + Anthropic 5MB 上限）
var VisionImageLimits = struct {
	MaxBytes   int64
	MIMETypes  map[string]string
}{MaxBytes: 5_000_000, MIMETypes: map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".webp": "image/webp", ".gif": "image/gif",
}}

// ──────────────────────────── 导出函数 ────────────────────────────

// IsImageEvidence 命中是否建立在图片证据上：kb_image_evidence 标记
// （mergeImageEvidence 同图去重产物）或 image_vector 型命中。
// WeKnora: searchutil.IsImageEvidence :29-36。
func IsImageEvidence(h SearchHit) bool {
	if h.Metadata == nil {
		return false
	}
	if v, _ := h.Metadata["kb_image_evidence"].(bool); v {
		return true
	}
	st, _ := h.Metadata["source_type"].(string)
	return st == "image_vector"
}

// CaptureImageEvidence 对图片证据型命中冻结 MatchedImages（从 metadata
// image_path 冻结；WeKnora :86-106 从 ImageInfo[0].URL——本仓 ImageInfo
// 落台账，命中 metadata 恒带 image_path，单冻结点等价）。
func CaptureImageEvidence(h *SearchHit) {
	if h == nil || len(h.MatchedImages) > 0 {
		return
	}
	if !IsImageEvidence(*h) {
		return
	}
	imagePath, _ := h.Metadata["image_path"].(string)
	if imagePath == "" {
		return
	}
	h.MatchedImages = append(h.MatchedImages, MatchedImage{
		ChunkID: h.ChunkID,
		KBID:    h.MetadataKBID(),
		Path:    imagePath,
	})
}

// InheritImageEvidence 去重继承：被弃副本携带图片证据时，保留方克隆继承
// MatchedImages 并打 image_vector_match 标记（WeKnora :42-59——图命中与其
// caption 命中合并后文本相同，任一侧被弃都不能丢证据）。
func InheritImageEvidence(kept, dropped *SearchHit) {
	if kept == nil || !IsImageEvidence(*dropped) {
		return
	}
	CaptureImageEvidence(kept)
	CaptureImageEvidence(dropped)
	kept.MatchedImages = append(kept.MatchedImages, dropped.MatchedImages...)
	for i := range kept.MatchedImages {
		for j := range kept.MatchedImages {
			if i != j && kept.MatchedImages[i].Path == kept.MatchedImages[j].Path &&
				i < j {
				kept.MatchedImages = append(kept.MatchedImages[:j], kept.MatchedImages[j+1:]...)
				j--
			}
		}
	}
	if kept.Metadata == nil {
		kept.Metadata = map[string]any{}
	}
	kept.Metadata["kb_image_evidence"] = true
}

// ContextImages 按命中顺序提取原图（vision 回答模型用）：仅取图片证据型
// 命中的 MatchedImages，(KBID, Path) 去重，上限 maxImages；读图失败/超限
// 仅 Warn 跳过不中断（caption 文本仍在）。
// WeKnora: searchutil.ContextImages :113-156。
func ContextImages(hits []SearchHit, maxImages int) ([]ContextImage, []int) {
	type key struct{ kb, p string }
	seen := map[key]bool{}
	var images []ContextImage
	var positions []int
	for i := range hits {
		CaptureImageEvidence(&hits[i])
		// 2026-12-15 扩展（spec 偏差：本仓无多模态 embedder、image_vector 腿
		// 恒缺——WK vision 看图依赖 image_vector 命中路径，本仓正文命中即图片
		// 证据等价物）：从命中正文内联的 kbimg:// 占位解析图片证据，与冻结的
		// MatchedImages 合并（同 (kb,path) 去重、保持命中顺序）
		for _, ref := range extractKbimgRefs(hits[i].Text) {
			hits[i].MatchedImages = append(hits[i].MatchedImages, MatchedImage{
				ChunkID: hits[i].ChunkID,
				KBID:    hits[i].MetadataKBID(),
				Path:    ref,
			})
		}
		for _, m := range hits[i].MatchedImages {
			k := key{m.KBID, m.Path}
			if seen[k] {
				continue
			}
			seen[k] = true
			uri, err := readContextImage(m.Path)
			if err != nil {
				logger.Warn(logComponent).Err(err).
					Str("image_path", m.Path).
					Msg("context image read failed, skipping")
				continue
			}
			images = append(images, ContextImage{
				ChunkID: m.ChunkID, DataURI: uri, Path: m.Path,
			})
			positions = append(positions, i)
			if len(images) >= maxImages {
				return images, positions
			}
		}
	}
	return images, positions
}

// ImageSourcesNote 上下文说明文字（对齐 WeKnora references.go:112-116
// ImageSourcesNote：告诉模型图片与来源 chunk 的对应关系）。中文文案按本仓
// prompt 语言规范。
func ImageSourcesNote(images []ContextImage) string {
	if len(images) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n以下是随上下文附带的检索图片（按顺序）：\n")
	for i, img := range images {
		fmt.Fprintf(&b, "%d. %s\n", i+1, img.Path)
	}
	return b.String()
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// readContextImage 读 kb_uploads 原图为 data URI（路径防逃逸 + 大小/格式
// 白名单受 VisionImageLimits 约束；与 web 端点 serveKBImageHTTP 同款守卫）。
func readContextImage(rel string) (string, error) {
	clean := path.Clean("/" + strings.TrimSpace(rel))
	if strings.Contains(clean, "..") {
		return "", fmt.Errorf("forbidden path: %s", rel)
	}
	ext := strings.ToLower(filepath.Ext(clean))
	mime, ok := VisionImageLimits.MIMETypes[ext]
	if !ok {
		return "", fmt.Errorf("forbidden type: %s", ext)
	}
	root := filepath.Join(wspath.WorkspaceDir(), "kb_uploads")
	full := filepath.Join(root, filepath.FromSlash(clean))
	if !strings.HasPrefix(full, root+string(os.PathSeparator)) {
		return "", fmt.Errorf("forbidden path: %s", rel)
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return "", err
	}
	if int64(len(data)) > VisionImageLimits.MaxBytes {
		return "", fmt.Errorf("image too large: %d > %d", len(data), VisionImageLimits.MaxBytes)
	}
	return fmt.Sprintf("data:%s;base64,", mime) + base64.StdEncoding.EncodeToString(data), nil
}

// answerModelSupportsVision 回答模型看图严格门控（对齐 WeKnora
// ChatModelSupportsVision：显式 supports_vision=true 才看图，nil/false 均不附）。
// 与 resolveVisionLLM 的宽松回落选型口径区分（spec 偏差 D4）。
func answerModelSupportsVision(client *llm.Model) bool {
	if client == nil || client.ClientConfig == nil || client.ClientConfig.SupportsVision == nil {
		return false
	}
	return *client.ClientConfig.SupportsVision
}

// kbimgRefRe 正文内联占位提取（kbimg:// 到首个右括号；markdown 图片语法限定）
var kbimgRefRe = regexp.MustCompile(`kbimg://[^)\s]+`)

// extractKbimgRefs 从命中正文提取 kbimg:// 相对路径集（保持出现顺序）
func extractKbimgRefs(text string) []string {
	if !strings.Contains(text, "kbimg://") {
		return nil
	}
	out := make([]string, 0, 2)
	for _, m := range kbimgRefRe.FindAllString(text, -1) {
		out = append(out, strings.TrimPrefix(m, "kbimg://"))
	}
	return out
}
