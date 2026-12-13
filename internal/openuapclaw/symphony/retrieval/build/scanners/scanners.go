package scanners

import "fmt"

// scanners.go 对齐 __init__.py：条目类型归一与扫描器工厂。

// ──────────────────────────── 导出函数 ────────────────────────────

// NormalizeItemType 条目类型归一（对齐 normalize_item_type：strip/lower 后仅
// skill|plugin 合法）。
func NormalizeItemType(itemType string) (string, error) {
	normalized := itemType
	if normalized == "" {
		normalized = "skill"
	}
	normalized = trimSpaceLower(normalized)
	if normalized != "skill" && normalized != "plugin" {
		return "", fmt.Errorf("item_type must be one of: skill, plugin")
	}
	return normalized, nil
}

// CreateScanner 扫描器工厂（对齐 create_scanner：item_type 派发）。
func CreateScanner(itemType, itemsDir, displayItemsDir string) (Scanner, error) {
	normalized, err := NormalizeItemType(itemType)
	if err != nil {
		return nil, err
	}
	if normalized == "plugin" {
		return NewPluginScanner(itemsDir, displayItemsDir), nil
	}
	return NewSkillScanner(itemsDir, displayItemsDir), nil
}

// ──────────────────────────── 结构体 ────────────────────────────

// Scanner 扫描器统一接口（对齐 ScannerType 类契约面：scan/to_dict_list/
// detect_item_root/scan_item_dir 四方法）。
type Scanner interface {
	Scan(showProgress bool) []*ScannedItem
	ToDictList(items []*ScannedItem) []map[string]any
	DetectItemRoot(path string) string
	ScanItemDir(itemDir string) *ScannedItem
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// trimSpaceLower strip+lower。
func trimSpaceLower(s string) string {
	runes := []rune(s)
	start, end := 0, len(runes)
	for start < end && isSpacePy(runes[start]) {
		start++
	}
	for end > start && isSpacePy(runes[end-1]) {
		end--
	}
	out := make([]rune, 0, end-start)
	for _, r := range runes[start:end] {
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		out = append(out, r)
	}
	return string(out)
}

// isSpacePy Python 空白判定（与 tree 包 isPySpace 同集合）。
func isSpacePy(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0x2028, 0x2029:
		return true
	}
	return false
}

// ScannerClass 扫描器类包装（对齐 Python get_scanner_class 返回类形态：
// DetectItemRoot 类级调用 + item_type 属性访问的显式化）。
type ScannerClass struct {
	// Scanner 空目录构造的扫描器实例
	Scanner Scanner
	// ItemTypeName 条目类型名
	ItemTypeName string
}

// GetScannerClass 扫描器类获取（对齐 get_scanner_class：未知类型报错）。
func GetScannerClass(itemType string) (*ScannerClass, error) {
	normalized, err := NormalizeItemType(itemType)
	if err != nil {
		return nil, err
	}
	scanner, err := CreateScanner(normalized, "", "")
	if err != nil {
		return nil, err
	}
	return &ScannerClass{Scanner: scanner, ItemTypeName: normalized}, nil
}
