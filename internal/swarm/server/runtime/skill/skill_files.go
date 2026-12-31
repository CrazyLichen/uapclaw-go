package skill

import (
	"bytes"
	"mime"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// ErrorUnsafePath 不安全路径错误码
	ErrorUnsafePath = "SKILL_UNSAFE_PATH"
	// ErrorFileNotFound 文件/技能不存在错误码
	ErrorFileNotFound = "SKILL_NOT_FOUND"
	// ErrorFileTooLarge 文件过大错误码
	ErrorFileTooLarge = "SKILL_FILE_TOO_LARGE"
	// DefaultTextPreviewMaxBytes 文本预览上限（512 KiB）
	DefaultTextPreviewMaxBytes = 512 * 1024
)

var (
	// textPreviewMimeExact 可按文本预览的精确 MIME
	textPreviewMimeExact = map[string]bool{
		"application/json": true, "application/xml": true, "application/javascript": true,
		"application/x-javascript": true, "application/yaml": true, "application/x-yaml": true,
		"application/toml": true, "application/sql": true,
	}
	// textPreviewSuffixes 可按文本预览的后缀
	textPreviewSuffixes = map[string]bool{
		".md": true, ".markdown": true, ".txt": true, ".json": true, ".yaml": true, ".yml": true,
		".toml": true, ".xml": true, ".html": true, ".htm": true, ".css": true, ".js": true,
		".ts": true, ".tsx": true, ".jsx": true, ".py": true, ".sh": true, ".bat": true,
		".ps1": true, ".csv": true, ".tsv": true, ".ini": true, ".cfg": true, ".conf": true,
		".env": true, ".log": true, ".svg": true,
	}
)

// ──────────────────────────── 结构体 ────────────────────────────

// SkillFilesError 文件预览业务错误
type SkillFilesError struct {
	// Code 错误码
	Code string
	// Message 错误信息
	Message string
}

// Error 实现 error 接口
func (e *SkillFilesError) Error() string { return e.Message }

// ErrorCode 返回错误码
func (e *SkillFilesError) ErrorCode() string { return e.Code }

// ──────────────────────────── 导出函数 ────────────────────────────

// GuessMimeType 推断文件 MIME 类型
func GuessMimeType(filePath string) string {
	ext := strings.ToLower(filepath.Ext(filePath))
	if guessed := mime.TypeByExtension(ext); guessed != "" {
		if idx := strings.Index(guessed, ";"); idx >= 0 {
			guessed = guessed[:idx]
		}
		return strings.TrimSpace(guessed)
	}
	if ext == ".md" || ext == ".markdown" {
		return "text/markdown"
	}
	return "application/octet-stream"
}

// ListSkillWorkspaceFiles 列出 workspace 工作副本文件树（隐藏根级 .archive/，跳过 symlink）
func ListSkillWorkspaceFiles(skillRoot string) ([]map[string]any, string) {
	if !dirExists(skillRoot) {
		return nil, ErrorFileNotFound
	}
	rootAbs, err := filepath.Abs(skillRoot)
	if err != nil {
		return nil, ErrorFileNotFound
	}
	if resolved, errEval := filepath.EvalSymlinks(rootAbs); errEval == nil {
		rootAbs = resolved
	}
	archiveAbs := filepath.Join(rootAbs, ArchiveDirname)
	type fileEntry struct {
		rel  string
		path string
	}
	var collected []fileEntry
	_ = filepath.WalkDir(rootAbs, func(current string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if current == rootAbs {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, errRel := filepath.Rel(rootAbs, current)
		if errRel != nil || strings.HasPrefix(rel, "..") {
			return nil
		}
		relPosix := filepath.ToSlash(rel)
		if relPosix == ArchiveDirname || strings.HasPrefix(relPosix, ArchiveDirname+"/") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		// 解析后再次确认未越界/未落入 .archive
		if resolved, errResolve := filepath.EvalSymlinks(current); errResolve == nil {
			if !pathWithinBase(rootAbs, resolved) || resolved == archiveAbs ||
				strings.HasPrefix(resolved, archiveAbs+string(filepath.Separator)) {
				return nil
			}
		}
		if d.IsDir() {
			collected = append(collected, fileEntry{rel: relPosix, path: current})
			return nil
		}
		if d.Type().IsRegular() {
			collected = append(collected, fileEntry{rel: relPosix, path: current})
		}
		return nil
	})
	sort.Slice(collected, func(i, j int) bool {
		return strings.ToLower(collected[i].rel) < strings.ToLower(collected[j].rel)
	})
	entries := make([]map[string]any, 0, len(collected))
	for _, item := range collected {
		info, errStat := os.Lstat(item.path)
		if errStat != nil {
			continue
		}
		if info.IsDir() {
			entries = append(entries, map[string]any{
				"path": item.rel, "type": "directory", "size": nil, "mime_type": nil,
			})
			continue
		}
		size := info.Size()
		entries = append(entries, map[string]any{
			"path": item.rel, "type": "file", "size": size, "mime_type": GuessMimeType(item.path),
		})
	}
	return entries, ""
}

// ResolveSkillRelativeFile 将相对路径安全解析为 workspace 内普通文件
func ResolveSkillRelativeFile(skillRoot string, relativePath string) (string, string, string) {
	raw := strings.TrimSpace(relativePath)
	if raw == "" {
		return "", "", ErrorUnsafePath
	}
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\") {
		return "", "", ErrorUnsafePath
	}
	if len(raw) >= 2 && raw[1] == ':' {
		return "", "", ErrorUnsafePath
	}
	normalized := strings.ReplaceAll(raw, "\\", "/")
	for _, segment := range strings.Split(normalized, "/") {
		if segment == ".." {
			return "", "", ErrorUnsafePath
		}
	}
	cleaned := path.Clean(normalized)
	if cleaned == "." || strings.HasPrefix(cleaned, "../") || cleaned == ".." || strings.HasPrefix(cleaned, "/") {
		return "", "", ErrorUnsafePath
	}
	parts := strings.Split(cleaned, "/")
	for _, part := range parts {
		if part == ".." || part == "" || part == "." {
			return "", "", ErrorUnsafePath
		}
	}
	if parts[0] == ArchiveDirname {
		return "", "", ErrorUnsafePath
	}
	rootAbs, err := filepath.Abs(skillRoot)
	if err != nil {
		return "", "", ErrorUnsafePath
	}
	if resolved, errEval := filepath.EvalSymlinks(rootAbs); errEval == nil {
		rootAbs = resolved
	}
	archiveAbs := filepath.Join(rootAbs, ArchiveDirname)
	candidate := filepath.Join(rootAbs, filepath.FromSlash(cleaned))
	// 路径链上任一组件（含最终文件）为符号链接均拒绝
	probe := candidate
	for {
		lstat, errL := os.Lstat(probe)
		if errL == nil && lstat.Mode()&os.ModeSymlink != 0 {
			return "", "", ErrorUnsafePath
		}
		if probe == rootAbs {
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		probe = parent
	}
	info, errStat := os.Lstat(candidate)
	if errStat != nil {
		if os.IsNotExist(errStat) {
			return "", "", ErrorFileNotFound
		}
		return "", "", ErrorUnsafePath
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return "", "", ErrorUnsafePath
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", "", ErrorUnsafePath
	}
	resolvedCandidate, errEval := filepath.EvalSymlinks(candidate)
	if errEval != nil {
		return "", "", ErrorUnsafePath
	}
	if !pathWithinBase(rootAbs, resolvedCandidate) {
		return "", "", ErrorUnsafePath
	}
	if resolvedCandidate == archiveAbs || strings.HasPrefix(resolvedCandidate, archiveAbs+string(filepath.Separator)) {
		return "", "", ErrorUnsafePath
	}
	if hardLinkCount(resolvedCandidate) > 1 {
		return "", "", ErrorUnsafePath
	}
	relPosix, errRel := filepath.Rel(rootAbs, candidate)
	if errRel != nil {
		return "", "", ErrorUnsafePath
	}
	return candidate, filepath.ToSlash(relPosix), ""
}

// IsTextPreviewable 判断文件是否可按文本预览
func IsTextPreviewable(filePath string, mimeType string) bool {
	if strings.HasPrefix(mimeType, "text/") || textPreviewMimeExact[mimeType] {
		return true
	}
	return textPreviewSuffixes[strings.ToLower(filepath.Ext(filePath))]
}

// ReadTextPreview 读取文本预览；超限/含 NUL/非 UTF-8 返回 false
func ReadTextPreview(filePath string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		maxBytes = DefaultTextPreviewMaxBytes
	}
	info, err := os.Stat(filePath)
	if err != nil {
		return "", false
	}
	if info.Size() > int64(maxBytes) {
		return "", false
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return "", false
	}
	probeLen := len(data)
	if probeLen > 8192 {
		probeLen = 8192
	}
	if bytes.IndexByte(data[:probeLen], 0) >= 0 {
		return "", false
	}
	if utf8.Valid(data) {
		return string(data), true
	}
	if len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF {
		rest := data[3:]
		if utf8.Valid(rest) {
			return string(rest), true
		}
	}
	return "", false
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// hardLinkCount 读取文件硬链接数，读取失败时返回 0。
func hardLinkCount(filePath string) uint64 {
	info, err := os.Lstat(filePath)
	if err != nil {
		return 0
	}
	sys := info.Sys()
	if sys == nil {
		return 0
	}
	value := reflect.ValueOf(sys)
	if value.Kind() == reflect.Pointer {
		if value.IsNil() {
			return 0
		}
		value = value.Elem()
	}
	field := value.FieldByName("Nlink")
	if !field.IsValid() {
		return 0
	}
	switch field.Kind() {
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return field.Uint()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if field.Int() > 0 {
			return uint64(field.Int())
		}
	}
	return 0
}
