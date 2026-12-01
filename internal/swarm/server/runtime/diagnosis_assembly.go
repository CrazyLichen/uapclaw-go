package runtime

import (
	"context"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/guidance"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/kbsearch"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"
)

const logComponentDiagnosisAssembly = logger.ComponentAgentServer

// ──────────────────────────── 结构体 ────────────────────────────

// DiagnosisAssembly 诊断工作流装配产物（31.10 拍板 6：触发权归属诊断域）。
// Workflow 可重入（每次调用产全新实例，会话态在 checkpointer 不在图实例——
// 跨 Invoke 恢复由调用方重新构造后 Invoke）。
type DiagnosisAssembly struct {
	// Workflow 诊断工作流图（NewDiagnosisWorkflow 产物）
	Workflow *workflow.Workflow
	// KBDomain 装配所用的 kb_admin 域引用（runner 历史沉淀/SettleNode 侧消费）
	KBDomain *kbadmin.Domain
}

// ──────────────────────────── 导出函数 ────────────────────────────

// AssembleDiagnosisWorkflow 诊断域装配入口（系统库启动创建的唯一触发点）：
//
//	①系统库幂等 upsert（工单首问前库必就绪；embedding 指纹不一致自动重建）；
//	②产出 graph KB 实例拼装检索 deps（31.9 集成套件 newCase 同款形态）；
//	③判别引导运行时（models.defaults 首个条目；无条目时 GuidanceRuntime 降级禁用）；
//	④NewDiagnosisWorkflow 成图。
//
// Python 对应物：问题定位工作流装配（openjiuwen 领域 31 设计，Go 侧 31.10 新增域）。
func AssembleDiagnosisWorkflow(ctx context.Context, kbDomain *kbadmin.Domain,
	cfg *diagstate.WorkflowConfig) (*DiagnosisAssembly, error) {
	if kbDomain == nil {
		return nil, fmt.Errorf("诊断装配: kbDomain 为空")
	}
	if cfg == nil {
		return nil, fmt.Errorf("诊断装配: WorkflowConfig 为空")
	}

	// 步①：系统库幂等 upsert（能力本体 kbadmin/system_kb.go 31.5 落地；
	// 触发权 31.10 迁入诊断域——原 getKBDomain 内嵌触发点已删除）
	if err := kbDomain.UpsertSystemKBs(ctx); err != nil {
		logger.Error(logComponentDiagnosisAssembly).Err(err).
			Msg("system kb upsert failed on diagnosis assembly")
		return nil, fmt.Errorf("诊断装配: 系统库 upsert 失败: %w", err)
	}

	// 步②：系统库实例 → 检索 deps（history 库 sealed 全锁唯一写方为 SettleNode；
	// 读侧实例经工厂构造返回接口，deps 收具体类型 *GraphKnowledgeBase——
	// 31.9 集成套件 newCase 同款断言；graph 类型必为 GraphKnowledgeBase，断言失败即装配错）
	hkbI, err := kbDomain.KB.Factory().CreateKnowledgeBase(ctx, kbadmin.SystemHistoryKBID, "graph")
	if err != nil {
		logger.Error(logComponentDiagnosisAssembly).Err(err).
			Str("kb_id", kbadmin.SystemHistoryKBID).
			Msg("diagnosis history kb instance build failed")
		return nil, fmt.Errorf("诊断装配: 历史库实例构造失败: %w", err)
	}
	bkbI, err := kbDomain.KB.Factory().CreateKnowledgeBase(ctx, kbadmin.SystemBusinessKBID, "graph")
	if err != nil {
		logger.Error(logComponentDiagnosisAssembly).Err(err).
			Str("kb_id", kbadmin.SystemBusinessKBID).
			Msg("diagnosis business kb instance build failed")
		return nil, fmt.Errorf("诊断装配: 业务库实例构造失败: %w", err)
	}
	hkb, ok := hkbI.(*knowledgebase.GraphKnowledgeBase)
	if !ok {
		return nil, fmt.Errorf("诊断装配: 历史库实例非 GraphKnowledgeBase（%T）", hkbI)
	}
	bkb, ok := bkbI.(*knowledgebase.GraphKnowledgeBase)
	if !ok {
		return nil, fmt.Errorf("诊断装配: 业务库实例非 GraphKnowledgeBase（%T）", bkbI)
	}

	// 步③：判别引导运行时（models.defaults 首个可用条目；缺条目降级禁用——
	// GenerateQuestions 恒 error，调用方走兜底卡，与 NewGuidanceRuntime(nil) 语义一致）
	grad, err := guidanceModel()
	if err != nil {
		logger.Warn(logComponentDiagnosisAssembly).Err(err).
			Msg("guidance model build failed; guidance runtime disabled")
	}
	g := guidance.NewGuidanceRuntime(grad)

	// 步④：成图（funnel 漏斗运行时 ⤴️31.12 真模型批；当前 nil 合法）
	w, err := diagnosis.NewDiagnosisWorkflow(cfg, nil,
		kbsearch.RetrievalDeps{KB: hkb, History: true},
		kbsearch.RetrievalDeps{KB: bkb},
		g, nil)
	if err != nil {
		logger.Error(logComponentDiagnosisAssembly).Err(err).
			Msg("diagnosis workflow assembly failed")
		return nil, fmt.Errorf("诊断装配: 工作流成图失败: %w", err)
	}
	logger.Info(logComponentDiagnosisAssembly).
		Str("history_kb", kbadmin.SystemHistoryKBID).
		Str("business_kb", kbadmin.SystemBusinessKBID).
		Msg("diagnosis workflow assembled")
	return &DiagnosisAssembly{Workflow: w, KBDomain: kbDomain}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// guidanceModel 取 models.defaults 首个可用条目构造 *llm.Model
// （image_modality_warmup buildProbeModels 同款条目解析；一个坏条目不拖垮装配——
// 跳过继续找，全坏返回 nil 走 GuidanceRuntime 降级）。
func guidanceModel() (*llm.Model, error) {
	entries := config.GetDefaultModels(nil)
	for _, entry := range entries {
		mcc, _ := entry["model_client_config"].(map[string]any)
		if len(mcc) == 0 {
			continue
		}
		if modelName, _ := mcc["model_name"].(string); modelName == "" {
			continue
		}
		mco, _ := entry["model_config_obj"].(map[string]any)
		model, err := adapter.BuildModelFromEntry(mcc, mco)
		if err != nil {
			continue
		}
		return model, nil
	}
	return nil, fmt.Errorf("models.defaults 无可用条目")
}
