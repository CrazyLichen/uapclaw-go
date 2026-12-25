package reward

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestClip_未超限原文返回 测试 clip 未超限（files.py:13-14）。
func TestClip_未超限原文返回(t *testing.T) {
	assert.Equal(t, "abc", Clip("abc", 10))
}

// TestClip_超限截断带标注 测试 clip 截断标注（files.py:13-14）。
func TestClip_超限截断带标注(t *testing.T) {
	text := strings.Repeat("字", 15)
	got := Clip(text, 10)
	assert.Len(t, []rune(got), 10+len("\n...[cut 5 characters]"))
	assert.True(t, strings.HasSuffix(got, "\n...[cut 5 characters]"))
}

// TestExtractText_普通文本 测试普通文件解码（files.py:17-38）。
func TestExtractText_普通文本(t *testing.T) {
	assert.Equal(t, "hello", ExtractText("a.txt", []byte("hello")))
}

// TestExtractText_含空字节判二进制 测试 NUL 判定（files.py:36-37）。
func TestExtractText_含空字节判二进制(t *testing.T) {
	assert.Equal(t, "", ExtractText("a.bin", append([]byte("ab\x00"), make([]byte, 10)...)))
}

// TestExtractText_docx抽XML词 测试 office 文件 XML 抽词（files.py:22-35）。
func TestExtractText_docx抽XML词(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "sample.docx"))
	require.NoError(t, err)
	text := ExtractText("sample.docx", data)
	assert.Contains(t, text, "word/document.xml")
	assert.Contains(t, text, "你好")
}

// TestExtractText_坏zip返回空 测试 BadZipFile → None（files.py:34-35）。
func TestExtractText_坏zip返回空(t *testing.T) {
	assert.Equal(t, "", ExtractText("bad.docx", []byte("not a zip")))
}

// TestReadFiles_目录递归与相对名 测试 read_files（files.py:41-50）。
func TestReadFiles_目录递归与相对名(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "sub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.txt"), []byte("A"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "sub", "b.txt"), []byte("B"), 0o644))
	files := ReadFiles([]string{root})
	assert.Equal(t, "A", files["a.txt"])
	assert.Equal(t, "B", files[filepath.Join("sub", "b.txt")])
}

// TestBundle_分节与限长 测试 bundle（files.py:53-55）。
func TestBundle_分节与限长(t *testing.T) {
	text := Bundle(map[string]string{"a.txt": "内容A", "b.txt": "内容B"}, 10_000)
	assert.Contains(t, text, "===== a.txt =====")
	assert.Contains(t, text, "内容A")
}
