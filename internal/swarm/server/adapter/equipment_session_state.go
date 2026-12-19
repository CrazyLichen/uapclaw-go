package adapter

// 会话装备快照读写（session_equipment）。
// 对应 Python: session_metadata.py:1763 save_session_equipment / :1799 get_session_equipment
// ——底座复用 Go 同层对应物 server/session/session_metadata.go。

import (
	"context"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// ──────────────────────────── 结构体 ────────────────────────────

// sessionEquipmentSnapshot 会话装备快照（对齐 Python 字段名，线上/落盘键一致）。
type sessionEquipmentSnapshot struct {
	AgentTemplateName string
	PluginNames       []string
	MCP               []string
}

// toMap 归一化为落盘 map（对齐 Python save_session_equipment 的 snapshot 结构）。
func (s sessionEquipmentSnapshot) toMap() map[string]any {
	return map[string]any{
		"agent_template_name": s.AgentTemplateName,
		"plugin_names":        s.PluginNames,
		"mcp":                 s.MCP,
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// getSessionEquipment 读取归一化装备快照，无记录返回零值快照。
// 对齐 Python: session_metadata.py:1799 get_session_equipment。
func (d *DeepAdapter) getSessionEquipment(_ context.Context, sessionID string) sessionEquipmentSnapshot {
	if strings.TrimSpace(sessionID) == "" {
		return sessionEquipmentSnapshot{}
	}
	metadata := session.GetSessionMetadata(sessionID)
	raw, _ := metadata["session_equipment"].(map[string]any)
	if raw == nil {
		return sessionEquipmentSnapshot{}
	}
	snap := sessionEquipmentSnapshot{}
	if name, ok := raw["agent_template_name"].(string); ok {
		snap.AgentTemplateName = strings.TrimSpace(name)
	}
	snap.PluginNames = normalizeEquipmentNames(raw["plugin_names"])
	snap.MCP = normalizeEquipmentNames(raw["mcp"])
	return snap
}

// saveSessionEquipment 持久化成功挂载后的有效装备快照。
// 对齐 Python: session_metadata.py:1763 save_session_equipment——快照相等短路；
// agent_template_name/plugin_names 归一化后写回。
func (d *DeepAdapter) saveSessionEquipment(_ context.Context, sessionID string, snap sessionEquipmentSnapshot) {
	if strings.TrimSpace(sessionID) == "" {
		return
	}
	snap.AgentTemplateName = strings.TrimSpace(snap.AgentTemplateName)
	snap.PluginNames = normalizeEquipmentNames(snap.PluginNames)
	snap.MCP = normalizeEquipmentNames(snap.MCP)
	current := d.getSessionEquipment(context.Background(), sessionID)
	if current.AgentTemplateName == snap.AgentTemplateName &&
		equalStringSlices(current.PluginNames, snap.PluginNames) &&
		equalStringSlices(current.MCP, snap.MCP) {
		return
	}
	session.UpdateSessionMetadata(session.SessionMetadataUpdate{
		SessionID:        sessionID,
		SessionEquipment: snap.toMap(),
	})
}

// normalizeEquipmentNames 归一化装备名列表（对齐 Python _normalize_session_equipment_names：
// trim + 去空 + 去重保序）。
func normalizeEquipmentNames(raw any) []string {
	list, ok := raw.([]string)
	if !ok {
		return nil
	}
	seen := make(map[string]bool, len(list))
	out := make([]string, 0, len(list))
	for _, name := range list {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// equalStringSlices 顺序等价比较（装备名快照短路判定用）。
func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
