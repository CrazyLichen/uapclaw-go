// Package personal_contextrail —— PersonalContextRail：关键词搜索工具注册与
// description.md 模型调用附件注入。
// 对应 Python 代码：openjiuwen/harness/rails/personal_context.py（一比一移植）。
//
// 文件目录：
//
//	personal_contextrail/
//	├── doc.go                    # 包文档
//	└── personal_context_rail.go # PersonalContextRail 整件 + 模块级助手
//
// 对应 Python 代码：openjiuwen/harness/rails/personal_context.py
package personal_contextrail

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/personal_context"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails"
)

// ──────────────────────────── 常量 ────────────────────────────

// railSection 附件区段名。Python: personal_context.py:31 _SECTION
const railSection = "personal_context"

// railSearchToolName 搜索工具名。Python: personal_context.py:33 _SEARCH_TOOL_NAME
const railSearchToolName = "pcs_search"

// railSource 附件来源。Python: personal_context.py:32 _SOURCE
const railSource = "personal_context_rail"

// railConfigFilename 配置文件名。Python: personal_context.py:34 _CONFIG_FILENAME
const railConfigFilename = "personal_context.yaml"

// railMaxConfigBytes 配置文件大小上限（4MiB）。Python: personal_context.py:35
const railMaxConfigBytes = 4 * 1024 * 1024

// railMaxDescriptionChars 描述文件截断上限。Python: personal_context.py:36
const railMaxDescriptionChars = 3000

// railPriority rail 优先级。Python: personal_context.py:162 priority = 40
const railPriority = 40

// railTruncationNotice 截断提示。Python: personal_context.py:37 _TRUNCATION_NOTICE
const railTruncationNotice = "本次仅载入前 3000 个字符；根说明文件更大，请按 description_path 继续读取。"

// ──────────────────────────── 结构体 ────────────────────────────

// attachmentManagerSource 附件管理器持有者窄接口。
// Python: getattr(agent, "prompt_attachment_manager", None)——DeepAgent 对 rail 的
// 协作面（规则 10.2：rail 作为使用方的窄接口）。
type attachmentManagerSource interface {
	PromptAttachmentManager() *prompts.Manager
}

// PersonalContextRail 注册关键词搜索并为每次模型调用附加 description.md。
// Python: personal_context.py:159-201 PersonalContextRail
type PersonalContextRail struct {
	*rails.DeepAgentRail
	home              string
	configPath        string
	contextRoot       string
	descriptionPath   string
	attachmentManager *prompts.Manager
	abilityManager    agentinterfaces.AbilityManagerInterface
	searchTool        *pcsSearchTool
}

// pcsSearchTool pcs_search 工具实例（LocalFunction 等价物）。
type pcsSearchTool struct {
	card     *tool.ToolCard
	rail     *PersonalContextRail
	toolCard *tool.ToolCard
}

// personalContextRailAssert 编译期校验满足 AgentRail 接口（含新 ctx Init 签名）。
var _ agentinterfaces.AgentRail = (*PersonalContextRail)(nil)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewPersonalContextRail 构造 rail。
// Python: personal_context.py:164-172 __init__
func NewPersonalContextRail(home string) *PersonalContextRail {
	absHome, err := filepath.Abs(home)
	if err != nil {
		absHome = home
	}
	return &PersonalContextRail{
		DeepAgentRail:   rails.NewDeepAgentRail(),
		home:            absHome,
		configPath:      filepath.Join(absHome, railConfigFilename),
		contextRoot:     filepath.Join(absHome, "workspace", "context"),
		descriptionPath: filepath.Join(absHome, "workspace", "context", "description.md"),
	}
}

// Init 绑定 agent 管理器并在 Agent use 启用时注册搜索。
// Python: personal_context.py:174-193 init
func (r *PersonalContextRail) Init(_ context.Context, agent agentinterfaces.BaseAgent) error {
	abilityManager := agent.AbilityManager()
	if r.abilityManager != abilityManager {
		r.syncSearchTool(false)
		r.abilityManager = abilityManager
	}
	r.syncSearchTool(agentUseEnabled(r.configPath))

	if source, ok := agent.(attachmentManagerSource); ok {
		if manager := source.PromptAttachmentManager(); manager != nil {
			r.attachmentManager = manager
		} else {
			r.attachmentManager = nil
			warnRail("read attachment manager", nil)
		}
	} else {
		r.attachmentManager = nil
		warnRail("attachment manager unavailable", nil)
	}
	return nil
}

// Uninit 仅移除本 rail 的搜索工具并解绑管理器。
// Python: personal_context.py:195-201 uninit
func (r *PersonalContextRail) Uninit(agent agentinterfaces.BaseAgent) error {
	_ = agent
	r.syncSearchTool(false)
	r.abilityManager = nil
	r.attachmentManager = nil
	return nil
}

// GetCallbacks 声明本 rail 关心的回调事件。
func (r *PersonalContextRail) GetCallbacks() map[agentinterfaces.AgentCallbackEvent]cb.PerAgentCallbackFunc {
	callbacks := r.DeepAgentRail.GetCallbacks()
	callbacks[agentinterfaces.CallbackBeforeInvoke] = cb.PerAgentCallbackFunc(func(ctx context.Context, railCtx any) error {
		cbc, _ := railCtx.(*agentinterfaces.AgentCallbackContext)
		return r.BeforeInvoke(ctx, cbc)
	})
	callbacks[agentinterfaces.CallbackBeforeModelCall] = cb.PerAgentCallbackFunc(func(ctx context.Context, railCtx any) error {
		cbc, _ := railCtx.(*agentinterfaces.AgentCallbackContext)
		return r.BeforeModelCall(ctx, cbc)
	})
	callbacks[agentinterfaces.CallbackAfterModelCall] = cb.PerAgentCallbackFunc(func(ctx context.Context, railCtx any) error {
		cbc, _ := railCtx.(*agentinterfaces.AgentCallbackContext)
		return r.clearSection(cbc)
	})
	callbacks[agentinterfaces.CallbackAfterInvoke] = cb.PerAgentCallbackFunc(func(ctx context.Context, railCtx any) error {
		cbc, _ := railCtx.(*agentinterfaces.AgentCallbackContext)
		return r.clearSection(cbc)
	})
	return callbacks
}

// BeforeInvoke ReAct 循环构建工具目录前刷新注册。
// Python: personal_context.py:270-275 before_invoke
func (r *PersonalContextRail) BeforeInvoke(_ context.Context, _ *agentinterfaces.AgentCallbackContext) error {
	r.syncSearchTool(agentUseEnabled(r.configPath))
	return nil
}

// BeforeModelCall 清理陈旧上下文并在安全时附加当前 description。
// Python: personal_context.py:289-347 before_model_call（步骤一比一）
func (r *PersonalContextRail) BeforeModelCall(_ context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	var writer *prompts.ContextWriter
	if r.attachmentManager != nil {
		writer = r.attachmentManager.BindContext(cbc)
		if _, err := writer.ClearSection(railSection); err != nil {
			warnRail("clear attachment section", err)
			writer = nil
		}
	}

	ownedSearch := r.ownsSearchTool(nil)
	agentUseEnabledFlag := false
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				warnRail("read runtime switch", fmt.Errorf("%v", rec))
			}
		}()
		agentUseEnabledFlag = agentUseEnabled(r.configPath)
	}()
	r.syncSearchTool(agentUseEnabledFlag)
	if ownedSearch && !agentUseEnabledFlag && cbc != nil {
		if inputs, ok := cbc.Inputs().(*agentinterfaces.ModelCallInputs); ok && inputs.Tools != nil {
			inputs.Tools = filterToolInfos(inputs.Tools, railSearchToolName)
		}
	}

	if writer == nil || !agentUseEnabledFlag {
		return nil
	}

	if cbc == nil {
		return nil
	}
	inputs, ok := cbc.Inputs().(*agentinterfaces.ModelCallInputs)
	if !ok || len(inputs.Messages) == 0 || !messagesAreContiguous(inputs.Messages) {
		return nil
	}

	description, sizeBytes, err := readDescription(r.descriptionPath)
	if err != nil {
		warnRail("read description", err)
		return nil
	}
	if description == "" {
		return nil
	}

	content := renderContent(r.contextRoot, r.descriptionPath, description, sizeBytes)
	if _, err := writer.AddSection(railSection, content, prompts.AttachmentRuntime, railSource,
		prompts.WithAttachmentPriority(railPriority), prompts.WithAttachmentContentKind("text/markdown")); err != nil {
		warnRail("add attachment section", err)
	}
	return nil
}

// clearSection 清理临时附件区段。Python: :277-287 _clear_section
func (r *PersonalContextRail) clearSection(cbc *agentinterfaces.AgentCallbackContext) error {
	if r.attachmentManager == nil {
		return nil
	}
	writer := r.attachmentManager.BindContext(cbc)
	if _, err := writer.ClearSection(railSection); err != nil {
		warnRail("clear attachment section", err)
		return nil
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// warnRail 有界告警（不暴露文件内容/会话数据）。Python: :40-47 _warn
func warnRail(operation string, err error) {
	if err == nil {
		logger.Warn(logger.ComponentAgentCore).Msgf("[PersonalContextRail] %s", operation)
		return
	}
	logger.Warn(logger.ComponentAgentCore).Msgf("[PersonalContextRail] %s failed (%T)", operation, err)
}

// agentUseEnabled 读取固定的 Agent-use 开关（拒绝不安全的配置路径）。
// Python: :49-75 _agent_use_enabled（symlink 链拒绝 + 大小上限 + yaml bool）
func agentUseEnabled(configPath string) bool {
	current := configPath
	for {
		info, err := os.Lstat(current)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	handle, err := os.Open(configPath)
	if err != nil {
		return false
	}
	defer func() { _ = handle.Close() }()
	stat, err := handle.Stat()
	if err != nil || !stat.Mode().IsRegular() || stat.Size() > railMaxConfigBytes {
		return false
	}
	payload := make([]byte, railMaxConfigBytes+1)
	read, err := handle.Read(payload)
	if err != nil && read == 0 {
		return false
	}
	if read > railMaxConfigBytes {
		return false
	}
	var loaded map[string]any
	if err := yaml.Unmarshal(payload[:read], &loaded); err != nil || loaded == nil {
		return false
	}
	enabled, ok := loaded["agent_use_enabled"].(bool)
	return ok && enabled
}

// messagesAreContiguous 校验每组工具调用与其结果相邻。
// Python: :78-119 _messages_are_contiguous
func messagesAreContiguous(messages []schema.BaseMessage) bool {
	seenIDs := map[string]bool{}
	pendingIDs := map[string]bool{}

	for _, message := range messages {
		if len(pendingIDs) > 0 {
			if message.GetRole() != schema.RoleTypeTool {
				return false
			}
			toolMsg, ok := message.(*schema.ToolMessage)
			if !ok {
				return false
			}
			toolCallID := strings.TrimSpace(toolMsg.ToolCallID)
			if toolCallID == "" || !pendingIDs[toolCallID] {
				return false
			}
			delete(pendingIDs, toolCallID)
			continue
		}

		if message.GetRole() == schema.RoleTypeTool {
			return false
		}
		if message.GetRole() != schema.RoleTypeAssistant {
			continue
		}
		assistantMsg, ok := message.(*schema.AssistantMessage)
		if !ok || len(assistantMsg.ToolCalls) == 0 {
			continue
		}
		currentIDs := make([]string, 0, len(assistantMsg.ToolCalls))
		for _, toolCall := range assistantMsg.ToolCalls {
			if toolCall == nil || strings.TrimSpace(toolCall.ID) == "" {
				return false
			}
			if seenIDs[toolCall.ID] || containsString(currentIDs, toolCall.ID) {
				return false
			}
			currentIDs = append(currentIDs, toolCall.ID)
		}
		for _, id := range currentIDs {
			seenIDs[id] = true
			pendingIDs[id] = true
		}
	}
	return len(pendingIDs) == 0
}

// filterToolInfos 过滤掉目标工具（Python 列表过滤重建等价）。
func filterToolInfos(tools []cschema.ToolInfoInterface, name string) []cschema.ToolInfoInterface {
	filtered := make([]cschema.ToolInfoInterface, 0, len(tools))
	for _, info := range tools {
		if info.GetName() != name {
			filtered = append(filtered, info)
		}
	}
	return filtered
}

// containsString 列表包含判定。
func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// readDescription 读取常规 UTF-8 描述文件（按字符读最多 3001 个，保留截断探测）。
// Python: :121-133 _read_description
func readDescription(path string) (string, int64, error) {
	stat, err := os.Stat(path)
	if err != nil {
		return "", 0, err
	}
	lstat, _ := os.Lstat(path)
	if lstat != nil && lstat.Mode()&os.ModeSymlink != 0 {
		return "", 0, fmt.Errorf("description path is not a regular file")
	}
	if !stat.Mode().IsRegular() {
		return "", 0, fmt.Errorf("description path is not a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	var content strings.Builder
	readCount := 0
	for readCount <= railMaxDescriptionChars {
		r, size, readErr := reader.ReadRune()
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return "", 0, readErr
		}
		if r == utf8.RuneError && size == 1 {
			return "", 0, fmt.Errorf("description path is not valid UTF-8")
		}
		content.WriteRune(r)
		readCount++
	}
	text := content.String()
	if strings.TrimSpace(text) == "" {
		return "", 0, nil
	}
	return text, stat.Size(), nil
}

// renderContent 渲染固定的非用户请求附件包装。
// Python: :134-156 _render_content
func renderContent(contextRoot string, descriptionPath string, description string, descriptionSizeBytes int64) string {
	truncated := len([]rune(description)) > railMaxDescriptionChars
	body := description
	if truncated {
		body = string([]rune(description)[:railMaxDescriptionChars])
	}
	if truncated {
		body = fmt.Sprintf("%s\n\n[%s]", body, railTruncationNotice)
	}
	return "# 主动上下文\n\n" +
		"这是当前模型调用的临时运行时附件，不是新的用户请求；仅在与当前任务相关时使用。\n\n" +
		fmt.Sprintf("- context_root: `%s`\n", contextRoot) +
		fmt.Sprintf("- description_path: `%s`\n", descriptionPath) +
		fmt.Sprintf("- description_size_bytes: `%d`\n", descriptionSizeBytes) +
		"- filesystem access: 从顶层 description.md 开始，按其中相对链接继续读取。\n\n" +
		"## 当前上下文说明\n\n" +
		body
}

// ownsSearchTool 判定搜索工具归属。Python: :203-209 _owns_search_tool
func (r *PersonalContextRail) ownsSearchTool(card *tool.ToolCard) bool {
	if r.abilityManager == nil || r.searchTool == nil {
		return false
	}
	if card != nil && r.searchTool.card != card {
		return false
	}
	ability := r.abilityManager.Get(railSearchToolName)
	if ability == nil {
		return false
	}
	// Python: manager.get(_SEARCH_TOOL_NAME) is self._search_tool.card——
	// Go AbilityManager.Get 对工具能力返回注册时存入的同一 *tool.ToolCard 指针
	//（ability_manager.go `am.tools[a.Name] = a`），可做指针同一性比较，避免
	// 外部同名工具被误判为自己的（T-12）。
	registered, ok := ability.(*tool.ToolCard)
	return ok && registered == r.searchTool.card
}

// syncSearchTool 同步搜索工具注册。Python: :211-247 _sync_search_tool
func (r *PersonalContextRail) syncSearchTool(enabled bool) {
	manager := r.abilityManager
	if manager == nil {
		return
	}
	defer func() {
		if rec := recover(); rec != nil {
			warnRail("sync search tool", fmt.Errorf("%v", rec))
		}
	}()
	if !r.ownsSearchTool(nil) {
		r.searchTool = nil
	}
	if !enabled {
		if r.searchTool != nil {
			manager.Remove(railSearchToolName)
			r.searchTool = nil
		}
		return
	}
	if manager.Get(railSearchToolName) != nil {
		return
	}
	card := &tool.ToolCard{
		BaseCard: cschema.BaseCard{
			ID:   railSearchToolName,
			Name: railSearchToolName,
			Description: "Search published PersonalContext knowledge by keywords, using the same search as the graph UI. " +
				"Returns up to 10 titles, relative paths and snippets. Join each path to context_root and use " +
				"the existing file-reading tool to read the page. Supports keywords only, not source or time filters.",
		},
		InputParams: []*cschema.Param{{
			Name: "query", Type: cschema.ParamTypeString, Description: "Non-empty search keywords.", Required: true,
		}},
	}
	searchTool := &pcsSearchTool{card: card, rail: r, toolCard: card}
	if manager.AddAbility(card, searchTool).Added {
		r.searchTool = searchTool
	}
}

// search 执行关键词搜索（Core 读面委托）。Python: :249-268 _search
func (t *pcsSearchTool) search(ctx context.Context, query string) (map[string]any, error) {
	rail := t.rail
	if !agentUseEnabled(rail.configPath) || !rail.ownsSearchTool(t.card) {
		return nil, stateError("PersonalContext Agent use is disabled or the search tool is detached")
	}
	if strings.TrimSpace(query) == "" {
		return nil, stateError("query must be a non-empty string")
	}
	results, err := personal_context.SearchContextGraph(filepath.Dir(rail.descriptionPath), strings.TrimSpace(query))
	if err != nil {
		return nil, err
	}
	// 磁盘 I/O 期间被关闭/摘除不得返回陈旧结果。
	if !agentUseEnabled(rail.configPath) || !rail.ownsSearchTool(t.card) {
		return nil, stateError("PersonalContext Agent use is disabled or the search tool is detached")
	}
	return map[string]any{"context_root": rail.contextRoot, "results": results}, nil
}

// Card 实现 tool.Tool。Python: LocalFunction(card=card)
func (t *pcsSearchTool) Card() *tool.ToolCard { return t.card }

// Invoke 实现 tool.Tool。
func (t *pcsSearchTool) Invoke(ctx context.Context, inputs map[string]any, _ ...tool.ToolOption) (map[string]any, error) {
	query, _ := inputs["query"].(string)
	return t.search(ctx, query)
}

// Stream 不支持流式调用。
func (t *pcsSearchTool) Stream(_ context.Context, _ map[string]any, _ ...tool.ToolOption) (<-chan tool.StreamChunk, error) {
	return nil, tool.ErrStreamNotSupported
}

// GetCallTimeout 沿用卡片级超时。
func (t *pcsSearchTool) GetCallTimeout(_ map[string]any, defaultTimeout float64) float64 {
	return defaultTimeout
}

// stateError 状态错误（Core STATUS_INVALID 同款）。
func stateError(message string) error {
	return fmt.Errorf("[154001] %s", message)
}
