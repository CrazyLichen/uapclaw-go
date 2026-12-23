package kbadmin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	fembedding "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	rembedding "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/processor/extractor"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
)

// ParseWorker 固定池解析执行器（spec §2 方案A：SQLite kb_task 台账为唯一真相源 +
// channel 唤醒空闲 worker + 启动期轮询恢复）
type ParseWorker struct {
	// store kbadmin SQLite 台账
	store *Store
	// kbFactory collection/indexer 构造接线
	factory *RetrievalKBFactory
	// sink 进度观察者
	sink *ProgressSink
	// tripleExtractor graph 类型抽取器（nil 跳过 triple 索引）
	tripleExtractor extractor.Extractor
	// size worker 池并发度
	size int
	// wake 任务 ID 唤醒通道（缓冲=池大小，防提交方阻塞）
	wake chan string
	// cancels taskID → context.CancelFunc（在途任务取消注册表）
	cancels sync.Map
	// stopOnce 优雅停机单次保护
	stopOnce sync.Once
	// stopCh 停机信号
	stopCh chan struct{}
	// wg worker goroutine 组
	wg sync.WaitGroup
}

// ──────────────────────────── 导出函数 ────────────────────────────

// pendingRescanInterval pending 兜底扫描周期（Enqueue 丢弃唤醒的运行期补偿）
const pendingRescanInterval = 2 * time.Second

// NewParseWorker 构造（size 并发度）
func NewParseWorker(store *Store, factory *RetrievalKBFactory, size int) *ParseWorker {
	if size <= 0 {
		size = 1
	}
	return &ParseWorker{store: store, factory: factory, size: size,
		wake: make(chan string, size), stopCh: make(chan struct{})}
}

// SetSink 注入观察者（Domain 组装期；含 publisher）
func (w *ParseWorker) SetSink(sink *ProgressSink) { w.sink = sink }

// SetTripleExtractor 注入 graph 类型抽取器（triple 步骤消费；nil 跳过 triple 索引）
func (w *ParseWorker) SetTripleExtractor(e extractor.Extractor) { w.tripleExtractor = e }

// Enqueue 提交唤醒（非阻塞：缓冲满则丢弃——启动恢复期 recoverOrphans 会重捞兜底）
func (w *ParseWorker) Enqueue(taskID string) {
	select {
	case w.wake <- taskID:
	default:
	}
}

// Start 启动：孤儿恢复 + N 个常驻 worker
func (w *ParseWorker) Start() {
	w.recoverOrphans()
	for i := 0; i < w.size; i++ {
		w.wg.Add(1)
		go w.loop()
	}
}

// Stop 优雅停机（测试与进程退出用）
func (w *ParseWorker) Stop() {
	w.stopOnce.Do(func() { close(w.stopCh) })
	w.wg.Wait()
}

// CancelTask 取消在途任务（cancelParse 编排调用）；任务不在途返回 false
func (w *ParseWorker) CancelTask(taskID string) bool {
	v, ok := w.cancels.Load(taskID)
	if !ok {
		return false
	}
	v.(context.CancelFunc)()
	return true
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// recoverOrphans 启动轮询：processing → cancelled(server_restart)（只认确切信号，
// 不推断中途进度——videotask 结算纪律）；pending → requeuePending 兜底重捞
func (w *ParseWorker) recoverOrphans() {
	orphans, err := w.store.Task().ListByStatus("processing")
	if err == nil {
		for i := range orphans {
			t := &orphans[i]
			t.Status = "cancelled"
			t.CancelReason = "server_restart"
			t.FinishedAt = time.Now().Unix()
			if uerr := w.store.Task().Update(t); uerr != nil {
				logger.Error(logComponent).Str("task_id", t.ID).Err(uerr).
					Msg("orphan task recovery failed")
				continue
			}
			w.syncDocStatus(t.DocID, "cancelled", "")
		}
	}
	w.requeuePending()
}

// requeuePending 运行期 pending 兜底重捞：把台账中全部 pending 任务重新 Enqueue。
// Enqueue 非阻塞投递在批量上传（任务数 > wake 缓冲）时会静默丢弃唤醒——丢弃后
// worker 处理完在途任务即永久空转，队列断粮（2026-12-16 批量上传卡死实测根因）。
// 此方法由 loop 内 ticker 周期调用兜底；重复投递无害（claimTask CAS 幂等去重）
func (w *ParseWorker) requeuePending() {
	pending, err := w.store.Task().ListByStatus("pending")
	if err != nil {
		logger.Error(logComponent).Err(err).
			Msg("pending task rescan failed")
		return
	}
	for i := range pending {
		w.Enqueue(pending[i].ID)
	}
}

// loop worker 主循环：wake 唤醒 + pending 兜底扫描双源驱动
func (w *ParseWorker) loop() {
	defer w.wg.Done()
	ticker := time.NewTicker(pendingRescanInterval)
	defer ticker.Stop()
	for {
		select {
		case <-w.stopCh:
			return
		case taskID := <-w.wake:
			w.runOne(taskID)
		case <-ticker.C:
			// pending 兜底扫描：任务认领有 claimTask CAS 保护，多 worker 重复
			// 扫描/重复投递均安全；空闲期扫描是 O(pending) 小查询
			w.requeuePending()
		}
	}
}

// claimTask CAS 单认领：UPDATE kb_task SET status='processing', started_at=?
// WHERE id=? AND status='pending'——影响行数=1 才算认领成功（双 worker 竞争安全）
func (w *ParseWorker) claimTask(taskID string) bool {
	res := w.store.DB().Model(&KBTask{}).
		Where("id = ? AND status = ?", taskID, "pending").
		Updates(map[string]any{"status": "processing", "started_at": time.Now().Unix()})
	return res.Error == nil && res.RowsAffected == 1
}

// runOne 单任务执行：认领 → 装配 env → runPipeline → 终态落库
func (w *ParseWorker) runOne(taskID string) {
	if !w.claimTask(taskID) {
		return // 他 worker 已认领或任务已取消
	}
	task, err := w.store.Task().Get(taskID)
	if err != nil {
		return
	}
	doc, err := w.store.Doc().Get(task.DocID)
	if err != nil {
		w.finishTask(task, "failed", err.Error())
		return
	}
	kb, err := w.store.KB().Get(task.KBID)
	if err != nil {
		w.finishTask(task, "failed", err.Error())
		return
	}
	job := &ParseJob{TaskID: task.ID, DocID: doc.ID, KBID: task.KBID, KBType: kb.Type,
		Config: ParseKBConfig(kb.ConfigJSON)}
	// docName/docTitle 必须在 runPipeline 之前装配：embedStep 的
	// embedIndexText 标题前缀增强消费 job.docTitle/job.docName——
	// 曾误放在 runPipeline 之后（只为 enhance 阶段服务），导致上传/重解析
	// 全部路径标题恒空串、标题从未进索引文本（2026-12-21 实测修复）
	job.docName = doc.FileName
	job.docTitle = doc.Title
	var meta struct {
		FinalPath    string                   `json:"final_path"`
		Chunker      *ChunkerConfig           `json:"chunker,omitempty"`       // 文档级切分器覆盖（31.5b 反馈②）
		Enhance      *DocEnhanceOverride      `json:"enhance,omitempty"`       // 文档级增强覆盖（31.5m）
		ImageCaption *DocImageCaptionOverride `json:"image_caption,omitempty"` // 文档级图像描述覆盖（31.5m）
	}
	_ = json.Unmarshal([]byte(doc.MetaJSON), &meta)
	job.FilePath = meta.FinalPath
	if meta.Chunker != nil {
		job.Config.Chunker = *meta.Chunker
	}
	// 增强运行时配置两级合并（2026-12-10 用户拍板①：文档级覆盖存在时整体
	// 覆盖库级，否则回落 KBConfig.Enhance，都未配置默认关闭；Model 留空回落
	// is_default 条目）。上传表单默认值由前端从库配置预填——提交即完整配置。
	enhanceCfg := job.Config.Enhance
	if enhanceCfg.QuestionCount <= 0 {
		enhanceCfg.QuestionCount = defaultQuestionCount
	}
	if enhanceCfg.QuestionCount > defaultQuestionCountMax {
		enhanceCfg.QuestionCount = defaultQuestionCountMax
	}
	if meta.Enhance != nil {
		enhanceCfg = EnhanceConfig{Enabled: false, QuestionCount: defaultQuestionCount}
		enhanceCfg.Enabled = meta.Enhance.Enabled
		enhanceCfg.SummaryEnabled = meta.Enhance.SummaryEnabled
		if meta.Enhance.Model != "" {
			enhanceCfg.Model = meta.Enhance.Model
		}
		if meta.Enhance.QuestionCount > 0 {
			enhanceCfg.QuestionCount = meta.Enhance.QuestionCount
			if enhanceCfg.QuestionCount > defaultQuestionCountMax {
				enhanceCfg.QuestionCount = defaultQuestionCountMax
			}
		}
		job.enhanceInstructions = meta.Enhance.CustomInstructions
	} else if job.Config.Enhance.Enabled && enhanceCfg.Model == "" {
		// 库级生效且未配模型 → 清空 doc 级残留指令（库级不支持 CustomInstructions）
		job.enhanceInstructions = ""
	}
	job.Enhance = enhanceCfg
	// 31.5m：文档级图像描述覆盖（nil = 自动；Enabled=false 显式关闭 captioner）。
	// 库级回落（2026-12-14 用户拍板）：文档级缺省时回落 KBConfig.ImageCaption
	// （业务系统库默认显式关闭），两级都缺省保持自动语义
	job.CaptionOverride = meta.ImageCaption
	if job.CaptionOverride == nil {
		job.CaptionOverride = job.Config.ImageCaption
	}

	ctx, cancel := context.WithCancel(context.Background())
	w.cancels.Store(taskID, cancel)
	defer func() {
		cancel()
		w.cancels.Delete(taskID)
	}()

	steps, ok := pipelinePlans[job.KBType]
	if !ok {
		w.finishTask(task, "failed", "未知库类型: "+job.KBType)
		w.syncDocStatus(doc.ID, "failed", "未知库类型")
		return
	}
	embedModel, embErr := buildEmbedModel(job.Config)
	if embErr != nil {
		// embedding 配置缺失：任务显式失败（原静默空客户端失败点远离根因）
		w.finishTask(task, "failed", "装配 embedding 失败: "+embErr.Error())
		w.syncDocStatus(doc.ID, "failed", embErr.Error())
		return
	}
	env := &pipelineEnv{store: w.store, kbFactory: w.factory,
		embedModel: embedModel, sink: w.sink,
		tripleExtractor: w.tripleExtractor}
	if err := runPipeline(ctx, job, steps, env); err != nil {
		// 取消判定以 ctx 确切信号为准（组件可能把 cancel 包装成业务错误如
		// 155108，errors.Is 链不保证透传——只认 ctx.Err）
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			// 取消回滚（spec §3）：本任务已写向量库 chunks 先删、台账再删（向量库先行固定顺序）
			w.rollbackDoc(job, ctx)
			w.finishTask(task, "cancelled", "")
			w.syncDocStatus(doc.ID, "cancelled", "")
			return
		}
		// 31.5v 修复②：失败路径同取消路径回收中间产物——半写入的向量 chunks/
		// triple 残留会让预览与检索出现幽灵数据；doc 行保留 parse_status=failed
		// + error_msg 供列表展示失败原因与重试（rollbackDoc 只清 chunks 层）
		w.rollbackDoc(job, ctx)
		w.finishTask(task, "failed", err.Error())
		w.syncDocStatus(doc.ID, "failed", err.Error())
		return
	}
	// 30.4 enhance 后处理（spec §3）：主链成功 → enhance 子阶段（任务仍
	// processing）→ 三子项收尾后 completed；enhance 不返回 error（子项
	// 失败已降级落库），任务终态恒 completed
	w.runEnhanceStage(task, job, env, ctx)
	w.finishTask(task, "completed", "")
	w.syncDocStatus(doc.ID, "completed", "")
}

// runEnhanceStage enhance 子阶段编排：extracting 时间线 enter → runEnhance →
// exit（按 doc 三状态写 error 摘要或置空）。取消/主链失败路径不触发（spec §3）
func (w *ParseWorker) runEnhanceStage(task *KBTask, job *ParseJob, env *pipelineEnv, ctx context.Context) {
	if w.sink != nil {
		w.sink.OnStageStart(job, "extracting")
	}
	runEnhance(ctx, job, env)
	// 读取三状态判定子阶段成败摘要（stages_json.extracting.error）
	errSummary := ""
	if doc, err := w.store.Doc().Get(job.DocID); err == nil {
		var failed []string
		if doc.SummaryState == enhanceStateFailed {
			failed = append(failed, "summary")
		}
		if doc.TagsState == enhanceStateFailed {
			failed = append(failed, "tags")
		}
		if doc.QuestionsState == enhanceStateFailed {
			failed = append(failed, "questions")
		}
		if len(failed) > 0 {
			errSummary = "enhance failed subtasks: " + strings.Join(failed, ",")
		}
	}
	if w.sink != nil {
		if errSummary != "" {
			w.sink.OnStageError(job, "extracting", errors.New(errSummary))
		} else {
			w.sink.OnStageEnd(job, "extracting")
		}
	}
}

// finishTask 终态落库 + 状态事件
func (w *ParseWorker) finishTask(task *KBTask, status, errMsg string) {
	task.Status = status
	task.FinishedAt = time.Now().Unix()
	if err := w.store.Task().Update(task); err != nil {
		logger.Error(logComponent).Str("task_id", task.ID).Err(err).
			Msg("task finish update failed")
	}
}

// syncDocStatus 文档状态跟随任务终态
func (w *ParseWorker) syncDocStatus(docID, status, errMsg string) {
	doc, err := w.store.Doc().Get(docID)
	if err != nil {
		return
	}
	doc.ParseStatus = status
	doc.UpdatedAt = time.Now().Unix()
	if errMsg != "" {
		doc.ErrorMsg = errMsg
	}
	_ = w.store.Doc().Update(doc)
}

// rollbackDoc 取消/失败回滚：向量库按 docID 删本任务 chunks（graph 库连带
// triple 索引）→ 台账 chunk 行删除（固定顺序：向量库先行，spec §3；向量库
// 删除失败仅记日志不阻断——终态仍落 cancelled/failed）
func (w *ParseWorker) rollbackDoc(job *ParseJob, ctx context.Context) {
	idx, err := w.factory.CreateIndexer(ctx, job.KBID)
	if err == nil {
		if _, derr := idx.DeleteIndex(ctx, job.DocID, "kb_"+job.KBID+"_chunks"); derr != nil {
			logger.Error(logComponent).Str("doc_id", job.DocID).Err(derr).
				Msg("rollback vector index failed")
		}
		// 31.5v 修复②：graph 库失败/取消时 triple 索引半写入一并回收
		if job.KBType == "graph" {
			if _, derr := idx.DeleteIndex(ctx, job.DocID, "kb_"+job.KBID+"_triples"); derr != nil {
				logger.Error(logComponent).Str("doc_id", job.DocID).Err(derr).
					Msg("rollback triple index failed")
			}
		}
		// 索引器为工厂缓存单实例，不在此 Close
	} else {
		logger.Error(logComponent).Str("kb_id", job.KBID).Err(err).
			Msg("rollback indexer construction failed")
	}
	metas, err := w.store.Chunk().ListByDoc(job.DocID)
	if err == nil {
		for _, m := range metas {
			_ = w.store.Chunk().DeleteMeta(m.ID)
		}
	}
}

// buildEmbedModel 构造 embedding 客户端（D-30-1-4 消费端；provider 缺省
// openai 兼容协议）。解析顺序（30.6c 拍板③）：KB config embedding →
// config.yaml embed 段（embed_model/embed_base_url/embed_api_key）→
// 两处皆空返回错误（原为静默空配置客户端，失败点远离根因——显式报错）。
func buildEmbedModel(cfg KBConfig) (fembedding.BaseEmbedding, error) {
	emb := cfg.Embedding
	if emb.ModelName == "" || emb.BaseURL == "" || emb.APIKey == "" {
		// config.yaml embed 段单点解析（31.5a config.GetGlobalEmbed；原内联 map 读取收口去重）
		def := config.GetGlobalEmbed()
		if emb.ModelName == "" {
			emb.ModelName = def.Model
		}
		if emb.BaseURL == "" {
			emb.BaseURL = def.BaseURL
		}
		if emb.APIKey == "" {
			emb.APIKey = def.APIKey
		}
	}
	if emb.ModelName == "" || emb.BaseURL == "" || emb.APIKey == "" {
		return nil, fmt.Errorf("embedding 配置缺失：KB config 与 config.yaml embed 段均未配置（model/base_url/api_key）")
	}
	embCfg := rembedding.EmbeddingConfig{
		ModelName: emb.ModelName,
		BaseURL:   emb.BaseURL,
		APIKey:    emb.APIKey,
	}
	// 31.5l 批 B：多模态 embedding 分派（image_vector 图搜图）——vllm/dashscope
	// 客户端实现 MultimodalEmbedder（EmbedMultimodal 图片输入）；openai 客户端
	// 刻意不实现（13.4 M-29 能力探测语义），image chunk 自动降级 caption 文本向量
	switch emb.Provider {
	case "vllm":
		return rembedding.NewVLLMEmbedding(rembedding.NewOpenAIEmbedding(embCfg)), nil
	case "dashscope":
		return rembedding.NewDashscopeEmbedding(embCfg), nil
	default:
		return rembedding.NewOpenAIEmbedding(embCfg), nil
	}
}
