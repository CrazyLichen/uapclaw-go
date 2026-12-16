package parser

import (
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"mime"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ImageCaptioner 图片描述生成器。
// 构造即检查 LLM 客户端支持度（nil 或模型名不在白名单仅 Warn 不报错——
// caption 是软能力，禁用态合法）。归档能力经包级 CpImage 提供。
// Python: captioner.py ImageCaptioner
type ImageCaptioner struct {
	// llmClient 可选 LLM 客户端（nil = 禁用态：仅归档不 caption）。
	llmClient *llm.Model
	// language 描述语言（31.5m-ui：WeKnora vlm_config.description_language
	// 对齐；空 = 默认中文输出——2026-12-10 用户拍板改默认，显式 english 保持
	// 英文 prompt 不加尾缀）
	language string
}

// ──────────────────────────── 常量 ────────────────────────────
const (
	// imageCaptionPrompt 图片描述生成提示词。
	// 31.5h 用户拍板：抛弃 Python openjiuwen 逐字 prompt，改用 WeKnora 语义版。
	// 来源：WeKnora 无固定摄取提示词（图片描述 per-deployment tunable，前端
	// ImagePipelineSettings 可调）——本 prompt 合成自其源码两处语义：
	// internal/agent/tool_images.go 的 image-first 描述目标 + 尾句逐字取自
	// toolImageDescriptionCaution（fallible observation 纪律）。
	// 出处登记 docs/superpowers/specs/2026-12-09-domain30-30.3-source-locators-design.md §11。
	imageCaptionPrompt = "You are a document image analysis assistant for a knowledge base. " +
		"Describe the provided image so that the description can be embedded into the document text " +
		"and used for semantic retrieval. " +
		"Cover all visible content: text, figures, charts, tables, diagrams and layout; " +
		"state what the image conveys and means, not merely what it depicts. " +
		"These are fallible observations, not a verbatim source: for chart or table values, " +
		"report only numbers explicitly paired with their category, series and unit, " +
		"and state uncertainty rather than guessing. " +
		"Do not include any preamble -- output only the description."

	// imageOCRPrompt 扫描页文字提取提示词（31.5k WeKnora 语义：渲染图片交
	// Go App VLM 提取文字——"最终文字识别仍由 Go App 的 VLM 完成"，docreader
	// README；RapidOCR 仅几何预处理默认关，不引入）。合成来源同 imageCaptionPrompt
	// 先例，spec §14 登记。
	imageOCRPrompt = "You are a document text extraction assistant. " +
		"Extract ALL visible text from this document page image, " +
		"preserving the natural reading order (top-to-bottom, left-to-right). " +
		"Keep the text verbatim: do not summarize, translate, add commentary, " +
		"or infer content that is not visible. " +
		"Preserve list numbering and table cell separators with | where a table is visible. " +
		"Do not include any preamble -- output only the extracted text."

	// imageSubDir 归档图片子目录名（31.5l：固定挂源文件同级的 images/ 子目录
	// ——kb_uploads/{文档目录}/images/，随文档删除整目录回收；原 savedImageDir
	// 相对 CWD 的随机落点废止）
	imageSubDir = "images"
)

// ──────────────────────────── 全局变量 ────────────────────────────
var (
	// supportedLLMClient 支持图片 captioning 的模型名前缀白名单。
	// Python: captioner.py ImageCaptioner._supported_llm_client（类属性，
	// Go 归入包级变量区块）。
	supportedLLMClient = []string{"gpt-4o", "gpt-5", "qwen3-vl", "qwen-vl"}
)

// ──────────────────────────── 导出函数 ────────────────────────────
// NewImageCaptioner 构造 ImageCaptioner。
// 构造即调用 isLLMSupported（对齐 Python __init__ 内 self._is_llm_supported()）。
// Python: captioner.py ImageCaptioner.__init__
func NewImageCaptioner(llmClient *llm.Model, language ...string) *ImageCaptioner {
	c := &ImageCaptioner{llmClient: llmClient}
	if len(language) > 0 {
		c.language = language[0]
	}
	c.isLLMSupported()
	return c
}

// CpImage 复制图片到源文件同级 images/ 子目录并返回目标路径（31.5l 归档迁移
// ——kb_uploads/{文档目录}/images/；Python cp_image 的 savedImageDir 全局常量
// 废止，Go 无默认参数惯例下显式传源路径推导 baseDir）。
// 分支（逐条对齐 Python cp_image）：
//  1. 源不存在 → 返回 error（对齐 raise FileNotFoundError）
//  2. 目标目录创建失败 → 返回 error（对齐 makedirs 异常传播）
//  3. 源与目标同一路径 → 跳过复制直接返回目标
//  4. 复制失败 → Warn 日志 + 返回原路径 + nil（软失败，对齐 Python fallback）
//
// Python: captioner.py ImageCaptioner.cp_image（static method）
func CpImage(imageLoc string) (string, error) {
	return CpImageInto(filepath.Dir(imageLoc), imageLoc)
}

// CpImageInto 复制图片到 baseDir/images/（31.5l 归档迁移核心实现）。
func CpImageInto(baseDir, imageLoc string) (string, error) {
	if _, err := os.Stat(imageLoc); err != nil {
		return "", err
	}

	destDir := filepath.Join(baseDir, imageSubDir)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", err
	}

	destPath := filepath.Join(destDir, filepath.Base(imageLoc))

	// 仅当目标与源不同路径时复制（对齐 Python abspath 比较）
	srcAbs, srcErr := filepath.Abs(imageLoc)
	destAbs, destErr := filepath.Abs(destPath)
	if srcErr == nil && destErr == nil && srcAbs == destAbs {
		return destPath, nil
	}

	if err := copyFile(imageLoc, destPath); err != nil {
		// 对齐 Python: logger.warning(f"Failed to save copy of {image_loc} to {dest_path}: {e}")
		logger.Warn(logComponent).
			Str("image_loc", imageLoc).
			Str("dest_path", destPath).
			Err(err).
			Msg("failed to save copy of image")
		// 复制失败回落原路径（对齐 Python fall back）
		return imageLoc, nil
	}
	return destPath, nil
}

// CaptionImages 逐图串行生成 caption 列表。
// 文件不存在的图：Warn + 空串占位（对齐 Python skip 分支）。
// 顺序与输入一致（对齐 Python captions.append 逐个累积）。
// Python: captioner.py ImageCaptioner.caption_images
func (c *ImageCaptioner) CaptionImages(ctx context.Context, imageLocs []string) []string {
	captions := make([]string, 0, len(imageLocs))
	for _, imageLoc := range imageLocs {
		var caption string
		if _, err := os.Stat(imageLoc); err != nil {
			// 对齐 Python: logger.warning(f"Image file {image_loc} does not exist, skipping captioning.")
			logger.Warn(logComponent).
				Str("image_loc", imageLoc).
				Msg("image file does not exist, skipping captioning")
			caption = ""
		} else {
			caption = c.llmCall(ctx, imageLoc, imageCaptionPrompt+captionLanguageSuffix(c.language))
		}
		captions = append(captions, caption)
	}
	return captions
}

// OCRTexts 逐图提取文字（31.5k 扫描页 VLM OCR；WeKnora"渲染交 Go App VLM"
// 同语义）。白名单 gate/nil 软失败同 CaptionImages；顺序与输入一致。
// 非 image 输入缺失文件 → Warn + 空串占位。
func (c *ImageCaptioner) OCRTexts(ctx context.Context, imageLocs []string) []string {
	texts := make([]string, 0, len(imageLocs))
	for _, imageLoc := range imageLocs {
		var text string
		if _, err := os.Stat(imageLoc); err != nil {
			logger.Warn(logComponent).
				Str("image_loc", imageLoc).
				Msg("image file does not exist, skipping OCR")
			text = ""
		} else {
			text = c.llmCall(ctx, imageLoc, imageOCRPrompt+captionLanguageSuffix(c.language))
		}
		texts = append(texts, text)
	}
	return texts
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// captionLanguageSuffix 描述语言指令尾缀（语言枚举 → 英文名注入 prompt）。
// 空/未知语言 = 默认中文（2026-12-10 用户拍板：caption 全英文不可用，缺省
// 即中文；显式 english 走英文 prompt 不加尾缀）。
func captionLanguageSuffix(lang string) string {
	names := map[string]string{
		"chinese": "Simplified Chinese",
		"english": "English",
		"korean":  "Korean",
		"russian": "Russian",
	}
	name, ok := names[lang]
	if !ok || lang == "" {
		name = "Simplified Chinese" // 缺省中文
	}
	if name == "English" {
		return "" // 英文 prompt 本体即英文，无需尾缀
	}
	return "\nRespond in " + name + "."
}

// init 注册 Python 端补充的 MIME 类型映射（幂等：retrieval/common/document.go
// init 已注册过，重复注册同一映射无副作用；字面对齐 captioner.py 模块级
// mimetypes.add_type("image/jpeg", ".jfif", strict=True)）。
func init() {
	// Python mimetypes.add_type 无返回值；注册失败仅影响该扩展名识别
	_ = mime.AddExtensionType(".jfif", "image/jpeg")
}

// isLLMSupported 检查 LLM 客户端对图片 captioning 的支持度。
// 两分支均仅 Warn 不报错（对齐 Python docstring 声明的 bool 语义但实现
// 只打日志）：
//  1. nil 客户端 → 禁用态提示
//  2. 模型名前缀不在白名单 → 可能不支持提示
//
// Python: captioner.py ImageCaptioner._is_llm_supported
func (c *ImageCaptioner) isLLMSupported() {
	if c.llmClient == nil {
		// Python f"...empty {self.llm_client=}..." 的 = 自省语法 Go 无等价物，
		// 用字面 "nil" 近似（偏差归档 spec §8-3）
		logger.Warn(logComponent).
			Str("llm_client", "nil").
			Msg("image captioning is disabled for empty llm_client, please ensure an appropriate VLM is used")
		return
	}
	modelName := ""
	if c.llmClient.ModelConfig != nil {
		modelName = c.llmClient.ModelConfig.ModelName
	}
	for _, base := range supportedLLMClient {
		if strings.HasPrefix(modelName, base) {
			return
		}
	}
	// 对齐 Python f"{self.llm_client.model_config.model_name=} may not be supported..."
	logger.Warn(logComponent).
		Str("model_name", modelName).
		Msg("model may not be supported for image captioning, please ensure an appropriate VLM is used")
}

// llmCall 生成单张图片的 caption。
// 流程（逐条对齐 Python _llm_call_async）：
//  1. nil 客户端 → 返回空串（禁用态非失败）
//  2. mime 按扩展名检测；未知 → 回落 image/png + Warn
//  3. 读文件 base64 编码
//  4. 多模态消息（text 提示词 + image_url data URI）Invoke
//  5. resp.Content.Text() 取描述
//  6. 任一步失败 → Warn + 返回空串（软失败）
//
// Python: captioner.py ImageCaptioner._llm_call_async
func (c *ImageCaptioner) llmCall(ctx context.Context, imageLoc, prompt string) string {
	if c.llmClient == nil {
		return ""
	}

	// 对齐 Python: mime_type, _ = mimetypes.guess_type(image_loc)
	mimeType := mime.TypeByExtension(filepath.Ext(imageLoc))
	if mimeType == "" {
		mimeType = "image/png"
		// 对齐 Python: logger.warning(f"Could not determine MIME type for {image_loc=}, using {mime_type}")
		logger.Warn(logComponent).
			Str("image_loc", imageLoc).
			Str("mime_type", mimeType).
			Msg("could not determine MIME type, using fallback")
	}

	// 对齐 Python: logger.info(f"Calling LLM for image captioning for {image_loc=}")
	logger.Info(logComponent).
		Str("image_loc", imageLoc).
		Msg("calling LLM for image captioning")

	imageBytes, err := os.ReadFile(imageLoc)
	if err != nil {
		// 对齐 Python: logger.warning(f"LLM-based caption for {image_loc=} with invocation failed for {image_loc}: {e}")
		//（Python 该条日志变量冗余，Go 字段单次——偏差归档 spec §8-4）
		logger.Warn(logComponent).
			Str("image_loc", imageLoc).
			Err(err).
			Msg("LLM-based caption failed for image")
		return ""
	}
	imageB64 := base64.StdEncoding.EncodeToString(imageBytes)

	// 对齐 Python messages=[{"role": "user", "content": [
	//   {"type": "text", "text": IMAGE_CAPTION_PROMPT},
	//   {"type": "image_url", "image_url": {"url": f"data:{mime_type};base64,{image_b64}"}}]}]
	msg := llmschema.NewUserMessage("", llmschema.WithMultiModalContent(
		llmschema.ContentPart{
			Type: "text",
			Text: prompt,
		},
		llmschema.ContentPart{
			Type: "image_url",
			ImageURL: &llmschema.ImageURL{
				URL: fmt.Sprintf("data:%s;base64,%s", mimeType, imageB64),
			},
		},
	))

	resp, err := c.llmClient.Invoke(ctx, model_clients.NewMessagesParam(msg))
	if err != nil {
		// 对齐 Python: logger.warning(f"LLM-based caption ... failed ...: {e}")
		//（Python 该条日志变量冗余，Go 字段单次——偏差归档 spec §8-4）
		logger.Warn(logComponent).
			Str("image_loc", imageLoc).
			Err(err).
			Msg("LLM-based caption failed for image")
		return ""
	}
	if resp == nil {
		return ""
	}
	// 对齐 Python: return resp.content if hasattr(resp, "content") else str(resp)
	return resp.Content.Text()
}

// copyFile 读源写目标复制文件。
// Python shutil.copy2 保留元数据；caption 场景仅读内容，元数据对下游
// （13.4 多模态嵌入读内容）无意义——偏差归档 spec §8-2。
func copyFile(src, dest string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dest, data, 0o644)
}

// kbimgSchemeRetrievalPlaceholder 正文图片占位 scheme（2026-12-14 批，对齐
// WeKnora provider:// 占位语义——解析层恒定行为，与 caption 开关无关）。
// 单机本地盘无多 storage backend，不复刻 provider:// 六前缀与 storageurl
// 改写层（spec 已知偏差 D1）：单一 kbimg:// scheme，占位形态
// `![{name}](kbimg://{文档目录名}/images/{文件名})`，HTTP 端点按路径前缀
// 反查 kb_uploads 根（偏差 D2：parser 不穿透 kb_id）。
const kbimgScheme = "kbimg://"

// 图标过滤阈值（对齐 WeKnora isIconImage：<64px 或 <512B；EMF/WMF 头部
// 兜底不移植——Go 侧此类格式在解码层已跳过）
const (
	iconImageMaxPixel = 64
	iconImageMaxBytes = 512
)

// 内联配额（对齐 WeKnora image_resolver：每文档 ≤1000 张 / 100MiB；
// 超限只落盘+产 image 子文档，不产正文占位）
const (
	inlineImageMaxCount = 1000
	inlineImageMaxTotal = 100 << 20
)

// kbimgRefFromPath 归档图片路径 → kbimg:// 占位 URL。
// 仅识别 {docDir}/images/{name} 归档形态（其余返回空串，调用方不产占位）。
func kbimgRefFromPath(imagePath string) string {
	dir := filepath.Base(filepath.Dir(imagePath))
	if dir != imageSubDir {
		return ""
	}
	docDir := filepath.Base(filepath.Dir(filepath.Dir(imagePath)))
	return kbimgScheme + path.Join(docDir, imageSubDir, filepath.Base(imagePath))
}

// isIconImageFile 图标过滤（对齐 WeKnora isIconImage：宽/高 <64px 或
// 文件 <512B；解码失败按非图标处理——宁多不漏）
func isIconImageFile(imagePath string) bool {
	st, err := os.Stat(imagePath)
	if err != nil || st.Size() < iconImageMaxBytes {
		return err == nil // 文件不存在按非图标（由上游落盘链路负责）
	}
	f, err := os.Open(imagePath)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return false
	}
	return cfg.Width < iconImageMaxPixel || cfg.Height < iconImageMaxPixel
}

// inlineImageBudget 单文档内联配额账本（对齐 WeKnora image_resolver 内联
// 配额：≤1000 张 / 100MiB；超限只落盘不占位）
type inlineImageBudget struct {
	count      int
	totalBytes int64
}

// allow 判断当前图片是否还在配额内（计入时返回 true）
func (b *inlineImageBudget) allow(size int64) bool {
	if b.count >= inlineImageMaxCount || b.totalBytes+size > inlineImageMaxTotal {
		return false
	}
	b.count++
	b.totalBytes += size
	return true
}

// fileSizeOf 图片文件字节数（Stat 失败返回 0——配额按 0 计，不阻塞占位）
func fileSizeOf(p string) int64 {
	if st, err := os.Stat(p); err == nil {
		return st.Size()
	}
	return 0
}
