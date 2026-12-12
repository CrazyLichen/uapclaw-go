package shared

import (
	"regexp"
	"strings"
)

// ──────────────────────────── 结构体 ────────────────────────────

// DataTypeInference 数据类型推断结果（对齐 data_types.py:10，frozen dataclass）
type DataTypeInference struct {
	// DataType 推断出的数据类型
	DataType string
}

// DataTypeVocabulary 图谱候选的嵌入式数据类型兼容词汇表。对齐 data_types.py:14。
type DataTypeVocabulary struct{}

// ──────────────────────────── 常量 ────────────────────────────

// ContentCarrierTypes 内容承载类型集（对齐 CONTENT_CARRIER_TYPES）
var ContentCarrierTypes = map[string]bool{
	"text": true, "markdown": true, "json": true, "csv": true, "table": true,
	"yaml": true, "xml": true, "html": true, "code": true,
}

// MarkupTextTypes 标记文本类型集（对齐 MARKUP_TEXT_TYPES）
var MarkupTextTypes = map[string]bool{"markdown": true, "html": true}

// StructuredTextTypes 结构化文本类型集（对齐 STRUCTURED_TEXT_TYPES）
var StructuredTextTypes = map[string]bool{"json": true, "yaml": true, "xml": true}

// TypeHierarchy 类型继承层级（对齐 TYPE_HIERARCHY）
var TypeHierarchy = map[string][]string{
	"markdown": {"file", "text"},
	"json":     {"file", "object", "text"},
	"csv":      {"file", "table", "text"},
	"table":    {"object", "text"},
	"yaml":     {"file", "object", "text"},
	"xml":      {"file", "object", "text"},
	"html":     {"file", "text"},
	"pdf":      {"file"},
	"docx":     {"file"},
	"pptx":     {"file"},
	"xlsx":     {"file", "table"},
	"png":      {"image", "file"},
	"jpeg":     {"image", "file"},
	"jpg":      {"image", "file"},
	"svg":      {"image", "file"},
	"webp":     {"image", "file"},
	"gif":      {"image", "file"},
	"image":    {"file"},
	"audio":    {"file"},
	"mp3":      {"audio", "file"},
	"wav":      {"audio", "file"},
	"video":    {"file"},
	"mp4":      {"video", "file"},
	"path":     {"file"},
	"code":     {"file", "text"},
	"archive":  {"file"},
}

// ──────────────────────────── 全局变量 ────────────────────────────

// urlPattern I/O 语义推断的 URL 识别正则（对齐 infer_from_io_semantics 的 re.search）
var urlPattern = regexp.MustCompile(`\b(?:https?|url|uri|remote url|download url)\b|_(?:url|uri)\b`)

// ──────────────────────────── 导出函数 ────────────────────────────

// DefaultVocabulary 默认词汇表（对齐 data_types.py:49 default classmethod）
func DefaultVocabulary() *DataTypeVocabulary { return &DataTypeVocabulary{} }

// IsSubtype 判断 child 是否为 parent 的子类型（含相等）。
// 对齐 data_types.py:51 is_subtype：沿 TYPE_HIERARCHY 前向闭包搜索。
func (v *DataTypeVocabulary) IsSubtype(child, parent string) bool {
	child = strings.ToLower(child)
	parent = strings.ToLower(parent)
	if child == parent {
		return true
	}
	frontier := append([]string{}, TypeHierarchy[child]...)
	seen := map[string]bool{}
	for len(frontier) > 0 {
		current := frontier[len(frontier)-1]
		frontier = frontier[:len(frontier)-1]
		if current == parent {
			return true
		}
		if !seen[current] {
			seen[current] = true
			frontier = append(frontier, TypeHierarchy[current]...)
		}
	}
	return false
}

// CanFeedByType 判断输出类型能否喂给输入类型。对齐 data_types.py:68 can_feed_by_type。
func (v *DataTypeVocabulary) CanFeedByType(outputType, inputType string) bool {
	if outputType == "unknown" || inputType == "unknown" {
		return false
	}
	if outputType == inputType || v.IsSubtype(outputType, inputType) {
		return true
	}
	if inputType == "text" && ContentCarrierTypes[outputType] {
		return true
	}
	if outputType == "text" && MarkupTextTypes[inputType] {
		return true
	}
	if MarkupTextTypes[outputType] && MarkupTextTypes[inputType] {
		return true
	}
	return StructuredTextTypes[outputType] && StructuredTextTypes[inputType]
}

// InferFromIOSemantics 从 I/O 名称与描述推断数据类型。
// 对齐 data_types.py:87 infer_from_io_semantics：命中 URL 模式返回 "url"，否则 None→nil。
func InferFromIOSemantics(ioName, description string) *DataTypeInference {
	text := strings.ToLower(ioName + " " + description)
	if urlPattern.MatchString(text) {
		return &DataTypeInference{DataType: "url"}
	}
	return nil
}
