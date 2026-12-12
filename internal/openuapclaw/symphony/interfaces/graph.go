package interfaces

import (
	"context"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// SkillGraphUpdater 已批准 Skill 资产变更后的窄集成协议（对齐 graph.py:14 Protocol）。
// 返回类型 models.GraphMutationResult 为偏差 D-16-1-a 的迁位定义
// （Python 位于 orchestration/contracts.py，Go 无前向引用）。
type SkillGraphUpdater interface {
	// AddSkills 发布一批新增 Skill 的原子变更
	AddSkills(ctx context.Context, changedSkillIDs []string, requestID, sourceRevision string) (*models.GraphMutationResult, error)
	// UpdateSkills 发布一批更新 Skill 的原子变更
	UpdateSkills(ctx context.Context, changedSkillIDs []string, requestID, sourceRevision string) (*models.GraphMutationResult, error)
	// DeleteSkills 发布一批删除 Skill 的原子变更
	DeleteSkills(ctx context.Context, changedSkillIDs []string, requestID, sourceRevision string) (*models.GraphMutationResult, error)
}
