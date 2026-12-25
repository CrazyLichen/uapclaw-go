package reward

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// FileLimit 每个交付物/参考文件保留的字符数（files.py:6）。
	FileLimit = 20000
	// EvidenceLimit 每个证据部分保留的字符数（files.py:8）。
	EvidenceLimit = 60000
)

// ──────────────────────────── 全局变量 ────────────────────────────

// officeText office 文件后缀 → 包内 XML 前缀（files.py:10）。
var officeText = map[string]string{".docx": "word/", ".pptx": "ppt/slides/", ".xlsx": "xl/"}

// xmlWord office XML 中的文本词（files.py:30 `>([^<>]+)<`）。
var xmlWord = regexp.MustCompile(`>([^<>]+)<`)

// ──────────────────────────── 导出函数 ────────────────────────────

// Clip 超长文本截断并带标注（files.py:13-14 clip）。
func Clip(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + fmt.Sprintf("\n...[cut %d characters]", len(runes)-limit)
}

// ExtractText 文件字节转可读文本：office 文件按 XML 文本抽取，其余按可解码
// 与否（files.py:17-38 extract_text）。不可解码返回空串（Python None 的 Go
// 零值等价）。
func ExtractText(name string, data []byte) string {
	prefix, ok := officeText[strings.ToLower(filepath.Ext(name))]
	if ok {
		archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return "" // BadZipFile（files.py:34-35）
		}
		names := make([]string, 0, len(archive.File))
		for _, f := range archive.File {
			names = append(names, f.Name)
		}
		sort.Strings(names)
		parts := []string{}
		for _, member := range names {
			if !strings.HasPrefix(member, prefix) || !strings.HasSuffix(member, ".xml") {
				continue
			}
			file, err := archive.Open(member)
			if err != nil {
				continue
			}
			raw, _ := io.ReadAll(file)
			_ = file.Close()
			xmlStr := decodeUTF8Ignore(raw)
			words := xmlWord.FindAllStringSubmatch(xmlStr, -1)
			if len(words) > 0 {
				kept := make([]string, 0, len(words))
				for _, w := range words {
					if trimmed := strings.TrimSpace(w[1]); trimmed != "" {
						kept = append(kept, trimmed)
					}
				}
				if len(kept) > 0 {
					parts = append(parts, member+"\n"+strings.Join(kept, " "))
				}
			}
		}
		return strings.Join(parts, "\n\n")
	}
	if hasNullHead(data) {
		return "" // 二进制（files.py:36-37）
	}
	return decodeUTF8Replace(data)
}

// ReadFiles 文件与目录（递归）的 {name: text}；不可解码文件按标记列出
// （files.py:41-50 read_files）。
func ReadFiles(paths []string) map[string]string {
	files := map[string]string{}
	for _, rootPath := range paths {
		root := filepath.Clean(rootPath)
		info, err := os.Stat(root)
		if err != nil {
			continue
		}
		if info.IsDir() {
			// Python sorted(root.rglob("*"))：先收集再排序保证确定性
			var pathsList []string
			_ = filepath.Walk(root, func(path string, fi os.FileInfo, err error) error {
				if err == nil && !fi.IsDir() {
					pathsList = append(pathsList, path)
				}
				return nil
			})
			sort.Strings(pathsList)
			for _, path := range pathsList {
				rel, _ := filepath.Rel(root, path)
				files[rel] = fileText(path)
			}
		} else {
			files[filepath.Base(root)] = fileText(root)
		}
	}
	return files
}

// Bundle 证据分节拼装并限长（files.py:53-55 bundle）。Python dict 保插入序，
// Go map 无序——按名字排序保证输出确定（呈现语义等价）。
func Bundle(files map[string]string, limit int) string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, fmt.Sprintf("===== %s =====\n%s", name, Clip(files[name], FileLimit)))
	}
	return Clip(strings.Join(parts, "\n\n"), limit)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// fileText 单文件文本（read_files 循环体的等价展开：None → "[binary file, not shown]"）。
func fileText(path string) string {
	data := mustRead(path)
	text := ExtractText(filepath.Base(path), data)
	if text == "" && hasNullHead(data) {
		return "[binary file, not shown]"
	}
	return text
}

// hasNullHead 前 4096 字节含 NUL（files.py:36）。
func hasNullHead(data []byte) bool {
	head := data
	if len(head) > 4096 {
		head = head[:4096]
	}
	return bytes.IndexByte(head, 0) >= 0
}

// mustRead 读文件，失败返回空（调用点均为已存在文件）。
func mustRead(path string) []byte {
	data, _ := os.ReadFile(path)
	return data
}

// decodeUTF8Ignore 解码 UTF-8 并忽略非法字节（Python decode("utf-8","ignore")）。
func decodeUTF8Ignore(data []byte) string {
	var out bytes.Buffer
	for len(data) > 0 {
		r, size := utf8.DecodeRune(data)
		if r == utf8.RuneError && size <= 1 {
			data = data[1:]
			continue
		}
		out.WriteRune(r)
		data = data[size:]
	}
	return out.String()
}

// decodeUTF8Replace 解码 UTF-8 并以 U+FFFD 替换非法字节（Python decode("utf-8","replace")）。
func decodeUTF8Replace(data []byte) string {
	if utf8.Valid(data) {
		return string(data)
	}
	var out bytes.Buffer
	for len(data) > 0 {
		r, size := utf8.DecodeRune(data)
		out.WriteRune(r)
		data = data[size:]
	}
	return out.String()
}
