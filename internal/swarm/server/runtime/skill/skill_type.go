package skill

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/skill/skillpack"
	"gopkg.in/yaml.v3"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// SkillTypeSkill 普通技能
	SkillTypeSkill = "skill"
	// SkillTypeSkillpack 技能包
	SkillTypeSkillpack = "skillpack"
	// SkillTypeSwarm 团队/集群技能
	SkillTypeSwarm = "swarm_skill"
	// SkillTypeMultimodal 多模态技能
	SkillTypeMultimodal = "multimodal_skill"
	// archiveDirname 根级版本库目录名（隐藏）
	archiveDirname = ".archive"
)

var (
	// swarmSkillKinds swarm skill frontmatter kind（team-skill 为兼容别名）
	swarmSkillKinds = map[string]bool{"swarm-skill": true, "team-skill": true}
	// multimediaSuffixes 判定多模态技能的资源后缀
	multimediaSuffixes = map[string]bool{
		".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true,
		".mp3": true, ".wav": true, ".mp4": true, ".mov": true,
	}
	// skillTypeFrontmatterRE 匹配技能 frontmatter
	skillTypeFrontmatterRE = regexp.MustCompile(`(?s)^---\s*\n(.*?)\n---\s*\n?`)
)

// ──────────────────────────── 导出函数 ────────────────────────────

// DetectSkillType 识别技能类型；优先级 skillpack > swarm_skill > multimodal_skill > skill
func DetectSkillType(skillDir string) string {
	if skillDir == "" {
		return SkillTypeSkill
	}
	if info, err := os.Stat(skillDir); err != nil || !info.IsDir() {
		return SkillTypeSkill
	}
	if skillpack.IsSkillpack(skillDir) {
		return SkillTypeSkillpack
	}
	if frontmatterKindIsSwarm(skillDir) {
		return SkillTypeSwarm
	}
	if hasMultimediaAsset(skillDir) {
		return SkillTypeMultimodal
	}
	return SkillTypeSkill
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// frontmatterKindIsSwarm 判断技能 frontmatter 里的 kind 是否属于 swarm 类型。
func frontmatterKindIsSwarm(skillDir string) bool {
	return swarmSkillKinds[readFrontmatterKind(skillDir)]
}

// readFrontmatterKind 读取技能 SKILL.md 的 YAML frontmatter 中的 kind 字段。
func readFrontmatterKind(skillDir string) string {
	var skillMD string
	for _, name := range []string{"SKILL.md", "skill.md"} {
		candidate := filepath.Join(skillDir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			skillMD = candidate
			break
		}
	}
	if skillMD == "" {
		return ""
	}
	data, err := os.ReadFile(skillMD)
	if err != nil {
		return ""
	}
	match := skillTypeFrontmatterRE.FindSubmatch(data)
	if match == nil {
		return ""
	}
	fmText := string(match[1])
	var loaded any
	if err := yaml.Unmarshal([]byte(fmText), &loaded); err != nil {
		loaded = nil
	}
	if mapping, ok := loaded.(map[string]any); ok {
		return strings.TrimSpace(anyToStringForType(mapping["kind"]))
	}
	if mapping, ok := loaded.(map[any]any); ok {
		if kind, exists := mapping["kind"]; exists {
			return strings.TrimSpace(anyToStringForType(kind))
		}
	}
	for _, line := range strings.Split(fmText, "\n") {
		stripped := strings.TrimSpace(line)
		if stripped == "" || strings.HasPrefix(stripped, "#") {
			continue
		}
		if !strings.Contains(stripped, ":") {
			continue
		}
		key, value, _ := strings.Cut(stripped, ":")
		if strings.TrimSpace(key) == "kind" {
			return strings.Trim(strings.TrimSpace(value), "\"'")
		}
	}
	return ""
}

// anyToStringForType 把 YAML 值转为字符串（仅支持字符串，其余返回空串）。
func anyToStringForType(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

// hasMultimediaAsset 判断技能目录（含归档）中是否存在多媒体资源文件。
func hasMultimediaAsset(skillDir string) bool {
	archive := filepath.Join(skillDir, archiveDirname)
	archiveResolved, _ := filepath.Abs(archive)
	found := false
	_ = filepath.WalkDir(skillDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != skillDir && strings.HasPrefix(d.Name(), ".archive") {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, relErr := filepath.Abs(path)
		if relErr != nil {
			return nil
		}
		if archiveResolved != "" && (rel == archiveResolved || strings.HasPrefix(rel, archiveResolved+string(filepath.Separator))) {
			return nil
		}
		if multimediaSuffixes[strings.ToLower(filepath.Ext(path))] {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}
