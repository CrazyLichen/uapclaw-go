package scanners

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
)

// skill.go 对齐 skill.py：SKILL.md 目录扫描器。

// ──────────────────────────── 结构体 ────────────────────────────

// SkillScanner 技能扫描器（对齐 SkillScanner；item_type="skill"）。
type SkillScanner struct {
	// BaseScanner 嵌入基类契约
	BaseScanner
	// metadata skills.json 元数据（对齐 _metadata）
	metadata map[string]map[string]any
}

// NewSkillScanner 构造（对齐 __init__：构造期装载 skills.json 元数据）。
func NewSkillScanner(itemsDir, displayItemsDir string) *SkillScanner {
	s := &SkillScanner{
		BaseScanner: NewBaseScanner("skill", itemsDir, displayItemsDir),
		metadata:    map[string]map[string]any{},
	}
	s.BaseScanner.scanItemDirHook = s.ScanItemDir
	s.loadMetadata()
	return s
}

// Scan 覆写基类（Go 无继承：组合类型方法绑定显式转发，偏差 D-L1 伴生）。
func (s *SkillScanner) Scan(showProgress bool) []*ScannedItem {
	return s.BaseScanner.Scan(showProgress)
}

// ToDictList 覆写基类（同上转发）。
func (s *SkillScanner) ToDictList(items []*ScannedItem) []map[string]any {
	return s.BaseScanner.ToDictList(items)
}

// ──────────────────────────── 导出函数 ────────────────────────────

// DetectItemRoot 识别技能根（对齐 detect_item_root：find_skill_file 命中即根）。
func (s *SkillScanner) DetectItemRoot(path string) string {
	if build.FindSkillFile(path) != "" {
		return path
	}
	return ""
}

// ScanItemDir 扫描单技能目录（对齐 scan_item_dir：frontmatter name/description、
// 空描述回退首段、skills.json 元数据合并）。
func (s *SkillScanner) ScanItemDir(itemDir string) *ScannedItem {
	itemRoot := s.DetectItemRoot(itemDir)
	if itemRoot == "" {
		return nil
	}
	skillFile := build.FindSkillFile(itemRoot)
	if skillFile == "" {
		return nil
	}
	frontmatter, body, _, err := build.ReadSkillFile(skillFile, true)
	if err != nil {
		console.Print(fmt.Sprintf("[yellow]Failed to read %s: %v[/yellow]", skillFile, err))
		return nil
	}
	itemID := filepath.Base(itemRoot)
	meta := s.metadata[itemID]
	name := strings.TrimSpace(stringOrPy(frontmatter["name"], filepath.Base(itemRoot)))
	if name == "" {
		name = filepath.Base(itemRoot)
	}
	description := strings.TrimSpace(stringOrPy(frontmatter["description"], ""))
	if description == "" {
		description = build.CleanFirstParagraph(body, 0)
	}
	githubURL := stringOrPy(meta["github_url"], "")
	stars := 0
	if v, ok := meta["stars"]; ok && v != nil {
		if f, ok := v.(float64); ok {
			stars = int(f)
		}
	}
	isOfficial := false
	if v, ok := meta["is_official"]; ok {
		if b, ok := v.(bool); ok {
			isOfficial = b
		}
	}
	author := stringOrPy(meta["author"], "")
	absPath, err := filepath.Abs(skillFile)
	if err != nil {
		absPath = skillFile
	}
	return &ScannedItem{
		ID:          itemID,
		Name:        name,
		Description: description,
		ItemPath:    absPath,
		Content:     strings.TrimSpace(body),
		GithubURL:   githubURL,
		Stars:       stars,
		IsOfficial:  isOfficial,
		Author:      author,
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// loadMetadata 装载 skills.json（对齐 _load_metadata：缺失静默；解析失败告警
// 返回；逐条 id 非空过滤）。
func (s *SkillScanner) loadMetadata() {
	metadataPath := filepath.Join(s.ItemsDir, "skills.json")
	if _, err := os.Stat(metadataPath); err != nil {
		return
	}
	raw, err := os.ReadFile(metadataPath)
	if err != nil {
		console.Print(fmt.Sprintf("[yellow]Warning: Failed to load skills.json: %v[/yellow]", err))
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		console.Print(fmt.Sprintf("[yellow]Warning: Failed to load skills.json: %v[/yellow]", err))
		return
	}
	skills, _ := payload["skills"].([]any)
	for _, item := range skills {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		itemID := strings.TrimSpace(stringOrPy(m["id"], ""))
		if itemID == "" {
			continue
		}
		s.metadata[itemID] = map[string]any{
			"github_url":  m["github_url"],
			"stars":       m["stars"],
			"is_official": m["is_official"],
			"author":      m["author"],
		}
	}
}

// stringOrPy str(value or default) 语义。
func stringOrPy(value any, def string) string {
	if value == nil {
		return def
	}
	if s, ok := value.(string); ok {
		if s == "" {
			return def
		}
		return s
	}
	return fmt.Sprintf("%v", value)
}
