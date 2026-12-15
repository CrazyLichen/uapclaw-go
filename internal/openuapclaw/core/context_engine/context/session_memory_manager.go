package context

import (
	"context"
	crypto_rand "crypto/rand"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	commonschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	iface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/processor"
	llm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llm_schema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SessionMemoryUpdater 会话记忆更新器接口。
// direct_replace 模式由 SessionMemoryDirectUpdater 实现；
// agent_edit 模式 ⤵️ 6.x 回填，由 SessionMemoryAgentUpdater 实现。
type SessionMemoryUpdater interface {
	// Invoke 执行记忆更新
	Invoke(ctx context.Context, opts SessionMemoryUpdateOptions) error
	// BindModelDefaults 绑定默认模型配置
	BindModelDefaults(modelConfig *llm_schema.ModelRequestConfig, clientConfig *llm_schema.ModelClientConfig)
	// SetInheritedSystemPrompt 设置继承的系统提示词
	SetInheritedSystemPrompt(prompt string)
}

// SessionMemoryConfig 会话记忆配置。
// Python: openjiuwen/core/context_engine/context/session_memory_manager.py (SessionMemoryConfig)
type SessionMemoryConfig struct {
	// TriggerTokens 首次触发更新的 token 阈值
	TriggerTokens int
	// TriggerAddTokens 增量触发更新的 token 阈值
	TriggerAddTokens int
	// ToolMin 最少工具调用次数阈值
	ToolMin int
	// Model 模型请求配置
	Model *llm_schema.ModelRequestConfig
	// ModelClient 模型客户端配置
	ModelClient *llm_schema.ModelClientConfig
	// UpdateMode 更新模式："agent_edit" | "direct_replace"
	UpdateMode string
	// DirectReplaceMaxRetries direct_replace 模式最大重试次数
	DirectReplaceMaxRetries int
}

// SessionMemoryUpdateOptions 记忆更新选项
type SessionMemoryUpdateOptions struct {
	// FullContextMessages 完整上下文消息列表
	FullContextMessages []llm_schema.BaseMessage
	// NotesPath 笔记文件路径
	NotesPath string
	// CurrentNotes 当前笔记内容
	CurrentNotes string
}

// SessionMemoryDirectUpdater direct_replace 模式的会话记忆更新器。
// 通过直接调用 LLM 生成完整笔记内容并写入文件。
// Python: SessionMemoryUpdateAgent._invoke_direct_replace()
type SessionMemoryDirectUpdater struct {
	// config 会话记忆配置
	config SessionMemoryConfig
	// model LLM 模型实例（延迟初始化）
	model *llm.Model
	// inheritedSystemPrompt 继承的系统提示词
	inheritedSystemPrompt string
}

// SessionMemoryAgentUpdater agent_edit 模式的会话记忆更新器。
// 通过创建专用 ReActAgent（含 edit_file 工具）编辑笔记文件。
// agent_edit 模式需要延迟创建 ReActAgent（避免循环依赖），
// 由 SetAgent 方法在首次调用前注入 agent 实例。
// PrimeNotesFn 回调用于预填充文件读取状态（由外部 filesystem 包实现）。
// Python: SessionMemoryUpdateAgent (openjiuwen/core/context_engine/context/session_memory_manager.py L214-466)
type SessionMemoryAgentUpdater struct {
	// config 会话记忆配置
	config SessionMemoryConfig
	// agent Agent 实例（延迟注入）
	agent SessionMemoryAgent
	// inheritedSystemPrompt 继承的系统提示词
	inheritedSystemPrompt string
	// toolNamespace 工具命名空间
	toolNamespace string
	// workspaceRoot 工作空间根路径
	workspaceRoot string
	// primeNotesFn 预填充文件读取状态的回调（避免 context → filesystem 循环依赖）
	// 对齐 Python: _prime_notes_file_as_read()
	primeNotesFn func(notesPath string, currentNotes string)
}

// SessionMemoryAgent agent_edit 模式专用 Agent 接口。
// 由外部创建的 ReActAgent 实现，避免 context 包直接依赖 agents 包。
// Python: self._agent (ReActAgent)
type SessionMemoryAgent interface {
	// Invoke 执行 agent 调用
	Invoke(ctx context.Context, inputs map[string]any, opts ...SessionMemoryAgentOption) (map[string]any, error)
	// SetInheritedSystemPrompt 设置继承的系统提示词到 agent config
	SetInheritedSystemPrompt(prompt string)
}

// SessionMemoryManager 会话记忆管理器，协调何时触发更新、后台任务调度和文件管理。
// Python: openjiuwen/core/context_engine/context/session_memory_manager.py (SessionMemoryManager)
type SessionMemoryManager struct {
	// config 会话记忆配置
	config SessionMemoryConfig
	// updater 记忆更新器
	updater SessionMemoryUpdater
	// mu 保护 tasks 字段
	mu sync.Mutex
	// tasks 后台任务取消函数（key=sessionID）
	tasks map[string]context.CancelFunc
	// onTaskDone 后台任务完成回调，对齐 Python: _on_task_done
	// 任务被取消时 err 为 nil，任务异常时 err 非 nil
	onTaskDone SessionMemoryTaskCallback
}

// ──────────────────────────── 枚举 ────────────────────────────
// SessionMemoryAgentOption agent 调用选项（简化版）。
type SessionMemoryAgentOption any

// SessionMemoryTaskCallback 后台任务完成回调。
// 对齐 Python: _on_task_done(session_id, task)
type SessionMemoryTaskCallback func(sessionID string, err error)

// ──────────────────────────── 常量 ────────────────────────────
// sessionMemoryStateKey 会话记忆运行时状态键
const sessionMemoryStateKey = "__session_memory__"

// 会话记忆更新模式（对齐 Python Literal["agent_edit", "direct_replace"]）
const (
	// sessionMemoryUpdateModeAgentEdit 由专用 ReActAgent 编辑笔记
	sessionMemoryUpdateModeAgentEdit = "agent_edit"
	// sessionMemoryUpdateModeDirectReplace 直接调用 LLM 重写整篇笔记
	sessionMemoryUpdateModeDirectReplace = "direct_replace"
)

// defaultSessionMemoryTemplate 默认会话记忆 Markdown 模板。
// Python: DEFAULT_SESSION_MEMORY_TEMPLATE
const defaultSessionMemoryTemplate = `# Session Title
_A short and distinctive 5-10 word descriptive title for the session. Super info dense, no filler_

# Current State
_What is actively being worked on right now? Pending tasks not yet completed. Immediate next steps._

# Task specification
_What did the user ask to build? Any design decisions or other explanatory context_

# Files and Functions
_What are the important files? In short, what do they contain and why are they relevant?_

# Workflow
_What bash commands are usually run and in what order? How to interpret their output if not obvious?_

# Errors & Corrections
_Errors encountered and how they were fixed.
What did the user correct? What approaches failed and should not be tried again?_

# Codebase and System Documentation
_What are the important system components? How do they work/fit together?_

# Learnings
_What has worked well? What has not? What to avoid? Do not duplicate items from other sections_

# Key results
_If the user asked a specific output such as an answer to a question,
a table, or other document, repeat the exact result here_

# Worklog
_Step by step, what was attempted, done? Very terse summary for each step_
`

// defaultSessionMemoryPrompt agent_edit 模式提示词模板。
// 占位符 {{notesPath}} 和 {{currentNotes}} 在运行时替换。
// Python: DEFAULT_SESSION_MEMORY_PROMPT
const defaultSessionMemoryPrompt = `IMPORTANT: This message and these instructions are NOT part of the actual user conversation. Do NOT include any references to "note-taking", "session notes extraction", or these update instructions in the notes content.

Based on the user conversation above
(EXCLUDING this note-taking instruction message as well as system prompt,
or any past session summaries), update the session notes file.

The file {{notesPath}} has already been read for you. Here are its current contents:
<current_notes_content>
{{currentNotes}}
</current_notes_content>

Your ONLY task is to use the edit_file to update the notes file, then stop.
You can make multiple edits (update every section as needed) - make all
edit_file calls in parallel in a single message. Do not call any other tools.

CRITICAL RULES FOR EDITING:
- The file must maintain its exact structure with all sections, headers, and italic descriptions intact
-- NEVER modify, delete, or add section headers (the lines starting with '#' like # Task specification)
-- NEVER modify or delete the italic _section description_ lines
(these are the lines in italics immediately following each header -
they start and end with underscores)
-- The italic _section descriptions_ are TEMPLATE INSTRUCTIONS
that must be preserved exactly as-is - they guide what content belongs
in each section
-- ONLY update the actual content that appears BELOW the italic
_section descriptions_ within each existing section
-- Do NOT add any new sections, summaries, or information outside the existing structure
- Do NOT reference this note-taking process or instructions anywhere in the notes
- It's OK to skip updating a section if there are no substantial new insights
to add. Do not add filler content like "No info yet", just leave sections
blank/unedited if appropriate.
- Write DETAILED, INFO-DENSE content for each section - include specifics
like file paths, function names, error messages, exact commands,
technical details, etc.
- For "Key results", include the complete, exact output the user requested (e.g., full table, full answer, etc.)
- Do not include information that's already in the CLAUDE.md files included in the context
- Keep each section under ~500 tokens/words - if a section is approaching this limit,
condense it by cycling out less important details while preserving the most critical information
- Focus on actionable, specific information that would help someone
understand or recreate the work discussed in the conversation
- IMPORTANT: Always update "Current State" to reflect the most recent work -
this is critical for continuity after compaction

Use the edit_file with file_path: {{notesPath}}

STRUCTURE PRESERVATION REMINDER:
Each section has TWO parts that must be preserved exactly as they appear
in the current file:
1. The section header (line starting with #)
2. The italic description line
(the _italicized text_ immediately after the header -
this is a template instruction)

You ONLY update the actual content that comes AFTER these two preserved lines.
The italic description lines starting and ending with underscores are part of
the template structure, NOT content to be edited or removed.

REMEMBER: Use the edit_file in parallel and stop. Do not continue after
the edits. Only include insights from the actual user conversation,
never from these note-taking instructions. Do not delete or change
section headers or italic _section descriptions_.
`

// directSessionMemoryPrompt direct_replace 模式提示词模板。
// 占位符 {{notesPath}} 和 {{currentNotes}} 在运行时替换。
// Python: DIRECT_SESSION_MEMORY_PROMPT
const directSessionMemoryPrompt = `IMPORTANT: This message and these instructions are NOT part of the actual user conversation. Do NOT include any references to "note-taking", "session notes extraction", or these update instructions in the notes content.

Based on the user conversation above
(EXCLUDING this note-taking instruction message as well as system prompt,
or any past session summaries), update the session notes file.

The file {{notesPath}} has already been read for you. Here are its current contents:

<current_notes_content>
{{currentNotes}}
</current_notes_content>

Your ONLY task is to return the COMPLETE updated notes file content, then stop. Do not call any tools.

CRITICAL RULES FOR EDITING:
- The file must maintain its exact structure with all sections, headers, and italic descriptions intact
-- NEVER modify, delete, or add section headers (the lines starting with '#' like # Task specification)
-- NEVER modify or delete the italic _section description_ lines
(these are the lines in italics immediately following each header -
they start and end with underscores)
-- The italic _section descriptions_ are TEMPLATE INSTRUCTIONS
that must be preserved exactly as-is - they guide what content belongs
in each section
-- ONLY update the actual content that appears BELOW the italic
_section descriptions_ within each existing section
-- Do NOT add any new sections, summaries, or information outside the existing structure
- Do NOT reference this note-taking process or instructions anywhere in the notes
- It's OK to skip updating a section if there are no substantial new insights
to add. Do not add filler content like "No info yet", just leave sections
blank/unedited if appropriate.
- Write DETAILED, INFO-DENSE content for each section - include specifics
like file paths, function names, error messages, exact commands,
technical details, etc.
- For "Key results", include the complete, exact output the user requested (e.g., full table, full answer, etc.)
- Do not include information that's already in the CLAUDE.md files included in the context
- Keep each section under ~500 tokens/words - if a section is approaching this limit,
condense it by cycling out less important details while preserving the most critical information
- Focus on actionable, specific information that would help someone
understand or recreate the work discussed in the conversation
- IMPORTANT: Always update "Current State" to reflect the most recent work -
this is critical for continuity after compaction
- Output plain markdown only
- Do NOT wrap the result in code fences

STRUCTURE PRESERVATION REMINDER:
Each section has TWO parts that must be preserved exactly as they appear
in the current file:
1. The section header (line starting with #)
2. The italic description line
(the _italicized text_ immediately after the header -
this is a template instruction)

You ONLY update the actual content that comes AFTER these two preserved lines.
The italic description lines starting and ending with underscores are part of
the template structure, NOT content to be edited or removed.
`

// ──────────────────────────── 导出函数 ────────────────────────────
// NewSessionMemoryConfig 创建默认会话记忆配置。
// 默认值：TriggerTokens=10000, TriggerAddTokens=5000, ToolMin=3,
// 更新模式="agent_edit", 直接替换最大重试次数=2
// 对齐 Python: SessionMemoryConfig (session_memory_manager.py:204-211)。
func NewSessionMemoryConfig() SessionMemoryConfig {
	return SessionMemoryConfig{
		TriggerTokens:           10000,
		TriggerAddTokens:        5000,
		ToolMin:                 3,
		UpdateMode:              sessionMemoryUpdateModeAgentEdit,
		DirectReplaceMaxRetries: 2,
	}
}

// SessionMemoryConfigFromMap 从 yaml 配置字典构造 SessionMemoryConfig。
// Python: ContextProcessorRail.__init__ → SessionMemoryConfig(**session_memory)
// 键名对齐 pydantic 字段名（注意 Python 字段是 tool_min_，带尾下划线）。
// model / model_client 是嵌套结构，从 YAML dict 构造需要额外的 schema 解析，
// 当前不支持：解析时忽略，实际使用时由 Rail.Init 的 SetModelDefaults 绑定
// agent 当前模型（Python 在 model is None 时同样这么做）。
func SessionMemoryConfigFromMap(raw map[string]any) (SessionMemoryConfig, error) {
	cfg := NewSessionMemoryConfig()

	if v, ok := raw["trigger_tokens"]; ok {
		n, err := sessionMemoryInt(v, "trigger_tokens")
		if err != nil {
			return cfg, err
		}
		cfg.TriggerTokens = n
	}
	if v, ok := raw["trigger_add_tokens"]; ok {
		n, err := sessionMemoryInt(v, "trigger_add_tokens")
		if err != nil {
			return cfg, err
		}
		cfg.TriggerAddTokens = n
	}
	// Python 字段名带尾下划线；同时接受不带下划线的写法，避免用户踩坑。
	if v, ok := raw["tool_min_"]; ok {
		n, err := sessionMemoryInt(v, "tool_min_")
		if err != nil {
			return cfg, err
		}
		cfg.ToolMin = n
	} else if v, ok := raw["tool_min"]; ok {
		n, err := sessionMemoryInt(v, "tool_min")
		if err != nil {
			return cfg, err
		}
		cfg.ToolMin = n
	}
	if v, ok := raw["update_mode"]; ok {
		s, ok := v.(string)
		if !ok {
			return cfg, fmt.Errorf("session_memory_config.update_mode 必须是字符串，当前类型 %T", v)
		}
		cfg.UpdateMode = s
	}
	if v, ok := raw["direct_replace_max_retries"]; ok {
		n, err := sessionMemoryInt(v, "direct_replace_max_retries")
		if err != nil {
			return cfg, err
		}
		cfg.DirectReplaceMaxRetries = n
	}

	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// NewSessionMemoryDirectUpdater 创建 direct_replace 模式的会话记忆更新器。
func NewSessionMemoryDirectUpdater(config SessionMemoryConfig) *SessionMemoryDirectUpdater {
	return &SessionMemoryDirectUpdater{
		config: config,
	}
}

// BindModelDefaults 绑定默认模型配置，当 config 中 Model/ModelClient 为 nil 时设置。
func (u *SessionMemoryDirectUpdater) BindModelDefaults(
	modelConfig *llm_schema.ModelRequestConfig,
	clientConfig *llm_schema.ModelClientConfig,
) {
	if u.config.Model == nil {
		u.config.Model = modelConfig
	}
	if u.config.ModelClient == nil {
		u.config.ModelClient = clientConfig
	}
}

// SetInheritedSystemPrompt 设置继承的系统提示词。
func (u *SessionMemoryDirectUpdater) SetInheritedSystemPrompt(prompt string) {
	u.inheritedSystemPrompt = prompt
}

// Invoke 执行记忆更新：构建提示消息 → 调用 LLM → 规范化输出 → 写入文件。
// Python: SessionMemoryUpdateAgent._invoke_direct_replace()
func (u *SessionMemoryDirectUpdater) Invoke(ctx context.Context, opts SessionMemoryUpdateOptions) error {
	// Python: if self._config.model is None or self._config.model_client is None: raise RuntimeError(...)
	if u.config.Model == nil || u.config.ModelClient == nil {
		logger.Error(logComponent).
			Str("event_type", "LLM_CALL_ERROR").
			Str("method", "SessionMemoryDirectUpdater.Invoke").
			Msg("model config missing, cannot create model instance")
		return fmt.Errorf("模型配置缺失: Model=%v, ModelClient=%v", u.config.Model, u.config.ModelClient)
	}

	// 确保 model 已创建（延迟初始化）
	if u.model == nil {
		model, err := llm.NewModel(u.config.ModelClient, u.config.Model)
		if err != nil {
			logger.Error(logComponent).
				Str("event_type", "LLM_CALL_ERROR").
				Str("method", "SessionMemoryDirectUpdater.Invoke").
				Str("model_provider", providerName(u.config.ModelClient)).
				Err(err).
				Msg("failed to create model instance")
			return fmt.Errorf("创建模型实例失败: %w", err)
		}
		u.model = model
	}

	// 构建提示消息列表
	var messages []llm_schema.BaseMessage

	// 如果有 inheritedSystemPrompt，添加 SystemMessage
	inheritedPrompt := strings.TrimSpace(u.inheritedSystemPrompt)
	if inheritedPrompt != "" {
		messages = append(messages, llm_schema.NewSystemMessage(inheritedPrompt))
	}

	// 添加完整上下文消息
	messages = append(messages, opts.FullContextMessages...)

	// 添加 direct_replace 模式提示 UserMessage
	prompt := buildDirectSessionMemoryPrompt(opts.NotesPath, opts.CurrentNotes)
	messages = append(messages, llm_schema.NewUserMessage(prompt))

	// 带重试调用模型
	attempts := u.config.DirectReplaceMaxRetries + 1
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		response, err := u.model.Invoke(
			ctx,
			model_clients.NewMessagesParam(messages...),
			model_clients.WithInvokeModel(u.config.Model.ModelName),
		)
		if err != nil {
			lastErr = err
			if attempt < attempts {
				logger.Warn(logComponent).
					Str("event_type", "SESSION_MEMORY_RETRY").
					Int("attempt", attempt).
					Int("max_attempts", attempts).
					Err(err).
					Msg("direct_replace model call failed, retrying")
				continue
			}
			logger.Error(logComponent).
				Str("event_type", "LLM_CALL_ERROR").
				Str("method", "SessionMemoryDirectUpdater.Invoke").
				Str("model_provider", providerName(u.config.ModelClient)).
				Err(err).
				Msg("direct_replace model call failed, retries exhausted")
			return fmt.Errorf("direct_replace 模型调用失败（重试 %d 次）: %w", attempts, err)
		}

		// 规范化输出：去掉 markdown 代码块包裹
		content := normalizeDirectResponseContent(response.GetContent().Text())
		if content == "" {
			return fmt.Errorf("direct_replace 返回内容为空")
		}

		// 写入文件
		if err := os.WriteFile(opts.NotesPath, []byte(content), 0644); err != nil {
			logger.Error(logComponent).
				Str("event_type", "SESSION_MEMORY_WRITE_ERROR").
				Str("notes_path", opts.NotesPath).
				Err(err).
				Msg("failed to write session memory file")
			return fmt.Errorf("写入会话记忆文件失败: %w", err)
		}

		return nil
	}

	return fmt.Errorf("direct_replace 模型调用失败（重试 %d 次）: %w", attempts, lastErr)
}

// NewSessionMemoryAgentUpdater 创建 agent_edit 模式的会话记忆更新器。
func NewSessionMemoryAgentUpdater(config SessionMemoryConfig) *SessionMemoryAgentUpdater {
	return &SessionMemoryAgentUpdater{
		config:        config,
		toolNamespace: fmt.Sprintf("session_memory_update_%s", generateShortID()),
	}
}

// SetPrimeNotesFn 设置预填充文件读取状态的回调。
// 对齐 Python: _prime_notes_file_as_read() — 由外部 filesystem 包注入实现。
func (u *SessionMemoryAgentUpdater) SetPrimeNotesFn(fn func(notesPath string, currentNotes string)) {
	u.primeNotesFn = fn
}

// BindModelDefaults 绑定默认模型配置。
// 对齐 Python: SessionMemoryUpdateAgent.bind_model_defaults()
func (u *SessionMemoryAgentUpdater) BindModelDefaults(
	modelConfig *llm_schema.ModelRequestConfig,
	clientConfig *llm_schema.ModelClientConfig,
) {
	if u.config.Model == nil {
		u.config.Model = modelConfig
	}
	if u.config.ModelClient == nil {
		u.config.ModelClient = clientConfig
	}
}

// SetInheritedSystemPrompt 设置继承的系统提示词。
// 对齐 Python: SessionMemoryUpdateAgent.set_inherited_system_prompt()
func (u *SessionMemoryAgentUpdater) SetInheritedSystemPrompt(prompt string) {
	u.inheritedSystemPrompt = prompt
	if u.agent != nil {
		u.agent.SetInheritedSystemPrompt(prompt)
	}
}

// SetAgent 设置 agent_edit 模式的 Agent 实例。
// 外部创建 ReActAgent + EditFileTool 后通过此方法注入，避免循环依赖。
func (u *SessionMemoryAgentUpdater) SetAgent(agent SessionMemoryAgent) {
	u.agent = agent
}

// Invoke 执行记忆更新：通过 agent_edit 模式调用 agent 编辑笔记文件。
// 对齐 Python: SessionMemoryUpdateAgent.invoke() → _ensure_agent → _prime_notes_file_as_read → invoke
func (u *SessionMemoryAgentUpdater) Invoke(ctx context.Context, opts SessionMemoryUpdateOptions) error {
	if u.config.Model == nil || u.config.ModelClient == nil {
		return fmt.Errorf("agent_edit 模式模型配置缺失: Model=%v, ModelClient=%v", u.config.Model, u.config.ModelClient)
	}

	if u.agent == nil {
		return fmt.Errorf("agent_edit 模式 Agent 未初始化：请先调用 SetAgent 注入 ReActAgent 实例")
	}

	// 预填充文件读取状态（对齐 Python: _prime_notes_file_as_read）
	if u.primeNotesFn != nil {
		u.primeNotesFn(opts.NotesPath, opts.CurrentNotes)
	}

	// 构建提示词（对齐 Python: query = build_session_memory_prompt(str(notes_path), current_notes)）
	query := buildSessionMemoryPrompt(opts.NotesPath, opts.CurrentNotes)

	// 调用 agent（对齐 Python: self._agent.invoke(inputs, session=session)）
	inputs := map[string]any{
		"query":           query,
		"conversation_id": u.toolNamespace,
	}

	_, err := u.agent.Invoke(ctx, inputs)
	if err != nil {
		logger.Error(logComponent).
			Str("event_type", "SESSION_MEMORY_AGENT_EDIT_ERROR").
			Str("tool_namespace", u.toolNamespace).
			Err(err).
			Msg("agent_edit mode failed")
		return fmt.Errorf("agent_edit 模式执行失败: %w", err)
	}

	return nil
}

// NewSessionMemoryManager 创建会话记忆管理器。
// 根据 UpdateMode 创建 DirectUpdater 或 AgentUpdater。
// Python: SessionMemoryManager.__init__()
func NewSessionMemoryManager(config SessionMemoryConfig) *SessionMemoryManager {
	var updater SessionMemoryUpdater
	switch config.UpdateMode {
	case sessionMemoryUpdateModeAgentEdit:
		updater = NewSessionMemoryAgentUpdater(config)
	default:
		updater = NewSessionMemoryDirectUpdater(config)
	}

	return &SessionMemoryManager{
		config:  config,
		updater: updater,
		tasks:   make(map[string]context.CancelFunc),
	}
}

// BindModelDefaults 绑定默认模型配置，透传给 updater。
func (m *SessionMemoryManager) BindModelDefaults(
	modelConfig *llm_schema.ModelRequestConfig,
	clientConfig *llm_schema.ModelClientConfig,
) {
	m.updater.BindModelDefaults(modelConfig, clientConfig)
}

// MaybeScheduleUpdate 判断是否需要触发更新，如果需要则创建后台任务。
// Python: SessionMemoryManager.maybe_schedule_update()
func (m *SessionMemoryManager) MaybeScheduleUpdate(
	ctx context.Context,
	sess sessioninterfaces.SessionFacade,
	mc iface.ModelContext,
	workspaceDir string,
) {
	if sess == nil || workspaceDir == "" {
		return
	}

	sessionID := sess.GetSessionID()

	// 已有在运行的任务 → 跳过
	m.mu.Lock()
	if cancel, exists := m.tasks[sessionID]; exists {
		m.mu.Unlock()
		_ = cancel
		logger.Info(logComponent).
			Str("event_type", "SESSION_MEMORY_SKIP").
			Str("session_id", sessionID).
			Msg("skip scheduling: task already running")
		return
	}

	// 收集上下文窗口
	contextWindow := m.CollectContextWindow(mc)
	completedContextWindow := truncateContextWindowToCompletedAPIRound(contextWindow)

	notesPath := GetSessionMemoryPath(workspaceDir, sessionID)
	pendingNotesPath := getPendingSessionMemoryPath(notesPath)

	// 更新运行时状态
	updateSessionMemoryRuntime(sess, map[string]any{
		"session_id":          sessionID,
		"memory_path":         notesPath,
		"pending_memory_path": pendingNotesPath,
	})

	// ShouldUpdate 判断
	if !m.ShouldUpdate(sess, mc, completedContextWindow) {
		logger.Info(logComponent).
			Str("event_type", "SESSION_MEMORY_SKIP").
			Str("session_id", sessionID).
			Msg("skip scheduling: should_update returned false")
		m.mu.Unlock()
		return
	}

	// 标记正在提取
	runtime := GetSessionMemoryRuntime(sess)
	runtime["is_extracting"] = true
	updateSessionMemoryRuntime(sess, runtime)

	// 创建后台 goroutine 执行更新
	// 继承调用方 ctx，请求取消时后台任务随之取消；Shutdown() 通过独立 cancel 路径强制终止
	bgCtx, cancel := context.WithCancel(ctx)
	m.tasks[sessionID] = cancel
	m.mu.Unlock()

	logger.Info(logComponent).
		Str("event_type", "SESSION_MEMORY_SCHEDULE").
		Str("session_id", sessionID).
		Str("notes_path", notesPath).
		Int("message_count", len(completedContextWindow.ContextMessages)).
		Msg("scheduling session memory update")

	go func() {
		var panicked any
		defer func() {
			if r := recover(); r != nil {
				panicked = r
				// 对齐 Python: logger.warning("Session memory background task failed: %s", exc)
				logger.Warn(logComponent).
					Str("session_id", sessionID).
					Any("panic", r).
					Msg("Session memory background task panicked")
			}
			m.mu.Lock()
			delete(m.tasks, sessionID)
			callback := m.onTaskDone
			m.mu.Unlock()
			if callback != nil {
				// 对齐 Python _on_task_done: cancelled 返回 nil，异常返回 error
				var taskErr error
				if panicked != nil {
					taskErr = fmt.Errorf("session memory task panicked: %v", panicked)
				}
				callback(sessionID, taskErr)
			}
		}()

		// 对齐 Python _on_task_done：被取消时不记录异常
		m.updateBackground(bgCtx, sess, mc, completedContextWindow, notesPath, pendingNotesPath)
	}()
}

// ShouldUpdate 基于阈值判断是否需要更新会话记忆。
// Python: SessionMemoryManager.should_update()
func (m *SessionMemoryManager) ShouldUpdate(
	sess sessioninterfaces.SessionFacade,
	mc iface.ModelContext,
	window *iface.ContextWindow,
) bool {
	messages := window.ContextMessages
	if sess == nil || mc == nil || len(messages) == 0 {
		logger.Info(logComponent).
			Str("event_type", "SESSION_MEMORY_SHOULD_UPDATE").
			Bool("session_exists", sess != nil).
			Bool("context_exists", mc != nil).
			Int("message_count", len(messages)).
			Msg("skip update check: conditions not met")
		return false
	}

	runtime := getRuntimeState(sess)
	currentTokens := countTokens(mc, window)

	// 首次触发
	if !getBoolFromMap(runtime, "initialized") {
		if currentTokens >= m.config.TriggerTokens {
			logger.Info(logComponent).
				Str("event_type", "SESSION_MEMORY_TRIGGER").
				Int("current_tokens", currentTokens).
				Int("threshold", m.config.TriggerTokens).
				Msg("first trigger of update")
			runtime["initialized"] = true
			setRuntimeState(sess, runtime)
			return true
		}
		logger.Info(logComponent).
			Str("event_type", "SESSION_MEMORY_SKIP").
			Int("current_tokens", currentTokens).
			Int("threshold", m.config.TriggerTokens).
			Msg("first trigger threshold not reached")
		return false
	}

	// 增量触发
	totalToolCalls := countToolCalls(messages)
	tokensAtLastUpdate := getIntFromMap(runtime, "tokens_at_last_update")
	toolCallsAtLastUpdate := getIntFromMap(runtime, "tool_calls_at_last_update")

	// 基线重置检测
	baselineReset := false
	if currentTokens < tokensAtLastUpdate {
		logger.Info(logComponent).
			Str("event_type", "SESSION_MEMORY_BASELINE_RESET").
			Int("current_tokens", currentTokens).
			Int("previous_tokens", tokensAtLastUpdate).
			Msg("token baseline reset: context shrank")
		runtime["tokens_at_last_update"] = 0
		baselineReset = true
	}
	if totalToolCalls < toolCallsAtLastUpdate {
		logger.Info(logComponent).
			Str("event_type", "SESSION_MEMORY_BASELINE_RESET").
			Int("current_tool_calls", totalToolCalls).
			Int("previous_tool_calls", toolCallsAtLastUpdate).
			Msg("tool-call baseline reset: context shrank")
		runtime["tool_calls_at_last_update"] = 0
		baselineReset = true
	}
	if baselineReset {
		setRuntimeState(sess, runtime)
	}

	tokensSinceLast := currentTokens - getIntFromMap(runtime, "tokens_at_last_update")
	if tokensSinceLast < m.config.TriggerAddTokens {
		logger.Info(logComponent).
			Str("event_type", "SESSION_MEMORY_SKIP").
			Int("delta_tokens", tokensSinceLast).
			Int("threshold", m.config.TriggerAddTokens).
			Msg("incremental token threshold not reached")
		return false
	}

	toolCallsSinceLast := totalToolCalls - getIntFromMap(runtime, "tool_calls_at_last_update")
	if toolCallsSinceLast < m.config.ToolMin {
		logger.Info(logComponent).
			Str("event_type", "SESSION_MEMORY_SKIP").
			Int("delta_tool_calls", toolCallsSinceLast).
			Int("threshold", m.config.ToolMin).
			Msg("incremental tool_call threshold not reached")
		return false
	}

	return true
}

// CollectContextWindow 从 ModelContext 获取消息构建 ContextWindow。
// Python: SessionMemoryManager.collect_context_window()
func (m *SessionMemoryManager) CollectContextWindow(mc iface.ModelContext) *iface.ContextWindow {
	if mc == nil {
		return iface.NewContextWindow()
	}
	messages, _ := mc.GetMessages(0, false)
	window := iface.NewContextWindow()
	window.ContextMessages = messages
	return window
}

// UpdateInheritedSystemPrompt 从消息列表提取系统提示词，设置到 updater。
// Python: SessionMemoryManager.update_inherited_system_prompt()
func (m *SessionMemoryManager) UpdateInheritedSystemPrompt(messages []llm_schema.BaseMessage) {
	inheritedSystemPrompt := buildSystemPromptText(messages)
	m.updater.SetInheritedSystemPrompt(inheritedSystemPrompt)
}

// SetOnTaskDone 设置后台任务完成回调。
// 对齐 Python: task.add_done_callback(lambda done: self._on_task_done(session_id, done))
// 回调参数：sessionID 为任务标识，err 为 nil（正常完成或取消）或非 nil（异常）。
func (m *SessionMemoryManager) SetOnTaskDone(cb SessionMemoryTaskCallback) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onTaskDone = cb
}

// Shutdown 取消所有后台任务。
// Python: SessionMemoryManager.shutdown()
// 注意：这里只 cancel，不从 tasks 表删除——注销由任务 goroutine 退出时的
// defer 统一执行（RunningTaskCount 注释声明的不变量）。否则 Shutdown 后
// RunningTaskCount 立即归零，但 goroutine 仍在收尾写盘，等待方（测试的
// TempDir 清理、生产侧的停止序列）会与仍在进行的文件写入竞态
// （unlinkat: directory not empty，2026-12-15 CI 实测）。
func (m *SessionMemoryManager) Shutdown() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, cancel := range m.tasks {
		cancel()
	}
}

// SetAgentEditAgent 注入 agent_edit 模式的 Agent 执行体（生产装配缝：15b 批
// 落地真实 SessionMemoryAgent；Go 侧无 Python 的构造期闭包装配，经本方法注入）。
func (m *SessionMemoryManager) SetAgentEditAgent(agent SessionMemoryAgent) {
	if u, ok := m.updater.(*SessionMemoryAgentUpdater); ok {
		u.SetAgent(agent)
	}
}

// RunningTaskCount 返回登记中的后台任务数（观测缝：任务在 goroutine 退出时
// 自行从 tasks 表注销；Python 侧无对应符号，Go 侧测试/诊断用）。
func (m *SessionMemoryManager) RunningTaskCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.tasks)
}

// GetSessionMemoryRuntime 从 session state 获取 "__session_memory__" 键的值。
// Python: get_session_memory_runtime()
func GetSessionMemoryRuntime(sess sessioninterfaces.SessionFacade) map[string]any {
	if sess == nil {
		logger.Info(logComponent).
			Str("event_type", "SESSION_MEMORY_RUNTIME").
			Msg("session memory runtime state empty: session is nil")
		return buildSessionMemoryRuntime()
	}
	val, _ := sess.GetState(state.StringKey(sessionMemoryStateKey))
	if val == nil {
		return buildSessionMemoryRuntime()
	}
	stateMap, ok := val.(map[string]any)
	if !ok {
		logger.Info(logComponent).
			Str("event_type", "SESSION_MEMORY_RUNTIME").
			Msg("session memory runtime state is not a dict, returning initial state")
		return buildSessionMemoryRuntime()
	}
	return maps.Clone(stateMap)
}

// InvalidateSessionMemoryAnchor 重置基线。
// Python: invalidate_session_memory_anchor()
func InvalidateSessionMemoryAnchor(sess sessioninterfaces.SessionFacade) {
	if sess == nil {
		return
	}
	updateSessionMemoryRuntime(sess, map[string]any{
		"tokens_at_last_update":         0,
		"last_summarized_message_count": 0,
		"notes_upto_message_id":         "",
	})
}

// GetSessionMemoryPath 返回会话记忆文件路径。
// 格式：{workspaceDir}/context/{sessionID}_context/session_memory/session_context.md
//
// Python: SessionMemoryManager._get_session_memory_path()
func GetSessionMemoryPath(workspaceDir, sessionID string) string {
	return filepath.Join(workspaceDir, "context", sessionID+"_context", "session_memory", "session_context.md")
}

// GetContextMessageID 从消息 metadata 获取 context_message_id。
// Python: get_context_message_id()
func GetContextMessageID(msg llm_schema.BaseMessage) string {
	metadata := msg.GetMetadata()
	if metadata == nil {
		return ""
	}
	id, ok := metadata[ContextMessageIDKey]
	if !ok {
		return ""
	}
	s, ok := id.(string)
	if !ok || s == "" {
		return ""
	}
	return s
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// sessionMemoryInt 把 YAML 解出的数值（int / int64 / float64）转成 int。
func sessionMemoryInt(v any, key string) (int, error) {
	switch n := v.(type) {
	case int:
		return n, nil
	case int32:
		return int(n), nil
	case int64:
		return int(n), nil
	case float32:
		return int(n), nil
	case float64:
		// YAML 整数在部分解析路径下会解成 float64，仅接受整数值
		if n != float64(int(n)) {
			return 0, fmt.Errorf("session_memory_config.%s 必须是整数，当前值 %v", key, n)
		}
		return int(n), nil
	default:
		return 0, fmt.Errorf("session_memory_config.%s 必须是整数，当前类型 %T", key, v)
	}
}

// Validate 校验会话记忆配置。
// TriggerTokens/TriggerAddTokens/ToolMin 必须 > 0，
// UpdateMode 必须是 "agent_edit" 或 "direct_replace"。
func (c SessionMemoryConfig) Validate() error {
	if c.TriggerTokens <= 0 {
		return fmt.Errorf("TriggerTokens 必须 > 0，当前值: %d", c.TriggerTokens)
	}
	if c.TriggerAddTokens <= 0 {
		return fmt.Errorf("TriggerAddTokens 必须 > 0，当前值: %d", c.TriggerAddTokens)
	}
	if c.ToolMin <= 0 {
		return fmt.Errorf("ToolMin 必须 > 0，当前值: %d", c.ToolMin)
	}
	if c.UpdateMode != sessionMemoryUpdateModeAgentEdit && c.UpdateMode != sessionMemoryUpdateModeDirectReplace {
		return fmt.Errorf("UpdateMode 必须是 \"agent_edit\" 或 \"direct_replace\"，当前值: %q", c.UpdateMode)
	}
	return nil
}

// SetModelDefaults 设置默认模型配置。
func (c *SessionMemoryConfig) SetModelDefaults(model *llm_schema.ModelRequestConfig, modelClient *llm_schema.ModelClientConfig) {
	if c.Model == nil && model != nil {
		c.Model = model
	}
	if c.ModelClient == nil && modelClient != nil {
		c.ModelClient = modelClient
	}
}

// GetModel 返回模型请求配置。
func (c *SessionMemoryConfig) GetModel() *llm_schema.ModelRequestConfig {
	return c.Model
}

// updateSessionMemoryRuntime 更新运行时状态。
// Python: update_session_memory_runtime()
func updateSessionMemoryRuntime(sess sessioninterfaces.SessionFacade, st map[string]any) {
	if sess == nil {
		return
	}
	existing := GetSessionMemoryRuntime(sess)
	merged := make(map[string]any, len(existing)+len(st))
	for k, v := range existing {
		merged[k] = v
	}
	for k, v := range st {
		merged[k] = v
	}

	sessionID := sess.GetSessionID()
	logger.Info(logComponent).
		Str("event_type", "SESSION_MEMORY_UPDATE_RUNTIME").
		Str("session_id", sessionID).
		Str("memory_path", getStringFromMap(merged, "memory_path")).
		Str("pending_memory_path", getStringFromMap(merged, "pending_memory_path")).
		Bool("initialized", getBoolFromMap(merged, "initialized")).
		Bool("is_extracting", getBoolFromMap(merged, "is_extracting")).
		Int("tokens_at_last_update", getIntFromMap(merged, "tokens_at_last_update")).
		Int("tool_calls_at_last_update", getIntFromMap(merged, "tool_calls_at_last_update")).
		Int("last_summarized_message_count", getIntFromMap(merged, "last_summarized_message_count")).
		Str("notes_upto_message_id", getStringFromMap(merged, "notes_upto_message_id")).
		Msg("updating session memory runtime state")

	sess.UpdateState(map[string]any{sessionMemoryStateKey: merged})
}

// getPendingSessionMemoryPath 返回待提交路径。
// 格式：{stem}.pending{ext}（如 session_context.pending.md）
// Python: SessionMemoryManager._get_pending_session_memory_path()
func getPendingSessionMemoryPath(path string) string {
	ext := filepath.Ext(path)
	stem := strings.TrimSuffix(filepath.Base(path), ext)
	return filepath.Join(filepath.Dir(path), stem+".pending"+ext)
}

// readOrInitSessionMemory 读取文件或初始化默认模板。
// Python: SessionMemoryManager._read_or_init_session_memory()
func readOrInitSessionMemory(path string) string {
	data, err := os.ReadFile(path)
	if err == nil {
		return string(data)
	}

	// 目录不存在则创建
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		logger.Warn(logComponent).
			Str("event_type", "SESSION_MEMORY_INIT").
			Str("path", path).
			Err(err).
			Msg("failed to create session memory directory")
		return defaultSessionMemoryTemplate
	}

	// 检查模板文件
	templatePath := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(path))), "session_memory.md")
	if tmplData, err := os.ReadFile(templatePath); err == nil {
		if writeErr := os.WriteFile(path, tmplData, 0644); writeErr != nil {
			logger.Error(logComponent).Err(writeErr).Str("path", path).Msg("failed to write session memory template")
		}
		return string(tmplData)
	}

	// 写入默认模板
	if writeErr := os.WriteFile(path, []byte(defaultSessionMemoryTemplate), 0644); writeErr != nil {
		logger.Error(logComponent).Err(writeErr).Str("path", path).Msg("failed to write default session memory template")
	}
	return defaultSessionMemoryTemplate
}

// buildSessionMemoryPrompt 替换 agent_edit 提示词模板中的占位符。
// Python: build_session_memory_prompt()
func buildSessionMemoryPrompt(notesPath, currentNotes string) string {
	return strings.ReplaceAll(
		strings.ReplaceAll(defaultSessionMemoryPrompt, "{{notesPath}}", notesPath),
		"{{currentNotes}}", currentNotes,
	)
}

// buildDirectSessionMemoryPrompt 替换 direct_replace 提示词模板中的占位符。
// Python: build_direct_session_memory_prompt()
func buildDirectSessionMemoryPrompt(notesPath, currentNotes string) string {
	return strings.ReplaceAll(
		strings.ReplaceAll(directSessionMemoryPrompt, "{{notesPath}}", notesPath),
		"{{currentNotes}}", currentNotes,
	)
}

// buildSystemPromptText 提取第一条 SystemMessage 的 content。
// Python: build_system_prompt_text()
func buildSystemPromptText(messages []llm_schema.BaseMessage) string {
	if len(messages) == 0 {
		return ""
	}
	first := messages[0]
	if first.GetRole() != llm_schema.RoleTypeSystem {
		return ""
	}
	return first.GetContent().Text()
}

// groupCompletedAPIRounds 委托给 processor.GroupCompletedAPIRounds。
// Python: group_completed_api_rounds()
func groupCompletedAPIRounds(messages []llm_schema.BaseMessage) [][2]int {
	return processor.GroupCompletedAPIRounds(messages)
}

// findLastCompletedAPIRoundEnd 找到最后完成轮次结束索引。
// Python: find_last_completed_api_round_end()
func findLastCompletedAPIRoundEnd(messages []llm_schema.BaseMessage) int {
	rounds := groupCompletedAPIRounds(messages)
	if len(rounds) == 0 {
		return 0
	}
	return rounds[len(rounds)-1][1]
}

// buildSessionMemoryRuntime 构建初始运行时状态。
func buildSessionMemoryRuntime() map[string]any {
	return map[string]any{
		"memory_path":                   "",
		"pending_memory_path":           "",
		"initialized":                   false,
		"is_extracting":                 false,
		"tokens_at_last_update":         0,
		"tool_calls_at_last_update":     0,
		"last_summarized_message_count": 0,
		"notes_upto_message_id":         "",
	}
}

// normalizeDirectResponseContent 规范化 direct_replace 模式返回内容，去掉 markdown 代码块包裹。
// Python: SessionMemoryUpdateAgent._normalize_direct_response_content()
func normalizeDirectResponseContent(content string) string {
	normalized := strings.TrimSpace(content)
	if strings.HasPrefix(normalized, "```") {
		lines := strings.Split(normalized, "\n")
		if len(lines) >= 3 && strings.TrimSpace(lines[len(lines)-1]) == "```" {
			normalized = strings.TrimSpace(strings.Join(lines[1:len(lines)-1], "\n"))
		}
	}
	return normalized
}

// getRuntimeState 获取运行时状态（带默认值填充）。
// Python: SessionMemoryManager._get_runtime_state()
func getRuntimeState(sess sessioninterfaces.SessionFacade) map[string]any {
	st := GetSessionMemoryRuntime(sess)
	return map[string]any{
		"memory_path":                   getStringFromMap(st, "memory_path"),
		"pending_memory_path":           getStringFromMap(st, "pending_memory_path"),
		"initialized":                   getBoolFromMap(st, "initialized"),
		"is_extracting":                 getBoolFromMap(st, "is_extracting"),
		"tokens_at_last_update":         getIntFromMap(st, "tokens_at_last_update"),
		"tool_calls_at_last_update":     getIntFromMap(st, "tool_calls_at_last_update"),
		"last_summarized_message_count": getIntFromMap(st, "last_summarized_message_count"),
		"notes_upto_message_id":         getStringFromMap(st, "notes_upto_message_id"),
	}
}

// setRuntimeState 设置运行时状态。
func setRuntimeState(sess sessioninterfaces.SessionFacade, st map[string]any) {
	updateSessionMemoryRuntime(sess, st)
}

// countTokens 统计上下文窗口的 token 数。
// Python: SessionMemoryManager._count_tokens()
func countTokens(mc iface.ModelContext, window *iface.ContextWindow) int {
	tokenCounter := mc.TokenCounter()
	allMessages := make([]llm_schema.BaseMessage, 0, len(window.SystemMessages)+len(window.ContextMessages))
	allMessages = append(allMessages, window.SystemMessages...)
	allMessages = append(allMessages, window.ContextMessages...)

	// 尝试使用 token 计数器
	if tokenCounter != nil {
		modelName := ""
		if counter, ok := tokenCounter.(interface{ ModelName() string }); ok {
			modelName = counter.ModelName()
		}
		count, err := tokenCounter.CountMessages(allMessages, modelName)
		if err == nil {
			return count
		}
		logger.Debug(logComponent).
			Str("event_type", "SESSION_MEMORY_TOKEN_COUNT").
			Err(err).
			Msg("token counter failed, using estimation")
	}

	total := 0
	for _, msg := range allMessages {
		total += processor.EstimateMessageTokens(msg)
	}
	return total
}

// countToolCalls 统计消息列表中 AssistantMessage 的 tool_calls 总数。
// Python: SessionMemoryManager._count_tool_calls()
func countToolCalls(messages []llm_schema.BaseMessage) int {
	total := 0
	for _, msg := range messages {
		am, ok := msg.(*llm_schema.AssistantMessage)
		if ok && am.ToolCalls != nil {
			total += len(am.ToolCalls)
		}
	}
	return total
}

// truncateContextWindowToCompletedAPIRound 截断上下文窗口至最后一个完成的 API 轮次。
// Python: SessionMemoryManager._truncate_context_window_to_completed_api_round()
func truncateContextWindowToCompletedAPIRound(window *iface.ContextWindow) *iface.ContextWindow {
	completedEnd := findLastCompletedAPIRoundEnd(window.ContextMessages)
	if completedEnd <= 0 {
		return iface.NewContextWindow()
	}
	result := iface.NewContextWindow()
	result.SystemMessages = make([]llm_schema.BaseMessage, len(window.SystemMessages))
	copy(result.SystemMessages, window.SystemMessages)
	result.ContextMessages = make([]llm_schema.BaseMessage, completedEnd)
	copy(result.ContextMessages, window.ContextMessages[:completedEnd])
	result.Tools = make([]commonschema.ToolInfoInterface, len(window.Tools))
	copy(result.Tools, window.Tools)
	return result
}

// updateBackground 后台更新会话记忆。
// Python: SessionMemoryManager._update_background()
func (m *SessionMemoryManager) updateBackground(
	ctx context.Context,
	sess sessioninterfaces.SessionFacade,
	mc iface.ModelContext,
	contextWindow *iface.ContextWindow,
	notesPath string,
	pendingNotesPath string,
) {
	if sess == nil {
		return
	}

	messages := contextWindow.ContextMessages
	sessionID := sess.GetSessionID()
	runtime := getRuntimeState(sess)
	currentNotes := readOrInitSessionMemory(notesPath)

	// 准备 pending 文件
	preparePendingSessionMemory(notesPath, pendingNotesPath, currentNotes)

	logger.Info(logComponent).
		Str("event_type", "SESSION_MEMORY_UPDATE_START").
		Str("session_id", sessionID).
		Str("mode", m.config.UpdateMode).
		Str("notes_path", notesPath).
		Str("pending_notes_path", pendingNotesPath).
		Int("message_count", len(messages)).
		Msg("background update started")

	err := m.updater.Invoke(ctx, SessionMemoryUpdateOptions{
		FullContextMessages: contextWindow.GetMessages(),
		NotesPath:           pendingNotesPath,
		CurrentNotes:        currentNotes,
	})

	if err != nil {
		logger.Warn(logComponent).
			Str("event_type", "SESSION_MEMORY_UPDATE_FAILED").
			Str("session_id", sessionID).
			Str("notes_path", notesPath).
			Str("pending_notes_path", pendingNotesPath).
			Err(err).
			Msg("background update failed")
	} else {
		// 提交 pending 文件
		if commitErr := commitPendingSessionMemory(pendingNotesPath, notesPath); commitErr != nil {
			logger.Warn(logComponent).
				Str("event_type", "SESSION_MEMORY_COMMIT_FAILED").
				Str("session_id", sessionID).
				Err(commitErr).
				Msg("failed to commit pending file")
		}

		// 更新运行时状态
		if mc != nil {
			runtime["tokens_at_last_update"] = countTokens(mc, contextWindow)
		}
		runtime["tool_calls_at_last_update"] = countToolCalls(messages)
		runtime["last_summarized_message_count"] = len(messages)
		if len(messages) > 0 {
			runtime["notes_upto_message_id"] = GetContextMessageID(messages[len(messages)-1])
		} else {
			runtime["notes_upto_message_id"] = ""
		}
		runtime["initialized"] = true

		logger.Info(logComponent).
			Str("event_type", "SESSION_MEMORY_UPDATE_COMPLETE").
			Str("notes_upto_message_id", getStringFromMap(runtime, "notes_upto_message_id")).
			Int("last_summarized_message_count", getIntFromMap(runtime, "last_summarized_message_count")).
			Int("tokens_at_last_update", getIntFromMap(runtime, "tokens_at_last_update")).
			Int("tool_calls_at_last_update", getIntFromMap(runtime, "tool_calls_at_last_update")).
			Msg("background update completed")
	}

	// 无论成功失败，重置提取标记
	runtime["is_extracting"] = false
	setRuntimeState(sess, runtime)
}

// preparePendingSessionMemory 准备 pending 文件。
// Python: SessionMemoryManager._prepare_pending_session_memory()
func preparePendingSessionMemory(activePath, pendingPath, currentNotes string) {
	dir := filepath.Dir(pendingPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		logger.Warn(logComponent).
			Str("event_type", "SESSION_MEMORY_PREPARE").
			Str("pending_path", pendingPath).
			Err(err).
			Msg("failed to create pending directory")
		return
	}

	// 如果 active 文件存在，复制到 pending
	if data, err := os.ReadFile(activePath); err == nil {
		if writeErr := os.WriteFile(pendingPath, data, 0644); writeErr != nil {
			logger.Error(logComponent).Err(writeErr).Str("pending_path", pendingPath).Msg("write pending sessionmemory failed")
		}
		return
	}

	// 否则写入当前笔记内容
	if writeErr := os.WriteFile(pendingPath, []byte(currentNotes), 0644); writeErr != nil {
		logger.Error(logComponent).Err(writeErr).Str("pending_path", pendingPath).Msg("failed to write current notes to pending")
	}
}

// commitPendingSessionMemory 提交 pending 文件为正式文件。
// Python: SessionMemoryManager._commit_pending_session_memory()
func commitPendingSessionMemory(pendingPath, activePath string) error {
	if _, err := os.Stat(pendingPath); os.IsNotExist(err) {
		return fmt.Errorf("pending 会话记忆文件不存在: %s", pendingPath)
	}
	return os.Rename(pendingPath, activePath)
}

// getIntFromMap 从 map 中安全获取 int 值。
func getIntFromMap(m map[string]any, key string) int {
	val, ok := m[key]
	if !ok || val == nil {
		return 0
	}
	switch v := val.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return 0
		}
		return int(n)
	default:
		return 0
	}
}

// getBoolFromMap 从 map 中安全获取 bool 值。
func getBoolFromMap(m map[string]any, key string) bool {
	val, ok := m[key]
	if !ok || val == nil {
		return false
	}
	b, ok := val.(bool)
	if !ok {
		return false
	}
	return b
}

// getStringFromMap 从 map 中安全获取 string 值。
func getStringFromMap(m map[string]any, key string) string {
	val, ok := m[key]
	if !ok || val == nil {
		return ""
	}
	s, ok := val.(string)
	if !ok {
		return ""
	}
	return s
}

// providerName 从 ModelClientConfig 安全获取 ClientProvider 名称。
func providerName(cfg *llm_schema.ModelClientConfig) string {
	if cfg == nil {
		return ""
	}
	return cfg.ClientProvider
}

// generateShortID 生成短随机 ID（8 字符十六进制）。
func generateShortID() string {
	b := make([]byte, 4)
	_, _ = crypto_rand.Read(b)
	return fmt.Sprintf("%x", b)
}

// AgentUpdater 返回 agent_edit 模式更新器（非 agent_edit 返回 false）。
// 装配缝：外部经 SetAgentEditAgent 注入执行体（15b）。
func (m *SessionMemoryManager) AgentUpdater() (*SessionMemoryAgentUpdater, bool) {
	u, ok := m.updater.(*SessionMemoryAgentUpdater)
	return u, ok
}
