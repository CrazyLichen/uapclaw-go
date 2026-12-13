package scanners

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
	"gopkg.in/yaml.v3"
)

// plugin.go 对齐 plugin.py：插件目录扫描器（.codex-plugin 元数据或 SKILL.md 回退）。

// ──────────────────────────── 结构体 ────────────────────────────

// PluginScanner 插件扫描器（对齐 PluginScanner；item_type="plugin"）。
type PluginScanner struct {
	// BaseScanner 嵌入基类契约
	BaseScanner
}

// NewPluginScanner 构造。
func NewPluginScanner(itemsDir, displayItemsDir string) *PluginScanner {
	s := &PluginScanner{BaseScanner: NewBaseScanner("plugin", itemsDir, displayItemsDir)}
	s.BaseScanner.scanItemDirHook = s.ScanItemDir
	return s
}

// Scan 覆写基类（组合转发，同 SkillScanner）。
func (s *PluginScanner) Scan(showProgress bool) []*ScannedItem {
	return s.BaseScanner.Scan(showProgress)
}

// ToDictList 覆写基类（同上转发）。
func (s *PluginScanner) ToDictList(items []*ScannedItem) []map[string]any {
	return s.BaseScanner.ToDictList(items)
}

// ──────────────────────────── 导出函数 ────────────────────────────

// DetectItemRoot 识别插件根（对齐 detect_item_root：元数据候选存在或三种
// SKILL.md 形态之一存在）。
func (s *PluginScanner) DetectItemRoot(path string) string {
	for _, candidate := range pluginMetadataCandidates(path) {
		if fileExists(candidate) {
			return path
		}
	}
	for _, filename := range []string{"SKILL.md", "skill.md", "Skill.md"} {
		if fileExists(filepath.Join(path, filename)) {
			return path
		}
	}
	return ""
}

// ScanItemDir 扫描单插件目录（对齐 scan_item_dir：plugin 元数据优先→payload
// 解析/readme 描述回退/author 两级回退；SKILL.md 回退路径）。
func (s *PluginScanner) ScanItemDir(itemDir string) *ScannedItem {
	itemRoot := s.DetectItemRoot(itemDir)
	if itemRoot == "" {
		return nil
	}
	var pluginFile string
	for _, candidate := range pluginMetadataCandidates(itemRoot) {
		if fileExists(candidate) {
			pluginFile = candidate
			break
		}
	}
	if pluginFile != "" {
		payload := loadPluginPayload(pluginFile)
		if payload == nil {
			return nil
		}
		readmeText := build.ReadTextIfExists(filepath.Join(itemRoot, "README.md"))
		description := strings.TrimSpace(stringOrPy(payload["description"], ""))
		if description == "" {
			description = build.CleanFirstParagraph(readmeText, 0)
		}
		content := strings.TrimSpace(readmeText)
		author := ""
		if metadata, ok := payload["metadata"].(map[string]any); ok {
			author = strings.TrimSpace(stringOrPy(metadata["author"], ""))
		}
		if author == "" {
			author = strings.TrimSpace(stringOrPy(payload["author"], ""))
		}
		displayName := strings.TrimSpace(stringOrPy(payload["display_name"], ""))
		pluginName := strings.TrimSpace(stringOrPy(payload["name"], ""))
		absPath, err := filepath.Abs(pluginFile)
		if err != nil {
			absPath = pluginFile
		}
		return &ScannedItem{
			ID:          filepath.Base(itemRoot),
			Name:        firstNonEmpty(displayName, pluginName, filepath.Base(itemRoot)),
			Description: description,
			ItemPath:    absPath,
			Content:     content,
			Author:      author,
		}
	}
	var skillFile string
	for _, name := range []string{"SKILL.md", "skill.md", "Skill.md"} {
		candidate := filepath.Join(itemRoot, name)
		if fileExists(candidate) {
			skillFile = candidate
			break
		}
	}
	if skillFile == "" {
		return nil
	}
	raw, err := os.ReadFile(skillFile)
	if err != nil {
		console.Print(fmt.Sprintf("[yellow]Failed to read %s: %v[/yellow]", skillFile, err))
		return nil
	}
	frontmatter, body := build.ParseFrontmatter(string(raw), true)
	description := strings.TrimSpace(stringOrPy(frontmatter["description"], ""))
	if description == "" {
		description = build.CleanFirstParagraph(body, 0)
	}
	absPath, err := filepath.Abs(skillFile)
	if err != nil {
		absPath = skillFile
	}
	name := strings.TrimSpace(stringOrPy(frontmatter["name"], filepath.Base(itemRoot)))
	if name == "" {
		name = filepath.Base(itemRoot)
	}
	return &ScannedItem{
		ID:          filepath.Base(itemRoot),
		Name:        name,
		Description: description,
		ItemPath:    absPath,
		Content:     strings.TrimSpace(body),
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// pluginMetadataCandidates 元数据候选路径（对齐 _plugin_metadata_candidates：
// .codex-plugin/plugin.yaml|.yml → 根下 yaml → json 两级）。
func pluginMetadataCandidates(path string) []string {
	metadataDir := filepath.Join(path, ".codex-plugin")
	yamlNames := []string{"plugin.yaml", "plugin.yml"}
	var candidates []string
	for _, name := range yamlNames {
		candidates = append(candidates, filepath.Join(metadataDir, name))
	}
	for _, name := range yamlNames {
		candidates = append(candidates, filepath.Join(path, name))
	}
	candidates = append(candidates, filepath.Join(metadataDir, "plugin.json"), filepath.Join(path, "plugin.json"))
	return candidates
}

// loadPluginPayload 装载插件元数据（对齐 _load_plugin_payload：json 后缀走
// json、其余走 yaml；非 mapping 告警返回 nil）。
func loadPluginPayload(pluginFile string) map[string]any {
	raw, err := os.ReadFile(pluginFile)
	if err != nil {
		console.Print(fmt.Sprintf("[yellow]Failed to read %s: %v[/yellow]", pluginFile, err))
		return nil
	}
	var payload map[string]any
	if strings.ToLower(filepath.Ext(pluginFile)) == ".json" {
		if err := json.Unmarshal(raw, &payload); err != nil {
			console.Print(fmt.Sprintf("[yellow]Failed to read %s: %v[/yellow]", pluginFile, err))
			return nil
		}
	} else {
		if err := yaml.Unmarshal(raw, &payload); err != nil {
			console.Print(fmt.Sprintf("[yellow]Failed to read %s: %v[/yellow]", pluginFile, err))
			return nil
		}
	}
	if payload == nil {
		console.Print(fmt.Sprintf("[yellow]Failed to read %s: expected a mapping payload[/yellow]", pluginFile))
		return nil
	}
	return payload
}

// fileExists 路径存在判定。
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// firstNonEmpty 首个非空串。
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
