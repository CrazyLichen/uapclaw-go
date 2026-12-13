package scanners

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
)

// base.go 对齐 base.py：规范化扫描条目与扫描器抽象契约。
// rich Progress 段走 D-16-1-c 降级桩（no-op）。

// ──────────────────────────── 常量 ────────────────────────────

// console 全局 Console（对齐模块级 console）
var console = shared.RichConsole{}

// ──────────────────────────── 结构体 ────────────────────────────

// ScannedItem 规范化扫描条目（对齐 ScannedItem dataclass）。
type ScannedItem struct {
	// ID 条目标识
	ID string
	// Name 名称
	Name string
	// Description 描述
	Description string
	// ItemPath 条目文件路径
	ItemPath string
	// Content 正文
	Content string
	// GithubURL GitHub 地址
	GithubURL string
	// Stars 星数
	Stars int
	// IsOfficial 是否官方
	IsOfficial bool
	// Author 作者
	Author string
}

// ToDict 序列化（对齐 to_dict：item_path 双键 skill_path/path 落键）。
func (s *ScannedItem) ToDict() map[string]any {
	return map[string]any{
		"id":          s.ID,
		"name":        s.Name,
		"description": s.Description,
		"skill_path":  s.ItemPath,
		"path":        s.ItemPath,
		"content":     s.Content,
		"github_url":  s.GithubURL,
		"stars":       s.Stars,
		"is_official": s.IsOfficial,
		"author":      s.Author,
	}
}

// BaseScanner 扫描器抽象契约（对齐 BaseScanner ABC；Go 侧以结构体+可覆写
// 方法组合承载，scanItemDir 由子类型实现）。
type BaseScanner struct {
	// ItemType 条目类型
	ItemType string
	// ItemsDir 扫描目录
	ItemsDir string
	// DisplayItemsDir 展示目录（缺省同 ItemsDir）
	DisplayItemsDir string

	// scanItemDirHook 子类型扫描钩子（Go 无继承：以构造期注入承载 Python 的
	// 虚方法派发，偏差 D-L1 伴生）
	scanItemDirHook func(itemDir string) *ScannedItem
}

// NewBaseScanner 构造（对齐 __init__：display_items_dir 缺省回退 items_dir）。
func NewBaseScanner(itemType, itemsDir, displayItemsDir string) BaseScanner {
	if displayItemsDir == "" {
		displayItemsDir = itemsDir
	}
	return BaseScanner{ItemType: itemType, ItemsDir: itemsDir, DisplayItemsDir: displayItemsDir}
}

// titleFirst 首字母大写（替代已弃用的 strings.Title，单词条目语义等价）。
func titleFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// Scan 扫描目录产出条目列表（对齐 scan：目录缺失告警返回空；子目录排序过滤
// 隐藏项；进度分支=降级桩 no-op 等价于 _scan_simple；按 name 小写排序）。
func (b *BaseScanner) Scan(showProgress bool) []*ScannedItem {
	var items []*ScannedItem
	if _, err := os.Stat(b.ItemsDir); err != nil {
		console.Print(fmt.Sprintf("[red]%ss directory not found: %s[/red]", titleFirst(b.ItemType), b.ItemsDir))
		return items
	}
	entries, err := os.ReadDir(b.ItemsDir)
	if err != nil {
		console.Print(fmt.Sprintf("[red]%ss directory not found: %s[/red]", titleFirst(b.ItemType), b.ItemsDir))
		return items
	}
	var subdirs []string
	for _, entry := range entries {
		// Python Path.is_dir() 跟随符号链接：os.Stat（非 DirEntry.IsDir 的
		// lstat 语义）判定，否则聚合目录符号链接条目会被跳过
		info, statErr := os.Stat(filepath.Join(b.ItemsDir, entry.Name()))
		isDir := statErr == nil && info.IsDir()
		if isDir && !strings.HasPrefix(entry.Name(), ".") {
			subdirs = append(subdirs, filepath.Join(b.ItemsDir, entry.Name()))
		}
	}
	sort.Strings(subdirs)
	// Python show_progress 分支经 rich 降级桩与 simple 分支等价，合并实现
	for _, itemDir := range subdirs {
		hook := b.scanItemDirHook
		var item *ScannedItem
		if hook != nil {
			item = hook(itemDir)
		} else {
			item = b.scanItemDir(itemDir)
		}
		if item != nil {
			items = append(items, item)
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})
	if showProgress {
		console.Print(fmt.Sprintf("[green]Found %d %ss in %s[/green]", len(items), b.ItemType, b.DisplayItemsDir))
	}
	return items
}

// ToDictList 条目列表序列化（对齐 to_dict_list：items 为 nil 时现扫）。
func (b *BaseScanner) ToDictList(items []*ScannedItem) []map[string]any {
	resolved := items
	if resolved == nil {
		resolved = b.Scan(true)
	}
	out := make([]map[string]any, 0, len(resolved))
	for _, item := range resolved {
		out = append(out, item.ToDict())
	}
	return out
}

// scanItemDir 单目录扫描（对齐 scan_item_dir 抽象方法，由子类型覆写）。
func (b *BaseScanner) scanItemDir(itemDir string) *ScannedItem { return nil }

// DetectItemRoot 识别条目根（对齐 detect_item_root 抽象方法，由子类型覆写）。
func (b *BaseScanner) DetectItemRoot(path string) string { return "" }
