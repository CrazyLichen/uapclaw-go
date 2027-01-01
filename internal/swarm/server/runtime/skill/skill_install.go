package skill

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/skill/skillpack"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// FileDownloadInfoBuilder 生成文件下载信息（由 tools 包 init 注入，避免包循环）
type FileDownloadInfoBuilder func(filePath, fileName, sessionID string, expiresIn int) map[string]any

var fileDownloadInfoBuilder FileDownloadInfoBuilder

// ──────────────────────────── 导出函数 ────────────────────────────

// SetFileDownloadInfoBuilder 注入文件下载信息构造器（tools 包 init 调用）
func SetFileDownloadInfoBuilder(builder FileDownloadInfoBuilder) {
	fileDownloadInfoBuilder = builder
}

// ──────────────────────────── SkillPack 投影/容器辅助 ────────────────────────────

// skillpackService 按当前技能目录与启用状态构造 SkillPack 服务实例。
func (sm *SkillManager) skillpackService() *skillpack.Service {
	return skillpack.NewService(sm.skillsDir, func(name string) bool {
		return GetSkillEnabled(sm.state, name)
	}, sm.resolveLocalSkillDir)
}

// skillpackDefinitionStatus 读取技能包定义并计算其启用状态。
func (sm *SkillManager) skillpackDefinitionStatus(skillDir string, expectedName string) (skillpack.Definition, skillpack.Status, error) {
	definition, err := skillpack.LoadSkillpack(skillDir, expectedName)
	if err != nil {
		return skillpack.Definition{}, skillpack.Status{}, err
	}
	status := skillpack.ComputeSkillpackStatus(definition, sm.skillsDir, func(name string) bool {
		return GetSkillEnabled(sm.state, name)
	})
	return definition, status, nil
}

// applySkillpackProjection 将技能包投影字段写入结果负载。
func (sm *SkillManager) applySkillpackProjection(payload map[string]any, skillDir string, includeMembers bool, expectedName string) error {
	definition, status, err := sm.skillpackDefinitionStatus(skillDir, expectedName)
	if err != nil {
		return err
	}
	skillpack.ProjectSkillpack(definition, status, includeMembers).ApplyTo(payload)
	return nil
}

// skillpackImpacts 查询技能包影响范围。
func (sm *SkillManager) skillpackImpacts(names []string) []map[string]any {
	return sm.skillpackService().Impacts(names)
}

// ensureSkillpackOperationSupported 校验技能包是否支持指定操作，不支持时报错。
func (sm *SkillManager) ensureSkillpackOperationSupported(name string, operation string) error {
	dir := sm.resolveLocalSkillDir(name)
	if skillpack.IsSkillpack(dir) {
		return NewRPCError(ErrCodeOperationUnsupported, fmt.Sprintf("SkillPack 暂不支持 %s: %s", operation, name))
	}
	return nil
}

// unavailableSkillpacks 列出当前不可用的技能包。
func (sm *SkillManager) unavailableSkillpacks() []string {
	return skillpack.UnavailableSkillpacks(sm.skillsDir, func(name string) bool {
		return GetSkillEnabled(sm.state, name)
	})
}

// applyArchiveVersionAndType 归档元数据补充版本号与技能类型。
func (sm *SkillManager) applyArchiveVersionAndType(meta map[string]any, skillDir string) {
	if meta == nil {
		return
	}
	if skillDir == "" || !dirExists(skillDir) {
		meta["version"] = nil
		meta["skill_type"] = SkillTypeSkill
		return
	}
	current, err := GetCurrentVersion(skillDir)
	if err != nil || current == nil {
		meta["version"] = nil
	} else {
		meta["version"] = *current
	}
	meta["skill_type"] = DetectSkillType(skillDir)
}

// buildContainerPackMeta 汇总容器型技能包的成员与阻塞信息。
func (sm *SkillManager) buildContainerPackMeta(child string, sourceDefault string, includeMembers bool) map[string]any {
	name := filepath.Base(child)
	members := skillpack.ContainerPackMembers(child, func(memberName string) bool {
		return GetSkillEnabled(sm.state, memberName)
	})
	blocked := make([]skillpack.BlockedMember, 0)
	for _, member := range members {
		if reason, ok := member["blocking_reason"].(string); ok && reason != "" {
			memberName, _ := member["name"].(string)
			blocked = append(blocked, skillpack.BlockedMember{Name: memberName, Reason: reason})
		}
	}
	requested := GetSkillEnabled(sm.state, name)
	source := sourceDefault
	if source == "" {
		source = sm.resolveSkillSource(name)
	}
	meta := map[string]any{
		"name":              name,
		"display_name":      name,
		"description":       skillpack.ContainerPackDescription(child),
		"source":            source,
		"installed":         true,
		"enabled":           requested && len(blocked) == 0,
		"is_builtin":        false,
		"is_builtin_source": false,
		"has_evolutions":    false,
	}
	projection := skillpack.Projection{
		SkillType:        SkillTypeSkillpack,
		MemberCount:      len(members),
		RequestedEnabled: requested,
		Enabled:          requested && len(blocked) == 0,
		Config:           skillpack.ProjectionConfig{Enabled: requested},
		BlockedMembers:   blocked,
	}
	if includeMembers {
		projection.Skillpack = &skillpack.ProjectionSkillpack{Members: members}
	}
	projection.ApplyTo(meta)
	return meta
}

// scanOneSkillDir 扫描单个技能目录，返回其元数据。
func (sm *SkillManager) scanOneSkillDir(child, sourceDefault string) map[string]any {
	md := sm.tryFindSkillFile(child)
	if md == "" {
		if skillpack.IsContainerSkillpack(child) {
			return sm.buildContainerPackMeta(child, sourceDefault, false)
		}
		return nil
	}
	meta := sm.parseSkillMD(md)
	if meta == nil {
		return nil
	}
	name := filepath.Base(child)
	meta["name"] = name
	source := sourceDefault
	if source == "" {
		source = sm.resolveSkillSource(name)
	}
	meta["source"] = source
	meta["installed"] = true
	meta["enabled"] = GetSkillEnabled(sm.state, name)
	if strings.TrimSpace(toString(meta["display_name"])) == "" {
		meta["display_name"] = name
	}
	meta["has_evolutions"] = fileExists(filepath.Join(child, evolutionFilename))
	sm.applyArchiveVersionAndType(meta, child)
	if meta["skill_type"] == SkillTypeSkillpack {
		if err := sm.applySkillpackProjection(meta, child, false, name); err != nil {
			logger.Warn(logComponent).Str("name", name).Err(err).Msg("[SkillPack] skip invalid package")
			return nil
		}
		meta["has_evolutions"] = false
	}
	delete(meta, "body")
	delete(meta, "path")
	return meta
}

// SetFileDownloadInfoBuilderForTest 测试注入辅助
func SetFileDownloadInfoBuilderForTest(builder FileDownloadInfoBuilder) {
	fileDownloadInfoBuilder = builder
}

// ──────────────────────────── 文件/版本 handler ────────────────────────────

// HandleSkillsFilesList 列出技能工作副本文件树（对齐 skill_manager.py handle_skills_files_list）
func (sm *SkillManager) HandleSkillsFilesList(ctx context.Context, params map[string]any) (map[string]any, error) {
	if params == nil {
		params = map[string]any{}
	}
	if versionValue, hasVersion := params["version"]; hasVersion && versionValue != nil {
		return nil, fmt.Errorf("skills.files.list 不接受 version 参数，仅列出 workspace 工作副本")
	}
	name := strings.TrimSpace(toString(params["name"]))
	if name == "" {
		return nil, fmt.Errorf("缺少参数: name")
	}
	safeName, err := safePathName(name, "skill")
	if err != nil {
		logRejectedName("skills.files.list", "skill", name, err)
		return nil, fmt.Errorf("%s", err.Error())
	}
	sm.mu.RLock()
	skillDir := sm.resolveLocalSkillDir(safeName)
	sm.mu.RUnlock()
	if skillDir == "" {
		return nil, NewRPCError(ErrCodeNotFound, fmt.Sprintf("未找到 skill: %s", safeName))
	}
	files, code := ListSkillWorkspaceFiles(skillDir)
	if code != "" {
		message := "列出技能文件失败"
		if code == ErrorFileNotFound {
			message = fmt.Sprintf("Skill 目录不存在: %s", skillDir)
		}
		return nil, &SkillFilesError{Code: code, Message: message}
	}
	return map[string]any{"name": safeName, "files": files}, nil
}

// HandleSkillsFilesGet 预览技能工作副本单个文件（对齐 skill_manager.py handle_skills_files_get）
func (sm *SkillManager) HandleSkillsFilesGet(ctx context.Context, params map[string]any) (map[string]any, error) {
	if params == nil {
		params = map[string]any{}
	}
	if versionValue, hasVersion := params["version"]; hasVersion && versionValue != nil {
		return nil, fmt.Errorf("skills.files.get 不接受 version 参数，仅预览 workspace 工作副本")
	}
	name := strings.TrimSpace(toString(params["name"]))
	relPath := strings.TrimSpace(toString(params["path"]))
	if name == "" {
		return nil, fmt.Errorf("缺少参数: name")
	}
	if relPath == "" {
		return nil, fmt.Errorf("缺少参数: path")
	}
	safeName, err := safePathName(name, "skill")
	if err != nil {
		logRejectedName("skills.files.get", "skill", name, err)
		return nil, fmt.Errorf("%s", err.Error())
	}
	sm.mu.RLock()
	skillDir := sm.resolveLocalSkillDir(safeName)
	sm.mu.RUnlock()
	if skillDir == "" {
		return nil, NewRPCError(ErrCodeNotFound, fmt.Sprintf("未找到 skill: %s", safeName))
	}
	filePath, normalized, code := ResolveSkillRelativeFile(skillDir, relPath)
	if code != "" {
		message := "文件路径非法或不可访问"
		if code == ErrorFileNotFound {
			message = fmt.Sprintf("文件不存在: %s", strings.ReplaceAll(relPath, "\\", "/"))
		}
		return nil, &SkillFilesError{Code: code, Message: message}
	}
	mimeType := GuessMimeType(filePath)
	info, err := os.Stat(filePath)
	if err != nil {
		return nil, &SkillFilesError{Code: ErrorFileNotFound, Message: fmt.Sprintf("无法读取文件: %s", normalized)}
	}
	out := map[string]any{
		"name":      safeName,
		"path":      normalized,
		"type":      "file",
		"mime_type": mimeType,
		"size":      info.Size(),
	}
	if IsTextPreviewable(filePath, mimeType) {
		preview, ok := ReadTextPreview(filePath, DefaultTextPreviewMaxBytes)
		if ok {
			out["encoding"] = "utf-8"
			out["content"] = preview
			return out, nil
		}
	}
	sessionID := strings.TrimSpace(toString(params["session_id"]))
	downloadURL := ""
	if fileDownloadInfoBuilder != nil {
		infoMap := fileDownloadInfoBuilder(filePath, filepath.Base(filePath), sessionID, 600)
		if url, ok := infoMap["download_url"].(string); ok {
			downloadURL = url
		}
	}
	if downloadURL != "" {
		out["download_url"] = downloadURL
	}
	return out, nil
}

// HandleSkillsVersionsList 列出技能本地产品版本（对齐 skill_manager.py handle_skills_versions_list）
func (sm *SkillManager) HandleSkillsVersionsList(ctx context.Context, params map[string]any) (map[string]any, error) {
	if params == nil {
		params = map[string]any{}
	}
	name := strings.TrimSpace(toString(params["name"]))
	if name == "" {
		return nil, fmt.Errorf("缺少参数: name")
	}
	safeName, err := safePathName(name, "skill")
	if err != nil {
		logRejectedName("skills.versions.list", "skill", name, err)
		return nil, fmt.Errorf("%s", err.Error())
	}
	sm.mu.RLock()
	skillDir := sm.resolveLocalSkillDir(safeName)
	sm.mu.RUnlock()
	if skillDir == "" {
		return nil, NewRPCError(ErrCodeNotFound, fmt.Sprintf("未找到 skill: %s", safeName))
	}
	payload, err := BuildVersionsListPayload(safeName, skillDir)
	if err != nil {
		var archiveErr *ArchiveError
		if errors.As(err, &archiveErr) {
			return nil, NewRPCError(archiveErr.Code, archiveErr.Message)
		}
		return nil, err
	}
	return payload, nil
}

// ──────────────────────────── 成员备份/恢复 ────────────────────────────

// locatePackForMember 按成员名查找其所属技能包。
func (sm *SkillManager) locatePackForMember(memberName string, memberDir string) string {
	entries, err := os.ReadDir(sm.skillsDir)
	if err != nil {
		return ""
	}
	memberAbs, _ := filepath.Abs(memberDir)
	for _, child := range entries {
		name := child.Name()
		if !child.IsDir() || strings.HasPrefix(name, "_") {
			continue
		}
		packDir := filepath.Join(sm.skillsDir, name)
		if skillpack.IsContainerSkillpack(packDir) {
			found := skillpack.FindContainerMemberDir(packDir, memberName)
			if found != "" {
				foundAbs, _ := filepath.Abs(found)
				if foundAbs == memberAbs {
					return packDir
				}
			}
			continue
		}
		if !skillpack.IsSkillpack(packDir) {
			continue
		}
		// 标准包成员与包目录同级（skills/<member> 与 skills/<pack>），
		// 通过 referencing_skillpacks 判定归属（修正 Python parent 比较恒不等缺陷）。
		for _, owner := range skillpack.ReferencingSkillpacks(sm.skillsDir, memberName) {
			if owner == name {
				return packDir
			}
		}
	}
	return ""
}

// captureContainerMemberBackup 备份容器成员现有技能内容。
func (sm *SkillManager) captureContainerMemberBackup(memberName string, memberDir string) string {
	packDir := sm.locatePackForMember(memberName, memberDir)
	if packDir == "" {
		return ""
	}
	backupRoot := skillpack.MemberBackupDir(packDir)
	backupDest := filepath.Join(backupRoot, filepath.Base(memberDir))
	if err := os.RemoveAll(backupDest); err != nil {
		logger.Warn(logComponent).Str("member", memberName).Str("pack", filepath.Base(packDir)).Err(err).Msg("[SkillPack] member backup cleanup failed")
		return ""
	}
	if err := os.MkdirAll(backupRoot, 0o755); err != nil {
		logger.Warn(logComponent).Str("member", memberName).Str("pack", filepath.Base(packDir)).Err(err).Msg("[SkillPack] member backup mkdir failed")
		return ""
	}
	if err := copySkillTree(memberDir, backupDest, false); err != nil {
		logger.Warn(logComponent).Str("member", memberName).Str("pack", filepath.Base(packDir)).Err(err).Msg("[SkillPack] member backup failed")
		return ""
	}
	logger.Info(logComponent).Str("member", memberName).Str("pack", filepath.Base(packDir)).Msg("[SkillPack] member backup captured")
	return backupDest
}

// HandleSkillsPackMemberInstall 从包内备份恢复已卸载成员（对应 Python handle_skills_pack_member_install）
func (sm *SkillManager) HandleSkillsPackMemberInstall(ctx context.Context, params map[string]any) (map[string]any, error) {
	packRaw := strings.TrimSpace(toString(params["pack"]))
	memberRaw := strings.TrimSpace(toString(params["name"]))
	if packRaw == "" || memberRaw == "" {
		return map[string]any{"success": false, "detail": "缺少参数: pack/name"}, nil
	}
	packName, err := safePathName(packRaw, "skill")
	if err != nil {
		logRejectedName("skills.pack_member.install", "pack", packRaw, err)
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}
	memberName, validErr := safePathName(memberRaw, "skill")
	if validErr != nil {
		logRejectedName("skills.pack_member.install", "skill", memberRaw, validErr)
		return map[string]any{"success": false, "detail": validErr.Error()}, nil
	}
	packDir, err := safeChildPath(sm.skillsDir, packName, "skill")
	if err != nil {
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}
	isStandard := skillpack.IsSkillpack(packDir)
	isContainer := skillpack.IsContainerSkillpack(packDir)
	if !dirExists(packDir) || (!isStandard && !isContainer) {
		return map[string]any{"success": false, "detail": fmt.Sprintf("未找到技能包: %s", packName)}, nil
	}
	backupSrc := filepath.Join(skillpack.MemberBackupDir(packDir), memberName)
	if !dirExists(backupSrc) {
		return map[string]any{"success": false, "detail": fmt.Sprintf("未找到技能 %s 的本地备份", memberName)}, nil
	}
	var dest string
	if isStandard {
		// 标准包成员位于 skills 根目录（与技能包目录同级），恢复到 skills/<member>。
		dest = filepath.Join(sm.skillsDir, memberName)
	} else {
		membersRoot := skillpack.ContainerMembersRoot(packDir)
		if membersRoot == "" {
			return map[string]any{"success": false, "detail": fmt.Sprintf("未找到技能包成员目录: %s", packName)}, nil
		}
		dest = filepath.Join(membersRoot, memberName)
	}
	if err := os.RemoveAll(dest); err != nil {
		logger.Warn(logComponent).Str("member", memberName).Str("pack", packName).Err(err).Msg("[SkillPack] member restore cleanup failed")
		return map[string]any{"success": false, "detail": fmt.Sprintf("恢复失败: %s", err)}, nil
	}
	if err := copySkillTree(backupSrc, dest, false); err != nil {
		logger.Warn(logComponent).Str("member", memberName).Str("pack", packName).Err(err).Msg("[SkillPack] member restore failed")
		return map[string]any{"success": false, "detail": fmt.Sprintf("恢复失败: %s", err)}, nil
	}
	sm.registerUnmanagedLocalSkills()
	sm.refreshAgentDataIndexes()
	logger.Info(logComponent).Str("member", memberName).Str("pack", packName).Msg("[SkillPack] member restored")
	return map[string]any{"success": true, "name": memberName, "pack": packName}, nil
}

// ──────────────────────────── 导入/安装安全与恢复 ────────────────────────────

// assertSkillPackageSafe 校验技能包内容安全（路径不越界等）。
func (sm *SkillManager) assertSkillPackageSafe(skillDir string, sourceTrusted bool, allowSkillpack bool) (map[string]any, error) {
	if dirExists(filepath.Join(skillDir, ArchiveDirname)) {
		return nil, NewRPCError(ErrCodeReservedPath, "Skill 包不得包含根级 .archive/")
	}
	md := filepath.Join(skillDir, "SKILL.md")
	if !fileExists(md) {
		found := sm.tryFindSkillFile(skillDir)
		if found == "" {
			return nil, NewRPCError(ErrCodeInvalidPackage, "缺少 SKILL.md")
		}
		md = found
	}
	meta := sm.parseSkillMD(md)
	if meta == nil {
		return nil, NewRPCError(ErrCodeInvalidMetadata, "无法解析 SKILL.md")
	}
	kind := strings.ToLower(strings.TrimSpace(toString(meta["kind"])))
	if kind == SkillPackKindName {
		if !allowSkillpack {
			return nil, NewRPCError(ErrCodeOperationUnsupported, "暂不支持导入 SkillPack")
		}
		if _, err := skillpack.LoadSkillpack(skillDir, ""); err != nil {
			return nil, NewRPCError(ErrCodeInvalidMetadata, err.Error())
		}
	}
	name := strings.TrimSpace(toString(meta["name"]))
	description := strings.TrimSpace(toString(meta["description"]))
	if name == "" {
		return nil, NewRPCError(ErrCodeInvalidMetadata, "SKILL.md YAML 须包含非空 name")
	}
	if !sourceTrusted && description == "" {
		return nil, NewRPCError(ErrCodeInvalidMetadata, "SKILL.md YAML 须包含非空 name 与 description")
	}
	return meta, nil
}

// SkillPackKindName 技能包类型的业务字面值（转发技能包常量，供安装流程识别包类型）。
const SkillPackKindName = skillpack.SkillPackKind

// installImportedSkillDir 将导入的技能目录安装到当前技能目录。
func (sm *SkillManager) installImportedSkillDir(src string, force bool, origin string, sourceTrusted bool, conflictCode string, allowSkillpack bool) (map[string]any, error) {
	meta, err := sm.assertSkillPackageSafe(src, sourceTrusted, allowSkillpack)
	if err != nil {
		return nil, err
	}
	rawSkillName := strings.TrimSpace(toString(meta["name"]))
	skillName, nameErr := safePathName(rawSkillName, "skill")
	if nameErr != nil {
		logRejectedName("skills.import_local", "skill", rawSkillName, nameErr)
		return map[string]any{"success": false, "detail": nameErr.Error()}, nil
	}
	dest, err := safeChildPath(sm.skillsDir, skillName, "skill")
	if err != nil {
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}
	existing := dirExists(dest)
	if existing && !force {
		return nil, NewRPCError(conflictCode, fmt.Sprintf("skill %s 已存在", skillName))
	}
	if existing {
		var defaultVersion *string
		if current, errCur := GetCurrentVersion(dest); errCur == nil {
			defaultVersion = current
		}
		staged := dest + ".new_import"
		_ = os.RemoveAll(staged)
		if err := copySkillTree(src, staged, true); err != nil {
			_ = os.RemoveAll(staged)
			return nil, NewRPCError(ErrCodeInvalidPackage, fmt.Sprintf("导入失败: %s", err))
		}
		if dirExists(filepath.Join(dest, ArchiveDirname)) {
			if err := copySkillTree(filepath.Join(dest, ArchiveDirname), filepath.Join(staged, ArchiveDirname), false); err != nil {
				_ = os.RemoveAll(staged)
				return nil, NewRPCError(ErrCodeInvalidPackage, fmt.Sprintf("保留版本库失败: %s", err))
			}
		}
		if err := os.RemoveAll(dest); err != nil {
			_ = os.RemoveAll(staged)
			return nil, NewRPCError(ErrCodeInvalidPackage, fmt.Sprintf("覆盖旧技能失败: %s", err))
		}
		if err := os.Rename(staged, dest); err != nil {
			_ = os.RemoveAll(staged)
			return nil, NewRPCError(ErrCodeInvalidPackage, fmt.Sprintf("覆盖安装失败: %s", err))
		}
		if defaultVersion != nil {
			if contentRoot, errRoot := ResolveVersionContentRoot(dest, *defaultVersion); errRoot == nil {
				sm.copyWorkspaceBusinessToVersion(dest, contentRoot)
				_ = TouchVersionMetadata(dest, *defaultVersion)
			}
		}
	} else {
		if err := copySkillTree(src, dest, true); err != nil {
			return nil, NewRPCError(ErrCodeInvalidPackage, fmt.Sprintf("安装失败: %s", err))
		}
	}

	sm.mu.Lock()
	if origin == "" {
		origin = "local"
	}
	recordSource := "local"
	for _, raw := range anySliceToMapSlice(sm.state["local_skills"]) {
		if toString(raw["name"]) == skillName {
			if srcVal := strings.TrimSpace(toString(raw["source"])); srcVal != "" {
				recordSource = srcVal
			}
			break
		}
	}
	sm.addLocalSkill(map[string]any{
		"name":         skillName,
		"origin":       origin,
		"source":       recordSource,
		"installed_at": nowRFC3339(),
	})
	sm.mu.Unlock()
	sm.refreshAgentDataIndexes()

	versionOut, _ := GetCurrentVersion(dest)
	var versionVal any = nil
	if versionOut != nil {
		versionVal = *versionOut
	}
	return map[string]any{
		"success": true,
		"skill": map[string]any{
			"name":           skillName,
			"description":    strings.TrimSpace(toString(meta["description"])),
			"version":        versionVal,
			"skill_type":     DetectSkillType(dest),
			"source":         sm.resolveDisplaySourceForImport(skillName),
			"workspace_path": dest,
		},
	}, nil
}

// InstallSymphonySkillArtifact 安装经评估通过的 Symphony SkillPack 产物
func (sm *SkillManager) InstallSymphonySkillArtifact(artifactDir string, expectedRoot string, packageID string, integrity string) (map[string]any, error) {
	source, err := filepath.Abs(artifactDir)
	if err != nil {
		return nil, NewRPCError(ErrCodeInvalidPackage, "Symphony Skill 产物路径无效")
	}
	if resolved, errEval := filepath.EvalSymlinks(source); errEval == nil {
		source = resolved
	}
	root, err := filepath.Abs(expectedRoot)
	if err != nil {
		return nil, NewRPCError(ErrCodeInvalidPackage, "Symphony Skill 产物根路径无效")
	}
	if resolvedRoot, errEval := filepath.EvalSymlinks(root); errEval == nil {
		root = resolvedRoot
	}
	rel, relErr := filepath.Rel(root, source)
	if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, NewRPCError(ErrCodeInvalidPackage, "Symphony Skill 产物不在受控目录内")
	}
	if strings.TrimSpace(packageID) == "" || strings.TrimSpace(integrity) == "" || !dirExists(source) {
		return nil, NewRPCError(ErrCodeInvalidPackage, "Symphony Skill 产物凭据无效")
	}
	definition, err := skillpack.LoadSkillpack(source, "")
	if err != nil {
		return nil, NewRPCError(ErrCodeInvalidMetadata, err.Error())
	}
	status := skillpack.ComputeSkillpackStatus(definition, sm.skillsDir, func(name string) bool {
		return GetSkillEnabled(sm.state, name)
	})
	for _, blocked := range status.BlockedMembers {
		reason := toString(blocked["reason"])
		if reason == "missing" || reason == "invalid" {
			return nil, NewRPCError(ErrCodeInvalidPackage, fmt.Sprintf("Symphony SkillPack 成员不可安装: %v", status.BlockedMembers))
		}
	}
	return sm.installImportedSkillDir(source, false, "symphony:"+packageID, false, ErrCodeAlreadyExists, true)
}

// RecoverSymphonySkillInstall 识别已完整复制但回执未写入的 Symphony SkillPack
func (sm *SkillManager) RecoverSymphonySkillInstall(artifactDir string, packageID string, integrity string) (map[string]any, error) {
	source, err := filepath.Abs(artifactDir)
	if err != nil {
		return nil, nil
	}
	if resolved, errEval := filepath.EvalSymlinks(source); errEval == nil {
		source = resolved
	}
	if strings.TrimSpace(packageID) == "" || strings.TrimSpace(integrity) == "" || !dirExists(source) {
		return nil, nil
	}
	meta, err := sm.assertSkillPackageSafe(source, false, true)
	if err != nil {
		return nil, nil
	}
	definition, err := skillpack.LoadSkillpack(source, "")
	if err != nil {
		return nil, nil
	}
	status := skillpack.ComputeSkillpackStatus(definition, sm.skillsDir, func(name string) bool {
		return GetSkillEnabled(sm.state, name)
	})
	for _, blocked := range status.BlockedMembers {
		reason := toString(blocked["reason"])
		if reason == "missing" || reason == "invalid" {
			return nil, nil
		}
	}
	rawName := strings.TrimSpace(toString(meta["name"]))
	skillName, err := safePathName(rawName, "skill")
	if err != nil {
		return nil, nil
	}
	dest, err := safeChildPath(sm.skillsDir, skillName, "skill")
	if err != nil || !dirExists(dest) {
		return nil, nil
	}
	if ComputeContentChecksum(source) != ComputeContentChecksum(dest) {
		return nil, nil
	}
	expectedOrigin := "symphony:" + packageID
	var record map[string]any
	for _, item := range anySliceToMapSlice(sm.state["local_skills"]) {
		if toString(item["name"]) == skillName {
			record = item
			break
		}
	}
	if record == nil {
		sm.mu.Lock()
		sm.addLocalSkill(map[string]any{"name": skillName, "origin": expectedOrigin, "source": "local"})
		sm.mu.Unlock()
	} else {
		origin := toString(record["origin"])
		if origin != expectedOrigin {
			if origin != "" && origin != "local" && origin != "project" {
				return nil, nil
			}
			sourceVal := toString(record["source"])
			if sourceVal == "" {
				sourceVal = "local"
			}
			sm.mu.Lock()
			sm.removeLocalSkill(skillName)
			sm.addLocalSkill(map[string]any{"name": skillName, "origin": expectedOrigin, "source": sourceVal})
			sm.mu.Unlock()
		}
	}
	sm.refreshAgentDataIndexes()
	versionOut, _ := GetCurrentVersion(dest)
	var versionVal any = nil
	if versionOut != nil {
		versionVal = *versionOut
	}
	return map[string]any{
		"success": true,
		"skill": map[string]any{
			"name":           skillName,
			"description":    strings.TrimSpace(toString(meta["description"])),
			"version":        versionVal,
			"skill_type":     DetectSkillType(dest),
			"source":         sm.resolveDisplaySourceForImport(skillName),
			"workspace_path": dest,
		},
		"recovered": true,
	}, nil
}

// resolveDisplaySourceForImport 推导导入技能的展示来源。
func (sm *SkillManager) resolveDisplaySourceForImport(skillName string) string {
	for _, localSkill := range anySliceToMapSlice(sm.state["local_skills"]) {
		if toString(localSkill["name"]) == skillName {
			if src := strings.TrimSpace(toString(localSkill["source"])); src != "" {
				return src
			}
		}
	}
	if resolved := sm.resolveSkillSource(skillName); resolved != "" {
		return resolved
	}
	return "local"
}

// copyWorkspaceBusinessToVersion 将工作区中的业务文件复制到版本目录。
func (sm *SkillManager) copyWorkspaceBusinessToVersion(skillDir string, contentRoot string) {
	parent := filepath.Dir(contentRoot)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return
	}
	tmpDir, err := os.MkdirTemp(parent, "skill-ver-sync-")
	if err != nil {
		return
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	staged := filepath.Join(tmpDir, "content")
	if err := copySkillTree(skillDir, staged, true); err != nil {
		return
	}
	backup := contentRoot + ".bak_rebuild"
	_ = os.RemoveAll(backup)
	if dirExists(contentRoot) {
		_ = os.Rename(contentRoot, backup)
	}
	if err := os.Rename(staged, contentRoot); err != nil {
		if dirExists(backup) {
			_ = os.Rename(backup, contentRoot)
		}
		return
	}
	_ = os.RemoveAll(backup)
}

// copySkillTree 递归复制技能目录树。
func copySkillTree(src string, dst string, excludeArchive bool) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("源不是目录: %s", src)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	return filepath.WalkDir(src, func(current string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if current == src {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, errRel := filepath.Rel(src, current)
		if errRel != nil {
			return errRel
		}
		if excludeArchive && d.IsDir() && d.Name() == ArchiveDirname {
			return filepath.SkipDir
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, errRead := os.ReadFile(current)
		if errRead != nil {
			return errRead
		}
		info, errInfo := d.Info()
		mode := os.FileMode(0o644)
		if errInfo == nil {
			mode = info.Mode().Perm()
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, mode)
	})
}

// writeTeamSkillsHubFirstCopy 团队技能首次复制到共享目录。
func (sm *SkillManager) writeTeamSkillsHubFirstCopy(skillDir string, dest string, assetID string, productVersion string) error {
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	if err := copySkillTree(skillDir, dest, true); err != nil {
		return err
	}
	rawUUID := strings.ReplaceAll(generateUUID(), "-", "")
	if len(rawUUID) > 12 {
		rawUUID = rawUUID[:12]
	}
	storageID := "ver-" + rawUUID
	contentRoot := versionContentDir(dest, storageID)
	if err := copySkillTree(skillDir, contentRoot, true); err != nil {
		return err
	}
	checksum := ComputeContentChecksum(contentRoot)
	return WriteSkillhubFirstInstallIndex(dest, productVersion, assetID, storageID, checksum)
}

// nowRFC3339 返回当前时间的 RFC3339 字符串。
func nowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339)
}

// sortedUniqueStrings 去重并排序字符串切片。
func sortedUniqueStrings(items []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	sort.Strings(out)
	return out
}

// skillpackEnableBlockedDetail 生成技能包被禁用时的说明文本。
func (sm *SkillManager) skillpackEnableBlockedDetail(skillDir string, isStandard bool, expectedName string) string {
	blocked := make([]map[string]any, 0)
	if isStandard {
		_, status, err := sm.skillpackDefinitionStatus(skillDir, expectedName)
		if err != nil {
			return ""
		}
		blocked = append(blocked, status.BlockedMembers...)
	} else {
		meta := sm.buildContainerPackMeta(skillDir, "", false)
		if items, ok := meta["blocked_members"].([]map[string]any); ok {
			blocked = append(blocked, items...)
		}
	}
	if len(blocked) == 0 {
		return ""
	}
	names := make([]string, 0, len(blocked))
	reasons := map[string]bool{}
	for _, item := range blocked {
		if name := strings.TrimSpace(toString(item["name"])); name != "" {
			names = append(names, name)
		}
		if reason := strings.TrimSpace(toString(item["reason"])); reason != "" {
			reasons[reason] = true
		}
	}
	suffix := ""
	if len(names) > 0 {
		suffix = "（" + strings.Join(names, "、") + "）"
	}
	onlyDisabled := true
	for reason := range reasons {
		if reason != "disabled" {
			onlyDisabled = false
		}
	}
	if onlyDisabled {
		return fmt.Sprintf("技能包包含已禁用的技能%s，请先在「包含技能」中启用后再启用技能包", suffix)
	}
	return fmt.Sprintf("技能包包含未安装的技能%s，请先在「包含技能」中安装，或重新下载完整技能包后再启用", suffix)
}

// buildSkillGetPayload 组装技能详情返回负载。
func (sm *SkillManager) buildSkillGetPayload(skillDir string, requestName string, requestedVersion *string) (map[string]any, error) {
	readRoot := skillDir
	responseVersion := any(nil)
	if requestedVersion != nil {
		resolved, err := ResolveVersionContentRoot(skillDir, *requestedVersion)
		if err != nil {
			var archiveErr *ArchiveError
			if errors.As(err, &archiveErr) {
				return nil, NewRPCError(archiveErr.Code, archiveErr.Message)
			}
			return nil, err
		}
		readRoot = resolved
		responseVersion = *requestedVersion
	} else if current, err := GetCurrentVersion(skillDir); err == nil && current != nil {
		responseVersion = *current
	}
	md := sm.tryFindSkillFile(readRoot)
	if md == "" {
		if requestedVersion == nil && skillpack.IsContainerSkillpack(skillDir) {
			meta := sm.buildContainerPackMeta(skillDir, "", true)
			meta["name"] = requestName
			meta["content"] = skillpack.ReadContainerPackBody(skillDir)
			meta["file_path"] = ""
			meta["version"] = nil
			meta["skill_type"] = SkillTypeSkillpack
			return meta, nil
		}
		if requestedVersion != nil {
			return nil, NewRPCError(ErrCodeVersionNotFound, fmt.Sprintf("版本副本缺少 SKILL.md: %s", *requestedVersion))
		}
		return nil, NewRPCError(ErrCodeNotFound, fmt.Sprintf("未找到 skill: %s", requestName))
	}
	meta := sm.parseSkillMD(md)
	if meta == nil {
		if requestedVersion != nil {
			return nil, NewRPCError(ErrCodeVersionInvalid, fmt.Sprintf("版本副本 SKILL.md 无法解析: %s", *requestedVersion))
		}
		return nil, NewRPCError(ErrCodeNotFound, fmt.Sprintf("未找到 skill: %s", requestName))
	}
	name := strings.TrimSpace(toString(meta["name"]))
	if name == "" {
		name = requestName
	}
	meta["name"] = name
	if body, ok := meta["body"]; ok {
		meta["content"] = body
		delete(meta, "body")
	}
	if pathVal, ok := meta["path"]; ok {
		meta["file_path"] = pathVal
		delete(meta, "path")
	}
	source := sm.resolveSkillSource(name)
	meta["source"] = source
	if strings.TrimSpace(toString(meta["display_name"])) == "" {
		meta["display_name"] = name
	}
	isBuiltin := source == "builtin"
	meta["is_builtin"] = isBuiltin
	meta["is_builtin_source"] = isBuiltin
	meta["has_evolutions"] = fileExists(filepath.Join(skillDir, evolutionFilename))
	enabled := GetSkillEnabled(sm.state, name)
	meta["enabled"] = enabled
	meta["config"] = map[string]any{"enabled": enabled}
	meta["version"] = responseVersion
	skillType := DetectSkillType(readRoot)
	meta["skill_type"] = skillType
	if skillType == SkillTypeSkillpack {
		if err := sm.applySkillpackProjection(meta, readRoot, true, name); err != nil {
			return nil, NewRPCError(ErrCodeInvalidMetadata, err.Error())
		}
	}
	return meta, nil
}

// removeSkillConfig 从配置中移除指定技能条目。
func (sm *SkillManager) removeSkillConfig(skillName string) {
	if skillName == "" {
		return
	}
	changed := false
	if cfg, ok := sm.state["skill_configs"].(map[string]any); ok {
		if _, exists := cfg[skillName]; exists {
			delete(cfg, skillName)
			changed = true
		}
	}
	if cfg, ok := sm.state["skill_configs"].(map[string]map[string]bool); ok {
		if _, exists := cfg[skillName]; exists {
			delete(cfg, skillName)
			changed = true
		}
	}
	if changed {
		sm.saveState()
	}
}
