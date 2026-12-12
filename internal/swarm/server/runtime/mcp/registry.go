package mcp

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// 本文件对齐 Python registry.py 的自定义 MCP 子集：
// list/get（custom 路径）/connect/disconnect/register_custom/delete_custom/
// save_credentials/cancel_connect/rollback 及其私有依赖。
// CLI/OAuth/包安装分支不迁（b-reg-1）；builtin 包目录扫描恒空（b-inst-1）；
// build_config_entry/_marketplace_mcp_cfg/get_mcp_skills/_bundled_skill_names
// 依赖包清单（b-skip-1）不迁。get_mcp_tools 经 toolToolsProvider 缝注入，
// 未接 ToolMgr 时返回空列表（对齐 Python 冷启动行为 :668-670）。

// ──────────────────────────── 常量 ────────────────────────────

// CodeNameConflict 自定义 MCP 名与预置包冲突错误码（Python CODE_NAME_CONFLICT）。
// 其余 CODE_* 与 CLI 安装分类一起不迁（b-reg-1）。
const CodeNameConflict = "MCP_NAME_CONFLICT"

// sensitiveMcpKeys mcp_spec 返回时打码的敏感键（Python _SENSITIVE_MCP_KEYS）。
var sensitiveMcpKeys = map[string]bool{"headers": true, "env": true}

// legacyBuiltinPackageIds 历史预置包 id（Python _LEGACY_BUILTIN_PACKAGE_IDS，
// 仅用于过滤 bundle 移除后的陈旧 state.json 记录）。
var legacyBuiltinPackageIds = map[string]bool{
	"amap": true, "baidu-map": true, "canva": true, "ctrip-wendao": true,
	"dingtalk": true, "feishu": true, "gitcode": true, "github": true,
	"harmonyos-mcp": true, "huaweiyun-mcp": true, "netease-mail": true,
	"qcc-company": true, "ssh-mcp-server": true, "tmeet": true, "tyc-mcp": true,
	"wecom": true, "wind-finance": true, "yingmi-mcp": true,
}

// McpListFilters mcp.list 合法 filter（Python _MCP_LIST_FILTERS）。
var McpListFilters = []string{"builtin", "local"}

// ──────────────────────────── 全局变量 ────────────────────────────

// connectCancelledMu 保护 connectCancelled。
var connectCancelledMu sync.Mutex

// connectCancelled 用户经 mcp.cancel_connect 取消的连接中名单
// （Python _CONNECT_CANCELLED；Go 并发移植加锁）。
var connectCancelled = map[string]bool{}

// toolToolsProvider 已注册 MCP 的工具列举缝（对齐 Python get_mcp_tools 经
// Runner.resource_mgr 直读 ToolMgr）。未装配时 GetMcpTools 返回空列表。
var toolToolsProvider func(name string) []map[string]any

// ──────────────────────────── 结构体 ────────────────────────────

// McpRegistryError 用户可见的注册表失败，携带结构化错误码供 handler 转 i18n 提示。
// Python: McpRegistryError(ValueError)（:111-119）。
type McpRegistryError struct {
	Code    string
	Message string
}

// Error 实现 error 接口。
func (e *McpRegistryError) Error() string { return e.Message }

// Registry 连接器注册表（Python 模块级函数集收敛为结构体，持凭证存储；
// Python 各函数直接 import CredentialStore() 构造——Go 侧构造期注入以便测试）。
type Registry struct {
	// Credentials 凭证存储（Python 每调用点临时构造 CredentialStore()）
	Credentials *CredentialStore
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ListMarketplaceMcps 按 filter 返回连接器摘要列表。
// - builtin：全部预置（包目录）MCP——Go 无预置包目录恒空（b-inst-1）；
// - local：自定义 MCP（registered+connected）+ 已连接的预置 MCP。
// 其余值按 builtin 兜底。
// Python: list_marketplace_mcps（registry.py:457-526）。
func (r *Registry) ListMarketplaceMcps(mcpFilter string) []map[string]any {
	f := strings.ToLower(strings.TrimSpace(mcpFilter))
	if f == "" {
		f = "builtin"
	}
	valid := false
	for _, v := range McpListFilters {
		if v == f {
			valid = true
		}
	}
	if !valid {
		logger.Debug(logComponent).Str("filter", mcpFilter).
			Msg("[mcp.registry] unknown mcp.list filter, fallback builtin")
		f = "builtin"
	}
	// 预置包目录扫描段：Go 无 marketplace 包目录，恒走 Python else 分支
	// （roots 不存在 → debug 日志 + 空），见 :478-493 / b-inst-1。
	connected := r.connectedServerNames()
	out := []map[string]any{}
	seenNames := map[string]bool{}
	// 自定义 MCP 只出现在 local——builtin 是纯预置目录（:494-525）。
	if f == "local" {
		for _, rec := range ListRegisteredMcps() {
			name := strings.TrimSpace(strOfAny(rec["name"]))
			if name == "" || seenNames[name] || isStaleMarketplaceRecord(name, rec) {
				continue
			}
			itype := strings.TrimSpace(strOfAny(rec["integration_type"]))
			if itype == "" {
				itype = "remote-mcp"
			}
			stateVal := strings.TrimSpace(strOfAny(rec["state"]))
			out = append(out, map[string]any{
				"name":               name,
				"display_name":       name,
				"description":        "User-defined custom MCP server",
				"category":           "custom",
				"integration_type":   itype,
				"connection_state":   connectionStateOf(stateVal),
				"has_bundled_skills": false,
				"icon":               nil,
				"source":             "customize",
			})
			seenNames[name] = true
		}
	}
	_ = connected // local 过滤已含预置已连接判定；无包目录时无预置项
	return out
}

// GetMcp 返回单个 MCP 详情，找不到返回 nil。
// 预置 MCP 读包目录（Go 无，b-inst-1）；自定义 MCP 从 state.json 合成详情，
// 附编辑回填字段（transport/command/args/env/url/headers/timeout_s）。
// Python: get_mcp（:529-595）。
func (r *Registry) GetMcp(name string) map[string]any {
	target := strings.TrimSpace(name)
	if target == "" {
		return nil
	}
	rec := GetMcpRecord(target)
	if rec == nil || isStaleMarketplaceRecord(target, rec) {
		return nil
	}
	itype := strings.TrimSpace(strOfAny(rec["integration_type"]))
	if itype == "" {
		itype = "remote-mcp"
	}
	stateVal := strings.TrimSpace(strOfAny(rec["state"]))
	// 回显连接字段供前端编辑对话框预填（镜像 record_to_mcp_entry 字段集）。
	detail := map[string]any{
		"name":               target,
		"display_name":       target,
		"category":           "custom",
		"integration_type":   itype,
		"connection_state":   connectionStateOf(stateVal),
		"has_bundled_skills": false,
		"icon":               nil,
		"source":             "customize",
		"description":        "User-defined custom MCP server",
		"examples":           []any{},
		"mcp_spec":           nil,
		"cli_spec_present":   false,
		"bundled_skills":     []any{},
		"skills":             []any{},
		"tools":              r.GetMcpTools(target),
		"transport":          orDefaultStr(rec["transport"], "streamable-http"),
		"args":               orDefaultList(rec["args"]),
		"env":                orDefaultMap(rec["env"]),
		"headers":            orDefaultMap(rec["headers"]),
		"timeout_s":          rec["timeout_s"],
	}
	if v, ok := rec["command"]; ok {
		detail["command"] = v
	} else {
		detail["command"] = nil
	}
	if v, ok := rec["url"]; ok {
		detail["url"] = v
	} else {
		detail["url"] = nil
	}
	return detail
}

// GetMcpTools 返回某已连接 MCP 当前注册的工具 [{name, description}]。
// 经 toolToolsProvider 直读 ToolMgr（不重连）。未装配/未连接/无 server 返回空。
// Python: get_mcp_tools（:632-670）。
func (r *Registry) GetMcpTools(name string) []map[string]any {
	n := strings.TrimSpace(name)
	if n == "" {
		return []map[string]any{}
	}
	if toolToolsProvider == nil {
		return []map[string]any{} // 冷启动等价分支（Python except → []）
	}
	defer func() {
		if rec := recover(); rec != nil {
			logger.Debug(logComponent).Str("name", n).
				Msg("[mcp.registry] get_mcp_tools failed")
		}
	}()
	return toolToolsProvider(n)
}

// CancelConnect 用户发起的在途连接中止。标记取消 + 回滚仍在 connecting 的
// state.json 记录（custom → registered）。幂等，无在途时安全。
// CLI auth proc 取消段随 cli_driver 不迁（b-reg-1）。
// Python: cancel_connect（:746-776）。
func (r *Registry) CancelConnect(name string) (map[string]any, error) {
	n := strings.TrimSpace(name)
	if n == "" {
		return nil, errors.New("mcp name is required")
	}
	connectCancelledMu.Lock()
	connectCancelled[n] = true
	connectCancelledMu.Unlock()
	// 只回滚在途 connecting 记录；已 connected 的绝不碰（取消迟到时不能
	// 悄悄摘掉一个已工作的 MCP）。
	rec := GetMcpRecord(n)
	if rec != nil && strOfAny(rec["state"]) == "connecting" {
		r.RollbackFailedConnect(n)
	}
	return map[string]any{"type": "cancelled", "name": n}, nil
}

// WasConnectCancelled 该名字的在途连接是否已被用户取消。
// Python: was_connect_cancelled（:779-781）。
func (r *Registry) WasConnectCancelled(name string) bool {
	connectCancelledMu.Lock()
	defer connectCancelledMu.Unlock()
	return connectCancelled[strings.TrimSpace(name)]
}

// ClearConnectCancel 清除取消标记（新连接开始时调用）。
// Python: clear_connect_cancel（:784-786）。
func (r *Registry) ClearConnectCancel(name string) {
	connectCancelledMu.Lock()
	defer connectCancelledMu.Unlock()
	delete(connectCancelled, strings.TrimSpace(name))
}

// ConnectMcp 连接一个 MCP。自定义 MCP（无包目录）：定义已在 state.json
// （register_custom_mcp 写为 registered），连接即置 connecting——handler 在
// 会话装配完成后再翻 connected；会话级加载由 chat.send 的 mcp 字段
// （reconcile_session_mcp）驱动，不由 connect 驱动。无记录报 not found。
// 返回定义供 handler 构造 McpServerConfig。
// Python: connect_mcp 的 package is None 分支（:789-854）；预置包分支不迁
// （b-inst-1）。
func (r *Registry) ConnectMcp(name string) (map[string]any, error) {
	n := strings.TrimSpace(name)
	if n == "" {
		return nil, errors.New("mcp name is required")
	}
	// 新连接覆盖旧取消标记（用户取消过一次后重试的场景）（:810-812）。
	r.ClearConnectCancel(n)
	rec := GetMcpRecord(n)
	if rec == nil {
		return nil, fmt.Errorf("mcp '%s' not found", n) // KeyError 等价
	}
	// 持久化为 connecting（非 connected）：server 尚未装配进 agent 会话。
	// connecting 意为"连接进行中"——get_mcp_servers 会合并它，前端显示
	// "connecting"（非幻影 "connected"），重启重读（同 connected），
	// 连接中途崩溃不会悄悄丢连接。handler 翻 connected（:824-835）。
	if err := SetMcpState(n, "connecting"); err != nil {
		return nil, err
	}
	// 返回定义供 handler 构造 McpServerConfig（:836-854）。
	itype := strings.TrimSpace(strOfAny(rec["integration_type"]))
	if itype == "" {
		itype = "remote-mcp"
	}
	mcpEntry := map[string]any{
		"name":      n,
		"transport": orDefaultStr(rec["transport"], "streamable-http"),
		"enabled":   true,
	}
	for _, key := range []string{"url", "headers", "command", "args", "env", "timeout_s", "server_id_scope"} {
		if v, ok := rec[key]; ok {
			mcpEntry[key] = v
		}
	}
	// 扁平返回（name/integration_type/auth_required 并入），handler 对预置
	// build_config_entry 结果同等消费：build_mcp_server_config(entry) 与
	// _mask_sensitive_fields(item) 顶层读 transport/url/headers。
	mcpEntry["integration_type"] = itype
	mcpEntry["auth_required"] = false
	return mcpEntry, nil
}

// RollbackFailedConnect 连接失败后的 state.json 回滚。
// 预置包 MCP（有包目录）：删记录 + 卸技能——Go 无包目录恒走 custom 分支；
// 自定义 MCP：state 翻回 registered 供用户重试/编辑。两分支都清凭证文件
// （失败连接意味着 token 未通过认证——保留会让下次 connect 跳过提示、
// 用坏 token 无限重试；清掉强制重新弹凭证框）。
// Python: rollback_failed_connect（:1018-1054）。
func (r *Registry) RollbackFailedConnect(name string) {
	n := strings.TrimSpace(name)
	if n == "" {
		return
	}
	// 无包目录 → custom 分支（b-inst-1：_resolve_package 恒 None）
	if err := SetMcpState(n, "registered"); err != nil {
		logger.Warn(logComponent).Err(err).Str("name", n).
			Msg("[mcp.registry] rollback failed")
	}
	r.wipeStoredCredentials(n)
}

// DisconnectMcp 移除一个 MCP。自定义 MCP：connected 翻回 registered（保留
// 定义，用户可免重注册直连）；清凭证；记录不存在返回 removed:false。
// handler 另调 apply_mcp_change(remove) 拆 live server。
// Python: disconnect_mcp 的 package is None 分支（:1413-1435）；预置包/CLI
// 分支不迁（b-reg-1）。
func (r *Registry) DisconnectMcp(name string) (map[string]any, error) {
	n := strings.TrimSpace(name)
	if n == "" {
		return nil, errors.New("mcp name is required")
	}
	rec := GetMcpRecord(n)
	if rec == nil {
		return map[string]any{"name": n, "removed": false}, nil
	}
	if err := SetMcpState(n, "registered"); err != nil {
		return nil, err
	}
	r.wipeStoredCredentials(n)
	return map[string]any{"name": n, "removed": true, "state": "registered"}, nil
}

// RegisterCustomMcp 注册用户自定义 MCP 到 state.json。无包实体，调用方直供
// transport/command/args/env 或 url/headers；写为 enabled + mcp:<name> scope。
// Python: register_custom_mcp（:1467-1541）。
func (r *Registry) RegisterCustomMcp(name string, config map[string]any) (map[string]any, error) {
	n := strings.TrimSpace(name)
	if n == "" {
		return nil, errors.New("mcp name is required")
	}
	// 拒绝与预置包目录撞名——connect_mcp 按目录存在性分派，预置会遮蔽自定义；
	// 自定义对自定义重名由 upsert 有意覆盖（b-inst-1：Go 无包目录，本检查
	// 恒不触发，保留为将来预置落地时的护栏）。
	if resolvePackageExists(n) {
		return nil, &McpRegistryError{
			Code: CodeNameConflict,
			Message: fmt.Sprintf(
				"MCP name '%s' conflicts with a builtin marketplace package; choose a different name", n),
		}
	}
	rawTransport := strings.ToLower(strings.TrimSpace(strOfAny(config["transport"])))
	switch rawTransport {
	case "stdio", "sse", "http", "streamable-http", "streamable_http":
	default:
		return nil, errors.New("transport must be one of stdio|sse|http|streamable-http")
	}
	// 归一化到 openjiuwen MCP client 注册表接受的值（sse/stdio/streamable-http）。
	// 'http' 非真实 client——映射为 streamable-http（:1489-1493）。
	transport := normalizeTransport(rawTransport, config)
	entry := map[string]any{
		"name":            n,
		"transport":       transport,
		"enabled":         true,
		"server_id_scope": fmt.Sprintf("mcp:%s", n),
	}
	if transport == "stdio" {
		command := strings.TrimSpace(strOfAny(config["command"]))
		if command == "" {
			return nil, errors.New("stdio transport requires command")
		}
		args := config["args"]
		if list, ok := args.([]any); ok {
			// 显式 args——command 原样，args 照用（:1500-1503）。
			entry["command"] = command
			entry["args"] = stringsToAny(stringsFromAny(list))
		} else if args == nil || (isBlankString(args)) {
			// 无显式 args：command 字段是整条调用（如 "npx -y bing-cn-mcp"），
			// 拆成 command + args。单 token command 仍补 args=[]（:1504-1512）。
			parts := strings.Fields(command)
			entry["command"] = parts[0]
			if len(parts) > 1 {
				entry["args"] = stringsToAny(parts[1:])
			} else {
				entry["args"] = []any{}
			}
		} else {
			// args 是非空字符串——包装为单元素列表（:1513-1516）。
			entry["command"] = command
			entry["args"] = []any{strOfAny(args)}
		}
		if env, ok := config["env"].(map[string]any); ok {
			entry["env"] = stringMapFromAny(env)
		}
	} else {
		url := strings.TrimSpace(strOfAny(config["url"]))
		if url == "" {
			return nil, errors.New("remote transport requires url")
		}
		entry["url"] = url
		if headers, ok := config["headers"].(map[string]any); ok {
			entry["headers"] = stringMapFromAny(headers)
		}
		if env, ok := config["env"].(map[string]any); ok {
			entry["env"] = stringMapFromAny(env)
		}
	}
	if timeoutNum, ok := numericField(config["timeout_s"]); ok && timeoutNum > 0 {
		entry["timeout_s"] = timeoutNum
	}
	prior := GetMcpRecord(n)
	wasConnected := prior != nil && strOfAny(prior["state"]) == "connected"
	integrationType := "remote-mcp"
	if transport == "stdio" {
		integrationType = "stdio-mcp"
	}
	if _, err := UpsertMcpRecord(n, entry, UpsertOptions{
		State:           "registered",
		IntegrationType: &integrationType,
	}); err != nil {
		return nil, err
	}
	entry["was_connected"] = wasConnected
	return entry, nil
}

// DeleteCustomMcp 彻底删除用户自定义 MCP——disconnect_mcp（保留记录+token
// 供重连）的终局对应。清 state.json 记录、凭证、技能。仅 source=customize
// 可删（预置由包目录驱动，state-only 删除会复活）。live server 拆卸是
// handler 的活（apply_mcp_change remove）；这里只管持久层。
// Python: delete_custom_mcp（:1544-1581）。
func (r *Registry) DeleteCustomMcp(name string) (map[string]any, error) {
	n := strings.TrimSpace(name)
	if n == "" {
		return nil, errors.New("mcp name is required")
	}
	if resolvePackageExists(n) {
		return nil, fmt.Errorf("MCP '%s' is a built-in marketplace package and cannot be deleted", n)
	}
	rec := GetMcpRecord(n)
	if rec == nil {
		return nil, fmt.Errorf("mcp '%s' not found in state", n) // KeyError 等价
	}
	wasConnected := strings.TrimSpace(strOfAny(rec["state"])) == "connected"
	RemoveMcpRecord(n) // 定义唯一归宿（自定义从不写 config.yaml）
	// 尽力而为：凭证/权限失败不得中断删除（:1570-1575）。
	r.Credentials.DeleteMcp(n)
	// 技能卸载段：自定义 MCP 无捆绑技能目录，no-op（b-skip-1 不迁 skill_installer）
	return map[string]any{"name": n, "removed": true, "was_connected": wasConnected}, nil
}

// SaveMcpCredentials 持久化用户为 form-B MCP 提供的 token。写入按 MCP 名键控
// 的本地凭证存储，绝不回显。connect_mcp 在解析 ${VAR} 占位符时读取。
// Python: save_mcp_credentials（:1584-1602）。
func (r *Registry) SaveMcpCredentials(name string, tokens map[string]any) (map[string]any, error) {
	n := strings.TrimSpace(name)
	if n == "" {
		return nil, errors.New("mcp name is required")
	}
	if tokens == nil || len(tokens) == 0 {
		return nil, errors.New("tokens (non-empty dict) is required")
	}
	savedKeys := []string{}
	for key, value := range tokens {
		if value == nil {
			continue
		}
		r.Credentials.SaveToken(n, key, fmt.Sprintf("%v", value))
		savedKeys = append(savedKeys, key)
	}
	sort.Strings(savedKeys)
	return map[string]any{"name": n, "saved_keys": savedKeys}, nil
}

// RegisterRegistryToCommon 注册 mcp_registry 能力域（幂等）。
// Python: _register_common_provider（:1634-1644）。
func RegisterRegistryToCommon(r *Registry) {
	commonRegister("mcp_registry", r)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// connectedServerNames state.json 中 state==connected 的 MCP 名集
// （前端 "connected" 徽标，不含 connecting）。Python: _connected_server_names（:404-427）。
func (r *Registry) connectedServerNames() map[string]bool {
	names := map[string]bool{}
	for _, rec := range ListTrulyConnectedMcps() {
		if n := strings.TrimSpace(strOfAny(rec["name"])); n != "" {
			names[n] = true
		}
	}
	return names
}

// connectionStateOf state 值 → connection_state 派生。
func connectionStateOf(stateVal string) string {
	switch stateVal {
	case "connected":
		return "connected"
	case "connecting":
		return "connecting"
	default:
		return "disconnected"
	}
}

// resolvePackageExists 包目录解析（b-inst-1：Go 无预置包目录，恒 false）。
// Python: _resolve_package(n) is not None。保留调用点，预置包落地时替换实现。
func resolvePackageExists(name string) bool { return false }

// isStaleMarketplaceRecord state 记录指向已消失的 marketplace 包时为真。
// 只读过滤；state.json 不动。Go 无包目录 → 包解析段恒缺；判据=遗留 builtin id
// 或 cli/skill-only 类型（自定义只可能是 stdio/remote）。
// Python: is_stale_marketplace_record（:159-195）；包解析与 Hub 安装态分支
// 不迁（b-skip-1/b-inst-1）。
func isStaleMarketplaceRecord(name string, record map[string]any) bool {
	n := strings.TrimSpace(name)
	if n == "" {
		return false
	}
	if legacyBuiltinPackageIds[n] {
		return true
	}
	if record == nil {
		record = GetMcpRecord(n)
	}
	if record != nil {
		itype := strings.TrimSpace(strOfAny(record["integration_type"]))
		if itype == "cli" || itype == "skill-only" {
			return true
		}
	}
	return false
}

// maskMcpSpec 返回 mcp_spec 副本，敏感键值整体打码为 ***。
// Python: _mask_mcp_spec（:298-303）。
func maskMcpSpec(mcpSpec map[string]any) map[string]any {
	masked := make(map[string]any, len(mcpSpec))
	for k, v := range mcpSpec {
		masked[k] = v
	}
	for key := range sensitiveMcpKeys {
		if m, ok := masked[key].(map[string]any); ok {
			starred := map[string]any{}
			for k := range m {
				starred[k] = "***"
			}
			masked[key] = starred
		}
	}
	return masked
}

// normalizeTransport 把 mcp.json transport 值映射到 openjiuwen 接受值。
// 规则：sse/stdio 原样；streamableHttp 三种写法 → streamable-http；
// 'http' 非真实 client → streamable-http；未知/空按 command vs url 推导。
// Python: _normalize_transport（:689-714）。
func normalizeTransport(raw string, cfg map[string]any) string {
	t := strings.ToLower(strings.TrimSpace(raw))
	switch t {
	case "sse", "stdio":
		return t
	case "streamablehttp", "streamable-http", "streamable_http":
		return "streamable-http"
	case "http":
		return "streamable-http"
	}
	if strOfAny(cfg["command"]) != "" {
		return "stdio"
	}
	return "streamable-http"
}

// wipeStoredCredentials 删除 MCP 本地凭证文件。断联即断认证，${VAR} token
// 不得滞留磁盘（重连重新提示）。尽力而为：失败不拖住断联主流程。
// Python: _wipe_stored_credentials（:1397-1410）。
func (r *Registry) wipeStoredCredentials(n string) {
	r.Credentials.DeleteMcp(n)
}

// entryMissingTokens 收集 entry 中尚未入库的 ${VAR} 占位符差集。
// Python: _entry_missing_tokens（:1057-1065）。
func (r *Registry) entryMissingTokens(entry map[string]any) map[string]bool {
	found := ExtractPlaceholders(entry)
	if len(found) == 0 {
		return map[string]bool{}
	}
	name := strings.TrimSpace(strOfAny(entry["name"]))
	stored := map[string]bool{}
	if name != "" {
		for k := range r.Credentials.GetAll(name) {
			stored[k] = true
		}
	}
	missing := map[string]bool{}
	for _, k := range found {
		if !stored[k] {
			missing[k] = true
		}
	}
	return missing
}

// orDefaultStr rec 值非空字符串返回之，否则 fallback。
func orDefaultStr(v any, fallback string) string {
	if s := strOfAny(v); s != "" {
		return s
	}
	return fallback
}

// orDefaultList rec 值是列表返回之，否则空列表。
func orDefaultList(v any) []any {
	if list, ok := v.([]any); ok {
		return list
	}
	return []any{}
}

// orDefaultMap rec 值是 dict 返回之，否则空 dict。
func orDefaultMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// isBlankString 值是空白字符串。
func isBlankString(v any) bool {
	s, ok := v.(string)
	return ok && strings.TrimSpace(s) == ""
}

// stringsFromAny []any → []string（非字符串元素跳过）。
func stringsFromAny(list []any) []string {
	out := make([]string, 0, len(list))
	for _, v := range list {
		out = append(out, strOfAny(v))
	}
	return out
}

// stringsToAny []string → []any。
func stringsToAny(list []string) []any {
	out := make([]any, len(list))
	for i, v := range list {
		out[i] = v
	}
	return out
}

// stringMapFromAny map[string]any → 全字符串化 map（Python :1517-1518）。
func stringMapFromAny(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[strOfAny(k)] = strOfAny(v)
	}
	return out
}

// numericField 宽松取正数值（int/float）。
func numericField(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	}
	return 0, false
}

// IsStaleMarketplaceRecord 导出陈旧记录判定（common get_mcp_servers 合并段
// 经 mcp_registry 能力域消费）。Python: is_stale_marketplace_record。
func (r *Registry) IsStaleMarketplaceRecord(name string, record map[string]any) bool {
	return isStaleMarketplaceRecord(name, record)
}
