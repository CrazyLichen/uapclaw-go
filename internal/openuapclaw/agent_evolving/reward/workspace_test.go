package reward

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMakeWorkspace_单文件带链接资产 测试 make_workspace 单文件分支
// （workspace.py:45-51）。
func TestMakeWorkspace_单文件带链接资产(t *testing.T) {
	src := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(src, "index.html"), []byte(`<html><link rel="stylesheet" href="style.css"><img src="a.png">`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "style.css"), []byte(`body{background:url(b.png)}`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "a.png"), []byte("png-a"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "b.png"), []byte("png-b"), 0o644))
	root, err := MakeWorkspace([]string{filepath.Join(src, "index.html")}, nil, nil)
	require.NoError(t, err)
	defer os.RemoveAll(root)
	for _, name := range []string{"index.html", "style.css", "a.png", "b.png"} {
		assert.FileExists(t, filepath.Join(root, name), "链接资产 %s 应被拷入", name)
	}
}

// TestMakeWorkspace_目录含页面走拷贝 测试 copy_work_folder 分支
// （workspace.py:41-42）：兄弟版本目录不混入。
func TestMakeWorkspace_目录含页面走拷贝(t *testing.T) {
	src := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(src, "index.html"), []byte(`<a href="page2.html">`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "page2.html"), []byte("<p>p2</p>"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "readme.txt"), []byte("R"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(src, "v2"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "v2", "old.html"), []byte("old"), 0o644))
	root, err := MakeWorkspace([]string{src}, nil, nil)
	require.NoError(t, err)
	defer os.RemoveAll(root)
	assert.FileExists(t, filepath.Join(root, "index.html"))
	assert.FileExists(t, filepath.Join(root, "page2.html"))
	assert.FileExists(t, filepath.Join(root, "readme.txt"))
	assert.NoFileExists(t, filepath.Join(root, "v2", "old.html"), "兄弟版本目录不拷贝")
}

// TestMakeWorkspace_纯目录整树拷贝 测试 copytree 分支（workspace.py:43-44）。
func TestMakeWorkspace_纯目录整树拷贝(t *testing.T) {
	src := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(src, "data"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "data", "x.json"), []byte("{}"), 0o644))
	root, err := MakeWorkspace([]string{src}, nil, nil)
	require.NoError(t, err)
	defer os.RemoveAll(root)
	assert.FileExists(t, filepath.Join(root, "data", "x.json"))
}

// TestMakeWorkspace_文本与参考文本 测试 texts/_inputs 写入（workspace.py:52-60）。
func TestMakeWorkspace_文本与参考文本(t *testing.T) {
	root, err := MakeWorkspace(nil,
		map[string]string{"回复.md": "# 回复"},
		map[string]string{"参考/清单.txt": "1. 要求"})
	require.NoError(t, err)
	defer os.RemoveAll(root)
	body, err := os.ReadFile(filepath.Join(root, "回复.md"))
	require.NoError(t, err)
	assert.Equal(t, "# 回复", string(body))
	body, err = os.ReadFile(filepath.Join(root, "_inputs", "参考", "清单.txt"))
	require.NoError(t, err)
	assert.Equal(t, "1. 要求", string(body))
}

// TestMakeWorkspace_不存在报错 测试 FileNotFoundError（workspace.py:36-38）。
func TestMakeWorkspace_不存在报错(t *testing.T) {
	_, err := MakeWorkspace([]string{filepath.Join(t.TempDir(), "missing.txt")}, nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not exist")
}

// TestSafeName_防穿越 测试 safe_name（workspace.py:64-67）。
func TestSafeName_防穿越(t *testing.T) {
	assert.Equal(t, filepath.Join("a", "b.txt"), SafeName("a/b.txt"))
	assert.Equal(t, filepath.Join("unnamed"), SafeName("../.."))
	got := SafeName(`a<b>:c|"d*e.txt`)
	assert.NotContains(t, got, "<")
}

// TestInside_越界拒绝 测试 inside（workspace.py:70-74）。
func TestInside_越界拒绝(t *testing.T) {
	root := t.TempDir()
	ok, err := Inside(root, "sub/file.txt")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(ok, root))
	_, err = Inside(root, filepath.Join("..", "escape.txt"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "leaves the workspace")
}

// TestWorkspaceFiles_交付物与inputs分拣 测试 workspace_files（workspace.py:77-90）。
func TestWorkspaceFiles_交付物与inputs分拣(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "main.html"), []byte("<p>正文</p>"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, InputsDir), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, InputsDir, "清单.txt"), []byte("要求"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".check_tmp"), []byte("内部"), 0o644))
	deliverable, inputs := WorkspaceFiles(root)
	assert.Contains(t, deliverable, "main.html")
	assert.NotContains(t, deliverable, filepath.Join(InputsDir, "清单.txt"))
	assert.Contains(t, inputs, "清单.txt")
	assert.NotContains(t, deliverable, ".check_tmp", ".check_ 前缀跳过")
}

// TestLinkedFiles_样式表资产递归 测试 linked_files 深度链（workspace.py:96-138）。
func TestLinkedFiles_样式表资产递归(t *testing.T) {
	src := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(src, "index.html"), []byte(`<link rel="stylesheet" href="css/main.css">`), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(src, "css"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "css", "main.css"), []byte("@import url('extra.css');"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "css", "extra.css"), []byte(`a{color:red}`), 0o644))
	found, err := LinkedFiles(filepath.Join(src, "index.html"))
	require.NoError(t, err)
	assert.Len(t, found, 2)
	assert.Contains(t, found, filepath.Join("css", "main.css"))
	assert.Contains(t, found, filepath.Join("css", "extra.css"))
}

// TestLinkedFiles_外部引用跳过 测试 http/data/绝对路径过滤（workspace.py:120-121）。
func TestLinkedFiles_外部引用跳过(t *testing.T) {
	src := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(src, "index.html"), []byte(`<img src="https://x.com/a.png"><img src="data:image/png;base64,xx"><img src="/abs.png"><img src="local.png">`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "local.png"), []byte("p"), 0o644))
	found, err := LinkedFiles(filepath.Join(src, "index.html"))
	require.NoError(t, err)
	assert.Len(t, found, 1)
}

// TestLinkedFiles_非页面返回空 测试后缀闸（workspace.py:102-103）。
func TestLinkedFiles_非页面返回空(t *testing.T) {
	found, err := LinkedFiles("a.txt")
	require.NoError(t, err)
	assert.Empty(t, found)
}
