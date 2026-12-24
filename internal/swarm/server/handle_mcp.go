package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/resources_manager"
	mcpconfig "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	runtime "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime"
	mcpruntime "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/mcp"
)

// 本文件对齐 Python handlers/mcp_hub.py 的自定义 MCP 子集（8 个 mcp.* RPC）：
// list / show / connect / disconnect / cancel_connect / register_custom /
// delete_custom / save_credentials。install/uninstall/wait_auth/oauth.start
// 不注册（spec 偏差 b-skip-1）。分派映射对齐 dispatch.py:181-191。
// agent_manager 联动（apply_mcp_change / clear_mcp_credentials /
// refresh_skill_rails）的 live 半区属 R-6 回填（Task 6），本批以 no-op 钩子
// 登记 ⤵️；凭证同步（sync_mcp_credentials）同理。

// ──────────────────────────── 常量 ────────────────────────────

// mcp RPC 错误码（Python 各 handler payload 的 code 字段）。
const (
	mcpCodeBadRequest  = "MCP_BAD_REQUEST"
	mcpCodeNotFound    = "MCP_NOT_FOUND"
	mcpCodeInternal    = "MCP_INTERNAL"
	mcpCodeUnreachable = "MCP_UNREACHABLE"
)

// mcpKeySensitiveSubstrings payload 键名脱敏子串表。
// Python: _MCP_KEY_SENSITIVE_SUBSTRINGS（handlers/mcp.py:39-43）。
var mcpKeySensitiveSubstrings = map[string]bool{
	"api_key": true, "access_key": true, "secret_key": true, "project_id": true,
	"auth_code": true, "auth_token": true, "amap_key": true, "map_ak": true,
	"token": true, "authorization": true, "secret": true,
}

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// mcpAgentHooks live 联动钩子（R-6 回填接线；未接线时为 no-op，
	// 与 Python services.agent_manager 缺失分支的容错语义一致）。
	mcpAgentHooks McpAgentHooks
)

// ──────────────────────────── 结构体 ────────────────────────────

// McpAgentHooks mcp handler 对 agent 管理面的 live 联动缝。
// Python: services.agent_manager.apply_mcp_change / clear_mcp_credentials /
// sync_mcp_credentials / refresh_skill_rails（mcp_hub.py 各 handler）。
// R-6（Task 6）在装配点接线真实现；缺省 no-op。
type McpAgentHooks struct {
	// ApplyMcpChange 单 MCP 定向装卸（name, "add"|"remove"）。
	ApplyMcpChange func(name, action string) error
	// ClearMcpCredentials 清 agent 进程内 token 环境变量。
	ClearMcpCredentials func(name string)
	// SyncMcpCredentials 同步凭证到环境。
	SyncMcpCredentials func()
	// RefreshSkillRails 重载技能 rail。
	RefreshSkillRails func()
}

// ──────────────────────────── 导出函数 ────────────────────────────

// SetMcpAgentHooks 装配 live 联动钩子（R-6 接线点）。
func SetMcpAgentHooks(hooks McpAgentHooks) { mcpAgentHooks = hooks }

// HandleMcpRequest mcp.* 方法统一分派入口。
// Python: dispatch.py:181-191 的 MCP_* 表（install/uninstall/wait_auth/oauth.start
// 不注册，见 spec b-skip-1）。
func (s *AgentServer) HandleMcpRequest(ctx context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	switch request.ReqMethod {
	case schema.ReqMethodMcpList:
		return s.handleMcpList(ctx, request)
	case schema.ReqMethodMcpShow:
		return s.handleMcpShow(ctx, request)
	case schema.ReqMethodMcpConnect:
		return s.handleMcpConnect(ctx, request)
	case schema.ReqMethodMcpCancelConnect:
		return s.handleMcpCancelConnect(ctx, request)
	case schema.ReqMethodMcpDisconnect:
		return s.handleMcpDisconnect(ctx, request)
	case schema.ReqMethodMcpRegisterCustom:
		return s.handleMcpRegisterCustom(ctx, request)
	case schema.ReqMethodMcpDeleteCustom:
		return s.handleMcpDeleteCustom(ctx, request)
	case schema.ReqMethodMcpSaveCredentials:
		return s.handleMcpSaveCredentials(ctx, request)
	}
	return nil, fmt.Errorf("unsupported mcp method: %s", request.ReqMethod)
}

// SharedMcpRegistry 当前工作区的注册表实例（测试断言用）。
func SharedMcpRegistry() *mcpruntime.Registry {
	return sharedMcpRegistry()
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// sharedMcpRegistry 按当前工作区构造注册表（Python 每个 handler 调用点
// 局部 import 并临时构造 CredentialStore 的等价形态；不缓存——工作区可变）。
func sharedMcpRegistry() *mcpruntime.Registry {
	reg := &mcpruntime.Registry{
		Credentials: mcpruntime.NewCredentialStore(workspace.WorkspaceDir()),
	}
	mcpruntime.RegisterRegistryToCommon(reg)
	mcpruntime.RegisterCredentialToCommon(reg.Credentials)
	mcpruntime.RegisterToCommon()
	return reg
}

// mcpOk ok 响应快捷构造。
func mcpOk(request *schema.AgentRequest, payload map[string]any) *schema.AgentResponse {
	return schema.NewAgentResponse(request.RequestID, request.ChannelID, schema.WithPayload(payload))
}

// mcpFail 失败响应快捷构造（ok=false）。
func mcpFail(request *schema.AgentRequest, payload map[string]any) *schema.AgentResponse {
	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithResponseOK(false), schema.WithPayload(payload))
}

// mcpParams 把 request.Params（json.RawMessage）解成 map；空/畸形返回空 map。
func mcpParams(params json.RawMessage) map[string]any {
	m := map[string]any{}
	if len(params) == 0 {
		return m
	}
	_ = json.Unmarshal(params, &m)
	return m
}

// mcpParamStr 取 string 参数并 trim。
func mcpParamStr(params map[string]any, key string) string {
	return strings.TrimSpace(strAny(params[key]))
}

// strAny 宽松字符串化。
func strAny(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// maskSensitiveFields 递归脱敏 payload（键名命中子串或值形如凭证 → "***"）。
// Python: _mask_sensitive_fields（handlers/mcp.py:46-61）。
func maskSensitiveFields(payload any) any {
	switch v := payload.(type) {
	case map[string]any:
		masked := make(map[string]any, len(v))
		for key, value := range v {
			keyText := strings.ToLower(key)
			valueText := ""
			if s, ok := value.(string); ok {
				valueText = strings.ToLower(s)
			}
			keySensitive := false
			for sub := range mcpKeySensitiveSubstrings {
				if strings.Contains(keyText, sub) {
					keySensitive = true
					break
				}
			}
			valueSensitive := strings.Contains(valueText, "bearer ") ||
				strings.Contains(valueText, "api-key ") ||
				strings.Contains(valueText, "secret-")
			if (keySensitive || valueSensitive) && !isDictOrList(value) {
				masked[key] = "***"
			} else {
				masked[key] = maskSensitiveFields(value)
			}
		}
		return masked
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = maskSensitiveFields(item)
		}
		return out
	default:
		return payload
	}
}

// isDictOrList 值是 dict/list。
func isDictOrList(v any) bool {
	switch v.(type) {
	case map[string]any, []any:
		return true
	}
	return false
}

// handleMcpList mcp.list：连接器摘要列表（只读）。
// Python: handle_mcp_list（mcp_hub.py:22-57）；list_mcps_with_hub 的 Hub 加成
// 段不迁（b-skip-1），直连 registry.ListMarketplaceMcps。
func (s *AgentServer) handleMcpList(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := mcpParams(request.Params)
	filterVal := strings.ToLower(mcpParamStr(params, "filter"))
	if filterVal == "" {
		filterVal = "builtin"
	}
	items := sharedMcpRegistry().ListMarketplaceMcps(filterVal)
	payload := map[string]any{"type": "list", "items": items}
	return mcpOk(request, payload), nil
}

// handleMcpShow mcp.show：单个 MCP 详情 + 工具。
// Python: handle_mcp_show（:60-105）+ fill_mcp_tools_fallback（mcp_config.py:
// 514-545）——connected 但 ToolMgr 读不到工具时临时连接兜底回填 tools。
func (s *AgentServer) handleMcpShow(ctx context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := mcpParams(request.Params)
	name := mcpParamStr(params, "id")
	if name == "" {
		name = mcpParamStr(params, "name")
	}
	if name == "" {
		return mcpFail(request, map[string]any{
			"type": "show_failed", "error": "mcp id or name is required", "code": mcpCodeBadRequest,
		}), nil
	}
	item := sharedMcpRegistry().GetMcp(name)
	if item == nil {
		return mcpFail(request, map[string]any{
			"type": "show_failed", "error": fmt.Sprintf("mcp '%s' not found", name), "code": mcpCodeNotFound,
		}), nil
	}
	mcpconfig.FillMcpToolsFallback(ctx, item, name)
	return mcpOk(request, map[string]any{"type": "detail", "item": item}), nil
}

// runMcpConnectFlow 共享连接流程，返回前端 payload。
// Python: _run_mcp_connect_flow（mcp_hub.py:257-318）。
func (s *AgentServer) runMcpConnectFlow(ctx context.Context, name string) map[string]any {
	reg := sharedMcpRegistry()
	item, err := reg.ConnectMcp(name)
	if err != nil {
		return map[string]any{
			"type": "connect_failed", "error": err.Error(), "code": mcpCodeNotFound, "name": name,
		}
	}
	if reg.WasConnectCancelled(name) {
		// connect_mcp 运行期间用户取消（cancel_connect 已回滚 connecting 记录）。
		logger.Info(logComponent).Str("name", name).Msg("[mcp] connect cancelled by user")
		return map[string]any{"type": "cancelled", "name": name}
	}
	if v, ok := item["auth_required"].(bool); ok && v {
		payload := map[string]any{"type": "auth_required"}
		for k, val := range maskSensitiveFields(item).(map[string]any) {
			payload[k] = val
		}
		return payload
	}
	if v, ok := item["credentials_required"].(bool); ok && v {
		// 必填 token 字段是元数据不是秘密，不打码。
		payload := map[string]any{"type": "credentials_required"}
		for k, val := range item {
			payload[k] = val
		}
		return payload
	}
	// connected 前确认 server 真实可用（Python probe_mcp_live_connection）。
	if !s.probeMcpLiveConnection(ctx, name, item) {
		reg.RollbackFailedConnect(name)
		return map[string]any{
			"type": "connect_failed", "error": "MCP live-connect probe failed",
			"code": mcpCodeUnreachable, "name": name,
		}
	}
	// 翻 connecting → connected（:298-308）。
	if err := mcpruntime.SetMcpState(name, "connected"); err != nil {
		logger.Warn(logComponent).Err(err).Str("name", name).
			Msg("[mcp] flip connecting→connected after connect failed")
	}
	if mcpAgentHooks.SyncMcpCredentials != nil {
		mcpAgentHooks.SyncMcpCredentials()
	}
	return map[string]any{
		"type": "connected", "name": name, "applied": true,
		"item": maskSensitiveFields(item),
	}
}

// probeMcpLiveConnection 连接前探活：按 entry 构造 McpServerConfig 经全局
// Runner.resource_mgr 真实连接。成功后连接**留在进程级缓存**——reconcile 的
// add_mcp_server 命中 existing-entry 分支不重 spawn（Python probe_mcp_live_connection
// mcp_config.py:545-608 同语义：server_id 与 reconcile 注册路径同源）。
// skill-only/纯 CLI 无 server 条目（entry 为 nil）→ 直接放行（经捆绑技能呈现）。
func (s *AgentServer) probeMcpLiveConnection(ctx context.Context, name string, entry map[string]any) bool {
	if entry == nil {
		// skill-only / 纯 CLI：无 server 可连，放行（mcp_config.py:560-563）。
		return true
	}
	scope := mcpParamStr(entry, "server_id_scope")
	if scope == "" {
		scope = "mcp:" + name
	}
	opts := mcpconfig.MCPServerConfigOptions{
		ServerIDScope:      scope,
		CredentialResolver: mcpconfig.BuildMcpCredentialResolver(name),
	}
	config := mcpconfig.BuildMCPServerConfig(entry, opts)
	if config == nil {
		// skill-only / 纯 CLI（integration_type 非 server 型）：无 server 可注册，
		// 放行走捆绑技能呈现（Python get_mcp_server_config→None→(True,"")）。
		itype, _ := entry["integration_type"].(string)
		if itype == "cli" || itype == "skill-only" {
			return true
		}
		return false
	}
	// Runner.resource_mgr 是进程级单例，不依赖 adapter 实例——冷启动（无会话/
	// 无 live agent）同样可验证。成功后子进程/HTTP 连接留缓存供 reconcile 复用。
	if _, err := runner.GetResourceMgr().AddMcpServer(ctx, config,
		resources_manager.WithMcpTag(resources_manager.Tag("mcp.probe"))); err != nil {
		logger.Warn(logComponent).Err(err).Str("name", name).
			Msg("[mcp] probe connect failed")
		return false
	}
	return true
}

// handleMcpConnect mcp.connect；探活失败/取消/需凭证均结构化返回。
// Python: handle_mcp_connect（:321-382）。
func (s *AgentServer) handleMcpConnect(ctx context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	name := mcpParamStr(mcpParams(request.Params), "name")
	if name == "" {
		return mcpFail(request, map[string]any{
			"type": "bad_request", "error": "mcp name is required", "code": mcpCodeBadRequest,
		}), nil
	}
	payload := s.runMcpConnectFlow(ctx, name)
	if t, _ := payload["type"].(string); t == "connect_failed" {
		return mcpFail(request, payload), nil
	}
	return mcpOk(request, payload), nil
}

// handleMcpCancelConnect mcp.cancel_connect：中止在途连接（幂等）。
// Python: handle_mcp_cancel_connect（:385-426）。
func (s *AgentServer) handleMcpCancelConnect(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	name := mcpParamStr(mcpParams(request.Params), "name")
	if name == "" {
		return mcpFail(request, map[string]any{
			"type": "bad_request", "error": "mcp name is required", "code": mcpCodeBadRequest,
		}), nil
	}
	payload, err := sharedMcpRegistry().CancelConnect(name)
	if err != nil {
		return mcpFail(request, map[string]any{
			"type": "bad_request", "error": err.Error(), "code": mcpCodeBadRequest,
		}), nil
	}
	return mcpOk(request, payload), nil
}

// handleMcpDisconnect mcp.disconnect：state 翻 registered + 清凭证 + live 拆卸。
// Python: handle_mcp_disconnect（:496-590）。
func (s *AgentServer) handleMcpDisconnect(ctx context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	name := mcpParamStr(mcpParams(request.Params), "name")
	if name == "" {
		return mcpFail(request, map[string]any{
			"type": "bad_request", "error": "mcp name is required", "code": mcpCodeBadRequest,
		}), nil
	}
	removed, err := sharedMcpRegistry().DisconnectMcp(name)
	if err != nil {
		return mcpFail(request, map[string]any{
			"type": "disconnect_failed", "error": err.Error(), "code": mcpCodeNotFound,
		}), nil
	}
	applied, errorMessage := s.applyMcpChangeBestEffort(ctx, name, "disconnect")
	if mcpAgentHooks.ClearMcpCredentials != nil {
		mcpAgentHooks.ClearMcpCredentials(name)
	}
	if mcpAgentHooks.RefreshSkillRails != nil {
		mcpAgentHooks.RefreshSkillRails()
	}
	payload := map[string]any{
		"type": "disconnected", "name": name, "applied": applied,
		"item": maskSensitiveFields(removed),
	}
	if errorMessage != "" {
		payload["error"] = errorMessage
	}
	return mcpOk(request, payload), nil
}

// handleMcpRegisterCustom mcp.register_custom：仅落盘（state=registered）秒回，
// 前端跟进 mcp.connect 激活。已连接实例被编辑时移除旧 live 实例。
// Python: handle_mcp_register_custom（:720-787）。
func (s *AgentServer) handleMcpRegisterCustom(ctx context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := mcpParams(request.Params)
	name := mcpParamStr(params, "name")
	if name == "" {
		return mcpFail(request, map[string]any{
			"type": "bad_request", "error": "mcp name is required", "code": mcpCodeBadRequest,
		}), nil
	}
	config := map[string]any{}
	for k, v := range params {
		if k != "name" {
			config[k] = v
		}
	}
	entry, err := sharedMcpRegistry().RegisterCustomMcp(name, config)
	if err != nil {
		var regErr *mcpruntime.McpRegistryError
		if asMcpRegistryError(err, &regErr) {
			return mcpFail(request, map[string]any{
				"type": "bad_request", "error": err.Error(), "code": regErr.Code, "name": name,
			}), nil
		}
		return mcpFail(request, map[string]any{
			"type": "bad_request", "error": err.Error(), "code": mcpCodeBadRequest,
		}), nil
	}
	wasConnected := false
	if v, ok := entry["was_connected"].(bool); ok {
		wasConnected = v
		delete(entry, "was_connected")
	}
	if wasConnected {
		// 已连接实例的编辑：移除旧 live，新配置在前端跟进的 connect 生效。
		// 失败非致命——旧实例也在下次 agent reload 时移除（:740-751）。
		if _, errMsg := s.applyMcpChangeBestEffort(ctx, name, "register_edit"); errMsg != "" && mcpAgentHooks.ApplyMcpChange == nil {
			logger.Warn(logComponent).Str("name", name).
				Msg("[mcp] remove old instance after register_custom failed (hooks not wired)")
		}
	}
	return mcpOk(request, map[string]any{
		"type": "registered", "name": name, "item": maskSensitiveFields(entry),
	}), nil
}

// handleMcpDeleteCustom mcp.delete_custom：自定义 MCP 终局拆除。
// Python: handle_mcp_delete_custom（:790-869）。
func (s *AgentServer) handleMcpDeleteCustom(ctx context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	name := mcpParamStr(mcpParams(request.Params), "name")
	if name == "" {
		return mcpFail(request, map[string]any{
			"type": "bad_request", "error": "mcp name is required", "code": mcpCodeBadRequest,
		}), nil
	}
	// 先清环境变量再删盘——删后 _mcp_env_keys 为空，token 会滞留 os.environ；
	// 先清时 CredentialStore 仍能读出键名单（:800-807）。
	if mcpAgentHooks.ClearMcpCredentials != nil {
		mcpAgentHooks.ClearMcpCredentials(name)
	}
	removed, err := sharedMcpRegistry().DeleteCustomMcp(name)
	if err != nil {
		return mcpFail(request, map[string]any{
			"type": "delete_failed", "error": err.Error(), "code": mcpCodeNotFound,
		}), nil
	}
	wasConnected := false
	if v, ok := removed["was_connected"].(bool); ok {
		wasConnected = v
	}
	applied, errorMessage := true, ""
	if wasConnected {
		applied, errorMessage = s.applyMcpChangeBestEffort(ctx, name, "delete")
	}
	if mcpAgentHooks.RefreshSkillRails != nil {
		mcpAgentHooks.RefreshSkillRails()
	}
	payload := map[string]any{
		"type": "deleted", "name": name, "applied": applied,
		"item": maskSensitiveFields(removed),
	}
	if errorMessage != "" {
		payload["error"] = errorMessage
	}
	return mcpOk(request, payload), nil
}

// handleMcpSaveCredentials mcp.save_credentials：持久化用户 token。
// Python: handle_mcp_save_credentials（:872-913）。
func (s *AgentServer) handleMcpSaveCredentials(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := mcpParams(request.Params)
	name := mcpParamStr(params, "name")
	if name == "" {
		return mcpFail(request, map[string]any{
			"type": "bad_request", "error": "mcp name is required", "code": mcpCodeBadRequest,
		}), nil
	}
	tokens, _ := params["tokens"].(map[string]any)
	if len(tokens) == 0 {
		return mcpFail(request, map[string]any{
			"type": "bad_request", "error": "tokens (non-empty dict) is required", "code": mcpCodeBadRequest,
		}), nil
	}
	result, err := sharedMcpRegistry().SaveMcpCredentials(name, tokens)
	if err != nil {
		return mcpFail(request, map[string]any{
			"type": "bad_request", "error": err.Error(), "code": mcpCodeBadRequest,
		}), nil
	}
	return mcpOk(request, map[string]any{
		"type": "credentials_saved", "name": name, "saved_keys": result["saved_keys"],
	}), nil
}

// applyMcpChangeBestEffort live 实例定向装卸（尽力而为）。
// Python 三场景（disconnect/delete/register_edit）均调 apply_mcp_change(name, "remove")。
// R-6（Task 6）接线真实现；未接线时 applied=false + 提示语（对齐 Python
// apply 失败分支的"state 已更新、下次 reload 清理"容错语义）。
func (s *AgentServer) applyMcpChangeBestEffort(_ context.Context, name, scenario string) (bool, string) {
	if mcpAgentHooks.ApplyMcpChange == nil {
		logger.Warn(logComponent).Str("name", name).Str("scenario", scenario).
			Msg("[mcp] apply_mcp_change hooks not wired (R-6 pending); state updated, server clears on next reload")
		return false, "MCP server teardown pending (state updated; server will clear on next reload)"
	}
	if err := mcpAgentHooks.ApplyMcpChange(name, "remove"); err != nil {
		return false, err.Error()
	}
	return true, ""
}

// asMcpRegistryError 错误类型断言助手。
func asMcpRegistryError(err error, target **mcpruntime.McpRegistryError) bool {
	if e, ok := err.(*mcpruntime.McpRegistryError); ok {
		*target = e
		return true
	}
	return false
}

// ──────────────────────────── live 联动钩子装配 ────────────────────────────

// wireMcpAgentHooks 装配 mcp handler 的 live 联动钩子（经 AgentManager 首个
// live adapter 转发；Python: services.agent_manager.apply_mcp_change 等转发）。
// Python: interface.py:5824 apply_mcp_change / :5933 sync_mcp_credentials /
// :5950 clear_mcp_credentials / :5969 refresh_skill_rails。
func wireMcpAgentHooks(am *runtime.AgentManager) {
	if am == nil {
		return
	}
	SetMcpAgentHooks(McpAgentHooks{
		ApplyMcpChange: func(name, action string) error {
			target := resolveMcpTarget(am)
			if target == nil {
				return fmt.Errorf("no live adapter for apply_mcp_change('%s', '%s')", name, action)
			}
			if action == "remove" {
				return target.UnregisterMcpByName(context.Background(), name)
			}
			return target.RegisterMcpByName(context.Background(), name)
		},
		ClearMcpCredentials: func(name string) {
			// Python: _clear_mcp_credentials_environment（interface_deep.py:5393-5401）
			// os.environ 是进程全局的，任一 live agent 清理即覆盖全进程。
			for _, k := range mcpEnvKeys(name) {
				_ = os.Unsetenv(k)
			}
		},
		SyncMcpCredentials: func() {
			// Python: _sync_mcp_credentials_environment（:5322-5391）
			// skill 脚本经 BashTool 继承 os.environ，token 环境变量须进程级可见。
			syncMcpCredentialsEnvironment()
		},
		RefreshSkillRails: func() {
			if target := resolveMcpTarget(am); target != nil {
				_ = target.RefreshSkillRails(context.Background())
			}
		},
	})
}

// mcpReconcileHookTarget live 联动钩子的目标能力面。
type mcpReconcileHookTarget interface {
	RegisterMcpByName(ctx context.Context, name string) error
	UnregisterMcpByName(ctx context.Context, name string) error
	RefreshSkillRails(ctx context.Context) error
}

// resolveMcpTarget 首个 live adapter 的能力面（未初始化/无实例返回 nil——
// 对齐 Python self._adapter is None 分支的容错语义）。
func resolveMcpTarget(am *runtime.AgentManager) mcpReconcileHookTarget {
	if a := am.RootAdapterSnapshot(); a != nil {
		if t, ok := a.(mcpReconcileHookTarget); ok {
			return t
		}
	}
	return nil
}

// mcpEnvKeys 某 MCP 拥有的 token 环境键：CredentialStore 键 + schema 必填键
// （覆盖 disconnect 时存储值已清但环境变量仍滞留的场景）。
// Python: _mcp_env_keys（interface_deep.py:5371-5391）；schema 必填键段随
// token-schema（b-skip-1）不迁，仅凭证存储键。
func mcpEnvKeys(name string) []string {
	n := strings.TrimSpace(name)
	if n == "" {
		return []string{}
	}
	store := mcpruntime.NewCredentialStore(workspace.WorkspaceDir())
	keys := []string{}
	for k := range store.GetAll(n) {
		if k != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// syncMcpCredentialsEnvironment 把已连接 MCP 的 token 注入 os.environ。
// 幂等：每次写当前已连接集合的全量 token。Python: _sync_mcp_credentials_environment。
func syncMcpCredentialsEnvironment() {
	store := mcpruntime.NewCredentialStore(workspace.WorkspaceDir())
	for _, rec := range mcpruntime.ListConnectedMcps() {
		n := strings.TrimSpace(strAny(rec["name"]))
		if n == "" {
			continue
		}
		for key, value := range store.GetAll(n) {
			if key != "" {
				_ = os.Setenv(key, value)
			}
		}
	}
}
