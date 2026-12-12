// Package mcp 内 state_store——MCP 连接状态存储读写全量。
// 对齐 Python state_store.py 全量（:1-425）；_register_common_provider 以
// RegisterToCommon（mcp_state 能力域）等价落地。2026-12-12 自定义 MCP 连接器
// 批补齐写侧，原缺口 10.3.31g 销账。
package mcp

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	"github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// stateVersion state.json 版本（Python _STATE_VERSION）
	stateVersion = 1
	// stateFileName 状态文件名（Python _STATE_FILE）
	stateFileName = "state.json"
	// mcpRootDir 统一 MCP 数据根目录名（Python _MCP_ROOT）
	mcpRootDir = "mcp"
	// skillsSubDir MCP 捆绑技能根子目录（connected_mcp_skill_dirs 的 skills_root）
	skillsSubDir = "skills"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// stateMu state.json 变更串行锁；reload 读并发安全（读到旧快照最多得到
// "尚未连接"，下次 reload 重试即修正）。Python _lock 等价。
var stateMu sync.RWMutex

// mcpStateRegisterOnce mcp_state 域一次性注册（Python: _register_common_provider
// :432-442 import 即注册；Go 侧按 team_binding_store 惯例在首次取用点注册，
// 消费方经 common.Provider("mcp_state") 断言方法集）。
var mcpStateRegisterOnce sync.Once

// ──────────────────────────── 结构体 ────────────────────────────

// UpsertOptions UpsertMcpRecord 的可选参数（Python 关键字参数展开）。
type UpsertOptions struct {
	// State 连接态，缺省 "connected"（Python state 参数默认值）。
	State string
	// IntegrationType 集成类型，nil 不触碰既有值。
	IntegrationType *string
	// Skills 捆绑技能名单，nil 不触碰既有值。
	Skills []string
	// Enabled TUI/全局默认开关，nil 不触碰既有值。
	Enabled *bool
}

// ──────────────────────────── 导出函数 ────────────────────────────

// McpRoot <workspace>/mcp/ —— 统一 MCP 数据根。
// Python: _mcp_root（state_store.py:58-60）。
func McpRoot() string {
	return filepath.Join(workspace.WorkspaceDir(), mcpRootDir)
}

// StatePath state.json 全路径。
// Python: _state_path（:69-70）。
func StatePath() string {
	return filepath.Join(McpRoot(), stateFileName)
}

// ReadMcpState 供 get_mcp_servers 合并的公开读取（返回新 dict）。
// Python: read_mcp_state（:100-103）。
func ReadMcpState() map[string]any {
	stateMu.Lock()
	defer stateMu.Unlock()
	return loadState()
}

// GetMcpRecord 返回单个 MCP 的状态记录，缺失返回 nil。
// Python: get_mcp_record（:105-112）。
func GetMcpRecord(name string) map[string]any {
	n := strings.TrimSpace(name)
	if n == "" {
		return nil
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	cons, _ := loadState()["mcp"].(map[string]any)
	rec, _ := cons[n].(map[string]any)
	return rec
}

// ListConnectedMcps 视为存活（state ∈ {connected, connecting}）的 MCP 全集。
// connecting 也算：入口已持久化、重启重读（注册/凭据路径必须含 connecting）。
// Python: list_connected_mcps（:131-162）。
func ListConnectedMcps() []map[string]any {
	stateMu.Lock()
	defer stateMu.Unlock()
	cons, _ := loadState()["mcp"].(map[string]any)
	return filterByStates(cons, map[string]bool{"connected": true, "connecting": true})
}

// ListTrulyConnectedMcps 仅 state==connected（connecting 排除）——前端
// "connected" 徽标只反映完成注册的 MCP。Python: list_truly_connected_mcps（:164-183）。
func ListTrulyConnectedMcps() []map[string]any {
	stateMu.Lock()
	defer stateMu.Unlock()
	cons, _ := loadState()["mcp"].(map[string]any)
	return filterByStates(cons, map[string]bool{"connected": true})
}

// ListConnectingMcps 仅 state==connecting（连接进行中）——前端 "connecting"
// 徽标驱动。Python: list_connecting_mcps（:185-201）。
func ListConnectingMcps() []map[string]any {
	stateMu.Lock()
	defer stateMu.Unlock()
	cons, _ := loadState()["mcp"].(map[string]any)
	return filterByStates(cons, map[string]bool{"connecting": true})
}

// ListTuiEnabledMcps 存活且 TUI/全局默认 enabled=True 的 MCP 全集。
// TUI 渠道（根 adapter）加载 config.yaml enabled 与这些记录的并集；web 忽略
// enabled（按 chat.send 的 mcp 字段加载）。Python: list_tui_enabled_mcps（:203-223）。
func ListTuiEnabledMcps() []map[string]any {
	out := []map[string]any{}
	for _, rec := range ListConnectedMcps() {
		if enabled, ok := rec["enabled"].(bool); ok && enabled {
			out = append(out, rec)
		}
	}
	return out
}

// ListRegisteredMcps state ∈ {registered, connected} 的自定义 MCP 全集——
// mcp.list 需要让已注册（未连接）的也露出，用户才能点连接。
// Python: list_registered_mcps（:249-268）。
func ListRegisteredMcps() []map[string]any {
	stateMu.Lock()
	defer stateMu.Unlock()
	cons, _ := loadState()["mcp"].(map[string]any)
	return filterByStates(cons, map[string]bool{"registered": true, "connected": true})
}

// ConnectedMcpSkillDirs 连接中 MCP 的捆绑技能目录。
// Python: connected_mcp_skill_dirs（:225-246）：state.json 连接记录逐个取
// <workspace>/mcp/skills/<name>/，磁盘存在才返回——断连删除记录后技能随
// 下一次扫描消失；remote/stdio MCP（无捆绑技能）从不写目录，自然缺席。
// 返回 [{"name", "dir"}] 形态。
func ConnectedMcpSkillDirs() []map[string]string {
	skillsRoot := filepath.Join(McpRoot(), skillsSubDir)
	out := []map[string]string{}
	for _, rec := range ListConnectedMcps() {
		name := strings.TrimSpace(strOfAny(rec["name"]))
		if name == "" {
			continue
		}
		d := filepath.Join(skillsRoot, name)
		if info, err := os.Stat(d); err == nil && info.IsDir() {
			out = append(out, map[string]string{"name": name, "dir": d})
		}
	}
	// Python dict 顺序 = state.json 键序（json 保序）；Go map 无序 → 按 name
	// 排序保证确定性（扫描根顺序影响多根同名去重的先扫优先，须稳定）。
	sort.Slice(out, func(i, j int) bool { return out[i]["name"] < out[j]["name"] })
	return out
}

// SaveState 原子写 state.json（无 BOM、排序键保证 diff 稳定）。
// Python: _save（:107-119）。写侧 upsert/remove/set_state 已随 2026-12-12
// 自定义 MCP 连接器批补齐（原缺口 10.3.31g 销账）。
func SaveState(state map[string]any) {
	root := McpRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		logger.Warn(logger.ComponentAgentServer).
			Str("path", root).
			Msg("[mcp.state] failed to ensure mcp dir")
		return
	}
	p := StatePath()
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		logger.Warn(logger.ComponentAgentServer).Err(err).
			Msg("[mcp.state] failed to serialize state")
		return
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		logger.Warn(logger.ComponentAgentServer).Err(err).
			Str("path", p).
			Msg("[mcp.state] failed to write")
		return
	}
	if err := os.Rename(tmp, p); err != nil {
		logger.Warn(logger.ComponentAgentServer).Err(err).
			Str("path", p).
			Msg("[mcp.state] failed to write")
	}
}

// UpsertMcpRecord 插入或更新一条 MCP 记录。entry 是 build_config_entry 结果
// （或自定义 MCP dict），其 transport/url/headers/command/args/env 字段原样存储
// （占位符保留给 CredentialStore 解析）。
// Python: upsert_mcp_record（state_store.py:272-319）。首插 enabled 默认 False
// （仅 TUI 读；web 忽略），更新时除非显式传入否则保留原值。
func UpsertMcpRecord(name string, entry map[string]any, opts UpsertOptions) (map[string]any, error) {
	n := strings.TrimSpace(name)
	if n == "" {
		return nil, errors.New("mcp name is required")
	}
	state := opts.State
	if state == "" {
		state = "connected"
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	st := loadState()
	cons, _ := st["mcp"].(map[string]any)
	if cons == nil {
		cons = map[string]any{}
		st["mcp"] = cons
	}
	prior, hasPrior := cons[n]
	var record map[string]any
	if m, ok := prior.(map[string]any); ok && hasPrior {
		record = make(map[string]any, len(m)+8)
		for k, v := range m {
			record[k] = v
		}
	} else {
		record = map[string]any{}
	}
	// 首插默认 enabled=False；后续 upsert 除非显式传入否则保留。
	if _, ok := record["enabled"]; !ok && !hasPrior {
		record["enabled"] = false
	}
	// 合并 entry 的连接字段（占位符原样保留）。
	for _, k := range []string{"transport", "url", "headers", "command", "args", "env",
		"timeout_s", "server_id_scope"} {
		if v, ok := entry[k]; ok {
			record[k] = v
		}
	}
	record["state"] = state
	if opts.IntegrationType != nil {
		record["integration_type"] = *opts.IntegrationType
	}
	if opts.Skills != nil {
		record["skills"] = append([]string{}, opts.Skills...)
	}
	if opts.Enabled != nil {
		record["enabled"] = *opts.Enabled
	}
	cons[n] = record
	SaveState(st)
	out := make(map[string]any, len(record))
	for k, v := range record {
		out[k] = v
	}
	return out, nil
}

// RemoveMcpRecord 删除一条 MCP 记录，返回被删记录或 nil。
// Python: remove_mcp_record（:322-333）。
func RemoveMcpRecord(name string) map[string]any {
	n := strings.TrimSpace(name)
	if n == "" {
		return nil
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	st := loadState()
	cons, _ := st["mcp"].(map[string]any)
	removed, ok := cons[n]
	if !ok {
		return nil
	}
	delete(cons, n)
	SaveState(st)
	rec, _ := removed.(map[string]any)
	return rec
}

// SetMcpState 翻转 MCP 的连接态（如 registered → connected）。
// connect_mcp 对定义已落在 state.json 的自定义 MCP 只翻态，定义字段不动。
// Python: set_mcp_state（:336-353）。缺失报 KeyError 等价 error。
func SetMcpState(name, state string) error {
	n := strings.TrimSpace(name)
	if n == "" {
		return errors.New("mcp name is required")
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	st := loadState()
	cons, _ := st["mcp"].(map[string]any)
	rec, ok := cons[n].(map[string]any)
	if !ok {
		return errors.New("mcp '" + n + "' not found in state")
	}
	rec["state"] = strings.TrimSpace(state)
	SaveState(st)
	return nil
}

// RecordToMcpEntry 把 state.json 的 MCP 记录转成 mcp.servers 形状的 dict。
// 与 build_config_entry 产物同形，get_mcp_servers 据此把 state.json MCP 并入
// config.yaml 同一列表。skill-only MCP（无 transport/url/command）返回 nil——
// 没有 MCP server 可注册，不得进合并列表。Python: record_to_mcp_entry（:356-388）。
func RecordToMcpEntry(name string, record map[string]any) map[string]any {
	n := strings.TrimSpace(name)
	hasMcpHost := strOfAny(record["transport"]) != "" ||
		strOfAny(record["url"]) != "" ||
		strOfAny(record["command"]) != ""
	if !hasMcpHost {
		return nil
	}
	entry := map[string]any{"name": n}
	transport := strOfAny(record["transport"])
	if transport == "" {
		transport = "streamable-http"
	}
	entry["transport"] = transport
	for _, k := range []string{"url", "headers", "command", "args", "env",
		"timeout_s", "server_id_scope"} {
		if v, ok := record[k]; ok && v != nil {
			entry[k] = v
		}
	}
	// enabled 是 TUI 专用；原样携带（缺省旧记录在读侧按 False 处理）。
	if _, ok := record["enabled"]; ok {
		entry["enabled"] = record["enabled"] == true
	}
	return entry
}

// SetMcpEnabled 翻转 MCP 的 TUI/全局默认 enabled 标志（连接态不变）。
// 仅 TUI 读 enabled；web 按 chat.send 的 mcp 字段加载。Python: set_mcp_enabled（:391-408）。
func SetMcpEnabled(name string, enabled bool) error {
	n := strings.TrimSpace(name)
	if n == "" {
		return errors.New("mcp name is required")
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	st := loadState()
	cons, _ := st["mcp"].(map[string]any)
	rec, ok := cons[n].(map[string]any)
	if !ok {
		return errors.New("mcp '" + n + "' not found in state")
	}
	rec["enabled"] = enabled
	SaveState(st)
	return nil
}

// McpStateProvider mcp_state 能力域 facade——把本包模块级函数收敛成一个
// 结构体注册给 common 注入点（Python 注册的是模块本体；Go 按方法集断言惯例
// 落成结构体）。Python: state_store.py __all__ 全量。
type McpStateProvider struct{}

// ReadState 读 state.json（read_mcp_state）。
func (McpStateProvider) ReadState() map[string]any { return ReadMcpState() }

// Record 取单条记录（get_mcp_record）。
func (McpStateProvider) Record(name string) map[string]any { return GetMcpRecord(name) }

// Upsert 插入或更新记录（upsert_mcp_record）。
func (p McpStateProvider) Upsert(name string, entry map[string]any, opts UpsertOptions) (map[string]any, error) {
	return UpsertMcpRecord(name, entry, opts)
}

// Remove 删除记录（remove_mcp_record）。
func (McpStateProvider) Remove(name string) map[string]any { return RemoveMcpRecord(name) }

// SetState 翻转连接态（set_mcp_state）。
func (McpStateProvider) SetState(name, state string) error { return SetMcpState(name, state) }

// SetEnabled 翻转 TUI enabled 标志（set_mcp_enabled）。
func (McpStateProvider) SetEnabled(name string, enabled bool) error {
	return SetMcpEnabled(name, enabled)
}

// Entry 记录转 mcp.servers 形状（record_to_mcp_entry）。
func (McpStateProvider) Entry(name string, record map[string]any) map[string]any {
	return RecordToMcpEntry(name, record)
}

// Connected 存活 MCP 全集（list_connected_mcps）。
func (McpStateProvider) Connected() []map[string]any { return ListConnectedMcps() }

// Registered 自定义 MCP 全集（list_registered_mcps）。
func (McpStateProvider) Registered() []map[string]any { return ListRegisteredMcps() }

// RegisterToCommon 注册 mcp_state 能力域（幂等）。
// Python: _register_common_provider（:432-442）。
func RegisterToCommon() {
	mcpStateRegisterOnce.Do(func() {
		common.Register("mcp_state", McpStateProvider{})
	})
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// loadState 读 state.json；容忍 BOM 与缺失/损坏文件。
// Python: _load（:82-99）：utf-8-sig 容忍旧工具（PowerShell Set-Content）写
// 的 BOM；解析失败/非 dict 回落空态并补默认键。
func loadState() map[string]any {
	p := StatePath()
	raw, err := os.ReadFile(p)
	if err != nil {
		return emptyState()
	}
	// utf-8-sig：剥前导 BOM
	text := strings.TrimPrefix(string(raw), "\ufeff")
	var data map[string]any
	if err := json.Unmarshal([]byte(text), &data); err != nil {
		logger.Warn(logger.ComponentAgentServer).Err(err).
			Str("path", p).
			Msg("[mcp.state] failed to read")
		return emptyState()
	}
	if data == nil {
		return emptyState()
	}
	if _, ok := data["version"]; !ok {
		data["version"] = stateVersion
	}
	if _, ok := data["mcp"]; !ok {
		data["mcp"] = map[string]any{}
	}
	if _, ok := data["mounts"]; !ok {
		data["mounts"] = map[string]any{}
	}
	return data
}

// emptyState 空态（Python _empty_state :75-77）。
func emptyState() map[string]any {
	return map[string]any{
		"version": stateVersion,
		"mcp":     map[string]any{},
		"mounts":  map[string]any{},
	}
}

// filterByStates 按 state 集合过滤并补 name 键（list_*_mcps 公共尾部）。
func filterByStates(cons map[string]any, states map[string]bool) []map[string]any {
	out := []map[string]any{}
	// 排序保证确定性（Python dict 保序；Go map 无序）
	names := make([]string, 0, len(cons))
	for name := range cons {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		c, ok := cons[name].(map[string]any)
		if !ok {
			continue
		}
		st := strOfAny(c["state"])
		if !states[st] {
			continue
		}
		rec := map[string]any{}
		for k, v := range c {
			rec[k] = v
		}
		rec["name"] = name
		out = append(out, rec)
	}
	return out
}

// strOfAny 宽松字符串化。
func strOfAny(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
