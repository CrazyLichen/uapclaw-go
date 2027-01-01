package skillpack

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// SkillPackKind SKILL.md frontmatter kind 取值
	SkillPackKind = "skillpack"
	// SkillPackSkillType skill_type 投影取值
	SkillPackSkillType = "skillpack"
	// MemberBackupDirname 成员卸载备份目录名
	MemberBackupDirname = "_member_backup"
	// ContainerSkillsDirname 容器型 SkillPack 的成员目录名
	ContainerSkillsDirname = "skills"
	// maxNameLength 名称最大长度
	maxNameLength = 128
)

var (
	// frontmatterRE 匹配文章开头 YAML frontmatter 与其后的正文
	frontmatterRE = regexp.MustCompile(`(?s)^(?:\s*\n)*---\s*\n(.*?)\n---\s*\n?(.*)`)
	// workflowHeadingRE 匹配 Workflow Graph 二级标题行
	workflowHeadingRE = regexp.MustCompile(`(?m)^## Workflow Graph[ \t]*$`)
	// jsonFenceRE 匹配 ```json 代码块
	jsonFenceRE = regexp.MustCompile("(?s)```json\\s*\\n(.*?)\\n```")
	// sectionHeadingRE 匹配二级标题行
	sectionHeadingRE = regexp.MustCompile(`(?m)^##[ \t]+([^\n]+)[ \t]*$`)
	// nextSectionRE 在 Workflow Graph 之后寻找下一个二级标题
	nextSectionRE = regexp.MustCompile(`(?m)^##[ \t]`)
	// requiredSections 必需正文章节（顺序固定）
	requiredSections = []string{
		"When to use",
		"Do not use",
		"Required inputs",
		"Side effects and confirmation",
		"Included Skills",
		"Execution Process",
		"Failure handling",
		"Final output",
	}
	// invalidNameChars 非法名称字符集合
	invalidNameChars = "<>:\"|?*"
	// reservedNameStems Windows 保留名
	reservedNameStems = func() map[string]bool {
		m := map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true}
		for i := 1; i <= 9; i++ {
			m[fmt.Sprintf("COM%d", i)] = true
			m[fmt.Sprintf("LPT%d", i)] = true
		}
		return m
	}()
)

// ──────────────────────────── 结构体 ────────────────────────────

// ValidationError 根文档不满足 SDD-0010 契约
type ValidationError struct {
	// Message 错误信息
	Message string
}

// Error 实现 error 接口
func (e *ValidationError) Error() string { return e.Message }

// OperationUnsupportedError SkillPack 不支持的操作
type OperationUnsupportedError struct {
	// Message 错误信息
	Message string
}

// Error 实现 error 接口
func (e *OperationUnsupportedError) Error() string { return e.Message }

// Definition 校验通过的根元数据与可选展示用工作流图
type Definition struct {
	// Name 包名
	Name string
	// Description 描述
	Description string
	// Members 成员技能 ID 列表
	Members []string
	// WorkflowGraph 可选 Workflow Graph JSON
	WorkflowGraph map[string]any
	// DisplayName 可选展示名
	DisplayName *string
}

// Status 计算后的包启用意图与成员可用状态
type Status struct {
	// RequestedEnabled 用户启停意愿
	RequestedEnabled bool
	// Enabled 实际可用状态（意愿且无阻塞）
	Enabled bool
	// Members 成员摘要列表
	Members []map[string]any
	// BlockedMembers 阻塞成员列表
	BlockedMembers []map[string]any
}

// BlockedMember 阻塞成员摘要（skills.pack / skillpack projection 使用）
type BlockedMember struct {
	// Name 成员名称
	Name string `json:"name"`
	// Reason 阻塞原因（disabled/missing/invalid/uninstalled）
	Reason string `json:"reason"`
}

// ProjectionConfig 技能包投影配置段
type ProjectionConfig struct {
	// Enabled 用户启停意愿
	Enabled bool `json:"enabled"`
}

// ProjectionSkillpack 技能包详情投影（include_members=true 时返回）
type ProjectionSkillpack struct {
	// WorkflowGraph 可选展示用工作流图
	WorkflowGraph map[string]any `json:"workflow_graph"`
	// Members 有序成员摘要
	Members []map[string]any `json:"members"`
}

// Projection skills.list / skills.get 的 SkillPack 附加响应字段
type Projection struct {
	// SkillType 固定 skillpack
	SkillType string `json:"skill_type"`
	// MemberCount 成员数量
	MemberCount int `json:"member_count"`
	// RequestedEnabled 用户启停意愿
	RequestedEnabled bool `json:"requested_enabled"`
	// Enabled 实际可用状态
	Enabled bool `json:"enabled"`
	// Config 配置段
	Config ProjectionConfig `json:"config"`
	// BlockedMembers 阻塞成员列表
	BlockedMembers []BlockedMember `json:"blocked_members"`
	// Skillpack include_members=true 时的成员与工作流图
	Skillpack *ProjectionSkillpack `json:"skillpack,omitempty"`
}

// ApplyTo 将投影字段写入 RPC 响应载荷（保持与 Python dict 字段兼容）
func (p Projection) ApplyTo(payload map[string]any) {
	if payload == nil {
		return
	}
	blocked := make([]map[string]any, 0, len(p.BlockedMembers))
	for _, item := range p.BlockedMembers {
		blocked = append(blocked, map[string]any{"name": item.Name, "reason": item.Reason})
	}
	payload["skill_type"] = p.SkillType
	payload["member_count"] = p.MemberCount
	payload["requested_enabled"] = p.RequestedEnabled
	payload["enabled"] = p.Enabled
	payload["config"] = map[string]any{"enabled": p.Config.Enabled}
	payload["blocked_members"] = blocked
	if p.Skillpack != nil {
		members := make([]map[string]any, 0, len(p.Skillpack.Members))
		for _, item := range p.Skillpack.Members {
			copied := make(map[string]any, len(item))
			for key, value := range item {
				copied[key] = value
			}
			members = append(members, copied)
		}
		payload["skillpack"] = map[string]any{
			"workflow_graph": p.Skillpack.WorkflowGraph,
			"members":        members,
		}
	}
}

// Service 协调 SkillPack 状态、响应投影与操作检查
type Service struct {
	// SkillsDir skills 根目录
	SkillsDir string
	// EnabledFor 查询技能启用状态
	EnabledFor func(string) bool
	// ResolveSkillDir 解析技能目录
	ResolveSkillDir func(string) string
}

// containerPackRoot 容器技能包根目录的解析结果（根元数据 + 目录）。
type containerPackRoot struct {
	frontmatter map[string]any
	dir         string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewService 创建 SkillPack 服务
func NewService(skillsDir string, enabledFor func(string) bool, resolveSkillDir func(string) string) *Service {
	return &Service{
		SkillsDir:       skillsDir,
		EnabledFor:      enabledFor,
		ResolveSkillDir: resolveSkillDir,
	}
}

// DefinitionStatus 加载根定义并计算当前成员状态
func (s *Service) DefinitionStatus(skillDir string, expectedName string) (Definition, Status, error) {
	definition, err := LoadSkillpack(skillDir, expectedName)
	if err != nil {
		return Definition{}, Status{}, err
	}
	status := ComputeSkillpackStatus(definition, s.SkillsDir, s.EnabledFor)
	return definition, status, nil
}

// ApplyProjection 将包状态与可选成员详情写入响应载荷
func (s *Service) ApplyProjection(payload map[string]any, skillDir string, includeMembers bool, expectedName string) error {
	definition, status, err := s.DefinitionStatus(skillDir, expectedName)
	if err != nil {
		return err
	}
	ProjectSkillpack(definition, status, includeMembers).ApplyTo(payload)
	return nil
}

// EnsureOperationSupported SkillPack 不支持的操作直接拒绝
// EnsureOperationSupported 对技能包不支持的操作返回错误。
func (s *Service) EnsureOperationSupported(skillName string, operation string) error {
	var skillDir string
	if s.ResolveSkillDir != nil {
		skillDir = s.ResolveSkillDir(skillName)
	}
	if IsSkillpack(skillDir) {
		return &OperationUnsupportedError{Message: fmt.Sprintf("SkillPack 暂不支持 %s: %s", operation, skillName)}
	}
	return nil
}

// Impacts 重新计算成员变化影响的技能包阻塞状态
func (s *Service) Impacts(skillpackNames []string) []map[string]any {
	impacts := make([]map[string]any, 0, len(skillpackNames))
	for _, name := range skillpackNames {
		var dir string
		if s.ResolveSkillDir != nil {
			dir = s.ResolveSkillDir(name)
		}
		if dir == "" {
			continue
		}
		_, status, err := s.DefinitionStatus(dir, name)
		if err != nil {
			impacts = append(impacts, map[string]any{
				"name": name,
				"blocked_members": []map[string]any{
					{"name": name, "reason": "invalid"},
				},
			})
			continue
		}
		blocked := make([]map[string]any, 0, len(status.BlockedMembers))
		for _, item := range status.BlockedMembers {
			copied := make(map[string]any, len(item))
			for key, value := range item {
				copied[key] = value
			}
			blocked = append(blocked, copied)
		}
		impacts = append(impacts, map[string]any{"name": name, "blocked_members": blocked})
	}
	return impacts
}

// ReadSkillKind 读取根 SKILL.md frontmatter kind（不接受非根文档回退）
func ReadSkillKind(skillDir string) string {
	if skillDir == "" {
		return ""
	}
	if info, err := os.Stat(skillDir); err != nil || !info.IsDir() {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md"))
	if err != nil || !utf8.Valid(data) {
		return ""
	}
	text := string(data)
	match := frontmatterRE.FindStringSubmatch(text)
	if match == nil {
		return ""
	}
	frontmatter := parseYAMLMap(match[1])
	if frontmatter != nil {
		return strings.ToLower(strings.TrimSpace(anyToString(frontmatter["kind"])))
	}
	for _, line := range strings.Split(match[1], "\n") {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		if strings.TrimSpace(parts[0]) == "kind" {
			value := strings.TrimSpace(parts[1])
			value = strings.Trim(value, "\"'")
			return strings.ToLower(value)
		}
	}
	return ""
}

// IsSkillpack 根文档是否声明 kind: skillpack
func IsSkillpack(skillDir string) bool {
	return ReadSkillKind(skillDir) == SkillPackKind
}

// LoadSkillpack 解析校验收到的 SkillPack 根目录
func LoadSkillpack(skillDir string, expectedName string) (Definition, error) {
	frontmatter, body, err := readSkillDocument(filepath.Join(skillDir, "SKILL.md"))
	if err != nil {
		return Definition{}, err
	}
	kind := strings.ToLower(strings.TrimSpace(anyToString(frontmatter["kind"])))
	if kind != SkillPackKind {
		return Definition{}, &ValidationError{Message: "SKILL.md kind 必须为 skillpack"}
	}
	rawName, nameOK := frontmatter["name"].(string)
	rawDescription, descOK := frontmatter["description"].(string)
	if !nameOK || !descOK {
		return Definition{}, &ValidationError{Message: "SkillPack name 和 description 必须是字符串"}
	}
	name := strings.TrimSpace(rawName)
	description := strings.TrimSpace(rawDescription)
	if err := validateSkillID(name, "name"); err != nil {
		return Definition{}, err
	}
	if expectedName != "" && name != expectedName {
		return Definition{}, &ValidationError{Message: "SkillPack name 必须与目录名一致"}
	}
	if description == "" {
		return Definition{}, &ValidationError{Message: "SKILL.md frontmatter 缺少 description"}
	}
	rawMembers, ok := frontmatter["skills"].([]any)
	if !ok {
		// yaml.v3 可能解码为 []interface{} 或 []string
		if rawStrings, okStrings := frontmatter["skills"].([]string); okStrings {
			rawMembers = make([]any, len(rawStrings))
			for i, v := range rawStrings {
				rawMembers[i] = v
			}
		} else {
			return Definition{}, &ValidationError{Message: "SkillPack skills 必须是成员 ID 列表"}
		}
	}
	members := make([]string, 0, len(rawMembers))
	for _, rawMember := range rawMembers {
		memberText, isStr := rawMember.(string)
		if !isStr {
			return Definition{}, &ValidationError{Message: "SkillPack 成员 ID 必须是字符串"}
		}
		member := strings.TrimSpace(memberText)
		if err := validateSkillID(member, "member"); err != nil {
			return Definition{}, err
		}
		members = append(members, member)
	}
	if len(members) < 2 {
		return Definition{}, &ValidationError{Message: "SkillPack 至少需要两个成员 Skill"}
	}
	seen := map[string]bool{}
	for _, m := range members {
		if seen[m] {
			return Definition{}, &ValidationError{Message: "SkillPack 成员 ID 不得重复"}
		}
		seen[m] = true
	}
	if seen[name] {
		return Definition{}, &ValidationError{Message: "SkillPack 不得引用自身"}
	}
	if err := validateRequiredSections(body); err != nil {
		return Definition{}, err
	}
	memberSet := map[string]bool{}
	for _, m := range members {
		memberSet[m] = true
	}
	workflowGraph, err := parseWorkflowGraph(body, memberSet)
	if err != nil {
		return Definition{}, err
	}
	var displayName *string
	if rawDisplay, ok := frontmatter["display_name"].(string); ok {
		trimmed := strings.TrimSpace(rawDisplay)
		if trimmed != "" {
			displayName = &trimmed
		}
	}
	return Definition{
		Name:          name,
		Description:   description,
		Members:       members,
		WorkflowGraph: workflowGraph,
		DisplayName:   displayName,
	}, nil
}

// ComputeSkillpackStatus 解析有序成员摘要与聚合启用状态
func ComputeSkillpackStatus(definition Definition, skillsDir string, enabledFor func(string) bool) Status {
	summaries := make([]map[string]any, 0, len(definition.Members))
	blocked := make([]map[string]any, 0)
	for _, member := range definition.Members {
		summary := inspectMember(skillsDir, member, enabledFor)
		if reason, _ := summary["blocking_reason"].(string); reason == "missing" {
			backup := filepath.Join(skillsDir, definition.Name, MemberBackupDirname, member)
			summary["restorable"] = dirExists(backup)
		}
		summaries = append(summaries, summary)
		if reason, ok := summary["blocking_reason"].(string); ok && reason != "" {
			blocked = append(blocked, map[string]any{"name": member, "reason": reason})
		}
	}
	requestedEnabled := false
	if enabledFor != nil {
		requestedEnabled = enabledFor(definition.Name)
	}
	return Status{
		RequestedEnabled: requestedEnabled,
		Enabled:          requestedEnabled && len(blocked) == 0,
		Members:          summaries,
		BlockedMembers:   blocked,
	}
}

// ProjectSkillpack 构造 skills.list / skills.get 的附加响应字段
func ProjectSkillpack(definition Definition, status Status, includeMembers bool) Projection {
	blocked := make([]BlockedMember, 0, len(status.BlockedMembers))
	for _, item := range status.BlockedMembers {
		name, _ := item["name"].(string)
		reason, _ := item["reason"].(string)
		blocked = append(blocked, BlockedMember{Name: name, Reason: reason})
	}
	projection := Projection{
		SkillType:        SkillPackSkillType,
		MemberCount:      len(definition.Members),
		RequestedEnabled: status.RequestedEnabled,
		Enabled:          status.Enabled,
		Config:           ProjectionConfig{Enabled: status.RequestedEnabled},
		BlockedMembers:   blocked,
	}
	if includeMembers {
		members := make([]map[string]any, 0, len(status.Members))
		for _, item := range status.Members {
			copied := make(map[string]any, len(item))
			for key, value := range item {
				copied[key] = value
			}
			members = append(members, copied)
		}
		projection.Skillpack = &ProjectionSkillpack{
			WorkflowGraph: definition.WorkflowGraph,
			Members:       members,
		}
	}
	return projection
}

// UnavailableSkillpacks 返回不可执行的已安装 SkillPack 名称列表
func UnavailableSkillpacks(skillsDir string, enabledFor func(string) bool) []string {
	if !dirExists(skillsDir) {
		return []string{}
	}
	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		return []string{}
	}
	unavailable := make([]string, 0)
	for _, child := range entries {
		name := child.Name()
		if strings.HasPrefix(name, "_") || !child.IsDir() {
			continue
		}
		childDir := filepath.Join(skillsDir, name)
		if IsSkillpack(childDir) {
			definition, err := LoadSkillpack(childDir, name)
			if err != nil {
				unavailable = append(unavailable, name)
				continue
			}
			status := ComputeSkillpackStatus(definition, skillsDir, enabledFor)
			if !status.Enabled {
				unavailable = append(unavailable, name)
			}
		} else if IsContainerSkillpack(childDir) {
			members := ContainerPackMembers(childDir, enabledFor)
			disabled := enabledFor == nil || !enabledFor(name)
			if disabled {
				unavailable = append(unavailable, name)
				continue
			}
			for _, member := range members {
				if reason, ok := member["blocking_reason"].(string); ok && reason != "" {
					unavailable = append(unavailable, name)
					break
				}
			}
		}
	}
	sort.Strings(unavailable)
	return unavailable
}

// ScanSkillpacks 扫描已安装标准 SkillPack（按名称排序，无效包跳过）
func ScanSkillpacks(skillsDir string) []Definition {
	packs := make([]Definition, 0)
	if !dirExists(skillsDir) {
		return packs
	}
	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		return packs
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, child := range entries {
		name := child.Name()
		if !child.IsDir() || strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") {
			continue
		}
		packDir := filepath.Join(skillsDir, name)
		if !fileExists(filepath.Join(packDir, "SKILL.md")) {
			continue
		}
		definition, err := LoadSkillpack(packDir, name)
		if err != nil {
			continue
		}
		packs = append(packs, definition)
	}
	return packs
}

// ReadSkillpackSection 返回 SKILL.md 指定 ## 章节正文，不存在返回空串
func ReadSkillpackSection(skillDir string, section string) string {
	if skillDir == "" || !dirExists(skillDir) {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md"))
	if err != nil || !utf8.Valid(data) {
		return ""
	}
	text := string(data)
	body := text
	if match := frontmatterRE.FindStringSubmatch(text); match != nil {
		body = match[2]
	}
	headings := sectionHeadingRE.FindAllStringSubmatchIndex(body, -1)
	for index, heading := range headings {
		title := body[heading[2]:heading[3]]
		if strings.EqualFold(strings.TrimSpace(title), strings.TrimSpace(section)) {
			start := heading[1]
			end := len(body)
			if index+1 < len(headings) {
				end = headings[index+1][0]
			}
			return strings.TrimSpace(body[start:end])
		}
	}
	return ""
}

// ReferencingSkillpacks 返回声明了 memberName 的合法已安装 SkillPack
func ReferencingSkillpacks(skillsDir string, memberName string) []string {
	if !dirExists(skillsDir) || memberName == "" {
		return []string{}
	}
	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		return []string{}
	}
	references := make([]string, 0)
	for _, child := range entries {
		name := child.Name()
		if strings.HasPrefix(name, "_") || !child.IsDir() {
			continue
		}
		childDir := filepath.Join(skillsDir, name)
		if IsSkillpack(childDir) {
			definition, err := LoadSkillpack(childDir, name)
			if err != nil {
				continue
			}
			for _, member := range definition.Members {
				if member == memberName {
					references = append(references, name)
					break
				}
			}
		} else if IsContainerSkillpack(childDir) {
			if FindContainerMemberDir(childDir, memberName) != "" {
				references = append(references, name)
			}
		}
	}
	sort.Strings(references)
	return references
}

// DirHasRootSkillMD 目录是否包含根 SKILL.md/skill.md
func DirHasRootSkillMD(directory string) bool {
	if fileExists(filepath.Join(directory, "SKILL.md")) {
		return true
	}
	return fileExists(filepath.Join(directory, "skill.md"))
}

// ContainerMembersRoot 返回容器直接子目录为成员的成员根
func ContainerMembersRoot(containerDir string) string {
	inner := filepath.Join(containerDir, ContainerSkillsDirname)
	if dirExists(inner) {
		if entries, err := os.ReadDir(inner); err == nil {
			for _, entry := range entries {
				if entry.IsDir() && DirHasRootSkillMD(filepath.Join(inner, entry.Name())) {
					return inner
				}
			}
		}
	}
	if entries, err := os.ReadDir(containerDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() && DirHasRootSkillMD(filepath.Join(containerDir, entry.Name())) {
				return containerDir
			}
		}
	}
	return ""
}

// IsContainerSkillpack 目录是否为 zip 原样解压的容器型技能包
func IsContainerSkillpack(skillDir string) bool {
	if skillDir == "" || !dirExists(skillDir) {
		return false
	}
	if DirHasRootSkillMD(skillDir) {
		return false
	}
	return ContainerMembersRoot(skillDir) != ""
}

// ContainerMemberBackupDir 容器包成员备份根
func ContainerMemberBackupDir(containerDir string) string {
	return filepath.Join(containerDir, ContainerSkillsDirname, MemberBackupDirname)
}

// MemberBackupDir 标准包/容器包成员备份根
func MemberBackupDir(packDir string) string {
	if IsContainerSkillpack(packDir) {
		return ContainerMemberBackupDir(packDir)
	}
	return filepath.Join(packDir, MemberBackupDirname)
}

// SummarizeMemberDir 构造单个成员摘要
func SummarizeMemberDir(memberDir string, enabled bool) map[string]any {
	invalid := map[string]any{
		"name":            filepath.Base(memberDir),
		"display_name":    filepath.Base(memberDir),
		"description":     "",
		"enabled":         false,
		"available":       false,
		"blocking_reason": "invalid",
	}
	frontmatter, _, err := readSkillDocument(filepath.Join(memberDir, "SKILL.md"))
	if err != nil {
		return invalid
	}
	rawName, _ := frontmatter["name"].(string)
	rawDescription, _ := frontmatter["description"].(string)
	name := strings.TrimSpace(rawName)
	description := strings.TrimSpace(rawDescription)
	kind := strings.ToLower(strings.TrimSpace(anyToString(frontmatter["kind"])))
	if name == "" || description == "" || (kind != "" && kind != "skill" && kind != "skillpack") {
		return invalid
	}
	if err := validateSkillID(name, "member name"); err != nil {
		return invalid
	}
	displayName := name
	if rawDisplay, ok := frontmatter["display_name"].(string); ok {
		trimmed := strings.TrimSpace(rawDisplay)
		if trimmed != "" {
			displayName = trimmed
		}
	}
	summary := map[string]any{
		"name":            name,
		"display_name":    displayName,
		"description":     description,
		"enabled":         enabled,
		"available":       true,
		"blocking_reason": nil,
	}
	if !enabled {
		summary["blocking_reason"] = "disabled"
	}
	return summary
}

// FindContainerMemberDir 在容器包内按目录名或 frontmatter name 查找成员目录
func FindContainerMemberDir(containerDir string, memberName string) string {
	if memberName == "" {
		return ""
	}
	root := ContainerMembersRoot(containerDir)
	if root == "" {
		return ""
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, sub := range entries {
		if !sub.IsDir() || !DirHasRootSkillMD(filepath.Join(root, sub.Name())) {
			continue
		}
		subDir := filepath.Join(root, sub.Name())
		if sub.Name() == memberName {
			return subDir
		}
		frontmatter, _, err := readSkillDocument(filepath.Join(subDir, "SKILL.md"))
		if err != nil {
			continue
		}
		if fmName, ok := frontmatter["name"].(string); ok && strings.TrimSpace(fmName) == memberName {
			return subDir
		}
	}
	return ""
}

// ContainerPackMembers 收集容器包成员摘要（含卸载备份成员）
func ContainerPackMembers(containerDir string, enabledFor func(string) bool) []map[string]any {
	root := ContainerMembersRoot(containerDir)
	members := make([]map[string]any, 0)
	if root == "" {
		return members
	}
	known := map[string]bool{}
	entries, err := os.ReadDir(root)
	if err == nil {
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, sub := range entries {
			name := sub.Name()
			if strings.HasPrefix(name, "_") || !sub.IsDir() || !DirHasRootSkillMD(filepath.Join(root, name)) {
				continue
			}
			enabled := false
			if enabledFor != nil {
				enabled = enabledFor(name)
			}
			summary := SummarizeMemberDir(filepath.Join(root, name), enabled)
			members = append(members, summary)
			known[name] = true
			if nameValue, ok := summary["name"].(string); ok && nameValue != "" {
				known[nameValue] = true
			}
		}
	}
	delete(known, "")
	members = append(members, uninstalledBackupMembers(ContainerMemberBackupDir(containerDir), known)...)
	return members
}

// ContainerPackDescription 返回容器包描述（优先内部 SkillPack 根）
func ContainerPackDescription(containerDir string) string {
	for _, root := range iterContainerPackRoots(containerDir) {
		if raw, ok := root.frontmatter["description"].(string); ok && strings.TrimSpace(raw) != "" {
			return strings.TrimSpace(raw)
		}
	}
	return ""
}

// ReadContainerPackBody 返回容器内 SkillPack 根文档正文
func ReadContainerPackBody(containerDir string) string {
	for _, root := range iterContainerPackRoots(containerDir) {
		_, body, err := readSkillDocument(filepath.Join(root.dir, "SKILL.md"))
		if err != nil {
			continue
		}
		return body
	}
	return ""
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// dirExists 判断给定路径是否存在且是目录。
func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// fileExists 判断给定路径是否存在且是文件（不是目录）。
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// anyToString 把任意值转成字符串（nil 返回空串，字符串原样返回）。
func anyToString(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprintf("%v", value)
}

// parseYAMLMap 把 YAML 文本解析为字符串键映射，失败或非对象时返回 nil。
func parseYAMLMap(text string) map[string]any {
	var parsed any
	if err := yaml.Unmarshal([]byte(text), &parsed); err != nil {
		return nil
	}
	if m, ok := parsed.(map[string]any); ok {
		return m
	}
	if m, ok := normalizeStringMap(parsed); ok {
		return m
	}
	return nil
}

// normalizeStringMap 把 map[string]any 或 map[any]any 统一转换为字符串键映射。
func normalizeStringMap(value any) (map[string]any, bool) {
	switch m := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(m))
		for k, v := range m {
			out[k] = v
		}
		return out, true
	case map[any]any:
		out := make(map[string]any, len(m))
		for k, v := range m {
			key := fmt.Sprintf("%v", k)
			if text, ok := k.(string); ok {
				key = text
			}
			out[key] = v
		}
		return out, true
	default:
		return nil, false
	}
}

// readSkillDocument 读取 SKILL.md 并解析其 YAML frontmatter，返回 frontmatter 映射与正文。
func readSkillDocument(path string) (map[string]any, string, error) {
	if !fileExists(path) {
		return nil, "", &ValidationError{Message: "缺少根 SKILL.md"}
	}
	data, err := os.ReadFile(path)
	if err != nil || !utf8.Valid(data) {
		return nil, "", &ValidationError{Message: "无法读取 SKILL.md"}
	}
	text := string(data)
	match := frontmatterRE.FindStringSubmatch(text)
	if match == nil {
		return nil, "", &ValidationError{Message: "SKILL.md 缺少合法 YAML frontmatter"}
	}
	var parsed any
	if err := yaml.Unmarshal([]byte(match[1]), &parsed); err != nil {
		return nil, "", &ValidationError{Message: "SKILL.md frontmatter YAML 无效"}
	}
	mapping, ok := normalizeStringMap(parsed)
	if !ok {
		return nil, "", &ValidationError{Message: "SKILL.md frontmatter 必须是 YAML 对象"}
	}
	return mapping, match[2], nil
}

// validateSkillID 校验 SkillPack 成员标识是否合法（长度、路径字符、保留名等）。
func validateSkillID(value string, label string) error {
	if value == "" || value == "." || value == ".." || utf8.RuneCountInString(value) > maxNameLength {
		return &ValidationError{Message: fmt.Sprintf("invalid SkillPack %s: %s", label, value)}
	}
	if strings.ContainsAny(value, `/\`) || filepath.IsAbs(value) || isWindowsAbsPath(value) {
		return &ValidationError{Message: fmt.Sprintf("invalid SkillPack %s: %s", label, value)}
	}
	if strings.ContainsAny(value, invalidNameChars) || strings.HasPrefix(value, ".") {
		return &ValidationError{Message: fmt.Sprintf("invalid SkillPack %s: %s", label, value)}
	}
	if strings.HasSuffix(value, ".") || strings.Trim(value, ".") == "" {
		return &ValidationError{Message: fmt.Sprintf("invalid SkillPack %s: %s", label, value)}
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7F {
			return &ValidationError{Message: fmt.Sprintf("invalid SkillPack %s: %s", label, value)}
		}
	}
	stem := strings.ToUpper(strings.SplitN(value, ".", 2)[0])
	if reservedNameStems[stem] {
		return &ValidationError{Message: fmt.Sprintf("invalid SkillPack %s: %s", label, value)}
	}
	return nil
}

// isWindowsAbsPath 判断路径是否为 Windows 绝对路径（盘符或 UNC 形式）。
func isWindowsAbsPath(value string) bool {
	if strings.HasPrefix(value, `\\`) {
		return true
	}
	if len(value) >= 3 && value[1] == ':' && (value[2] == '\\' || value[2] == '/') {
		drive := value[0]
		return (drive >= 'A' && drive <= 'Z') || (drive >= 'a' && drive <= 'z')
	}
	return false
}

// validateRequiredSections 校验正文包含全部必需章节且顺序正确，并检查 Workflow Graph 章节位置。
func validateRequiredSections(body string) error {
	positions := make([]int, 0, len(requiredSections))
	for _, section := range requiredSections {
		pattern := regexp.MustCompile(`(?m)^##[ \t]+` + regexp.QuoteMeta(section) + `[ \t]*$`)
		loc := pattern.FindStringIndex(body)
		if loc == nil {
			positions = append(positions, -1)
		} else {
			positions = append(positions, loc[0])
		}
	}
	missing := make([]string, 0)
	for i, position := range positions {
		if position < 0 {
			missing = append(missing, requiredSections[i])
		}
	}
	if len(missing) > 0 {
		return &ValidationError{Message: "SkillPack 正文缺少章节: " + strings.Join(missing, ", ")}
	}
	for i := 1; i < len(positions); i++ {
		if positions[i] < positions[i-1] {
			return &ValidationError{Message: "SkillPack 正文章节顺序无效"}
		}
	}
	if wfStart, _, ok := findWorkflowGraphSection(body); ok && wfStart < positions[len(positions)-1] {
		return &ValidationError{Message: "Workflow Graph 章节顺序无效"}
	}
	return nil
}

// findWorkflowGraphSection 定位正文中的 Workflow Graph 章节，返回起始偏移、章节内容与是否存在。
func findWorkflowGraphSection(body string) (int, string, bool) {
	loc := workflowHeadingRE.FindStringIndex(body)
	if loc == nil {
		return 0, "", false
	}
	start := loc[0]
	afterHeading := loc[1]
	if afterHeading < len(body) && body[afterHeading] == '\n' {
		afterHeading++
	}
	contentStart := afterHeading
	end := len(body)
	if next := nextSectionRE.FindStringIndex(body[afterHeading:]); next != nil {
		end = afterHeading + next[0]
	}
	content := body[contentStart:end]
	return start, content, true
}

// parseWorkflowGraph 解析并校验正文 Workflow Graph 章节中的图定义（节点成员、边关系）。
func parseWorkflowGraph(body string, members map[string]bool) (map[string]any, error) {
	_, section, ok := findWorkflowGraphSection(body)
	if !ok {
		return nil, nil
	}
	fenced := jsonFenceRE.FindStringSubmatch(section)
	if fenced == nil {
		return nil, &ValidationError{Message: "Workflow Graph 缺少 JSON 代码块"}
	}
	var payloadAny any
	if err := json.Unmarshal([]byte(fenced[1]), &payloadAny); err != nil {
		return nil, &ValidationError{Message: "Workflow Graph JSON 无效"}
	}
	payload, ok := payloadAny.(map[string]any)
	if !ok {
		return nil, &ValidationError{Message: "Workflow Graph 必须包含 graph 对象"}
	}
	graph, ok := payload["graph"].(map[string]any)
	if !ok {
		return nil, &ValidationError{Message: "Workflow Graph 必须包含 graph 对象"}
	}
	graphType, _ := graph["type"].(string)
	directed, _ := graph["directed"].(bool)
	if graphType != "skillpack_workflow" || !directed {
		return nil, &ValidationError{Message: "Workflow Graph 类型或 directed 无效"}
	}
	nodes, nodesOK := graph["nodes"].(map[string]any)
	edges, edgesOK := graph["edges"].([]any)
	if !nodesOK || !edgesOK {
		return nil, &ValidationError{Message: "Workflow Graph nodes 或 edges 无效"}
	}
	for nodeID, rawNode := range nodes {
		node, ok := rawNode.(map[string]any)
		if !ok {
			return nil, &ValidationError{Message: "Workflow Graph node 无效"}
		}
		metadata, _ := node["metadata"].(map[string]any)
		skill, _ := metadata["skill"].(string)
		if skill == "" || !members[skill] {
			return nil, &ValidationError{Message: "Workflow Graph node 引用了未声明成员"}
		}
		_ = nodeID
	}
	for _, rawEdge := range edges {
		edge, ok := rawEdge.(map[string]any)
		if !ok {
			return nil, &ValidationError{Message: "Workflow Graph edge 无效"}
		}
		source, sourceOK := edge["source"].(string)
		target, targetOK := edge["target"].(string)
		relation, _ := edge["relation"].(string)
		if !sourceOK || !targetOK {
			return nil, &ValidationError{Message: "Workflow Graph edge 引用或关系无效"}
		}
		if _, exists := nodes[source]; !exists {
			return nil, &ValidationError{Message: "Workflow Graph edge 引用或关系无效"}
		}
		if _, exists := nodes[target]; !exists {
			return nil, &ValidationError{Message: "Workflow Graph edge 引用或关系无效"}
		}
		if relation != "can_feed" {
			return nil, &ValidationError{Message: "Workflow Graph edge 引用或关系无效"}
		}
	}
	return payload, nil
}

// inspectMember 检查一个 SkillPack 成员目录并生成摘要（缺失/非法/启用状态）。
func inspectMember(skillsDir string, member string, enabledFor func(string) bool) map[string]any {
	memberDir := filepath.Join(skillsDir, member)
	if !dirExists(memberDir) {
		return map[string]any{
			"name":            member,
			"display_name":    member,
			"description":     "",
			"enabled":         false,
			"available":       false,
			"blocking_reason": "missing",
		}
	}
	invalid := map[string]any{
		"name":            member,
		"display_name":    member,
		"description":     "",
		"enabled":         false,
		"available":       false,
		"blocking_reason": "invalid",
	}
	frontmatter, _, err := readSkillDocument(filepath.Join(memberDir, "SKILL.md"))
	if err != nil {
		return invalid
	}
	rawName, _ := frontmatter["name"].(string)
	rawDescription, _ := frontmatter["description"].(string)
	name := strings.TrimSpace(rawName)
	description := strings.TrimSpace(rawDescription)
	kind := strings.ToLower(strings.TrimSpace(anyToString(frontmatter["kind"])))
	if name == "" || description == "" || (kind != "" && kind != "skill") {
		return invalid
	}
	if err := validateSkillID(name, "member name"); err != nil {
		return invalid
	}
	enabled := false
	if enabledFor != nil {
		enabled = enabledFor(member)
	}
	displayName := member
	if rawDisplay, ok := frontmatter["display_name"].(string); ok {
		trimmed := strings.TrimSpace(rawDisplay)
		if trimmed != "" {
			displayName = trimmed
		}
	}
	summary := map[string]any{
		"name":            member,
		"display_name":    displayName,
		"description":     description,
		"enabled":         enabled,
		"available":       true,
		"blocking_reason": nil,
	}
	if !enabled {
		summary["blocking_reason"] = "disabled"
	}
	return summary
}

// backupMemberSummary 根据备份目录生成已卸载成员的摘要（可恢复标记）。
func backupMemberSummary(backupDir string, name string) map[string]any {
	summary := map[string]any{
		"name":            name,
		"display_name":    name,
		"description":     "",
		"enabled":         false,
		"available":       false,
		"blocking_reason": "uninstalled",
		"restorable":      true,
	}
	frontmatter, _, err := readSkillDocument(filepath.Join(backupDir, "SKILL.md"))
	if err != nil {
		return summary
	}
	if rawName, ok := frontmatter["name"].(string); ok && strings.TrimSpace(rawName) != "" {
		summary["name"] = strings.TrimSpace(rawName)
	}
	if rawDescription, ok := frontmatter["description"].(string); ok && strings.TrimSpace(rawDescription) != "" {
		summary["description"] = strings.TrimSpace(rawDescription)
	}
	if rawDisplay, ok := frontmatter["display_name"].(string); ok && strings.TrimSpace(rawDisplay) != "" {
		summary["display_name"] = strings.TrimSpace(rawDisplay)
	}
	return summary
}

// uninstalledBackupMembers 列出备份根目录中当前未安装的成员摘要。
func uninstalledBackupMembers(backupRoot string, knownNames map[string]bool) []map[string]any {
	members := make([]map[string]any, 0)
	if !dirExists(backupRoot) {
		return members
	}
	entries, err := os.ReadDir(backupRoot)
	if err != nil {
		return members
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, sub := range entries {
		name := sub.Name()
		if strings.HasPrefix(name, "_") || !sub.IsDir() || !DirHasRootSkillMD(filepath.Join(backupRoot, name)) {
			continue
		}
		if knownNames[name] {
			continue
		}
		members = append(members, backupMemberSummary(filepath.Join(backupRoot, name), name))
	}
	return members
}

// iterContainerPackRoots 枚举容器目录下所有 SkillPack 子包的根目录与 frontmatter。
func iterContainerPackRoots(containerDir string) []containerPackRoot {
	roots := make([]containerPackRoot, 0)
	root := ContainerMembersRoot(containerDir)
	if root == "" {
		return roots
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return roots
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, sub := range entries {
		name := sub.Name()
		if !sub.IsDir() || !DirHasRootSkillMD(filepath.Join(root, name)) {
			continue
		}
		subDir := filepath.Join(root, name)
		frontmatter, _, err := readSkillDocument(filepath.Join(subDir, "SKILL.md"))
		if err != nil {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(anyToString(frontmatter["kind"])))
		if kind == SkillPackKind {
			roots = append(roots, containerPackRoot{frontmatter: frontmatter, dir: subDir})
		}
	}
	return roots
}
