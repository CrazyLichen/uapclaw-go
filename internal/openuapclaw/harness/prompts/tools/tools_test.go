package tools

import (
	"strings"
	"testing"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// TestValidateToolMetadata_所有工具 校验所有已注册工具的双语元数据完整性
func TestValidateToolMetadata_所有工具(t *testing.T) {
	providers := AllProviders()
	if len(providers) == 0 {
		t.Fatal("AllProviders() 返回空，说明没有工具注册到全局注册表")
	}

	// 不需要严格校验的工具（空 description 或空参数 schema 是允许的）
	skipValidate := map[string]bool{
		"list_skill": true, // description 为空
		"skill_tool": true, // description 为空
	}

	for _, provider := range providers {
		name := provider.GetName()
		t.Run(name, func(t *testing.T) {
			if skipValidate[name] {
				t.Skipf("工具 %s 跳过 ValidateToolMetadata 校验", name)
			}
			if err := ValidateToolMetadata(provider); err != nil {
				t.Errorf("ValidateToolMetadata(%s) 失败: %v", name, err)
			}
		})
	}
}

// TestGetToolProvider_已注册工具 查找已注册的工具提供者
func TestGetToolProvider_已注册工具(t *testing.T) {
	names := []string{
		"bash", "code", "ask_user",
		"read_file", "write_file", "edit_file", "glob", "list_files", "grep",
		"audio_transcription", "audio_question_answering", "audio_metadata",
		"list_skill", "tool_search", "tool_call", "skill_tool",
		"switch_mode", "enter_plan_mode", "exit_plan_mode",
		"coding_memory_read", "coding_memory_write", "coding_memory_edit",
		"cron",
		"enter_worktree", "exit_worktree",
		"lsp",
		"list_mcp_resources", "read_mcp_resource",
		"memory_search", "memory_get", "write_memory", "edit_memory", "read_memory",
		"powershell",
		"sessions_list", "sessions_spawn", "sessions_cancel",
		"subagent_spawn", "subagent_wait", "subagent_list",
		"subagent_send_input", "subagent_close", "subagent_resume",
		"task_tool",
		"todo_create", "todo_list", "todo_modify", "todo_get",
		"video_understanding",
		"image_ocr", "visual_question_answering",
		"free_search", "paid_search", "fetch_webpage",
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			provider, ok := GetToolProvider(name)
			if !ok {
				t.Errorf("GetToolProvider(%q) 未找到", name)
				return
			}
			if provider.GetName() != name {
				t.Errorf("GetName() = %q, 期望 %q", provider.GetName(), name)
			}
		})
	}
}

// TestSubagentToolsMetadataProvider 校验 6 个 runtime 子代理工具的元数据与参数 Schema。
func TestSubagentToolsMetadataProvider(t *testing.T) {
	providers := []struct {
		provider    ToolMetadataProvider
		name        string
		required    []string
		propertyKey string
	}{
		{&SubagentSpawnMetadataProvider{}, "subagent_spawn", []string{"subagent_type", "task_description", "display_name", "role"}, "subagent_type"},
		{&SubagentWaitMetadataProvider{}, "subagent_wait", []string{"subagent_ids"}, "timeout_ms"},
		{&SubagentListMetadataProvider{}, "subagent_list", []string{}, ""},
		{&SubagentSendInputMetadataProvider{}, "subagent_send_input", []string{"subagent_id", "query"}, "interrupt"},
		{&SubagentCloseMetadataProvider{}, "subagent_close", []string{"subagent_id"}, "subagent_id"},
		{&SubagentResumeMetadataProvider{}, "subagent_resume", []string{"subagent_id"}, "subagent_id"},
	}
	for _, tt := range providers {
		t.Run(tt.name, func(t *testing.T) {
			if tt.provider.GetName() != tt.name {
				t.Fatalf("GetName=%q，期望 %q", tt.provider.GetName(), tt.name)
			}
			descCn := tt.provider.GetDescription("cn")
			descEn := tt.provider.GetDescription("en")
			if strings.TrimSpace(descCn) == "" || strings.TrimSpace(descEn) == "" {
				t.Fatalf("双语描述为空: cn=%q en=%q", descCn, descEn)
			}
			if descCn == descEn {
				t.Fatalf("cn/en 描述不应相同")
			}
			if tt.provider.GetDescription("xyz") != descCn {
				t.Fatalf("未知语言应回退 cn")
			}
			if err := ValidateToolMetadata(tt.provider); err != nil {
				t.Fatalf("ValidateToolMetadata 失败: %v", err)
			}
			schema := tt.provider.GetInputParams("cn")
			required, _ := schema["required"].([]any)
			if len(required) != len(tt.required) {
				t.Fatalf("required=%v，期望 %v", required, tt.required)
			}
			for i, want := range tt.required {
				if required[i] != want {
					t.Fatalf("required[%d]=%v，期望 %q", i, required[i], want)
				}
			}
			props, _ := schema["properties"].(map[string]any)
			if tt.propertyKey != "" {
				if _, ok := props[tt.propertyKey]; !ok {
					t.Fatalf("properties 缺少 %q", tt.propertyKey)
				}
			}
			if tt.name == "subagent_spawn" {
				if !strings.Contains(descCn, "{available_agents}") || !strings.Contains(descEn, "{available_agents}") {
					t.Fatalf("spawn 描述缺少 {available_agents} 占位符")
				}
				if !strings.Contains(descCn, "不能单凭此列表 spawn") || !strings.Contains(descEn, "does not authorize spawning alone") {
					t.Fatalf("spawn 授权约束文案缺失")
				}
				browserProp, _ := props["browser_capabilities"].(map[string]any)
				if browserProp == nil || browserProp["type"] != "array" {
					t.Fatalf("browser_capabilities schema=%v", props["browser_capabilities"])
				}
			}
			if tt.name == "subagent_wait" && !strings.Contains(descCn, "1800000（30 分钟）") {
				t.Fatalf("wait 描述应保留上游默认超时文案: %q", descCn)
			}
		})
	}
	// resume idle 文案双语存在
	if strings.TrimSpace(SubagentResumeIdleMessage["cn"]) == "" || strings.TrimSpace(SubagentResumeIdleMessage["en"]) == "" {
		t.Fatalf("SubagentResumeIdleMessage 双语为空: %v", SubagentResumeIdleMessage)
	}
}

// TestGetToolProvider_未注册工具 查找不存在的工具应返回 false
func TestGetToolProvider_未注册工具(t *testing.T) {
	_, ok := GetToolProvider("nonexistent_tool")
	if ok {
		t.Error("GetToolProvider(\"nonexistent_tool\") 不应找到")
	}
}

// TestAllProviders_非空 AllProviders 应返回非空列表
func TestAllProviders_非空(t *testing.T) {
	providers := AllProviders()
	if len(providers) == 0 {
		t.Error("AllProviders() 不应返回空列表")
	}
}

// TestToolMetadata_双语描述 所有工具的双语描述应非空
func TestToolMetadata_双语描述(t *testing.T) {
	providers := AllProviders()
	for _, provider := range providers {
		name := provider.GetName()
		t.Run(name, func(t *testing.T) {
			for _, lang := range []string{"cn", "en"} {
				desc := provider.GetDescription(lang)
				// list_skill 和 skill_tool 的 description 允许为空
				if name == "list_skill" || name == "skill_tool" {
					return
				}
				if strings.TrimSpace(desc) == "" {
					t.Errorf("GetDescription(%q) 返回空", lang)
				}
			}
		})
	}
}

// TestToolMetadata_参数Schema 结构校验
func TestToolMetadata_参数Schema(t *testing.T) {
	providers := AllProviders()
	for _, provider := range providers {
		name := provider.GetName()
		t.Run(name, func(t *testing.T) {
			for _, lang := range []string{"cn", "en"} {
				schema := provider.GetInputParams(lang)
				if schema["type"] != "object" {
					t.Errorf("GetInputParams(%q)[\"type\"] = %v, 期望 \"object\"", lang, schema["type"])
				}
				if _, ok := schema["properties"]; !ok {
					t.Errorf("GetInputParams(%q) 缺少 \"properties\" 键", lang)
				}
				if _, ok := schema["required"]; !ok {
					t.Errorf("GetInputParams(%q) 缺少 \"required\" 键", lang)
				}
			}
		})
	}
}

// TestToolMetadata_默认语言回退 非法语言应回退到 cn
func TestToolMetadata_默认语言回退(t *testing.T) {
	providers := AllProviders()
	for _, provider := range providers {
		name := provider.GetName()
		t.Run(name, func(t *testing.T) {
			descCn := provider.GetDescription("cn")
			descFallback := provider.GetDescription("xyz")
			if descCn != descFallback {
				t.Errorf("GetDescription(\"xyz\") 未回退到 cn: got %q, want %q", descFallback, descCn)
			}
			schemaCn := provider.GetInputParams("cn")
			schemaFallback := provider.GetInputParams("xyz")
			if len(schemaCn) != len(schemaFallback) {
				t.Errorf("GetInputParams(\"xyz\") 未回退到 cn: schema 长度不一致")
			}
		})
	}
}

// TestBashMetadataProvider bash 工具专项测试
func TestBashMetadataProvider(t *testing.T) {
	provider := &BashMetadataProvider{}
	if provider.GetName() != "bash" {
		t.Errorf("GetName() = %q, 期望 \"bash\"", provider.GetName())
	}
	descCn := provider.GetDescription("cn")
	if !strings.Contains(descCn, "Shell") {
		t.Error("中文描述应包含 'Shell'")
	}
	descEn := provider.GetDescription("en")
	if !strings.Contains(descEn, "bash") {
		t.Error("英文描述应包含 'bash'")
	}
	params := provider.GetInputParams("cn")
	props, _ := params["properties"].(map[string]any)
	if _, ok := props["command"]; !ok {
		t.Error("参数 schema 缺少 'command' 属性")
	}
	if _, ok := props["timeout"]; !ok {
		t.Error("参数 schema 缺少 'timeout' 属性")
	}
}

// TestFilesystemMetadataProvider 文件系统工具专项测试
func TestFilesystemMetadataProvider(t *testing.T) {
	t.Run("read_file", func(t *testing.T) {
		p := &ReadFileMetadataProvider{}
		if p.GetName() != "read_file" {
			t.Errorf("GetName() = %q, 期望 \"read_file\"", p.GetName())
		}
		params := p.GetInputParams("cn")
		props, _ := params["properties"].(map[string]any)
		if _, ok := props["file_path"]; !ok {
			t.Error("read_file schema 缺少 'file_path'")
		}
	})
	t.Run("edit_file", func(t *testing.T) {
		p := &EditFileMetadataProvider{}
		if p.GetName() != "edit_file" {
			t.Errorf("GetName() = %q, 期望 \"edit_file\"", p.GetName())
		}
		params := p.GetInputParams("cn")
		props, _ := params["properties"].(map[string]any)
		for _, key := range []string{"file_path", "old_string", "new_string"} {
			if _, ok := props[key]; !ok {
				t.Errorf("edit_file schema 缺少 '%s'", key)
			}
		}
	})
}

// TestAskUserMetadataProvider ask_user 工具专项测试
func TestAskUserMetadataProvider(t *testing.T) {
	p := &AskUserMetadataProvider{}
	if p.GetName() != "ask_user" {
		t.Errorf("GetName() = %q, 期望 \"ask_user\"", p.GetName())
	}
	params := p.GetInputParams("cn")
	props, _ := params["properties"].(map[string]any)
	questions, _ := props["questions"].(map[string]any)
	if questions == nil {
		t.Error("ask_user schema 缺少 'questions' 属性")
	}
	if questions["type"] != "array" {
		t.Error("questions 属性 type 应为 'array'")
	}
}

// TestMemoryMetadataProvider 记忆工具专项测试
func TestMemoryMetadataProvider(t *testing.T) {
	t.Run("memory_search", func(t *testing.T) {
		p := &MemorySearchMetadataProvider{}
		if p.GetName() != "memory_search" {
			t.Errorf("GetName() = %q", p.GetName())
		}
		params := p.GetInputParams("en")
		props, _ := params["properties"].(map[string]any)
		if _, ok := props["query"]; !ok {
			t.Error("memory_search schema 缺少 'query'")
		}
	})
	t.Run("write_memory", func(t *testing.T) {
		p := &WriteMemoryMetadataProvider{}
		if p.GetName() != "write_memory" {
			t.Errorf("GetName() = %q", p.GetName())
		}
		params := p.GetInputParams("cn")
		props, _ := params["properties"].(map[string]any)
		for _, key := range []string{"path", "content", "append"} {
			if _, ok := props[key]; !ok {
				t.Errorf("write_memory schema 缺少 '%s'", key)
			}
		}
	})
}

// TestTodoMetadataProvider todo 工具专项测试
func TestTodoMetadataProvider(t *testing.T) {
	t.Run("todo_create", func(t *testing.T) {
		p := &TodoCreateMetadataProvider{}
		if p.GetName() != "todo_create" {
			t.Errorf("GetName() = %q", p.GetName())
		}
		params := p.GetInputParams("cn")
		props, _ := params["properties"].(map[string]any)
		if _, ok := props["tasks"]; !ok {
			t.Error("todo_create schema 缺少 'tasks'")
		}
	})
	t.Run("todo_modify", func(t *testing.T) {
		p := &TodoModifyMetadataProvider{}
		if p.GetName() != "todo_modify" {
			t.Errorf("GetName() = %q", p.GetName())
		}
		params := p.GetInputParams("en")
		props, _ := params["properties"].(map[string]any)
		if _, ok := props["action"]; !ok {
			t.Error("todo_modify schema 缺少 'action'")
		}
	})
}

// TestWebToolsMetadataProvider 联网搜索工具专项测试
func TestWebToolsMetadataProvider(t *testing.T) {
	t.Run("free_search", func(t *testing.T) {
		p := &FreeSearchMetadataProvider{}
		if p.GetName() != "free_search" {
			t.Errorf("GetName() = %q", p.GetName())
		}
	})
	t.Run("paid_search", func(t *testing.T) {
		p := &PaidSearchMetadataProvider{}
		if p.GetName() != "paid_search" {
			t.Errorf("GetName() = %q", p.GetName())
		}
		params := p.GetInputParams("cn")
		props, _ := params["properties"].(map[string]any)
		if _, ok := props["provider"]; !ok {
			t.Error("paid_search schema 缺少 'provider'")
		}
	})
	t.Run("fetch_webpage", func(t *testing.T) {
		p := &FetchWebpageMetadataProvider{}
		if p.GetName() != "fetch_webpage" {
			t.Errorf("GetName() = %q", p.GetName())
		}
		params := p.GetInputParams("en")
		props, _ := params["properties"].(map[string]any)
		if _, ok := props["url"]; !ok {
			t.Error("fetch_webpage schema 缺少 'url'")
		}
	})
}

// TestValidateToolMetadata_结构不一致 校验 cn/en schema 不一致时报错
func TestValidateToolMetadata_结构不一致(t *testing.T) {
	// 构造一个 cn/en properties key 不一致的 provider
	provider := &testBadProvider{}
	err := ValidateToolMetadata(provider)
	if err == nil {
		t.Error("期望 ValidateToolMetadata 报错，但返回 nil")
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// testBadProvider 用于测试 ValidateToolMetadata 的错误路径
type testBadProvider struct{}

func (p *testBadProvider) GetName() string                       { return "test_bad" }
func (p *testBadProvider) GetDescription(language string) string { return "test" }
func (p *testBadProvider) GetInputParams(language string) map[string]any {
	if language == "cn" {
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"foo": map[string]any{"type": "string", "description": "测试"},
			},
			"required": []any{"foo"},
		}
	}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"bar": map[string]any{"type": "string", "description": "test"},
		},
		"required": []any{"bar"},
	}
}

// ──────────────────────────── BuildToolCard 测试 ────────────────────────────

func TestBuildToolCard_已注册工具(t *testing.T) {
	card, err := BuildToolCard("tool_search", "ToolSearchTool", "cn", nil, "agent1")
	if err != nil {
		t.Fatalf("BuildToolCard 失败: %v", err)
	}
	if card.GetName() != "tool_search" {
		t.Errorf("GetName() = %q, 期望 %q", card.GetName(), "tool_search")
	}
	if !strings.Contains(card.GetID(), "ToolSearchTool_agent1") {
		t.Errorf("GetID() = %q, 应包含 'ToolSearchTool_agent1'", card.GetID())
	}
	if card.GetDescription() == "" {
		t.Error("GetDescription() 不应为空")
	}
	if len(card.InputParams) == 0 {
		t.Error("InputParams 不应为空")
	}
}

func TestBuildToolCard_双语切换(t *testing.T) {
	cardCN, err1 := BuildToolCard("tool_search", "ToolSearchTool", "cn", nil, "")
	if err1 != nil {
		t.Fatalf("BuildToolCard cn 失败: %v", err1)
	}
	cardEN, err2 := BuildToolCard("tool_search", "ToolSearchTool", "en", nil, "")
	if err2 != nil {
		t.Fatalf("BuildToolCard en 失败: %v", err2)
	}
	// 中文和英文描述应该不同
	if cardCN.GetDescription() == cardEN.GetDescription() {
		t.Error("cn 和 en 描述应不同")
	}
}

func TestBuildToolCard_未注册工具报错(t *testing.T) {
	_, err := BuildToolCard("nonexistent", "Xxx", "cn", nil, "")
	if err == nil {
		t.Error("未注册工具应返回错误")
	}
	if !strings.Contains(err.Error(), "注册表中注册") {
		t.Errorf("错误信息应包含 '注册表中注册'，实际: %v", err)
	}
}

func TestBuildToolCard_formatArgs填充(t *testing.T) {
	// sessions_spawn 使用 {available_agents} 占位符
	card, err := BuildToolCard("sessions_spawn", "sessions_spawn", "cn",
		map[string]string{"available_agents": "general-purpose,react"}, "agent1")
	if err != nil {
		t.Fatalf("BuildToolCard formatArgs 失败: %v", err)
	}
	if !strings.Contains(card.GetDescription(), "general-purpose,react") {
		t.Errorf("描述应包含 formatArgs 填充的内容，实际: %s", card.GetDescription())
	}
}

func TestBuildToolCard_无AgentID时自动生成UUID(t *testing.T) {
	card, err := BuildToolCard("tool_search", "ToolSearchTool", "en", nil, "")
	if err != nil {
		t.Fatalf("BuildToolCard 失败: %v", err)
	}
	// 当 agentID 为空时，ID 应包含 toolID + "_" + uuid 前 8 位
	if !strings.Contains(card.GetID(), "ToolSearchTool_") {
		t.Errorf("GetID() = %q, 应包含 'SearchToolsTool_'", card.GetID())
	}
}

// TestSubmitGoalReportProvider 校验 submit_goal_report 元数据双语与 schema。
func TestSubmitGoalReportProvider(t *testing.T) {
	p := &SubmitGoalReportMetadataProvider{}
	if p.GetName() != "submit_goal_report" {
		t.Fatalf("GetName=%q", p.GetName())
	}
	if p.GetDescription("cn") == "" || p.GetDescription("en") == "" {
		t.Fatal("description 双语为空")
	}
	schema := p.GetInputParams("cn")
	props := schema["properties"].(map[string]any)
	status := props["status"].(map[string]any)
	enum := status["enum"].([]any)
	if len(enum) != 3 || enum[0] != "continue" || enum[1] != "complete" || enum[2] != "blocked" {
		t.Fatalf("status enum=%v", enum)
	}
	required := schema["required"].([]any)
	if len(required) != 2 || required[0] != "status" || required[1] != "evidence" {
		t.Fatalf("required=%v", required)
	}
	if err := ValidateToolMetadata(p); err != nil {
		t.Fatalf("metadata 校验失败: %v", err)
	}
}

// TestGetCurrentGoalProvider 校验 get_current_goal 元数据。
func TestGetCurrentGoalProvider(t *testing.T) {
	p := &GetCurrentGoalMetadataProvider{}
	if p.GetName() != "get_current_goal" {
		t.Fatalf("GetName=%q", p.GetName())
	}
	if err := ValidateToolMetadata(p); err != nil {
		t.Fatalf("metadata 校验失败: %v", err)
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// maxOutputCharsSchema 取指定工具的 max_output_chars 属性 schema
func maxOutputCharsSchema(t *testing.T, provider ToolMetadataProvider) map[string]any {
	t.Helper()
	params := provider.GetInputParams("cn")
	props, _ := params["properties"].(map[string]any)
	field, ok := props["max_output_chars"].(map[string]any)
	if !ok {
		t.Fatal("max_output_chars 属性缺失")
	}
	return field
}

// TestBashInputParams_MaxOutputCharsSchema 验证 bash 的 max_output_chars 文案与 minimum 约束
func TestBashInputParams_MaxOutputCharsSchema(t *testing.T) {
	field := maxOutputCharsSchema(t, &BashMetadataProvider{})

	// minimum 必须存在且为 0：负数在 schema 层拒绝，
	// 否则会被解析函数 min(200, v) 悄悄放大成 200
	if min, ok := field["minimum"].(int); !ok || min != 0 {
		t.Fatalf("minimum 应为 0，实际 %v", field["minimum"])
	}
	desc, _ := field["description"].(string)
	if !strings.Contains(desc, "默认 20000") {
		t.Fatalf("描述应说明默认 20000，实际 %q", desc)
	}
	if !strings.Contains(desc, "显式传 0 表示不限制") {
		t.Fatalf("描述应说明显式 0 不限制，实际 %q", desc)
	}
}

// TestPowerShellInputParams_MaxOutputCharsSchema 验证 powershell 的同构约束
func TestPowerShellInputParams_MaxOutputCharsSchema(t *testing.T) {
	field := maxOutputCharsSchema(t, &PowerShellMetadataProvider{})

	if min, ok := field["minimum"].(int); !ok || min != 0 {
		t.Fatalf("minimum 应为 0，实际 %v", field["minimum"])
	}
	desc, _ := field["description"].(string)
	if !strings.Contains(desc, "默认 20000") {
		t.Fatalf("描述应说明默认 20000，实际 %q", desc)
	}
}
