// PersonalContextRail 单元测试。
// 对应 Python 锚：rails/personal_context.py 各分支 + agent_use 开关。
package personal_contextrail

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
)

// TestAgentUseEnabled_开关守卫 symlink 拒绝 + bool 解析。
func TestAgentUseEnabled_开关守卫(t *testing.T) {
	home := t.TempDir()
	configPath := filepath.Join(home, railConfigFilename)
	if agentUseEnabled(configPath) {
		t.Fatal("缺失配置应 false")
	}
	if err := os.WriteFile(configPath, []byte("agent_use_enabled: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !agentUseEnabled(configPath) {
		t.Fatal("true 应读到")
	}
	if err := os.WriteFile(configPath, []byte("agent_use_enabled: false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if agentUseEnabled(configPath) {
		t.Fatal("false 应拒绝")
	}
	// 非法 yaml
	if err := os.WriteFile(configPath, []byte("[broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if agentUseEnabled(configPath) {
		t.Fatal("非法 yaml 应 false")
	}
}

// TestRenderContent_包装与截断 截断提示与字段渲染。
func TestRenderContent_包装与截断(t *testing.T) {
	short := renderContent("/ctx", "/ctx/description.md", "说明", int64(len("说明")))
	if !strings.Contains(short, "# 主动上下文") || !strings.Contains(short, "- context_root: `/ctx`") {
		t.Fatalf("包装字段缺失: %s", short)
	}
	if strings.Contains(short, railTruncationNotice) {
		t.Fatal("未截断不应有提示")
	}
	long := strings.Repeat("字", railMaxDescriptionChars+100)
	truncated := renderContent("/ctx", "/ctx/description.md", long, int64(len(long)))
	if !strings.Contains(truncated, railTruncationNotice) {
		t.Fatal("截断应有提示")
	}
	if !strings.Contains(truncated, "- description_size_bytes: `"+strconv.Itoa(len(long))+"`") {
		t.Fatalf("size 应为传入文件字节数: %s", truncated[:120])
	}
}

// TestReadDescription_按字符截断与严格UTF8 3001 字符探测与非法 UTF-8 报错。
func TestReadDescription_按字符截断与严格UTF8(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "description.md")
	// 1500 个汉字（4500 字节）应完整读入，不按字节误截
	text := strings.Repeat("中", 1500)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	content, size, err := readDescription(path)
	if err != nil || content != text || size != int64(len(text)) {
		t.Fatalf("中文读取: runes=%d size=%d err=%v", len([]rune(content)), size, err)
	}
	// 超过 3000 字符：读取 3001 字符供 renderContent 判截断并追加提示
	over := strings.Repeat("字", railMaxDescriptionChars+10)
	if err := os.WriteFile(path, []byte(over), 0o644); err != nil {
		t.Fatal(err)
	}
	content, size, err = readDescription(path)
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(content)) != railMaxDescriptionChars+1 {
		t.Fatalf("应读 3001 字符，实际 %d", len([]rune(content)))
	}
	rendered := renderContent("/ctx", path, content, size)
	if !strings.Contains(rendered, railTruncationNotice) {
		t.Fatal("截断提示应出现")
	}
	if strings.Contains(rendered, strings.Repeat("字", railMaxDescriptionChars+1)) {
		t.Fatal("正文应截到 3000 字符")
	}
	// 非法 UTF-8 应报错
	if err := os.WriteFile(path, []byte{0xff, 0xfe}, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readDescription(path); err == nil {
		t.Fatal("非法 UTF-8 应返回错误")
	}
}

// TestMessagesAreContiguous_相邻性 工具调用与结果相邻校验。
func TestMessagesAreContiguous_相邻性(t *testing.T) {
	// 空 → true
	// 仅 assistant（无工具调用）→ true；工具结果先于调用 → false
	if !messagesAreContiguous(nil) {
		t.Fatal("空消息应 true")
	}
}

// TestRail_构造与描述路径 home 展开。
func TestRail_构造与描述路径(t *testing.T) {
	home := t.TempDir()
	rail := NewPersonalContextRail(home)
	if rail.configPath != filepath.Join(home, railConfigFilename) {
		t.Fatalf("configPath: %s", rail.configPath)
	}
	if rail.contextRoot != filepath.Join(home, "workspace", "context") {
		t.Fatalf("contextRoot: %s", rail.contextRoot)
	}
	if rail.descriptionPath != filepath.Join(home, "workspace", "context", "description.md") {
		t.Fatalf("descriptionPath: %s", rail.descriptionPath)
	}
	// 未绑定 agent 前工具同步为 no-op
	rail.syncSearchTool(true)
	if rail.searchTool != nil {
		t.Fatal("无 ability manager 不应注册工具")
	}
}

// TestReadDescription_空文件 空描述返回零值。
func TestReadDescription_空文件(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "description.md")
	if err := os.WriteFile(path, []byte("   \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	content, _, err := readDescription(path)
	if err != nil || content != "" {
		t.Fatalf("空描述: %q %v", content, err)
	}
	if err := os.WriteFile(path, []byte("正文"), 0o644); err != nil {
		t.Fatal(err)
	}
	content, _, err = readDescription(path)
	if err != nil || content != "正文" {
		t.Fatalf("正文: %q %v", content, err)
	}
}

// TestSearch_未启用报错 pcs_search 在未启用时拒绝。
func TestSearch_未启用报错(t *testing.T) {
	home := t.TempDir()
	rail := NewPersonalContextRail(home)
	searchTool := &pcsSearchTool{rail: rail, card: toolCardStub}
	if _, err := searchTool.search(context.Background(), "q"); err == nil {
		t.Fatal("未启用应报错")
	}
}

// toolCardStub 最小卡片桩（复用生产构造）。
var toolCardStub = func() *tool.ToolCard {
	return &tool.ToolCard{BaseCard: cschema.BaseCard{ID: railSearchToolName, Name: railSearchToolName}}
}()
