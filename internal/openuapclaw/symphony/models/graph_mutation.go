package models

import (
	"encoding/json"
	"fmt"
)

// ──────────────────────────── 结构体 ────────────────────────────

// GraphMutationDelta 一次原子变更批物化的图谱变化量。
// 对齐 orchestration/contracts.py:32；偏差 D-16-1-a：Python 位于 orchestration 包，
// Go 因无前向引用迁入 models 供 interfaces.SkillGraphUpdater 编译期消费。
type GraphMutationDelta struct {
	// AddedNodeCount 新增节点数
	AddedNodeCount int `json:"added_node_count,omitempty"`
	// UpdatedNodeCount 更新节点数
	UpdatedNodeCount int `json:"updated_node_count,omitempty"`
	// RemovedNodeCount 移除节点数
	RemovedNodeCount int `json:"removed_node_count,omitempty"`
	// AddedEdgeCount 新增边数
	AddedEdgeCount int `json:"added_edge_count,omitempty"`
	// RemovedEdgeCount 移除边数
	RemovedEdgeCount int `json:"removed_edge_count,omitempty"`
}

// GraphMutationResult 一次同质 Skill 变更批原子应用的结果。
// 对齐 orchestration/contracts.py:43（偏差 D-16-1-a 同上）。
type GraphMutationResult struct {
	// RequestID 请求标识
	RequestID string `json:"request_id"`
	// Operation 操作（字面量 add|update|delete）
	Operation string `json:"operation"`
	// Status 状态（字面量 published|noop）
	Status string `json:"status"`
	// PreviousVersion 变更前版本
	PreviousVersion string `json:"previous_version"`
	// Version 变更后版本
	Version string `json:"version"`
	// SourceSnapshotID 源快照标识
	SourceSnapshotID string `json:"source_snapshot_id"`
	// ChangedCapabilityIDs 变更能力标识元组
	ChangedCapabilityIDs []string `json:"changed_capability_ids"`
	// Delta 物化变化量
	Delta GraphMutationDelta `json:"delta"`
	// Diagnostics 诊断信息元组
	Diagnostics []map[string]any `json:"diagnostics,omitempty"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewGraphMutationDelta 构造入口
func NewGraphMutationDelta(addedNodeCount, updatedNodeCount, removedNodeCount, addedEdgeCount, removedEdgeCount int) (*GraphMutationDelta, error) {
	d := &GraphMutationDelta{
		AddedNodeCount:   addedNodeCount,
		UpdatedNodeCount: updatedNodeCount,
		RemovedNodeCount: removedNodeCount,
		AddedEdgeCount:   addedEdgeCount,
		RemovedEdgeCount: removedEdgeCount,
	}
	return d, d.validate()
}

// NewGraphMutationResult 构造入口：operation/status 字面量校验
func NewGraphMutationResult(requestID, operation, status, previousVersion, version, sourceSnapshotID string,
	changedCapabilityIDs []string, delta GraphMutationDelta, diagnostics []map[string]any) (*GraphMutationResult, error) {
	r := &GraphMutationResult{
		RequestID:            requestID,
		Operation:            operation,
		Status:               status,
		PreviousVersion:      previousVersion,
		Version:              version,
		SourceSnapshotID:     sourceSnapshotID,
		ChangedCapabilityIDs: changedCapabilityIDs,
		Delta:                delta,
		Diagnostics:          diagnostics,
	}
	return r, r.validate()
}

// UnmarshalJSON 反序列化入口：extra=ignore + 同一 validate
func (r *GraphMutationResult) UnmarshalJSON(data []byte) error {
	type alias GraphMutationResult
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*r = GraphMutationResult(a)
	return r.validate()
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// validate GraphMutationDelta 校验：计数非负
func (d *GraphMutationDelta) validate() error {
	for name, count := range map[string]int{
		"added_node_count":   d.AddedNodeCount,
		"updated_node_count": d.UpdatedNodeCount,
		"removed_node_count": d.RemovedNodeCount,
		"added_edge_count":   d.AddedEdgeCount,
		"removed_edge_count": d.RemovedEdgeCount,
	} {
		if count < 0 {
			return fmt.Errorf("%s: 计数不可为负，得 %d", name, count)
		}
	}
	return nil
}

// validate GraphMutationResult 校验：operation/status 字面量集 + delta 校验
func (r *GraphMutationResult) validate() error {
	switch r.Operation {
	case "add", "update", "delete":
	default:
		return fmt.Errorf("operation: 必须为 add|update|delete，得 %q", r.Operation)
	}
	switch r.Status {
	case "published", "noop":
	default:
		return fmt.Errorf("status: 必须为 published|noop，得 %q", r.Status)
	}
	if err := r.Delta.validate(); err != nil {
		return err
	}
	return nil
}
