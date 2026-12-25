package reward

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// ──────────────────────────── 常量 ────────────────────────────

// InputsDir 批处理参考文本目录（workspace.py:12）。
const InputsDir = "_inputs"

// ──────────────────────────── 全局变量 ────────────────────────────

// linkRe 页面内资源引用（workspace.py:92 LINK）。
var linkRe = regexp.MustCompile(`(?i)(?:src|href|poster|data-src)\s*=\s*["']([^"'#?]+)|url\(\s*["']?([^"')#?]+)`)

// cssImportRe 样式表 @import（workspace.py:93 CSS_IMPORT）。
var cssImportRe = regexp.MustCompile(`(?i)@import\s*["']([^"'#?]+)`)

// externalRefRe data:/http:/绝对路径等外部引用（workspace.py:120）。
var externalRefRe = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.\-]*:|^/|^//`)

// unsafeChars 安全名中的非法字符（workspace.py:67）。
var unsafeChars = regexp.MustCompile(`[<>:"|?*]`)

// pathSplitRe 相对路径切分（workspace.py:66 `[\\/]+`）。
var pathSplitRe = regexp.MustCompile(`[\\/]+`)

// ──────────────────────────── 导出函数 ────────────────────────────

// CopyWorkFolder 顶层即作品页面的目录：只拷顶层文件与页面链接的资产，不拷
// 同项目下的兄弟版本目录（workspace.py:15-27 copy_work_folder）。
func CopyWorkFolder(source, root string) error {
	entries, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	for _, item := range entries {
		if item.Type().IsRegular() {
			if err := copyFile(filepath.Join(source, item.Name()), filepath.Join(root, item.Name())); err != nil {
				return err
			}
		}
	}
	pages, err := filepath.Glob(filepath.Join(source, "*.htm*"))
	if err != nil {
		return err
	}
	sort.Strings(pages)
	for _, page := range pages {
		found, err := LinkedFiles(page)
		if err != nil {
			return err
		}
		for _, name := range sortedKeys(found) {
			target := filepath.Join(root, name)
			if _, err := os.Stat(target); err == nil {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := copyFile(found[name], target); err != nil {
				return err
			}
		}
	}
	return nil
}

// MakeWorkspace 作品的临时沙盒副本：products（文件或目录）置顶层；texts/
// reference_texts（{name: text}）写成文件，后者放 _inputs/ 下（workspace.py:30-61
// make_workspace）。返回沙盒根目录，调用方负责删除。
func MakeWorkspace(products []string, texts, referenceTexts map[string]string) (string, error) {
	for _, source := range products {
		info, err := os.Stat(source)
		if err != nil || (!info.Mode().IsRegular() && !info.IsDir()) {
			return "", fmt.Errorf("artifact does not exist or is not a file/directory: %s", source)
		}
	}
	root, err := os.MkdirTemp("", "reward_")
	if err != nil {
		return "", err
	}
	for _, source := range products {
		info, err := os.Stat(source)
		if err != nil {
			return "", err
		}
		if info.IsDir() {
			pages, _ := filepath.Glob(filepath.Join(source, "*.htm*"))
			if len(pages) > 0 {
				if err := CopyWorkFolder(source, root); err != nil {
					return "", err
				}
			} else if err := copyTree(source, root); err != nil {
				return "", err
			}
		} else {
			if err := copyFile(source, filepath.Join(root, filepath.Base(source))); err != nil {
				return "", err
			}
			// 页面自身的图片、样式与脚本（workspace.py:47-51）
			found, err := LinkedFiles(source)
			if err != nil {
				return "", err
			}
			for _, name := range sortedKeys(found) {
				target := filepath.Join(root, name)
				if _, err := os.Stat(target); err == nil {
					continue
				}
				if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
					return "", err
				}
				if err := copyFile(found[name], target); err != nil {
					return "", err
				}
			}
		}
	}
	for _, name := range sortedKeys(texts) {
		target := filepath.Join(root, SafeName(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(target, []byte(texts[name]), 0o644); err != nil {
			return "", err
		}
	}
	inputs := filepath.Join(root, InputsDir)
	for _, name := range sortedKeys(referenceTexts) {
		target := filepath.Join(inputs, SafeName(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(target, []byte(referenceTexts[name]), 0o644); err != nil {
			return "", err
		}
	}
	return root, nil
}

// SafeName 保持在工作区内部的相对路径（workspace.py:64-67 safe_name）。
func SafeName(name string) string {
	parts := pathSplitRe.Split(name, -1)
	kept := []string{}
	for _, part := range parts {
		if part != "" && part != "." && part != ".." {
			kept = append(kept, unsafeChars.ReplaceAllString(part, "_"))
		}
	}
	if len(kept) == 0 {
		return "unnamed"
	}
	return filepath.Join(kept...)
}

// Inside 解析沙盒内的相对路径，越界报错（workspace.py:70-74 inside）。
func Inside(root, relative string) (string, error) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	target, err := filepath.Abs(filepath.Join(root, relative))
	if err != nil {
		return "", err
	}
	if target != rootAbs && !strings.HasPrefix(target, rootAbs+string(os.PathSeparator)) {
		return "", fmt.Errorf("path leaves the workspace: %s", relative)
	}
	return target, nil
}

// WorkspaceFiles 工作区的（交付物 {name: text}, 输入 {name: text}）
// （workspace.py:77-90 workspace_files）。
func WorkspaceFiles(root string) (map[string]string, map[string]string) {
	deliverable, inputs := map[string]string{}, map[string]string{}
	var pathsList []string
	_ = filepath.Walk(root, func(path string, fi fs.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			pathsList = append(pathsList, path)
		}
		return nil
	})
	sort.Strings(pathsList)
	for _, path := range pathsList {
		base := filepath.Base(path)
		if strings.HasPrefix(base, ".check_") {
			continue
		}
		rel, _ := filepath.Rel(root, path)
		body := fileText(path)
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if parts[0] == InputsDir {
			inputs[filepath.Join(parts[1:]...)] = body
		} else {
			deliverable[filepath.FromSlash(rel)] = body
		}
	}
	return deliverable, inputs
}

// LinkedFiles 页面文件夹下的本地 HTML/CSS 依赖，含链接样式表的资产
// （workspace.py:96-138 linked_files）。只跟随显式引用，不推断动态脚本加载。
func LinkedFiles(page string, options ...int) (map[string]string, error) {
	maxFiles := 200
	if len(options) > 0 {
		maxFiles = options[0]
	}
	const maxBytes = 200_000_000
	ext := strings.ToLower(filepath.Ext(page))
	if ext != ".html" && ext != ".htm" {
		return map[string]string{}, nil
	}
	pageAbs, err := filepath.Abs(page)
	if err != nil {
		return nil, err
	}
	base, err := filepath.Abs(filepath.Dir(page))
	if err != nil {
		return nil, err
	}
	found, total := map[string]string{}, 0
	pending := []string{pageAbs}
	scanned := map[string]bool{}
	for len(pending) > 0 {
		document := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if scanned[document] {
			continue
		}
		scanned[document] = true
		raw, err := os.ReadFile(document)
		if err != nil {
			continue
		}
		text := decodeUTF8Replace(raw)
		var refs []string
		for _, match := range linkRe.FindAllStringSubmatch(text, -1) {
			if match[1] != "" {
				refs = append(refs, match[1])
			} else {
				refs = append(refs, match[2])
			}
		}
		if strings.ToLower(filepath.Ext(document)) == ".css" {
			for _, match := range cssImportRe.FindAllStringSubmatch(text, -1) {
				refs = append(refs, match[1])
			}
		}
		for _, value := range refs {
			ref, err := url.PathUnescape(strings.TrimSpace(value))
			if err != nil {
				continue
			}
			if ref == "" || externalRefRe.MatchString(ref) {
				continue // data:、http:、绝对路径
			}
			target, err := filepath.Abs(filepath.Join(filepath.Dir(document), ref))
			if err != nil {
				continue
			}
			info, err := os.Stat(target)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			if !withinBase(target, base) || samePath(target, pageAbs) {
				continue
			}
			name, err := filepath.Rel(base, target)
			if err != nil {
				continue
			}
			if _, dup := found[name]; dup {
				continue
			}
			if len(found) >= maxFiles || total+int(info.Size()) > maxBytes {
				return nil, errors.New("linked artifact resources exceed the workspace copy limit")
			}
			found[name] = target
			total += int(info.Size())
			lex := strings.ToLower(filepath.Ext(target))
			if lex == ".html" || lex == ".htm" || lex == ".css" {
				pending = append(pending, target)
			}
		}
	}
	return found, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// copyFile 等价 shutil.copy2（保留字节内容；Go 侧不复制 mtime）。
func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

// copyTree 等价 shutil.copytree(dirs_exist_ok=True)。
func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if fi.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return copyFile(path, target)
	})
}

// sortedKeys map 键排序（Python dict 保插入序，Go 侧以排序保证确定）。
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// withinBase target 是否位于 base 之下（Python is_relative_to）。
func withinBase(target, base string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// samePath 两个绝对路径是否指向同一文件。
func samePath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}
