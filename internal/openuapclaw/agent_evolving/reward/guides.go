package reward

import (
	"context"
	"embed"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

//go:embed metrics/*.md
var bundledMetrics embed.FS

// ──────────────────────────── 常量 ────────────────────────────

// GuideLimit 给模型的评测知识文本字符数（guides.py:14）。
const GuideLimit = 8000

// PickPrompt 模型挑选评测知识的提示词（guides.py:55-57）。
const PickPrompt = `You choose which evaluation guides fit a Task. You see the Task and, for each guide, its name and
opening. Choose a guide only when the work the Task asks for is of the kind the guide is about. Return JSON:
{"guides": ["name", ...]} (empty when none fits).`

// keywordsRe 首行 "keywords: a, b, c"（guides.py:35）。
var keywordsRe = regexp.MustCompile(`(?i)^\s*keywords\s*:\s*(.*)`)

// ──────────────────────────── 结构体 ────────────────────────────

// Guide 一份评测知识（guides.py:31-37 read_guide 的三元组）。
type Guide struct {
	// Name 文件名去后缀
	Name string
	// Body 正文（去 keywords 行）
	Body string
	// Keywords 关键词表（小写）
	Keywords []string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// UserFolder 用户评测知识目录：$REWARD_HOME/metrics（缺省 ~/.reward/metrics）
// （guides.py:17-18）。注意 Python 缺省值 "~/.reward" 也要 expanduser。
func UserFolder() string {
	home := os.Getenv("REWARD_HOME")
	if home == "" {
		home = "~/.reward"
	}
	if strings.HasPrefix(home, "~") {
		userHome, _ := os.UserHomeDir()
		home = filepath.Join(userHome, home[1:])
	}
	return filepath.Join(home, "metrics")
}

// GuideFiles 内嵌 guides、用户目录与 extra 指名的文件/目录，各一次，按此顺序
// （guides.py:21-28）。
func GuideFiles(extra []string) []string {
	found := []string{}
	seen := map[string]bool{}
	add := func(file string) {
		abs, err := filepath.Abs(file)
		if err != nil {
			return
		}
		if !seen[abs] {
			seen[abs] = true
			found = append(found, file)
		}
	}
	// 内嵌 guides（guides.py:13 BUNDLED，Go //go:embed 等价）
	bundled, _ := bundledMetrics.ReadDir("metrics")
	var bundledNames []string
	for _, entry := range bundled {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".md") {
			bundledNames = append(bundledNames, "metrics/"+entry.Name())
		}
	}
	sortStrings(bundledNames)
	for _, name := range bundledNames {
		add(name)
	}
	sources := []string{UserFolder()}
	for _, path := range extra {
		sources = append(sources, expandUser(path))
	}
	for _, source := range sources {
		var files []string
		if info, err := os.Stat(source); err == nil && info.IsDir() {
			entries, err := os.ReadDir(source)
			if err == nil {
				for _, entry := range entries {
					if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".md") {
						files = append(files, filepath.Join(source, entry.Name()))
					}
				}
			}
		} else if info, err := os.Stat(source); err == nil && info.Mode().IsRegular() {
			files = []string{source}
		}
		sortStrings(files)
		for _, file := range files {
			add(file)
		}
	}
	return found
}

// ByKeywords 按关键词选中的 guides 与暂无关键词待定者（guides.py:40-53）。
func ByKeywords(task string, config map[string]any) ([]Guide, []Guide) {
	text := strings.ToLower(task)
	var extra []string
	if guides, ok := config["metric_guides"].([]string); ok {
		extra = guides
	}
	chosen, undecided := []Guide{}, []Guide{}
	for _, path := range GuideFiles(extra) {
		var guide *Guide
		if strings.HasPrefix(path, "metrics/") {
			data, err := bundledMetrics.ReadFile(path)
			if err != nil {
				continue
			}
			guide = readGuideText(filepath.Base(path), string(data))
		} else {
			data, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			guide = readGuideText(filepath.Base(path), string(data))
		}
		if guide == nil {
			continue
		}
		if len(guide.Keywords) == 0 {
			undecided = append(undecided, *guide)
		} else {
			for _, keyword := range guide.Keywords {
				if strings.Contains(text, keyword) {
					chosen = append(chosen, *guide)
					break
				}
			}
		}
	}
	return chosen, undecided
}

// ForTask 适配本任务的评测知识：关键词命中 + 无关键词者由模型挑（无模型则
// 跳过；挑失败告警）（guides.py:60-75）。
func ForTask(task string, config map[string]any, model *Model, log func(string), notes *[]string) ([]Guide, error) {
	chosen, undecided := ByKeywords(task, config)
	if len(undecided) > 0 && model != nil {
		payload := map[string]any{
			"task":   task,
			"guides": openingPayload(undecided),
		}
		text, err := json.Marshal(payload)
		if err != nil {
			return chosen, nil
		}
		found, err := model.JSON(context.Background(), PickPrompt, string(text), nil)
		if err != nil {
			if log != nil {
				log(Clip("choosing guides failed: "+err.Error(), 200))
			}
			if notes != nil {
				*notes = append(*notes, "挑选评测知识没有完成，本次只用了按关键词选中的文档。")
			}
			return chosen, nil
		}
		names := map[string]bool{}
		if list, ok := found["guides"].([]any); ok {
			for _, item := range list {
				if name, ok := item.(string); ok {
					names[name] = true
				}
			}
		}
		for _, guide := range undecided {
			if names[guide.Name] {
				chosen = append(chosen, guide)
			}
		}
	}
	return chosen, nil
}

// AsText 选中的 guides 拼成提示词块，截到 GuideLimit（guides.py:78-81）。
func AsText(guides []Guide) string {
	parts := make([]string, 0, len(guides))
	for _, guide := range guides {
		parts = append(parts, "## Guide: "+guide.Name+"\n"+guide.Body)
	}
	text := strings.Join(parts, "\n\n")
	runes := []rune(text)
	if len(runes) > GuideLimit {
		return string(runes[:GuideLimit])
	}
	return text
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// readGuideText 单个评测知识文件解析（guides.py:31-37）。
func readGuideText(name, text string) *Guide {
	first, rest, _ := strings.Cut(text, "\n")
	body := strings.TrimSpace(text)
	if match := keywordsRe.FindStringSubmatch(first); match != nil {
		keywords := []string{}
		for _, k := range strings.Split(match[1], ",") {
			if trimmed := strings.TrimSpace(k); trimmed != "" {
				keywords = append(keywords, strings.ToLower(trimmed))
			}
		}
		body = strings.TrimSpace(rest)
		return &Guide{Name: strings.TrimSuffix(name, filepath.Ext(name)), Keywords: keywords, Body: body}
	}
	return &Guide{Name: strings.TrimSuffix(name, filepath.Ext(name)), Body: body}
}

// openingPayload 挑选载荷：各 guide 的名字与前 400 字符（guides.py:68）。
func openingPayload(guides []Guide) []map[string]string {
	items := make([]map[string]string, 0, len(guides))
	for _, guide := range guides {
		runes := []rune(guide.Body)
		opening := guide.Body
		if len(runes) > 400 {
			opening = string(runes[:400])
		}
		items = append(items, map[string]string{"name": guide.Name, "opening": opening})
	}
	return items
}

// expandUser ~ 前缀展开。
func expandUser(path string) string {
	if strings.HasPrefix(path, "~") {
		userHome, _ := os.UserHomeDir()
		return filepath.Join(userHome, path[1:])
	}
	return path
}

// sortStrings 字符串排序（避免各文件重复 import sort）。
func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}
