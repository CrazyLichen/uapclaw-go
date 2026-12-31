package skill

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// ArchiveDirname 根级版本库目录名
	ArchiveDirname = archiveDirname
	// ArchiveVersionsDirname 版本目录名
	ArchiveVersionsDirname = "versions"
	// ArchiveIndexFilename 版本索引文件名
	ArchiveIndexFilename = "index.json"
	// ArchiveContentDirname 版本内容副本目录名
	ArchiveContentDirname = "content"
	// ArchiveSchemaVersion 版本索引 schema 版本
	ArchiveSchemaVersion = 2
	// ChecksumAlgoVersion checksum 算法版本
	ChecksumAlgoVersion = 2
	// SkillVersionNotFound 版本不存在错误码
	SkillVersionNotFound = "SKILL_VERSION_NOT_FOUND"
	// SkillVersionContentInvalid 版本内容/索引损坏错误码
	SkillVersionContentInvalid = "SKILL_VERSION_CONTENT_INVALID"
)

var (
	// checksumExcludedDirNames 内容身份排除目录
	checksumExcludedDirNames = map[string]bool{archiveDirname: true, "__pycache__": true}
	// checksumExcludedFileSuffixes 内容身份排除后缀
	checksumExcludedFileSuffixes = map[string]bool{".pyc": true}
)

// ──────────────────────────── 结构体 ────────────────────────────

// ArchiveError 版本库读写错误
type ArchiveError struct {
	// Code 错误码
	Code string
	// Message 错误信息
	Message string
}

// Error 实现 error 接口
func (e *ArchiveError) Error() string { return e.Message }

// ErrorCode 返回错误码
func (e *ArchiveError) ErrorCode() string { return e.Code }

// ──────────────────────────── 导出函数 ────────────────────────────

// EmptyVersionsIndex 标准空版本索引
func EmptyVersionsIndex() map[string]any {
	return map[string]any{
		"schema_version":         ArchiveSchemaVersion,
		"current_version":        nil,
		"installed_asset_id":     nil,
		"versions":               []any{},
		"remote_asset_id":        nil,
		"last_published_version": nil,
		"updated_at":             "",
	}
}

// ReadVersionsIndex 读取版本索引；不存在返回 nil；损坏抛 ArchiveError
func ReadVersionsIndex(skillDir string) (map[string]any, error) {
	path := versionsIndexPath(skillDir)
	if !fileExists(path) {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, &ArchiveError{Code: SkillVersionContentInvalid, Message: "版本索引损坏或无法解析"}
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, &ArchiveError{Code: SkillVersionContentInvalid, Message: "版本索引损坏或无法解析"}
	}
	index, ok := raw.(map[string]any)
	if !ok {
		return nil, &ArchiveError{Code: SkillVersionContentInvalid, Message: "版本索引根节点必须是对象"}
	}
	if err := validateIndexShape(index); err != nil {
		return nil, err
	}
	return index, nil
}

// GetCurrentVersion 读取 current_version；无索引/空值返回 nil 指针
func GetCurrentVersion(skillDir string) (*string, error) {
	if skillDir == "" || !dirExists(skillDir) {
		return nil, nil
	}
	index, err := ReadVersionsIndex(skillDir)
	if err != nil {
		return nil, err
	}
	if index == nil {
		return nil, nil
	}
	if current, ok := index["current_version"].(string); ok && strings.TrimSpace(current) != "" {
		trimmed := strings.TrimSpace(current)
		return &trimmed, nil
	}
	return nil, nil
}

// FindVersionEntry 在索引 versions[] 查找版本条目
func FindVersionEntry(index map[string]any, version string) map[string]any {
	target := strings.TrimSpace(version)
	if target == "" || index == nil {
		return nil
	}
	entries, _ := index["versions"].([]any)
	for _, raw := range entries {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if strings.TrimSpace(stringField(entry, "version")) == target {
			return entry
		}
	}
	return nil
}

// ResolveVersionContentRoot 解析指定产品版本的完整副本根目录
func ResolveVersionContentRoot(skillDir string, version string) (string, error) {
	index, err := ReadVersionsIndex(skillDir)
	if err != nil {
		return "", err
	}
	if index == nil {
		return "", &ArchiveError{Code: SkillVersionNotFound, Message: fmt.Sprintf("未找到本地版本: %s", version)}
	}
	entry := FindVersionEntry(index, version)
	if entry == nil {
		return "", &ArchiveError{Code: SkillVersionNotFound, Message: fmt.Sprintf("未找到本地版本: %s", version)}
	}
	storageID := strings.TrimSpace(stringField(entry, "storage_id"))
	contentRoot := versionContentDir(skillDir, storageID)
	if !dirExists(contentRoot) {
		return "", &ArchiveError{Code: SkillVersionNotFound, Message: fmt.Sprintf("版本副本缺失: %s", version)}
	}
	base, errBase := filepath.Abs(filepath.Join(skillDir, ArchiveDirname, ArchiveVersionsDirname, ArchiveContentDirname))
	rootAbs, errRoot := filepath.Abs(contentRoot)
	if errBase != nil || errRoot != nil {
		return "", &ArchiveError{Code: SkillVersionNotFound, Message: fmt.Sprintf("版本副本路径非法: %s", version)}
	}
	if !pathWithinBase(base, rootAbs) {
		return "", &ArchiveError{Code: SkillVersionNotFound, Message: fmt.Sprintf("版本副本路径非法: %s", version)}
	}
	return contentRoot, nil
}

// BuildVersionsListPayload 构造 skills.versions.list 业务载荷
func BuildVersionsListPayload(skillName string, skillDir string) (map[string]any, error) {
	index, err := ReadVersionsIndex(skillDir)
	if err != nil {
		return nil, err
	}
	if index == nil {
		return map[string]any{
			"success":         true,
			"name":            skillName,
			"default_version": nil,
			"versions":        []map[string]any{},
		}, nil
	}
	var defaultVersion *string
	if current, ok := index["current_version"].(string); ok && strings.TrimSpace(current) != "" {
		trimmed := strings.TrimSpace(current)
		defaultVersion = &trimmed
	}
	entriesRaw, _ := index["versions"].([]any)
	entries := make([]map[string]any, 0, len(entriesRaw))
	for _, raw := range entriesRaw {
		if entry, ok := raw.(map[string]any); ok {
			entries = append(entries, entry)
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return stringField(entries[i], "created_at") > stringField(entries[j], "created_at")
	})
	versionsOut := make([]map[string]any, 0, len(entries))
	defaultSeen := false
	for _, entry := range entries {
		ver := strings.TrimSpace(stringField(entry, "version"))
		if ver == "" {
			continue
		}
		storageID := strings.TrimSpace(stringField(entry, "storage_id"))
		contentRoot := ""
		if storageID != "" {
			contentRoot = versionContentDir(skillDir, storageID)
		}
		available := false
		if contentRoot != "" && dirExists(contentRoot) {
			if fileExists(filepath.Join(contentRoot, "SKILL.md")) {
				available = true
			} else if matches, _ := filepath.Glob(filepath.Join(contentRoot, "*.md")); len(matches) > 0 {
				available = true
			}
		}
		isDefault := defaultVersion != nil && ver == *defaultVersion
		if isDefault {
			defaultSeen = true
		}
		source := strings.TrimSpace(stringField(entry, "source"))
		if source == "" {
			source = "skillhub"
		}
		versionsOut = append(versionsOut, map[string]any{
			"version":    ver,
			"is_default": isDefault,
			"source":     source,
			"available":  available,
			"created_at": stringField(entry, "created_at"),
			"updated_at": stringField(entry, "updated_at"),
		})
	}
	var defaultOut any = nil
	if len(versionsOut) == 0 {
		defaultVersion = nil
	} else if defaultVersion != nil && !defaultSeen {
		return nil, &ArchiveError{Code: SkillVersionContentInvalid, Message: fmt.Sprintf("默认版本 %s 不在 versions[] 中", *defaultVersion)}
	} else if defaultVersion != nil {
		for _, v := range versionsOut {
			v["is_default"] = v["version"] == *defaultVersion
		}
	}
	if defaultVersion != nil && len(versionsOut) > 0 {
		defaultOut = *defaultVersion
	}
	return map[string]any{
		"success":         true,
		"name":            skillName,
		"default_version": defaultOut,
		"versions":        versionsOut,
	}, nil
}

// ComputeContentChecksum 计算版本内容副本 sha256（排除 .archive/__pycache__/*.pyc/符号链接）
func ComputeContentChecksum(contentRoot string) string {
	h := sha256.New()
	if !dirExists(contentRoot) {
		return hex.EncodeToString(h.Sum(nil))
	}
	rootAbs, err := filepath.Abs(contentRoot)
	if err != nil {
		rootAbs = contentRoot
	}
	var rels []string
	_ = filepath.WalkDir(rootAbs, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if path != rootAbs && checksumExcludedDirNames[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if checksumExcludedFileSuffixes[strings.ToLower(filepath.Ext(d.Name()))] {
			return nil
		}
		rel, errRel := filepath.Rel(rootAbs, path)
		if errRel != nil || strings.HasPrefix(rel, "..") {
			return nil
		}
		rels = append(rels, filepath.ToSlash(rel))
		return nil
	})
	sort.Strings(rels)
	for _, rel := range rels {
		data, errRead := os.ReadFile(filepath.Join(rootAbs, filepath.FromSlash(rel)))
		if errRead != nil {
			continue
		}
		h.Write([]byte(rel))
		h.Write([]byte{0})
		h.Write(data)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// WriteVersionsIndex 校验并原子写回版本索引
func WriteVersionsIndex(skillDir string, index map[string]any) error {
	if err := validateIndexShape(index); err != nil {
		return err
	}
	data := make(map[string]any, len(index))
	for key, value := range index {
		data[key] = value
	}
	if schema, ok := data["schema_version"].(int); !ok || schema == 0 {
		data["schema_version"] = ArchiveSchemaVersion
	}
	data["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	encoded, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return &ArchiveError{Code: SkillVersionContentInvalid, Message: "版本索引序列化失败"}
	}
	encoded = append(encoded, '\n')
	path := versionsIndexPath(skillDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return &ArchiveError{Code: SkillVersionContentInvalid, Message: "版本索引目录创建失败"}
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".index.json.*")
	if err != nil {
		return &ArchiveError{Code: SkillVersionContentInvalid, Message: "版本索引临时文件创建失败"}
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return &ArchiveError{Code: SkillVersionContentInvalid, Message: "版本索引写入失败"}
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return &ArchiveError{Code: SkillVersionContentInvalid, Message: "版本索引同步失败"}
	}
	if err := tmp.Close(); err != nil {
		return &ArchiveError{Code: SkillVersionContentInvalid, Message: "版本索引关闭失败"}
	}
	if err := os.Rename(tmpName, path); err != nil {
		return &ArchiveError{Code: SkillVersionContentInvalid, Message: "版本索引替换失败"}
	}
	cleanup = false
	return nil
}

// WriteSkillhubFirstInstallIndex SkillHub 首次安装写入唯一产品版本与资产身份
func WriteSkillhubFirstInstallIndex(skillDir string, version string, assetID string, storageID string, checksumSHA256 string) error {
	ver := strings.TrimSpace(version)
	aid := strings.TrimSpace(assetID)
	sid := strings.TrimSpace(storageID)
	if ver == "" || aid == "" || sid == "" {
		return &ArchiveError{Code: SkillVersionContentInvalid, Message: "首次安装索引缺少 version/asset_id/storage_id"}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	index := map[string]any{
		"schema_version":     ArchiveSchemaVersion,
		"current_version":    ver,
		"installed_asset_id": aid,
		"versions": []any{map[string]any{
			"version":         ver,
			"storage_id":      sid,
			"source":          "skillhub",
			"checksum_sha256": checksumSHA256,
			"created_at":      now,
			"updated_at":      now,
		}},
		"remote_asset_id":        nil,
		"last_published_version": nil,
		"updated_at":             now,
	}
	return WriteVersionsIndex(skillDir, index)
}

// TouchVersionMetadata 重算指定版本副本 checksum 并更新 updated_at
func TouchVersionMetadata(skillDir string, version string) error {
	index, err := ReadVersionsIndex(skillDir)
	if err != nil {
		return err
	}
	if index == nil {
		return &ArchiveError{Code: SkillVersionNotFound, Message: fmt.Sprintf("未找到本地版本: %s", version)}
	}
	entry := FindVersionEntry(index, version)
	if entry == nil {
		return &ArchiveError{Code: SkillVersionNotFound, Message: fmt.Sprintf("未找到本地版本: %s", version)}
	}
	storageID := strings.TrimSpace(stringField(entry, "storage_id"))
	contentRoot := versionContentDir(skillDir, storageID)
	if !dirExists(contentRoot) {
		return &ArchiveError{Code: SkillVersionNotFound, Message: fmt.Sprintf("版本副本缺失: %s", version)}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	entry["checksum_sha256"] = ComputeContentChecksum(contentRoot)
	entry["updated_at"] = now
	return WriteVersionsIndex(skillDir, index)
}

// UpdatePublishRemoteMetadata 发布成功后只更新远端发布字段
func UpdatePublishRemoteMetadata(skillDir string, remoteAssetID string, lastPublishedVersion string) error {
	index, err := ReadVersionsIndex(skillDir)
	if err != nil {
		return err
	}
	if index == nil {
		index = EmptyVersionsIndex()
	} else {
		copied := make(map[string]any, len(index))
		for k, v := range index {
			copied[k] = v
		}
		if entries, ok := copied["versions"].([]any); ok {
			newEntries := make([]any, 0, len(entries))
			for _, raw := range entries {
				if entry, ok := raw.(map[string]any); ok {
					ec := make(map[string]any, len(entry))
					for ek, ev := range entry {
						ec[ek] = ev
					}
					newEntries = append(newEntries, ec)
				} else {
					newEntries = append(newEntries, raw)
				}
			}
			copied["versions"] = newEntries
		}
		index = copied
	}
	if strings.TrimSpace(remoteAssetID) == "" {
		index["remote_asset_id"] = nil
	} else {
		index["remote_asset_id"] = strings.TrimSpace(remoteAssetID)
	}
	if strings.TrimSpace(lastPublishedVersion) == "" {
		index["last_published_version"] = nil
	} else {
		index["last_published_version"] = strings.TrimSpace(lastPublishedVersion)
	}
	return WriteVersionsIndex(skillDir, index)
}

// GetInstalledAssetID 读取 installed_asset_id
func GetInstalledAssetID(skillDir string) string {
	if skillDir == "" || !dirExists(skillDir) {
		return ""
	}
	index, err := ReadVersionsIndex(skillDir)
	if err != nil || index == nil {
		return ""
	}
	if installed, ok := index["installed_asset_id"].(string); ok && strings.TrimSpace(installed) != "" {
		return strings.TrimSpace(installed)
	}
	return ""
}

// GetLastPublishedVersion 读取 last_published_version
func GetLastPublishedVersion(skillDir string) string {
	if skillDir == "" || !dirExists(skillDir) {
		return ""
	}
	index, err := ReadVersionsIndex(skillDir)
	if err != nil || index == nil {
		return ""
	}
	if last, ok := index["last_published_version"].(string); ok && strings.TrimSpace(last) != "" {
		return strings.TrimSpace(last)
	}
	return ""
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// versionsIndexPath 返回技能版本索引文件路径。
func versionsIndexPath(skillDir string) string {
	return filepath.Join(skillDir, ArchiveDirname, ArchiveVersionsDirname, ArchiveIndexFilename)
}

// versionContentDir 返回指定存储 ID 对应的版本内容目录。
func versionContentDir(skillDir string, storageID string) string {
	return filepath.Join(skillDir, ArchiveDirname, ArchiveVersionsDirname, ArchiveContentDirname, storageID)
}

// validateIndexShape 校验版本索引文件的字段结构与类型是否符合约定。
func validateIndexShape(data map[string]any) error {
	if data == nil {
		return &ArchiveError{Code: SkillVersionContentInvalid, Message: "版本索引根节点必须是对象"}
	}
	versionsRaw, exists := data["versions"]
	if !exists {
		return &ArchiveError{Code: SkillVersionContentInvalid, Message: "版本索引缺少 versions 数组"}
	}
	versions, ok := versionsRaw.([]any)
	if !ok {
		return &ArchiveError{Code: SkillVersionContentInvalid, Message: "版本索引缺少 versions 数组"}
	}
	currentRaw, hasCurrent := data["current_version"]
	if hasCurrent && currentRaw != nil {
		if _, ok := currentRaw.(string); !ok {
			return &ArchiveError{Code: SkillVersionContentInvalid, Message: "版本索引 current_version 类型无效"}
		}
	}
	installedRaw, hasInstalled := data["installed_asset_id"]
	if hasInstalled && installedRaw != nil {
		if _, ok := installedRaw.(string); !ok {
			return &ArchiveError{Code: SkillVersionContentInvalid, Message: "版本索引 installed_asset_id 类型无效"}
		}
	}
	currentStr := ""
	if currentRaw != nil {
		if value, ok := currentRaw.(string); ok {
			currentStr = strings.TrimSpace(value)
		}
	}
	installedStr := ""
	if installedRaw != nil {
		if value, ok := installedRaw.(string); ok {
			installedStr = strings.TrimSpace(value)
		}
	}
	currentEmpty := currentStr == ""
	installedEmpty := installedStr == ""
	if currentEmpty != installedEmpty {
		return &ArchiveError{Code: SkillVersionContentInvalid, Message: "版本索引 current_version 与 installed_asset_id 必须同时为空或同时有值"}
	}
	for idx, raw := range versions {
		entry, ok := raw.(map[string]any)
		if !ok {
			return &ArchiveError{Code: SkillVersionContentInvalid, Message: fmt.Sprintf("versions[%d] 必须是对象", idx)}
		}
		for _, key := range []string{"version", "storage_id", "source", "created_at", "updated_at"} {
			if strings.TrimSpace(valueToText(entry[key])) == "" {
				return &ArchiveError{Code: SkillVersionContentInvalid, Message: fmt.Sprintf("versions[%d] 缺少字段: %s", idx, key)}
			}
		}
	}
	return nil
}

// stringField 读取映射中的字符串字段，缺失或类型不符时返回空串。
func stringField(data map[string]any, key string) string {
	if data == nil {
		return ""
	}
	value, ok := data[key].(string)
	if !ok {
		return ""
	}
	return value
}

// valueToText 把任意值转为文本（nil 返回空串）。
func valueToText(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprintf("%v", value)
}

// pathWithinBase 判断目标路径是否位于基准目录之内（允许等于基准目录）。
func pathWithinBase(base string, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}
