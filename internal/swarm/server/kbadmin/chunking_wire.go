package kbadmin

// chunking_wire.go WeKnora 切分器接线层（31.5b 对齐：Tencent/WeKnora
// internal/infrastructure/chunker 1:1 迁移于本目录 chunking 包；本文件把
// kbadmin 配置模型（ChunkerConfig）映射到 chunking.SplitterConfig，并统一
// 文档级切分入口——解析管线（chunkStep）与切分预览（ChunkService.Preview）
// 共用，保证"预览所见 = 入库所得"（WeKnora chunker/preview 同款约束）。

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/sourceloc"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/processor/chunker"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin/chunking"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// WeknoraStrategy 校验/归一 WeKnora 切分策略值（chunker.type 配置合法集）：
// auto/heading/heuristic/recursive/legacy 直传；旧值 text/char → legacy
// （等价递归兜底切分，配置向后兼容）；空 → auto（WeKnora 推荐值，文档画像
// 自适应选 Tier）。
func WeknoraStrategy(chunkerType string) string {
	switch chunkerType {
	case "auto", "heading", "heuristic", "recursive", "legacy":
		return chunkerType
	case "text", "char":
		// 旧配置值兼容：text/char 均为定长递归切分语义 → legacy
		return "legacy"
	default:
		return "auto"
	}
}

// SplitDocText 文档级切分统一入口（31.5b 反馈②：切分器配置文档级可选）。
// Excel 行列（metadata.source_type ∈ row/column，ExcelParser 产物）整体单块
// 保护（对齐 WeKnora HybridChunker 的 noSplitWhen 默认谓词语义——结构化表格
// 行不拆散）；其余文档走 chunking.SplitWithDiagnostics（文档画像 → Tier 链 →
// 校验 → 回退）——31.5h：诊断（实际胜出 tier/画像摘要）写 Info 日志并落
// chunk metadata chunker_tier，替换此前诊断被丢弃的 Split。
// 面包屑（ContextHeader）按 WeKnora EmbeddingContent 语义拼入索引输入正文。
func SplitDocText(docs []reranker.Document, cfg ChunkerConfig) []common.TextChunk {
	chunks, _ := SplitDocTextWithDiagnostics(docs, cfg)
	return chunks
}

// SplitDocTextWithDiagnostics SplitDocText 的诊断版（31.5h：预览端点展示实际
// 胜出 tier 与统计；多文档时返回最后一个非 Excel 行列文档的诊断——预览单文档
// 场景即该文档）。
func SplitDocTextWithDiagnostics(docs []reranker.Document, cfg ChunkerConfig) ([]common.TextChunk, *chunking.Diagnostics) {
	splitterCfg := chunking.SplitterConfig{
		ChunkSize:    cfg.ChunkSize,
		ChunkOverlap: cfg.ChunkOverlap,
		Strategy:     WeknoraStrategy(cfg.Type),
		// 31.5m-ui：WeKnora chunkingConfig 三可选字段透传（空值 = 切分器默认）
		Separators: cfg.Separators,
		TokenLimit: cfg.TokenLimit,
		Languages:  cfg.Languages,
	}
	chunks := make([]common.TextChunk, 0)
	var lastDiag *chunking.Diagnostics
	for _, doc := range docs {
		docText := doc.Text
		sm := doc.SourceMaps
		// 31.5l：图片衍生文档（caption/OCR/vector）单块保护——文本即整体，
		// 无需画像/tier；定位锚走 SynthesizeImageLocator（宿主页/图 bbox）
		if isImageSourceDoc(doc) {
			var locs []sourceloc.SourceLocator
			if imgLoc, ok := SynthesizeImageLocator(doc.Metadata); ok {
				locs = append(locs, imgLoc)
			}
			chunks = append(chunks, newWeknoraChunk(doc.Text, doc, 0, 1, locs...))
			continue
		}
		// Excel 行/列整块保护（对齐 WeKnora noSplitWhen 默认谓词）——单块走
		// 全范围定位映射（pdf 页锚/docx 段落 sidecar 不丢）
		if st, _ := doc.Metadata["source_type"].(string); st == "row" || st == "column" {
			cursor := 0
			var locs []sourceloc.SourceLocator
			if start, end, ok := ChunkRange(docText, docText, &cursor); ok {
				locs = MapChunkLocators(docText, start, end, sm)
				if sm != nil && sm.CharRange {
					// 31.5w-fix⑤：char_range 锚 = 码点偏移（字节直发 CJK 错位）
					locs = append(locs, MapCharRangeLocator(
						byteToCodePoint(docText, start), byteToCodePoint(docText, end), docText))
				}
			}
			// 31.5f：Excel 行/列 chunk 合成 sheet 定位（metadata → sheet+row 锚）
			if sheetLoc, ok := SynthesizeSheetLocator(doc.Metadata); ok {
				locs = append(locs, sheetLoc)
			}
			chunks = append(chunks, newWeknoraChunk(doc.Text, doc, 0, 1, locs...))
			continue
		}
		// WeKnora Split：文档画像 → Tier 链（heading/heuristic/legacy）→ 校验 → 回退；
		// 面包屑 ContextHeader 只入 metadata（不拼正文——保 chunkRange 精确子串定位；
		// 标题+面包屑索引前缀增强已实施（embedStep embedIndexText）——对齐 WeKnora
		// buildKnowledgeIndexContent + EmbeddingContent 语义）
		subs, diag := chunking.SplitWithDiagnostics(docText, splitterCfg)
		logChunkerDiagnostics(doc, diag, splitterCfg)
		lastDiag = diag
		nSubs := len(subs)
		// 31.5v 修复①：切分器自带源区间直取——Chunk.Start/End 是切分输入文本
		// （= docText）的 rune 偏移，各 tier 与内容同源维护；全文 rune→字节偏移
		// 表一次构建，逐块 O(1) 换算，替代原先逐块的全文子串回找（重复文本/
		// 游标推进的错位风险一并消除）。校验不过（合成/改写内容）回落 ChunkRange。
		runes := []rune(docText)
		byteOffsets := make([]int, len(runes)+1)
		for i, r := range runes {
			byteOffsets[i+1] = byteOffsets[i] + utf8.RuneLen(r)
		}
		for i, c := range subs {
			cursor := 0
			var locs []sourceloc.SourceLocator
			start, end, ok := splitterByteRange(byteOffsets, runes, c)
			if !ok {
				start, end, ok = ChunkRange(docText, c.Content, &cursor)
			}
			if !ok {
				// 2026-12-12：heading 切分器对超预算表格行做行级裁剪后
				// Content 不再是全文连续子串（如表格头保留+中部行裁剪），
				// 整段子串搜索必失败 → 全部 locator 丢失（实测 79/156 块）。
				// 回退首行/尾行定位：跨度覆盖 chunk 实际覆盖的原文区间
				// （对齐 WeKnora Locators 区间求交语义，超集锚无害）。
				start, end, ok = LocateChunkSpan(docText, c.Content, &cursor)
			}
			if ok {
				locs = MapChunkLocators(docText, start, end, sm)
				if sm != nil && sm.CharRange {
					// 31.5w-fix⑤：char_range 锚语义 = 码点偏移（前端 rangeForOffsets
					// 按 code point 切）——内部区间为字节偏移，落锚前换算为码点；
					// 字节直发时 CJK 文本前端高亮错位（纯 ASCII 巧合一致）
					locs = append(locs, MapCharRangeLocator(
						runeIndexOfByte(byteOffsets, start), runeIndexOfByte(byteOffsets, end), c.Content))
				}
			} else if sm != nil {
				logger.Warn(logComponent).Msg("chunk_locator_miss (weknora split)")
			}
			chunk := newWeknoraChunk(c.Content, doc, i, nSubs, locs...)
			if c.ContextHeader != "" {
				chunk.Metadata["context_header"] = c.ContextHeader
			}
			// 31.5h：实际胜出切分层随块落 metadata（解析结果可查）
			chunk.Metadata["chunker_tier"] = string(diag.SelectedTier)
			chunks = append(chunks, chunk)
		}
	}
	return chunks, lastDiag
}

// SplitDocParentChild 父子两级切分统一入口（31.5c：WeKnora enable_parent_child
// 对齐——父块 4096 提供大窗口、子块 ChunkSize 做检索匹配；父块不进向量索引，
// 正文随台账回捞；子块 Seq 全文档连续，ParentChunkID 由 chunkStep 装配）。
// 返回（父块, 子块）：父块 Content=正文；子块仍为精确原文子串。
// locator 产链（31.5f 对齐补齐）：父块按 ChunkRange 游标定全文区间（父块可带
// overlap 重叠段，游标进 1 防同位重复命中）；子块在父块区间内二次定位后做
// 全文区间求交（MapChunkLocators）+ char_range 锚；Excel row/column 单块
// 保护走 SynthesizeSheetLocator——与非父子路径 SplitDocTextWithDiagnostics
// 同口径，保证"预览所见 = 入库所得"约束在父子模式下同样成立。
func SplitDocParentChild(docs []reranker.Document, cfg ChunkerConfig) ([]common.TextChunk, []common.TextChunk) {
	base := chunking.SplitterConfig{
		ChunkSize:    cfg.ChunkSize,
		ChunkOverlap: cfg.ChunkOverlap,
		Strategy:     WeknoraStrategy(cfg.Type),
		Separators:   cfg.Separators,
		TokenLimit:   cfg.TokenLimit,
		Languages:    cfg.Languages,
	}
	// 子块尺寸：child_chunk_size 显式配置优先（WeKnora chunkingConfig
	// childChunkSize 同款）；未配（0）→ DeriveParentChildConfigs 内回落
	// WeKnora 默认 384——此前误传 ChunkSize(500) 作子块尺寸，子块粒度与
	// WeKnora 生产链错位（2026-12-14 真实 docx 对拍：同文本 103 vs 165 子块）。
	parentCfg, childCfg := chunking.DeriveParentChildConfigs(base, cfg.ParentChunkSize, cfg.ChildChunkSize)
	parents := make([]common.TextChunk, 0)
	children := make([]common.TextChunk, 0)
	for _, doc := range docs {
		// 2026-12-21 修复：_parent_index 语义 = 全局父块数组下标（chunkStep
		// 用跨文档 parents 装配 ParentChunkID），本文档父块从 len(parents) 起——
		// 多 sheet xlsx 每 sheet 一个 Document，此前各文档子块都从 0 起算，
		// 全部错挂到首文档父块（真机 VS-ESA9100 七 sheet 388 子块 202 错挂实证）
		base := len(parents)
		// Excel 行/列单块保护（对齐 WeKnora noSplitWhen 默认谓词——结构化
		// 表格行不拆散）：一父一子，定位 = 全文区间求交 + sheet 锚
		if st, _ := doc.Metadata["source_type"].(string); st == "row" || st == "column" {
			var locs []sourceloc.SourceLocator
			cursor := 0
			if start, end, ok := ChunkRange(doc.Text, doc.Text, &cursor); ok {
				locs = MapChunkLocators(doc.Text, start, end, doc.SourceMaps)
				if doc.SourceMaps != nil && doc.SourceMaps.CharRange {
					// 31.5w-fix⑤：char_range 锚 = 码点偏移（字节直发 CJK 错位）
					locs = append(locs, MapCharRangeLocator(
						byteToCodePoint(doc.Text, start), byteToCodePoint(doc.Text, end), doc.Text))
				}
			}
			if sheetLoc, ok := SynthesizeSheetLocator(doc.Metadata); ok {
				locs = append(locs, sheetLoc)
			}
			p := newWeknoraChunk(doc.Text, doc, 0, 1)
			p.Metadata["chunk_type"] = "parent_text"
			c := newWeknoraChunk(doc.Text, doc, 0, 1, locs...)
			c.Metadata["_parent_index"] = base
			parents = append(parents, p)
			children = append(children, c)
			continue
		}
		result := chunking.SplitParentChild(doc.Text, parentCfg, childCfg)
		docText := doc.Text
		sm := doc.SourceMaps
		// 父块全文区间（游标推进；区间缺失时子块回落全文游标定位）
		parentRanges := make([][2]int, len(result.Parents))
		parentLocated := make([]bool, len(result.Parents))
		pCursor := 0
		for i := range result.Parents {
			if start, end, ok := ChunkRange(docText, result.Parents[i].Content, &pCursor); ok {
				parentRanges[i] = [2]int{start, end}
				parentLocated[i] = true
			} else {
				logger.Warn(logComponent).Str("doc_id", docIDOf(doc)).Msg("chunk_locator_miss (parent)")
			}
		}
		docParents := make([]common.TextChunk, 0, len(result.Parents))
		for _, pc := range result.Parents {
			p := newWeknoraChunk(pc.Content, doc, 0, len(result.Parents))
			p.Metadata["chunk_type"] = "parent_text"
			docParents = append(docParents, p)
		}
		parents = append(parents, docParents...)
		for _, cc := range result.Children {
			c := newWeknoraChunk(cc.Content, doc, cc.Seq, len(result.Children))
			if cc.ContextHeader != "" {
				c.Metadata["context_header"] = cc.ContextHeader
			}
			// ParentChunkID 经 metadata 暂存索引（chunkStep 用全局 parents 下标装配
			// ——本文档父块起始偏移 base，2026-12-21 多 sheet 串位修复）；
			// cc.ParentIndex=-1 语义 = 单子块即父（不建父块，chunkStep idx>=0 跳过），
			// 加 base 会指到前一个文档的父块，原值保留
			pi := cc.ParentIndex
			if pi >= 0 {
				pi += base
			}
			c.Metadata["_parent_index"] = pi
			// 子块定位：父块区间内二次定位 → 全文区间求交（区间缺失回落
			// 全文游标定位——preprocessor 改写文本的防御路径）
			var locs []sourceloc.SourceLocator
			var start, end int
			var ok bool
			if cc.ParentIndex >= 0 && cc.ParentIndex < len(parentRanges) && parentLocated[cc.ParentIndex] {
				pr := parentRanges[cc.ParentIndex]
				if rel := strings.Index(docText[pr[0]:pr[1]], cc.Content); rel >= 0 {
					start, end, ok = pr[0]+rel, pr[0]+rel+len(cc.Content), true
				}
			}
			if !ok {
				cCursor := 0
				start, end, ok = ChunkRange(docText, cc.Content, &cCursor)
			}
			if ok {
				locs = MapChunkLocators(docText, start, end, sm)
				if sm != nil && sm.CharRange {
					// 31.5w-fix⑤：char_range 锚 = 码点偏移（同非父子路径——字节
					// 直发时 CJK 文本前端高亮错位）
					locs = append(locs, MapCharRangeLocator(
						byteToCodePoint(docText, start), byteToCodePoint(docText, end), cc.Content))
				}
			} else if sm != nil {
				logger.Warn(logComponent).Str("doc_id", docIDOf(doc)).Msg("chunk_locator_miss (child)")
			}
			c.SourceLocators = locs
			children = append(children, c)
		}
	}
	return parents, children
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// isImageSourceDoc 图片衍生文档判定（31.5l：caption/OCR/image_vector 独立
// chunk——WeKnora IsImageChildChunkType 同语义，单块保护不切分）
func isImageSourceDoc(doc reranker.Document) bool {
	switch st, _ := doc.Metadata["source_type"].(string); st {
	case "image_caption", "image_ocr", "image_vector":
		return true
	default:
		return false
	}
}

// logChunkerDiagnostics 切分诊断 Info 日志（31.5h：实际胜出 tier/画像摘要
// 生产可观测——此前仅 Debug 级 rejection 日志，选层不可见）。
func logChunkerDiagnostics(doc reranker.Document, diag *chunking.Diagnostics, cfg chunking.SplitterConfig) {
	entry := logger.Info(logComponent).
		Str("doc_id", docIDOf(doc)).
		Str("strategy", cfg.Strategy).
		Str("chunk_size", fmt.Sprintf("%d", cfg.ChunkSize)).
		Str("selected_tier", string(diag.SelectedTier)).
		Str("tier_chain", tierChainLabel(diag.TierChain))
	if diag.Profile != nil {
		entry = entry.
			Int("md_heading_total", diag.Profile.MdHeadingTotal).
			Int("numbered_sections", diag.Profile.NumberedSectionCount).
			Int("total_chars", diag.Profile.TotalChars)
	}
	if len(diag.Rejected) > 0 {
		entry = entry.Str("rejected_tiers", tierRejectionsLabel(diag.Rejected))
	}
	entry.Msg("chunker: split diagnostics")
}

// tierChainLabel tier 链 → 逗号串（日志/前端展示用）
func tierChainLabel(chain []chunking.StrategyTier) string {
	parts := make([]string, 0, len(chain))
	for _, t := range chain {
		parts = append(parts, string(t))
	}
	return strings.Join(parts, ",")
}

// tierRejectionsLabel 拒绝记录 → "tier:reason" 分号串
func tierRejectionsLabel(rejections []chunking.TierRejection) string {
	parts := make([]string, 0, len(rejections))
	for _, r := range rejections {
		parts = append(parts, string(r.Tier)+":"+r.Reason)
	}
	return strings.Join(parts, ";")
}

// byteToCodePoint 字节偏移 → 码点偏移（char_range 锚对外语义 = 码点，前端
// rangeForOffsets 按 code point 消费；31.5w-fix⑤）
func byteToCodePoint(docText string, b int) int {
	if b <= 0 {
		return 0
	}
	if b >= len(docText) {
		b = len(docText)
	}
	return utf8.RuneCountInString(docText[:b])
}

// runeIndexOfByte 预构建 rune→字节偏移表中反查码点下标（字节值升序二分；
// 31.5w-fix⑤）
func runeIndexOfByte(byteOffsets []int, b int) int {
	lo, hi := 0, len(byteOffsets)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if byteOffsets[mid] <= b {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
}

// splitterByteRange 切分器自带源区间直取（31.5v 修复①）：Chunk.Start/End 为
// 切分输入文本的 rune 偏移。校验 runes[start:end] == Content 通过后按预构建的
// rune→字节偏移表换算字节区间返回（MapChunkLocators/MapCharRangeLocator 消费
// 字节偏移）；合成内容（表格头注入/预算裁剪改写）校验不过返回 false，由调用方
// 回落 ChunkRange 子串定位。
func splitterByteRange(byteOffsets []int, runes []rune, c chunking.Chunk) (int, int, bool) {
	if c.Start < 0 || c.End <= c.Start || c.End > len(runes) {
		return 0, 0, false
	}
	if string(runes[c.Start:c.End]) != c.Content {
		return 0, 0, false
	}
	return byteOffsets[c.Start], byteOffsets[c.End], true
}

// newWeknoraChunk 构造 TextChunk（ID 新生成；locator 由调用方可选提供）。
func newWeknoraChunk(text string, doc reranker.Document, chunkIndex, totalChunks int, locators ...sourceloc.SourceLocator) common.TextChunk {
	// 31.5c：chunk_id 三键经 chunker.MergeChunkMetadata（检索 enabled 过滤与
	// 父子回捞依赖此键——31.5b 曾漏装，导出包装后补齐）
	meta := chunker.MergeChunkMetadata(doc.Metadata, chunkIndex, totalChunks, "")
	meta["kind"] = "text"
	return common.TextChunk{
		ID:             uuid.NewString(),
		Text:           text,
		DocID:          docIDOf(doc),
		Metadata:       meta,
		SourceLocators: locators,
	}
}

// docIDOf 从文档 metadata 取父文档 ID（缺失回退空——pipeline 层 job.DocID 兜底）。
func docIDOf(doc reranker.Document) string {
	if id, ok := doc.Metadata["doc_id"].(string); ok {
		return id
	}
	return ""
}
