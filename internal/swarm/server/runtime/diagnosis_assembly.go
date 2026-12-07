package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	diagprompts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/prompts"
	providers "github.com/uapclaw/uapclaw-go/internal/swarm/agents/swarm/providers"
	"path/filepath"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	commonutils "github.com/uapclaw/uapclaw-go/internal/common/utils"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/query_rewriter"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/agent"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/confirm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/guidance"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/kbsearch"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/settle"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	harness "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	hworkspace "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/workspace"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"
	sysop_builder "github.com/uapclaw/uapclaw-go/internal/swarm/server/sysop_builder"
	"strings"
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

	// 步③：表象判别运行时（31.6b 刷新：guidance 包现仅承载 MatchSymptom——
	// 31.4 判别卡链路已随 31.5b 判定树退役并删除；缺条目降级禁用，
	// MatchSymptom 恒 error → kbsearch 走不匹配重查分支）
	grad, err := guidanceModel()
	if err != nil {
		logger.Warn(logComponentDiagnosisAssembly).Err(err).
			Msg("guidance model build failed; guidance runtime disabled")
	}
	// 步③：confirm 应答分类器（真实 LLM 三态判定——业界分类提示词，见
	// confirm.NewIntentClassifierFromModel；models.defaults 同款复用 guidance
	// 条目；nil 降级恒兜底 unresolved_supplement）
	classifier := confirm.NewIntentClassifierFromModel(grad)

	g := guidance.NewGuidanceRuntime(grad)

	// 步③b：settle 归档依赖（31.8 §5.4：专用写入实例 extractor=nil——决议 10；
	// 绕护栏直调——决议 1；Lookup/Neighbor 闭包走 SearchTriples 单点；
	// 抽取运行时复用 guidance 模型条目；演进信号 EvolveFn nil——
	// handleEvolutionFromSignals 属 skill 域 rail 内部方法，31.6 AgentNode
	// 接回批桥接，表项 evolution=true 时 fn nil 跳过并记日志）
	sdeps, err := buildSettleDeps(ctx, kbDomain, grad)
	if err != nil {
		logger.Error(logComponentDiagnosisAssembly).Err(err).
			Msg("settle deps build failed on diagnosis assembly")
		return nil, fmt.Errorf("诊断装配: settle 依赖构造失败: %w", err)
	}

	// 步③c：查询改写接真（31.6——原 nil 缺口；diagnosis_completion 模板；
	// 历史源=DiagnosisState.History 经真实 SessionModelContext；构造失败降级 nil
	// 与 guidance 同款纪律：调用方走确定性 query）
	rewriteFn := buildDiagnosisRewrite(grad)

	// 步③d：AgentNode 装配依赖（31.6）：BuildAgent=harness.CreateDeepAgent
	//（诊断 SystemPrompt 替换 identity 节 + guidance 模型条目）；BuildInputs=
	// BuildUserPrompt 原函数复用（文档附件元数据 + 多模态图片）
	agentD := buildAgentDeps(grad)

	// 步④：成图（funnel 漏斗运行时 ⤴️31.12 真模型批；当前 nil 合法）
	// 31.5y：结论润色运行时（guidance 同款模型条目 + kbadmin 案例台账缓存——
	// doc_id+sha256 重放幂等）；model nil 降级确定性路径
	polishRt := kbsearch.NewPolishRuntime(grad, kbPolishCache{domain: kbDomain})
	w, err := diagnosis.NewDiagnosisWorkflow(cfg, nil,
		kbsearch.RetrievalDeps{KB: hkb, History: true},
		kbsearch.RetrievalDeps{KB: bkb},
		g, rewriteFn, sdeps, classifier, &agentD, polishRt)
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

// buildSettleDeps settle 归档依赖构造（31.8 §5.4）：
//   - 写入实例=工厂 graph 实例（系统库装配不注入 extractor——决议 10 勘误前提）；
//   - Lookup：边级字段查询闭包（filter 有 case_doc_id → 按案例回查全部边；
//     有端点三元组 → caption 语义查询+端点等值校验）；
//   - SymptomNeighbor/RootCauseNeighbor：归类边 subject/object 侧实体近邻；
//   - Extract：models.defaults 条目运行时（nil 降级纪律）。
func buildSettleDeps(ctx context.Context, kbDomain *kbadmin.Domain,
	grad *llm.Model) (*settle.Deps, error) {
	// indexer 先建（31.5x：chunker 注入随 AddDocuments 退役删除；
	// indexer 与检索侧共享同实例缓存）
	idx, err := kbDomain.KB.Factory().CreateIndexer(ctx, kbadmin.SystemHistoryKBID)
	if err != nil {
		return nil, fmt.Errorf("settle 写入实例 indexer 构造失败: %w", err)
	}
	wkbI, err := kbDomain.KB.Factory().CreateKnowledgeBaseForSettle(ctx, kbadmin.SystemHistoryKBID, "graph",
		knowledgebase.WithStrictValidationFalse())
	if err != nil {
		return nil, fmt.Errorf("settle 写入实例构造失败: %w", err)
	}
	wkb, ok := wkbI.(*knowledgebase.GraphKnowledgeBase)
	if !ok {
		return nil, fmt.Errorf("settle 写入实例非 GraphKnowledgeBase（%T）", wkbI)
	}
	// 后置注入 indexManager（31.5x：AddDocuments 案例归档退役——chunker 注入
	// 删除，wkb 只承担 AddTripleIndex 边落库；构造期注入触发 database_name
	// 构造校验——factory indexer 惰性 per-call extra，见 AttachWriterComponents 注记）
	wkb.AttachWriterComponents(nil, idx)

	// 31.5x/31.5y：案例文本归档闭包（kbadmin 同步入口——台账行/父子切分/
	// 富化键集统一继承；绑定历史库 KBID；返回父块 ID 供问题提取关联）+
	// 检索问题两步落库闭包（QuestionsJSON + gq 向量行）
	archiveFn := func(ctx context.Context, docID string, caseDoc reranker.Document,
		extraDocs []reranker.Document) (string, error) {
		parentIDs, _, aerr := kbDomain.ArchiveCaseDoc(ctx, kbadmin.SystemHistoryKBID, docID, caseDoc, extraDocs)
		if aerr != nil {
			return "", aerr
		}
		parentID := ""
		if len(parentIDs) > 0 {
			parentID = parentIDs[0]
		}
		return parentID, nil
	}
	archiveQuestionsFn := func(ctx context.Context, docID, chunkID, docName string, questions []string) error {
		return kbDomain.ArchiveCaseQuestions(ctx, kbadmin.SystemHistoryKBID, chunkID, docID, docName, questions)
	}

	lookup := func(ctx context.Context, filter map[string]string) ([]common.Triple, error) {
		// 查询文本：端点 caption 优先（语义查询主路）；case_doc_id 回查场景
		// 过滤已限定结果集，查询向量取中性词（topK 覆盖案例全部边）
		q := filter["subject"] + " " + filter["predicate"] + " " + filter["object"]
		if q == "  " {
			q = "triple"
		}
		fm := map[string]any{}
		for k, v := range filter {
			if v != "" {
				fm[k] = v
			}
		}
		res, err := wkb.SearchTriples(ctx, q, 20, fm)
		if err != nil {
			return nil, err
		}
		out := make([]common.Triple, 0, len(res))
		for _, r := range res {
			tr := tripleFromMeta(r.Metadata)
			// 端点等值校验（过滤字段齐备时确定性复核——语义查询近邻噪声剔除）
			if filter["subject"] != "" && tr.Subject != filter["subject"] {
				continue
			}
			if filter["object"] != "" && tr.Object != filter["object"] {
				continue
			}
			out = append(out, tr)
		}
		return out, nil
	}
	symptomN := sideNeighbor(wkb, "subject")
	rootCauseN := sideNeighbor(wkb, "object")
	return &settle.Deps{
		KB:                wkb,
		Archive:           archiveFn,
		ArchiveQuestions:  archiveQuestionsFn,
		Lookup:            lookup,
		SymptomNeighbor:   symptomN,
		RootCauseNeighbor: rootCauseN,
		Extract:           settle.NewExtractRuntime(grad),
		EntityUpsert: func(ctx context.Context, kind, name string) error {
			return wkb.UpsertEntities(ctx, kind, name)
		},
	}, nil
}

// sideNeighbor 归类边单侧实体近邻闭包（side=subject 表象 / object 根因）
func sideNeighbor(wkb *knowledgebase.GraphKnowledgeBase, side string) settle.EntityNeighbor {
	return func(ctx context.Context, text string, topK int) ([]settle.ScoredEntity, error) {
		// 归档增强：实体池优先（实体名单独嵌入，比对维度=实体 vs 实体——
		// 旧整条边 caption 比对被根因文本稀释，表象同根因不同时归一系统性失效）
		kind := side
		if side == "subject" {
			kind = "symptom"
		} else if side == "object" {
			kind = "root_cause"
		}
		res, err := wkb.SearchEntities(ctx, text, topK, kind)
		if err != nil {
			// 实体池查询失败降级旧路：整条边 caption 比对（行为兼容）
			res, err = wkb.SearchTriples(ctx, text, topK, map[string]any{"predicate": "归类"})
			if err != nil {
				return nil, err
			}
			out := make([]settle.ScoredEntity, 0, len(res))
			for _, r := range res {
				if name, _ := r.Metadata[side].(string); name != "" {
					out = append(out, settle.ScoredEntity{Name: name, Score: r.Score})
				}
			}
			return out, nil
		}
		out := make([]settle.ScoredEntity, 0, len(res))
		for _, r := range res {
			if name, _ := r.Metadata["name"].(string); name != "" {
				out = append(out, settle.ScoredEntity{Name: name, Score: r.Score})
			}
		}
		return out, nil
	}
}

// tripleFromMeta 检索 metadata → Triple（平铺字段优先——settle annotateEdge 写入
// 契约；回退解析嵌套 triple JSON——31.5 种子 chunk 形态，aggregateCandidates 同款）
func tripleFromMeta(meta map[string]any) common.Triple {
	str := func(k string) string { s, _ := meta[k].(string); return s }
	tr := common.Triple{Subject: str("subject"), Predicate: str("predicate"), Object: str("object"),
		Metadata: map[string]any{}}
	if tr.Subject == "" || tr.Object == "" || tr.Predicate == "" {
		if tj, _ := meta["triple"].(string); tj != "" {
			var parsed common.Triple
			if err := json.Unmarshal([]byte(tj), &parsed); err == nil {
				if tr.Subject == "" {
					tr.Subject = parsed.Subject
				}
				if tr.Predicate == "" {
					tr.Predicate = parsed.Predicate
				}
				if tr.Object == "" {
					tr.Object = parsed.Object
				}
			}
		}
	}
	for k, v := range meta {
		tr.Metadata[k] = v
	}
	return tr
}

// buildDiagnosisRewrite 构造诊断域查询改写闭包（kbsearch.QueryRewriteFunc 形态）。
// 每次调用以 DiagnosisState.History 临时装配真实 SessionModelContext（压缩写回
// 不回写 state）；diagnosis_completion 模板 + guidance 同款模型条目。
// grad nil（models.defaults 无可用条目）→ 返回 nil（改写禁用降级纪律）。
func buildDiagnosisRewrite(grad *llm.Model) kbsearch.QueryRewriteFunc {
	if grad == nil {
		return nil
	}
	return func(ctx context.Context, st *diagstate.DiagnosisState, query string) (string, error) {
		if st == nil {
			return "", fmt.Errorf("diagnosis rewrite: state nil")
		}
		mc, err := diagstate.NewHistoryModelContext("diag_rewrite", "diag_rewrite_session",
			diagstate.HistoryToMessages(st.History))
		if err != nil {
			logger.Warn(logComponentDiagnosisAssembly).Err(err).
				Msg("diagnosis rewrite model context build failed")
			return "", err
		}
		// 31.6b：诊断模板已迁 diagnosis/prompts 包——经统一 loader 注入文本
		//（旧按名加载 prompts/diagnosis_completion 已随迁移删除，规则 8）
		qr, err := query_rewriter.NewQueryRewriter(diagRewriterModelConfig(), mc,
			query_rewriter.WithModelClientOption(grad),
			query_rewriter.WithRewriteTemplateText(
				diagprompts.MustLoad("diagnosis_completion_zh.md")))
		if err != nil {
			return "", err
		}
		out, err := qr.Rewrite(ctx, query)
		if err != nil {
			return "", err
		}
		return commonutils.PyText(out["standalone_query"]), nil
	}
}

// buildAgentDeps AgentNode 装配依赖（31.6 spec §3）：
//   - BuildAgent：harness.CreateDeepAgent 完整装配——SystemPrompt 诊断模板
//     （identity 节替换）；模型=guidance 条目复用；grad nil 时返回 build 错误
//     （agent 路径无模型不可用——失败出口经 confirm 由节点自身兜底）
//   - BuildInputs：BuildUserPrompt 原函数复用——content=诊断指引、
//     files=文档五字段元数据（uploaded_documents 同款形态）、
//     图片附件=_multimodal_image_files（聊天模式同款多模态链）
func buildAgentDeps(grad *llm.Model) agent.Deps {
	return agent.Deps{
		BuildAgent: func(ctx context.Context) (*harness.DeepAgent, error) {
			if grad == nil {
				return nil, fmt.Errorf("diagnosis agent: model unavailable (models.defaults empty)")
			}
			// 31.6b：装配收拢进诊断场景工厂（skill 检索面 rail+toolkit+工具实例）；
			// 身份提示词经诊断模板包加载（workspace 覆盖优先，§4.2 定稿）；
			// 禁用名单与聊天同源（providers.LoadGlobalDisabledSkills——界面启停
			// 对诊断 skill 生效）；sysop 透传/显式 workspace 语义不变（注释见工厂）
			return CreateDiagnosisDeepAgent(ctx, DiagnosisAgentParams{
				SystemPrompt: diagprompts.MustLoad("diagnosis_identity_zh.md"),
				Model:        grad,
				SkillDirectories: []string{
					filepath.Join(pathutil.AgentWorkspaceDir(), "skills", "diagxxx"),
				},
				DisabledSkills: providers.LoadGlobalDisabledSkills,
				SessionScope:   "diagnosis",
				ModelName:      diagModelName(),
				Workspace:      hworkspace.NewWorkspace(pathutil.AgentWorkspaceDir(), "zh"),
				// 31.6 KReal4：task loop 模式（tool_call/reasoning 流帧产出面）
				EnableTaskLoop: true,
				// [2026-12-05 用户裁决：对齐聊天透传] 聊天同款 LOCAL 卡——工厂
				// 默认 restrict 曾把 uploads 拒在沙箱外（透传裁决注释见 31.6）
				SysOperation: sysop_builder.CreateSysOperationFromCard(sysop_builder.CreateLocalSysOpCard()),
			})
		},
		BuildInputs: func(ctx context.Context, st *diagstate.DiagnosisState) map[string]any {
			return buildAgentInputs(st)
		},
	}
}

// buildAgentInputs 首轮 inputs 装配（BuildUserPrompt 原函数复用，与聊天模式
// 逐字节同构——spec 31.6 §3）。
func buildAgentInputs(st *diagstate.DiagnosisState) map[string]any {
	in := st.Input
	files := map[string]any{}
	docs := make([]map[string]any, 0, len(in.Attachments))
	imgs := make([]map[string]any, 0)
	for _, a := range in.Attachments {
		// 附件原路径透传（sysop restrict=false 对齐聊天——uploads/落盘引用
		// 均直接可读；物化链已退役，用户裁决 2026-12-05）
		path := a.Path
		entry := map[string]any{
			"filename": a.Filename, "path": path,
			"mime_type": a.MimeType, "size_bytes": a.SizeBytes,
		}
		if a.Kind == "document" {
			docs = append(docs, entry) // 文档 → files 元数据（read_file 工具读）
		} else {
			imgs = append(imgs, entry) // 图片 → 多模态链
		}
	}
	if len(docs) > 0 {
		files["uploaded_documents"] = docs
	}
	query := BuildUserPrompt(
		diagnosisAgentInstruction(len(docs), len(imgs)),
		files, "diagnosis", "zh", nil,
		map[string]any{"problem_id": in.ProblemID})
	inputs := map[string]any{"query": query}
	if len(imgs) > 0 {
		inputs["_multimodal_image_files"] = imgs
	}
	return inputs
}

// diagnosisAgentInstruction 首条消息指引文本（附件形态分叉）。
func diagnosisAgentInstruction(docCount, imgCount int) string {
	var b strings.Builder
	b.WriteString("请基于以上诊断上下文给出排查结论，一次性完整输出。")
	if docCount > 0 {
		b.WriteString("文档附件请用 read_file 工具按 path 读取原文后再下结论。")
	}
	if imgCount > 0 {
		b.WriteString("截图附件已随消息提供，请结合分析。")
	}
	return b.String()
}

// diagRewriterModelConfig 改写器 ModelConfig 最小形态（WithModelClientOption
// 注入真 Model 后 ModelInfo 不参与内部构造——仅占位补齐签名）。
func diagRewriterModelConfig() *llmschema.ModelConfig {
	mi := llmschema.NewBaseModelInfo("https://ark.local", llmschema.WithModelNameForInfo("rewrite"))
	return llmschema.NewModelConfig("OpenAI", *mi)
}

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

// kbPolishCache 润色缓存适配（kbsearch.CasePolishCache 窄接口 ← kbadmin Domain
// 案例台账自由键实现——31.5y GetCasePolish/SetCasePolish 直通）。
type kbPolishCache struct {
	domain *kbadmin.Domain
}

func (c kbPolishCache) GetPolish(ctx context.Context, docID, hash string) (string, bool) {
	v, h, ok := c.domain.GetCasePolish(ctx, docID)
	if !ok || h != hash {
		return "", false
	}
	return v, true
}

func (c kbPolishCache) PutPolish(ctx context.Context, docID, hash, text string) error {
	return c.domain.SetCasePolish(ctx, docID, hash, text)
}

// diagModelName 取 models.defaults 首个可用条目模型名（SkillEvolutionRail
// 演进信号归因；guidanceModel 同款解析，取不到回落空串由 rail 兜底）。
func diagModelName() string {
	for _, entry := range config.GetDefaultModels(nil) {
		mcc, _ := entry["model_client_config"].(map[string]any)
		if name, _ := mcc["model_name"].(string); name != "" {
			return name
		}
	}
	return ""
}
