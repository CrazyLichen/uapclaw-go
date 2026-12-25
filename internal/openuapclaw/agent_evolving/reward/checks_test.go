package reward

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAvailableTools_纯文本作品 测试 available_tools（checks.py:299-308）。
func TestAvailableTools_纯文本作品(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "report.md"), []byte("# 报告"), 0o644))
	tools, err := AvailableTools(root, nil, nil)
	require.NoError(t, err)
	assert.Contains(t, tools, "read")
	if _, lookErr := exec.LookPath("python3"); lookErr == nil {
		assert.Contains(t, tools, "python")
	} else {
		assert.NotContains(t, tools, "python")
	}
	assert.NotContains(t, tools, "browser")
}

// TestAvailableTools_python3缺失裁工具 测试环境探测（偏差 D-22.10a-2）。
func TestAvailableTools_python3缺失裁工具(t *testing.T) {
	root := t.TempDir()
	emptyPath := t.TempDir()
	t.Setenv("PATH", emptyPath)
	warnings := []string{}
	tools, err := AvailableTools(root, nil, func(w string) { warnings = append(warnings, w) })
	require.NoError(t, err)
	assert.NotContains(t, tools, "python")
	assert.Contains(t, tools, "read")
	require.Len(t, warnings, 1)
}

// TestAvailableTools_有页面无Chrome报错 测试整次拒评（checks.py:302-306）。
func TestAvailableTools_有页面无Chrome报错(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "index.html"), []byte("<p>x</p>"), 0o644))
	t.Setenv("CHROME_PATH", filepath.Join(t.TempDir(), "nonexistent-chrome"))
	_, err := AvailableTools(root, nil, nil)
	if browserAvailable() {
		t.Skip("本机有真实浏览器，无法模拟缺失场景")
	}
	require.Error(t, err)
	assert.Contains(t, err.Error(), "judging them needs")
}

// TestWholeLines_整行不切半 测试 whole_lines（checks.py:385-396）。
func TestWholeLines_整行不切半(t *testing.T) {
	numbered := [][2]any{{1, "first"}, {2, strings.Repeat("x", CheckOutput)}, {3, "third"}}
	body := WholeLines(numbered)
	assert.Contains(t, body, "1: first")
	assert.NotContains(t, body, "3: third", "装不下的整行整体丢弃")
}

// TestRunCheck_read_范围与跳过 测试 read 检查（checks.py:406-443）。
func TestRunCheck_read_范围与跳过(t *testing.T) {
	root := t.TempDir()
	content := []string{}
	for i := 1; i <= 500; i++ {
		content = append(content, strings.Repeat("line-", 4)+strings.Repeat("0", 2)+strconv.Itoa(i%100))
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.txt"), []byte(strings.Join(content, "\n")), 0o644))
	tools := []string{"read", "python"}
	facts, _, err := RunCheck(map[string]any{"tool": "read", "path": "a.txt", "start": 5, "count": 10}, root, tools, 1, context.Background())
	require.NoError(t, err)
	assert.Contains(t, facts["lines"], "5-14 of 500")
	assert.Contains(t, facts["output"], "5: ")

	// pattern 命中与 context 窗口
	facts, _, err = RunCheck(map[string]any{"tool": "read", "path": "a.txt", "pattern": "099", "context": 1}, root, tools, 1, context.Background())
	require.NoError(t, err)
	assert.Greater(t, facts["matches"], 0)
}

// TestRunCheck_read_缺path与未知工具 测试 skip 语义（checks.py:407-408, 462）。
func TestRunCheck_read_缺path与未知工具(t *testing.T) {
	root := t.TempDir()
	facts, _, err := RunCheck(map[string]any{"tool": "read"}, root, []string{"read"}, 1, context.Background())
	require.NoError(t, err)
	assert.Contains(t, facts["skipped"], "needs a")
	// Python checks.py:403 先查 tools 列表再分发：未知工具同样走 not-available
	facts, _, err = RunCheck(map[string]any{"tool": "teleport"}, root, []string{"read"}, 1, context.Background())
	require.NoError(t, err)
	assert.Contains(t, facts["skipped"], "not available")
}

// TestRunCheck_python_限时与GUARD 测试 python 检查（checks.py:444-454）。
func TestRunCheck_python_限时与GUARD(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("本机无 python3")
	}
	root := t.TempDir()
	// 正常检查：读工作区文件
	require.NoError(t, os.WriteFile(filepath.Join(root, "data.txt"), []byte("42"), 0o644))
	facts, _, err := RunCheck(map[string]any{"tool": "python", "code": "print(open('data.txt').read())"}, root, []string{"read", "python"}, 1, context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, facts["exit_code"])
	assert.Contains(t, facts["stdout"], "42")
	// GUARD：越界写被拒
	facts, _, err = RunCheck(map[string]any{"tool": "python", "code": "open('/tmp/reward_guard_escape.txt','w').write('x')"}, root, []string{"read", "python"}, 2, context.Background())
	require.NoError(t, err)
	assert.NotEqual(t, 0, facts["exit_code"], "GUARD 拒绝越界写")
	assert.Contains(t, facts["stderr"], "not allowed")
	// GUARD：禁网络
	facts, _, err = RunCheck(map[string]any{"tool": "python", "code": "import socket\ns=socket.socket(); s.connect(('127.0.0.1', 80))"}, root, []string{"read", "python"}, 3, context.Background())
	require.NoError(t, err)
	assert.NotEqual(t, 0, facts["exit_code"], "GUARD 拒绝联网")
}

// TestRunCheck_python_限时超时 测试 60s 限时（checks.py:370-374）。
func TestRunCheck_python_限时超时(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("本机无 python3")
	}
	root := t.TempDir()
	facts, _, err := RunCheck(map[string]any{"tool": "python", "code": "print('x'); import time; time.sleep(120)"}, root, []string{"read", "python"}, 1, context.Background())
	require.NoError(t, err)
	require.NotNil(t, facts["timed_out"], "超时进程被 kill 并标记")
}

// TestRunCheck_工具缺席skip 测试不可用工具跳过（checks.py:403-405）。
func TestRunCheck_工具缺席skip(t *testing.T) {
	root := t.TempDir()
	facts, _, err := RunCheck(map[string]any{"tool": "python", "code": "print(1)"}, root, []string{"read"}, 1, context.Background())
	require.NoError(t, err)
	assert.Contains(t, facts["skipped"], "not available")
}

// TestPictureData_缩图与尺寸 测试 picture_data（checks.py:253-271）。
func TestPictureData_缩图与尺寸(t *testing.T) {
	// 造一张 40x30 png
	pngPath := filepath.Join(t.TempDir(), "p.png")
	require.NoError(t, os.WriteFile(pngPath, makeTestPNG(40, 30), 0o644))
	data, size, err := PictureData(pngPath)
	require.NoError(t, err)
	assert.Equal(t, "40x30", size)
	assert.NotEmpty(t, data)
	// 非图片 → PictureOrNone 空
	txt := filepath.Join(t.TempDir(), "x.txt")
	require.NoError(t, os.WriteFile(txt, []byte("text"), 0o644))
	data2, size2 := PictureOrNone(txt)
	assert.Empty(t, data2)
	assert.Empty(t, size2)
}

// TestImageViews_排序与上限 测试 image_views（checks.py:284-296）。
func TestImageViews_排序与上限(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"page2.png", "page10.png", "page1.png"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), makeTestPNG(10, 10), 0o644))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "junk.txt"), []byte("no"), 0o644))
	shots := ImageViews([]string{
		filepath.Join(dir, "page10.png"), filepath.Join(dir, "page2.png"),
		filepath.Join(dir, "page1.png"), filepath.Join(dir, "junk.txt"),
	}, 8)
	require.Len(t, shots, 3)
	assert.Equal(t, "page1.png", shots[0][0], "natural 序：page1 < page2 < page10")
	assert.Equal(t, "page2.png", shots[1][0])
	assert.Equal(t, "page10.png", shots[2][0])
}

// TestCDNFile_缓存命中 测试 cdn_file 缓存路径（checks.py:50-66）：预种缓存后
// 不发网络请求直接命中。
func TestCDNFile_缓存命中(t *testing.T) {
	home := t.TempDir()
	t.Setenv("REWARD_HOME", home)
	target := "https://cdn.jsdelivr.net/npm/lib@1.0.0/lib.js"
	require.NoError(t, os.MkdirAll(filepath.Join(home, "cdn"), 0o755))
	seed := filepath.Join(home, "cdn", fmt.Sprintf("%x", sha256.Sum256([]byte(target))))
	require.NoError(t, os.WriteFile(seed, []byte("cached-body"), 0o644))
	assert.Equal(t, []byte("cached-body"), CDNFile(target))
}

// makeTestPNG 造一张 w x h 的纯色 PNG 字节。
func makeTestPNG(w, h int) []byte {
	picture := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			picture.Set(x, y, color.RGBA{R: 255, A: 255})
		}
	}
	buffer := &bytes.Buffer{}
	_ = png.Encode(buffer, picture)
	return buffer.Bytes()
}
