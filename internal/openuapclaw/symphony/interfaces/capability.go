package interfaces

import (
	"context"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// CapabilityProvider 归一化能力清单的异步来源（对齐 capability.py:13 Protocol）。
type CapabilityProvider interface {
	// Capabilities 返回当前提供方快照中的能力清单
	Capabilities(ctx context.Context) ([]*models.CapabilityDescriptor, error)
	// SourceSnapshot 返回当前提供方快照的稳定身份
	SourceSnapshot(ctx context.Context) (*models.SourceSnapshot, error)
}

// AtomicCapabilityProvider 原子读取清单与身份的可选扩展（对齐 capability.py:28）
type AtomicCapabilityProvider interface {
	CapabilityProvider
	// InventorySnapshot 返回一次相互一致的快照与清单
	InventorySnapshot(ctx context.Context) (*models.SourceSnapshot, []*models.CapabilityDescriptor, error)
}
