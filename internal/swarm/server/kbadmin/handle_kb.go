package kbadmin

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/indexer"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/processor/extractor"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 常量 ────────────────────────────

// Domain kb_admin 域聚合（server 侧单点注入）
type Domain struct {
	// KB 知识库 CRUD 编排
	KB *KBService
	// Doc 文档管理编排（30.2 真实现：解析任务/重解析/取消/列表）
	Doc *DocService
	// Chunk 分块管理编排（30.6 回填）
	Chunk *ChunkService
	// Search 检索测试编排（30.6 回填）
	Search *SearchService
	// store 底层存储（31.5m-ui：tag 直访；其余编排走 service）
	store *Store
	// Worker 解析执行器（30.2）
	Worker *ParseWorker
	// Sink 进度观察者（stage/progress 台账 + 停滞扫描；事件半边已摘除）
	Sink *ProgressSink
	// push 通用事件推送（server 侧注入：事件名 + 载荷 → WS event 帧写出；
	// kb.search.stream 检索流式消费）
	push func(channelID, eventName string, data any)
	// pushMu 保护 push 接线与待发缓冲（接线发生在首个 kb.* 请求应答写帧期，
	// 流式 goroutine 可能先于接线产生事件——缓冲待接线后冲刷）
	pushMu      sync.Mutex
	pendingPush []pendingPushEvent
}

// pendingPushEvent 接线前缓冲的待发事件
type pendingPushEvent struct {
	channelID string
	eventName string
	data      any
}

// ──────────────────────────── 常量 ────────────────────────────
// ErrCodeKBNotImplemented 方法待后续批次实现
const ErrCodeKBNotImplemented = "KB_NOT_IMPLEMENTED"

// ErrCodeKBReadonly 系统库只读（库级写被拒，31.5 拍板 4/5）
const ErrCodeKBReadonly = "KB_READONLY"

// ErrCodeKBSealed 系统库封存（历史工单库，文档/分块写被拒）
const ErrCodeKBSealed = "KB_SEALED"

// ErrCodeKBNotFound 知识库不存在
const ErrCodeKBNotFound = "KB_NOT_FOUND"

// ErrCodeKBInternal 内部错误
const ErrCodeKBInternal = "KB_INTERNAL"

// ErrCodeChromaRuntime chroma 嵌入式运行库不可用（30.9c 反馈⑧方案B：
// 结构化错误码，前端按码分派中文指引，替代文本嗅探）
const ErrCodeChromaRuntime = "CHROMA_RUNTIME_UNAVAILABLE"

// ErrCodeKBInvalidParams 参数解析失败
const ErrCodeKBInvalidParams = "KB_CONFIG_INVALID"

// ErrCodeDocDeleteTimeout 文档删除超时（31.5m 反馈④：删除带 30s 超时上下文，
// 向量库逐块删除挂死不再拖死管理面；前端按码提示可重试）
const ErrCodeDocDeleteTimeout = "DOC_DELETE_TIMEOUT"

// stallScanThreshold 停滞扫描阈值（spec §3：仅标记不自动取消）
const stallScanThreshold = 10 * time.Minute

// docDeleteTimeout 文档删除整体超时（31.5m 反馈④；向量库逐块删除挂死保护）
const docDeleteTimeout = 30 * time.Second

// searchStreamTimeout 检索流式整体超时（检索 + rerank + LLM 答案流式）
const searchStreamTimeout = 5 * time.Minute

// ──────────────────────────── 全局变量 ────────────────────────────
// readonlyKBDenySet 库级写方法集（Readonly 库拒绝；31.5 拍板 4：业务库锁到这一级）
var readonlyKBDenySet = map[schema.ReqMethod]bool{
	schema.ReqMethodKBKBUpdate:          true,
	schema.ReqMethodKBKBDelete:          true,
	schema.ReqMethodKBKBPin:             true,
	schema.ReqMethodKBKBMove:            true,
	schema.ReqMethodKBKBSetConfig:       true,
	schema.ReqMethodKBKBGenerateProfile: true,
}

// sealedKBDenySet 文档/分块写方法集（Sealed 库拒绝；历史工单库唯一写方 SettleNode）
var sealedKBDenySet = map[schema.ReqMethod]bool{
	schema.ReqMethodKBDocUpload:              true,
	schema.ReqMethodKBFileUploadChunk:        true,
	schema.ReqMethodKBFileUploadComplete:     true,
	schema.ReqMethodKBDocCancelUpload:        true,
	schema.ReqMethodKBDocImportURL:           true,
	schema.ReqMethodKBDocImportManual:        true,
	schema.ReqMethodKBDocUpdate:              true,
	schema.ReqMethodKBDocDelete:              true,
	schema.ReqMethodKBDocBatchDelete:         true,
	schema.ReqMethodKBDocReparse:             true,
	schema.ReqMethodKBDocBatchReparse:        true,
	schema.ReqMethodKBDocCancelParse:         true,
	schema.ReqMethodKBDocRegenerateSummary:   true,
	schema.ReqMethodKBChunkUpdate:            true,
	schema.ReqMethodKBChunkRevert:            true,
	schema.ReqMethodKBChunkDelete:            true,
	schema.ReqMethodKBChunkGenerateQuestions: true,
}

// ──────────────────────────── 导出函数 ────────────────────────────
// NewDomain 组装 kb_admin 域
func NewDomain(store *Store, kbFactory *RetrievalKBFactory) (*Domain, error) {
	// 31.5c：父块回捞 provider 装配期注入——检索接口内统一编排（kb.search.test
	// 与诊断工作流 kbsearch 双链自动生效；检索差异化走配置与 provider 输入）
	kbFactory.SetParentContentProvider(chunkMetaParentProvider{store: store})
	// 31.5r：命中富化 provider 装配期注入（rerank 前批量回查台账补
	// 正文/面包屑/文档标题——对齐 WeKnora enrich→rerank 顺序）
	kbFactory.SetChunkEnrichProvider(chunkMetaEnrichProvider{store: store})
	kbSvc, err := NewKBService(store, kbFactory)
	if err != nil {
		return nil, err
	}
	docSvc := NewDocService(store, kbFactory)
	docSvc.SetUploadsRoot(filepath.Join(path.WorkspaceDir(), "kb_uploads"))
	d := &Domain{
		KB:     kbSvc,
		Doc:    docSvc,
		Chunk:  NewChunkService(store, kbFactory),
		Search: NewSearchService(store, kbFactory),
		store:  store,
	}
	// 30.5 上传槽位表：落盘根目录置于 WorkspaceDir()/kb_uploads（既有
	// isPathWithinUserDirs 边界内，file.upload_chunk 复用协议可直接写）；
	// TTL 清理挂后台周期任务（泄漏防护）
	uploads := NewUploadStore(filepath.Join(path.WorkspaceDir(), "kb_uploads"))
	d.Doc.SetUploadStore(uploads)
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			// 31.5b 修复：completed 上传目录即文档 final_path，janitor 清扫前先归集
			// 保护清单（ListAll 全量文档的 final_path 目录），避免误删导致预览失败
			protected := map[string]struct{}{}
			if docs, derr := store.Doc().ListAll(); derr == nil {
				for i := range docs {
					var meta struct {
						FinalPath string `json:"final_path"`
					}
					if json.Unmarshal([]byte(docs[i].MetaJSON), &meta) == nil && meta.FinalPath != "" {
						protected[filepath.Dir(meta.FinalPath)] = struct{}{}
					}
				}
			}
			uploads.CleanupExpiredProtected(protected)
		}
	}()
	// 30.2 解析任务链装配：worker 池 + 进度观察者 + 任务提交/取消接线 +
	// 停滞扫描周期任务（spec §2）。池并发度 4（2026-12-16 批量上传实测调升：
	// 2 池配合 embedding 120ms+ 外部 IO 是吞吐瓶颈；任务认领有 claimTask CAS
	// 保护，多 worker 安全；chroma 写路径由 store 内 mu 串行保护）
	d.Sink = NewProgressSink(store)
	d.Worker = NewParseWorker(store, kbFactory, 4)
	d.Worker.SetSink(d.Sink)
	// 删库前置：在途解析任务取消接线（KBService.Delete ①）
	kbSvc.cancelTask = d.Worker.CancelTask
	// graph 类型 KB 的三元组抽取装配（此前零调用——tripleStep 静默跳过，
	// 图库入库从不产生 triple 索引）：默认模型装配文本 LLM + WKGraphExtractor
	//（WeKnora graphBuilder 一比一移植，31.5u 推荐装配）；无可用模型时
	// 保持 nil——与 UseGraph=false 等价语义，解析不阻塞（软失败对齐 caption）
	if client, match := resolveEnhanceLLM(""); client != nil {
		d.Worker.SetTripleExtractor(extractor.NewWKGraphExtractor(client, "Chinese"))
		logger.Info(logComponent).Str("match", match).
			Msg("kb graph triple extractor wired (default model)")
	} else {
		logger.Warn(logComponent).
			Msg("no default LLM, graph triple extraction disabled")
	}
	d.Doc.SetEnqueue(d.Worker.Enqueue)
	d.Doc.SetCancelFn(d.Worker.CancelTask)
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			d.Sink.ScanStalled(stallScanThreshold)
		}
	}()
	d.Worker.Start()
	// 启动期台账登记（进程重启/域重建后 factory 内存登记表为空——建库/改配置
	// 路径的登记只在当次进程内有效；消费方 CreateKnowledgeBase 查内存表落空
	// 即 "config 未登记"。此处域启动时统一从台账补登，登记权归属 kbadmin 域，
	// 消费方不再各自懒登记。CreateCollection 对 chroma get-or-create 幂等，
	// milvus 登记 store=nil 占位。单库失败只告警不阻断启动——坏库不拖垮域。
	if kbs, err := store.KB().List(); err != nil {
		logger.Error(logComponent).Err(err).Msg("kb ledger list failed on domain startup registration")
	} else {
		for i := range kbs {
			if _, ok := kbFactory.Config(kbs[i].ID); ok {
				continue
			}
			if err := kbFactory.CreateCollection(context.Background(), kbs[i].ID, kbs[i].ConfigJSON); err != nil {
				logger.Error(logComponent).Err(err).
					Str("kb_id", kbs[i].ID).
					Msg("kb ledger config registration failed on domain startup")
			}
		}
		// 2026-12-16 修复：启动自愈——chroma WAL 有 pending 记录即补 compact
		//（shim 无启动 WAL 回放；修复既有"重启后检索恒空"损坏数据，用户无需
		// 删 collections 目录重传）。⚠️ 库层缺口（scout_logs 未实现）下 compact
		// 为 no-op；独立 Embedded 与主 client 存在 sqlite 锁竞争——放后台
		// goroutine 串行执行，不阻塞域启动
		go kbFactory.selfHealKBChromaStores(kbIDs(kbs))
	}
	return d, nil
}

// Stop 停机（测试与优雅退出用）：worker 停止 + 释放工厂缓存的 chroma client。
// 域重建前必须先停旧域——chroma PersistentClient 同路径双实例并发会锁竞争/
// 读可见性抖动（30.2 集成 flake 根因），单停 worker 不够
func (d *Domain) Stop() {
	d.Worker.Stop()
	d.KB.CloseIndexers()
}

// SetPushFunc 注入通用事件推送函数（server 侧接线：事件名 + 载荷 → WS 帧写出）。
// 接线前缓冲的事件按序冲刷。
func (d *Domain) SetPushFunc(fn func(channelID, eventName string, data any)) {
	d.pushMu.Lock()
	d.push = fn
	pending := d.pendingPush
	d.pendingPush = nil
	d.pushMu.Unlock()
	for _, p := range pending {
		fn(p.channelID, p.eventName, p.data)
	}
}

// emitSearchEvent 检索流式事件推送（kb.search.stream 发起渠道定向）。push 未
// 接线时缓冲（接线竞态窗口），接线后立即冲刷。
func (d *Domain) emitSearchEvent(channelID string, ev SearchEvent) {
	d.pushMu.Lock()
	if d.push == nil {
		d.pendingPush = append(d.pendingPush, pendingPushEvent{
			channelID: channelID, eventName: "kb.search.event", data: ev,
		})
		d.pushMu.Unlock()
		return
	}
	fn := d.push
	d.pushMu.Unlock()
	fn(channelID, "kb.search.event", ev)
}

// IsKBMethod 判定是否 kb.* 方法族
func IsKBMethod(method string) bool { return strings.HasPrefix(method, "kb.") }

// BootstrapErrorResponse 域装配失败的统一错误响应（server 薄适配层使用）
func BootstrapErrorResponse(request *schema.AgentRequest) *schema.AgentResponse {
	return errorResponse(request, "kb_admin 域装配失败", ErrCodeKBInternal)
}

// HandleKBRequest kb.* 方法族统一分发（30.1 注册全族；未实现返 KB_NOT_IMPLEMENTED）。
// 对齐 repositories.HandleProjectRequest 写法：返回 *schema.AgentResponse，
// 失败经 OK=false + payload.error_code 表达；由 server 侧薄适配写回。
func HandleKBRequest(domain *Domain, request *schema.AgentRequest) *schema.AgentResponse {
	// 31.5 系统库护栏：readonly/sealed 库写路径拦截（拍板 4/5）
	if resp, blocked := guardLockedKB(domain, request); blocked {
		return resp
	}
	notImplemented := func() *schema.AgentResponse {
		return errorResponse(request, "方法将在后续批次实现", ErrCodeKBNotImplemented)
	}
	switch request.ReqMethod {
	case schema.ReqMethodKBGlobalDefaults:
		// 31.5a 拍板 9：全局 embed/rerank 默认查询（创建向导回显，留空=跟随全局）
		embed := config.GetGlobalEmbed()
		// 30.9c 反馈④：config.yaml embed 段为 ${EMBED_*} 占位符而 env 未注入时
		// 解析为空串 → 环境变量兜底（GetGlobalEmbedFromEnv 此前为死代码，接通）
		fallback := config.GetGlobalEmbedFromEnv()
		if embed.APIKey == "" {
			embed.APIKey = fallback.APIKey
		}
		if embed.BaseURL == "" {
			embed.BaseURL = fallback.BaseURL
		}
		if embed.Model == "" {
			embed.Model = fallback.Model
		}
		rerank := config.GetGlobalRerank()
		return okResponse(request, map[string]any{
			"embed": map[string]any{
				"api_key": embed.APIKey, "base_url": embed.BaseURL, "model": embed.Model,
			},
			"rerank": map[string]any{
				"api_key": rerank.APIKey, "base_url": rerank.BaseURL, "model": rerank.Model,
			},
		})
	case schema.ReqMethodKBKBList:
		list, err := domain.KB.List()
		if err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"kbs": mustJSONAny(list)})
	case schema.ReqMethodKBKBGet:
		var p struct {
			ID string `json:"id"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		kb, err := domain.KB.Get(p.ID)
		if err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBNotFound)
		}
		return okResponse(request, map[string]any{"kb": mustJSONValue(kb)})
	case schema.ReqMethodKBKBCreate:
		var p struct {
			ID         string `json:"id"`
			Name       string `json:"name"`
			Type       string `json:"type"`
			ConfigJSON string `json:"config_json"`
			FolderPath string `json:"folder_path"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		if p.Type == "" {
			p.Type = "document"
		}
		kb, err := domain.KB.Create(context.Background(), p.ID, p.Name, p.Type, p.ConfigJSON, p.FolderPath)
		if err != nil {
			// 30.9c 反馈⑧方案B：chroma 运行库类错误给结构化错误码（前端按码分派中文指引）
			var cre *ChromaRuntimeError
			if errors.As(err, &cre) {
				return errorResponse(request, err.Error(), ErrCodeChromaRuntime)
			}
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"kb": mustJSONValue(kb)})
	case schema.ReqMethodKBKBUpdate:
		var kb KBInfo
		if err := parseParams(request, &kb); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		updated, err := domain.KB.Update(&kb)
		if err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"kb": mustJSONValue(updated)})
	case schema.ReqMethodKBKBDelete:
		var p struct {
			ID string `json:"id"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		if err := domain.KB.Delete(context.Background(), p.ID); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBNotFound)
		}
		return okResponse(request, map[string]any{"deleted": true})
	// ── 上传分帧通道（30.5；X 边界：落盘成功不触发解析，⤵️30.2 加挂点）──
	case schema.ReqMethodKBDocUpload:
		var p struct {
			KBID     string `json:"kb_id"`
			FileName string `json:"file_name"`
			Size     int64  `json:"size"`
			FileHash string `json:"file_hash"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		slot, err := domain.Doc.InitUpload(p.KBID, p.FileName, p.Size, p.FileHash)
		if err != nil {
			// 超限拒绝补防御性日志（规则 3.4）：此前该路径零日志，前端"文件过大"
			// 无从排查（2026-12-16 用户实测反馈）
			if errors.Is(err, ErrFileTooLarge) {
				logger.Warn(logComponent).Str("kb_id", p.KBID).
					Str("file_name", p.FileName).Int64("size", p.Size).
					Msg("kb upload rejected: file too large")
			}
			return errorResponse(request, err.Error(), uploadErrCode(err))
		}
		return okResponse(request, map[string]any{"upload": mustJSONValue(slot)})
	case schema.ReqMethodKBFileUploadComplete:
		// 完成上传触发解析：登记推送渠道（30.8 偏差，替代 kb.task.subscribe）
		// 31.5m：chunker 单键泛化为 chunker/enhance/image_caption 三键文档级覆盖
		// 31.5m-ui：folder_path/tag_ids 上传元数据（目的地/标签指派）
		var p struct {
			UploadID string `json:"upload_id"`
			// FolderPath 目标文档夹（空 = 库根；WeKnora destination 对齐）
			FolderPath string `json:"folder_path,omitempty"`
			// TagIDs 指派的库标签 ID 集
			TagIDs []string `json:"tag_ids,omitempty"`
			DocParseOverride
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		override := p.DocParseOverride
		if override.ImageCaption != nil {
			if verr := validateCaptionLanguage(override.ImageCaption.Language); verr != nil {
				return errorResponse(request, verr.Error(), ErrCodeKBInvalidParams)
			}
		}
		meta := &DocUploadMeta{FolderPath: p.FolderPath, TagIDs: p.TagIDs}
		done, err := domain.Doc.CompleteUploadWithOverride(p.UploadID, &override, meta)
		if err != nil {
			return errorResponse(request, err.Error(), uploadErrCode(err))
		}
		return okResponse(request, map[string]any{"file": mustJSONValue(done)})
	case schema.ReqMethodKBDocCancelUpload:
		var p struct {
			UploadID string `json:"upload_id"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		if err := domain.Doc.CancelUpload(p.UploadID); err != nil {
			return errorResponse(request, err.Error(), uploadErrCode(err))
		}
		return okResponse(request, map[string]any{"cancelled": true})
	case schema.ReqMethodKBDocDownload:
		var p struct {
			Path   string `json:"path"`
			Offset int    `json:"offset"`
			Limit  int    `json:"limit"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		data, eof, err := domain.Doc.DownloadChunk(p.Path, p.Offset, p.Limit)
		if err != nil {
			return errorResponse(request, err.Error(), uploadErrCode(err))
		}
		return okResponse(request, map[string]any{
			"data_base64": base64.StdEncoding.EncodeToString(data),
			"offset":      p.Offset,
			"eof":         eof,
		})
	// ── 文档管理面（30.2 摘除）──
	case schema.ReqMethodKBDocList:
		var p struct {
			KBID   string `json:"kb_id"`
			Status string `json:"status"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		docs, err := domain.Doc.List(p.KBID, p.Status)
		if err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"docs": mustJSONAny(docs)})
	case schema.ReqMethodKBDocGet:
		var p struct {
			ID string `json:"id"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		doc, err := domain.Doc.Get(p.ID)
		if err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBNotFound)
		}
		return okResponse(request, map[string]any{"doc": mustJSONValue(doc)})
	case schema.ReqMethodKBDocReparse:
		// 31.5m：可选文档级解析覆盖（chunker/enhance/image_caption）——重解析即改配置
		var p struct {
			DocID string `json:"doc_id"`
			DocParseOverride
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		override := p.DocParseOverride
		if override.ImageCaption != nil {
			if verr := validateCaptionLanguage(override.ImageCaption.Language); verr != nil {
				return errorResponse(request, verr.Error(), ErrCodeKBInvalidParams)
			}
		}
		var ov *DocParseOverride
		if override.Chunker != nil || override.Enhance != nil || override.ImageCaption != nil {
			ov = &override
		}
		task, err := domain.Doc.Reparse(p.DocID, ov)
		if err != nil {
			return errorResponse(request, err.Error(), docErrCode(err))
		}
		return okResponse(request, map[string]any{"task": mustJSONValue(task)})
	case schema.ReqMethodKBDocCancelParse:
		var p struct {
			TaskID string `json:"task_id"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		if err := domain.Doc.CancelParse(p.TaskID); err != nil {
			return errorResponse(request, err.Error(), docErrCode(err))
		}
		return okResponse(request, map[string]any{"cancelled": true})
	// ── 解析任务通信面（30.2 全量：spec §5）──
	case schema.ReqMethodKBTaskProgress:
		var p struct {
			TaskIDs []string `json:"task_ids"`
			KBID    string   `json:"kb_id"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		tasks, err := domain.TaskProgress(p.TaskIDs, p.KBID)
		if err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"tasks": mustJSONAny(tasks)})
	// ── 分块管理面（30.6a 摘除）──
	case schema.ReqMethodKBChunkList:
		var p struct {
			KBID   string `json:"kb_id"`
			DocID  string `json:"doc_id"`
			Offset int    `json:"offset"`
			Limit  int    `json:"limit"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		items, total, err := domain.Chunk.List(context.Background(), p.KBID, p.DocID, p.Offset, p.Limit)
		if err != nil {
			return errorResponse(request, err.Error(), chunkErrCode(err))
		}
		return okResponse(request, map[string]any{"chunks": mustJSONAny(items), "total": total})
	case schema.ReqMethodKBChunkUpdate:
		var p struct {
			ChunkID  string `json:"chunk_id"`
			KBID     string `json:"kb_id"`
			Text     string `json:"text"`
			Revision int64  `json:"revision"`
			Enabled  *bool  `json:"enabled"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		meta, err := domain.Chunk.Update(context.Background(), p.ChunkID, p.Text, p.Revision, p.Enabled, p.KBID)
		if err != nil {
			if errors.Is(err, ErrRevisionConflict) {
				// 冲突响应附最新 revision（spec §4）
				latest := int64(0)
				if m, gerr := domain.Chunk.Meta(p.ChunkID); gerr == nil {
					latest = m.Revision
				}
				return errorResponse(request, err.Error(), ErrCodeChunkRevisionConflict,
					map[string]any{"latest_revision": latest})
			}
			return errorResponse(request, err.Error(), chunkErrCode(err))
		}
		return okResponse(request, map[string]any{"chunk": mustJSONValue(meta)})
	case schema.ReqMethodKBChunkRevisions:
		var p struct {
			ChunkID string `json:"chunk_id"`
			Limit   int    `json:"limit"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		revs, err := domain.Chunk.Revisions(p.ChunkID, p.Limit)
		if err != nil {
			return errorResponse(request, err.Error(), chunkErrCode(err))
		}
		return okResponse(request, map[string]any{"revisions": mustJSONAny(revs)})
	case schema.ReqMethodKBChunkRevert:
		var p struct {
			ChunkID        string `json:"chunk_id"`
			TargetRevision int64  `json:"target_revision"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		meta, err := domain.Chunk.Revert(context.Background(), p.ChunkID, p.TargetRevision)
		if err != nil {
			if errors.Is(err, ErrRevisionConflict) {
				latest := int64(0)
				if m, gerr := domain.Chunk.Meta(p.ChunkID); gerr == nil {
					latest = m.Revision
				}
				return errorResponse(request, err.Error(), ErrCodeChunkRevisionConflict,
					map[string]any{"latest_revision": latest})
			}
			return errorResponse(request, err.Error(), chunkErrCode(err))
		}
		return okResponse(request, map[string]any{"chunk": mustJSONValue(meta)})
	case schema.ReqMethodKBChunkDelete:
		var p struct {
			ChunkID string `json:"chunk_id"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		if err := domain.Chunk.Delete(context.Background(), p.ChunkID); err != nil {
			return errorResponse(request, err.Error(), chunkErrCode(err))
		}
		return okResponse(request, map[string]any{"deleted": true})
	case schema.ReqMethodKBChunkListQuestions:
		var p struct {
			ChunkID string `json:"chunk_id"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		questions, err := domain.Chunk.ListQuestions(p.ChunkID)
		if err != nil {
			return errorResponse(request, err.Error(), chunkErrCode(err))
		}
		return okResponse(request, map[string]any{"questions": mustJSONAny(questions)})
	case schema.ReqMethodKBChunkerPreview:
		var p struct {
			Text         string   `json:"text"`
			ChunkerType  string   `json:"chunker_type"`
			ChunkSize    int      `json:"chunk_size"`
			ChunkOverlap int      `json:"chunk_overlap"`
			Separators   []string `json:"separators,omitempty"`
			TokenLimit   int      `json:"token_limit,omitempty"`
			Languages    []string `json:"languages,omitempty"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		chunks, diag, err := domain.Chunk.Preview(context.Background(), PreviewRequest{
			Text: p.Text, ChunkerType: p.ChunkerType,
			ChunkSize: p.ChunkSize, ChunkOverlap: p.ChunkOverlap,
			Separators: p.Separators, TokenLimit: p.TokenLimit, Languages: p.Languages,
		})
		if err != nil {
			return errorResponse(request, err.Error(), chunkErrCode(err))
		}
		// 31.5h：tier + 统计（KBChunkingDebug 对齐：块数/平均/min/max 字数）
		return okResponse(request, map[string]any{
			"chunks": mustJSONAny(chunks),
			"tier":   string(diag.SelectedTier),
			"stats":  previewStats(chunks),
		})
	// ── 检索测试面（31.5 收编批：同步 kb.search.test 摘除，改流式 kb.search.stream
	// ——请求应答只回 search_id，检索/答案经 kb.search.event 事件帧分阶段推送，
	// 对齐 WK 聊天流式检索呈现）──
	case schema.ReqMethodKBSearchStream:
		var p struct {
			KBID                  string        `json:"kb_id"`
			KBIDs                 []string      `json:"kb_ids"`
			Query                 string        `json:"query"`
			TopK                  int           `json:"top_k"`
			ScoreThreshold        *float64      `json:"score_threshold"`
			KeywordThreshold      *float64      `json:"keyword_threshold"` // 关键词腿阈值覆盖（31.5 gse 批）
			UseGeneratedQuestions *bool         `json:"use_generated_questions"`
			Rerank                *RerankConfig `json:"rerank,omitempty"` // 请求级覆盖（31.5b：rerank 迁移至检索测试）
			RerankEnabled         *bool         `json:"rerank_enabled"`   // rerank 显式开关（2026-12-05 spec §1.1：false=显式关闭）
			WithAnswer            bool          `json:"with_answer"`      // 答案渲染开关（2026-12-05 spec §1.2）
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		searchID, err := newSearchStreamID()
		if err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		// 后台执行：请求应答即时返回，事件经 kb.search.event 分阶段推送（答案
		// LLM 流式生成可能数十秒；ctx 独立于请求——响应帧写出后请求 ctx 已终结）
		streamCtx, cancel := context.WithTimeout(context.Background(), searchStreamTimeout)
		go func() {
			defer cancel()
			_ = domain.Search.StreamTest(streamCtx, SearchTestRequest{
				KBID: p.KBID, KBIDs: p.KBIDs, Query: p.Query, TopK: p.TopK,
				ScoreThreshold:        p.ScoreThreshold,
				KeywordThreshold:      p.KeywordThreshold,
				UseGeneratedQuestions: p.UseGeneratedQuestions,
				Rerank:                p.Rerank,
				RerankEnabled:         p.RerankEnabled,
				WithAnswer:            p.WithAnswer,
			}, searchID, func(ev SearchEvent) {
				domain.emitSearchEvent(request.ChannelID, ev)
			})
		}()
		return okResponse(request, map[string]any{"search_id": searchID})
	// 其余方法族：30.1 只注册不实现（spec D-30-1-2，30.6 各批摘除；
	// 30.2 已摘除 kb.doc.list/get/reparse/cancel_parse 与 kb.task.progress/subscribe；
	// 30.6a 已摘除 kb.chunk.list/update/revisions/revert/delete/list_questions
	// 与 kb.chunker.preview；30.6b 已摘除 kb.search.test）
	case schema.ReqMethodKBKBPin:
		var p struct {
			ID     string `json:"id"`
			Pinned bool   `json:"pinned"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		kb, err := domain.KB.Pin(p.ID, p.Pinned)
		if err != nil {
			if errors.Is(err, ErrKBNotFound) {
				return errorResponse(request, err.Error(), ErrCodeKBNotFound)
			}
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"kb": mustJSONValue(kb)})
	case schema.ReqMethodKBKBStatistics:
		stats, err := domain.KB.Statistics()
		if err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"statistics": mustJSONAny(stats)})
	// ── 文档组织面（30.6c 摘除）──
	case schema.ReqMethodKBDocDelete:
		var p struct {
			ID string `json:"id"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		// 31.5m 反馈④：删除带超时上下文（向量库逐块删除挂死保护）
		delCtx, delCancel := context.WithTimeout(context.Background(), docDeleteTimeout)
		defer delCancel()
		if err := domain.Doc.Delete(delCtx, p.ID); err != nil {
			if errors.Is(err, ErrDocNotFound) {
				return errorResponse(request, err.Error(), ErrCodeKBNotFound)
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return errorResponse(request, err.Error(), ErrCodeDocDeleteTimeout)
			}
			return errorResponse(request, err.Error(), chunkErrCode(err))
		}
		return okResponse(request, map[string]any{"deleted": true})
	case schema.ReqMethodKBDocBatchDelete:
		var p struct {
			IDs []string `json:"ids"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		// 31.5m 反馈④：批量删除同挂超时上下文（整批共享一个超时窗）
		delCtx, delCancel := context.WithTimeout(context.Background(), docDeleteTimeout)
		defer delCancel()
		items, err := domain.Doc.BatchDelete(delCtx, p.IDs)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return errorResponse(request, err.Error(), ErrCodeDocDeleteTimeout)
			}
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"results": mustJSONAny(items)})
	case schema.ReqMethodKBDocUpdate:
		var p struct {
			ID         string `json:"id"`
			FileName   string `json:"file_name"`
			FolderPath string `json:"folder_path"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		doc, err := domain.Doc.UpdateDoc(p.ID, p.FileName, p.FolderPath)
		if err != nil {
			if errors.Is(err, ErrDocNotFound) {
				return errorResponse(request, err.Error(), ErrCodeKBNotFound)
			}
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"doc": mustJSONValue(doc)})
	case schema.ReqMethodKBDocBatchReparse:
		var p struct {
			IDs []string `json:"ids"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		items, err := domain.Doc.BatchReparse(p.IDs)
		if err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"results": mustJSONAny(items)})
	// ── 文档导入面（30.6c 摘除）──
	case schema.ReqMethodKBDocImportManual:
		var p struct {
			KBID     string `json:"kb_id"`
			FileName string `json:"file_name"`
			Content  string `json:"content"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		task, doc, err := domain.Doc.ImportManual(p.KBID, p.FileName, p.Content, domain.Doc.uploadsRoot)
		if err != nil {
			if errors.Is(err, ErrKBNotFound) {
				return errorResponse(request, err.Error(), ErrCodeKBNotFound)
			}
			if errors.Is(err, ErrDocDuplicate) {
				return errorResponse(request, err.Error(), "DOC_DUPLICATE")
			}
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"task": mustJSONValue(task), "doc": mustJSONValue(doc)})
	case schema.ReqMethodKBDocImportURL:
		var p struct {
			KBID string `json:"kb_id"`
			URL  string `json:"url"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		task, doc, err := domain.Doc.ImportURL(p.KBID, p.URL, domain.Doc.uploadsRoot)
		if err != nil {
			if errors.Is(err, ErrKBNotFound) {
				return errorResponse(request, err.Error(), ErrCodeKBNotFound)
			}
			if errors.Is(err, ErrDocDuplicate) {
				return errorResponse(request, err.Error(), "DOC_DUPLICATE")
			}
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"task": mustJSONValue(task), "doc": mustJSONValue(doc)})
	// ── KB 配置面（30.6c 摘除）──
	case schema.ReqMethodKBKBMove:
		var p struct {
			ID         string `json:"id"`
			FolderPath string `json:"folder_path"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		kb, err := domain.KB.Move(p.ID, p.FolderPath)
		if err != nil {
			if errors.Is(err, ErrKBNotFound) {
				return errorResponse(request, err.Error(), ErrCodeKBNotFound)
			}
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"kb": mustJSONValue(kb)})
	case schema.ReqMethodKBKBSetConfig:
		// 全库重解析编排：登记推送渠道（30.8 偏差，替代 kb.task.subscribe）
		var p struct {
			ID         string `json:"id"`
			ConfigJSON string `json:"config_json"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		kb, items, err := domain.KB.SetConfig(context.Background(), p.ID, p.ConfigJSON,
			func(docID string) (*KBTask, error) { return domain.Doc.Reparse(docID, nil) })
		if err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"kb": mustJSONValue(kb), "results": mustJSONAny(items)})
	case schema.ReqMethodKBKBGenerateProfile:
		var p struct {
			ID string `json:"id"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		kb, err := domain.KB.GenerateProfile(context.Background(), p.ID)
		if err != nil {
			if errors.Is(err, ErrKBNotFound) {
				return errorResponse(request, err.Error(), ErrCodeKBNotFound)
			}
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"kb": mustJSONValue(kb)})
	// ── 补做链（30.6c 摘除）──
	case schema.ReqMethodKBDocRegenerateSummary:
		var p struct {
			ID string `json:"id"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		doc, err := domain.Doc.RegenerateSummary(context.Background(), p.ID)
		if err != nil {
			if errors.Is(err, ErrDocNotFound) {
				return errorResponse(request, err.Error(), ErrCodeKBNotFound)
			}
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"doc": mustJSONValue(doc)})
	case schema.ReqMethodKBChunkGenerateQuestions:
		var p struct {
			ChunkID string `json:"chunk_id"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		meta, err := domain.Chunk.GenerateQuestions(context.Background(), p.ChunkID)
		if err != nil {
			if errors.Is(err, ErrChunkNotFound) {
				return errorResponse(request, err.Error(), ErrCodeChunkNotFound)
			}
			return errorResponse(request, err.Error(), chunkErrCode(err))
		}
		return okResponse(request, map[string]any{"chunk": mustJSONValue(meta)})
	// ── 库标签（31.5m-ui：WeKnora tag 实体对齐）──
	case schema.ReqMethodKBTagList:
		var p struct {
			KBID string `json:"kb_id"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		tags, err := domain.store.Tag().List(p.KBID)
		if err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"tags": mustJSONAny(tags)})
	case schema.ReqMethodKBTagCreate:
		var p struct {
			KBID  string `json:"kb_id"`
			Name  string `json:"name"`
			Color string `json:"color"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		if p.Name == "" {
			return errorResponse(request, "标签名不能为空", ErrCodeKBInvalidParams)
		}
		tag := &KBTag{ID: uuid.NewString(), KBID: p.KBID, Name: p.Name, Color: p.Color, CreatedAt: time.Now().Unix()}
		if err := domain.store.Tag().Create(tag); err != nil {
			if errors.Is(err, ErrTagDuplicate) {
				return errorResponse(request, err.Error(), "TAG_DUPLICATE")
			}
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"tag": mustJSONValue(tag)})
	case schema.ReqMethodKBTagDelete:
		var p struct {
			ID string `json:"id"`
		}
		if err := parseParams(request, &p); err != nil {
			return errorResponse(request, err.Error(), ErrCodeKBInvalidParams)
		}
		if err := domain.store.Tag().Delete(p.ID); err != nil {
			if errors.Is(err, ErrTagNotFound) {
				return errorResponse(request, err.Error(), ErrCodeKBNotFound)
			}
			return errorResponse(request, err.Error(), ErrCodeKBInternal)
		}
		return okResponse(request, map[string]any{"deleted": true})
	case schema.ReqMethodKBDocPreview:
		return notImplemented()
	default:
		return errorResponse(request, "未知的 kb 方法", ErrCodeKBInternal)
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// newSearchStreamID 流次标识（crypto/rand 32 位十六进制，同 newUploadID 口径）
func newSearchStreamID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// guardLockedKB 系统库护栏：命中 deny 集时按 params（id/kb_id）定位库并校验
// Readonly/Sealed 标记；未命中/无法定位库一律放行（由原分支按既有逻辑报错）。
func guardLockedKB(domain *Domain, request *schema.AgentRequest) (*schema.AgentResponse, bool) {
	level := 0
	if readonlyKBDenySet[request.ReqMethod] {
		level = 1
	}
	if sealedKBDenySet[request.ReqMethod] {
		level = 2
	}
	if level == 0 {
		return nil, false
	}
	var p struct {
		ID   string `json:"id"`
		KBID string `json:"kb_id"`
	}
	_ = parseParams(request, &p)
	kbID := p.ID
	if kbID == "" {
		kbID = p.KBID
	}
	if kbID == "" {
		return nil, false
	}
	kb, err := domain.KB.Get(kbID)
	if err != nil {
		return nil, false
	}
	if kb.Sealed && level == 2 {
		return errorResponse(request, "系统知识库已封存（历史工单库），禁止文档写操作", ErrCodeKBSealed), true
	}
	// 31.5b 反馈：readonly 只锁库级写（level 1）；库内文档/分块操作（level 2）放行——
	// 问题诊断业务库形态 = 允许上传/导入/重解析，仅禁库管理操作（历史工单库 readonly+sealed 全锁不受影响）
	if kb.Readonly && level == 1 {
		return errorResponse(request, "系统知识库为只读，禁止该操作", ErrCodeKBReadonly), true
	}
	return nil, false
}

// previewStats 试切统计（rune 字数口径；空输入零值）
func previewStats(chunks []common.TextChunk) map[string]any {
	if len(chunks) == 0 {
		return map[string]any{"count": 0, "avg_chars": 0, "min_chars": 0, "max_chars": 0}
	}
	total, minLen, maxLen := 0, -1, 0
	for _, c := range chunks {
		n := len([]rune(c.Text))
		total += n
		if minLen < 0 || n < minLen {
			minLen = n
		}
		if n > maxLen {
			maxLen = n
		}
	}
	return map[string]any{
		"count":     len(chunks),
		"avg_chars": total / len(chunks),
		"min_chars": minLen,
		"max_chars": maxLen,
	}
}

// chunkErrCode 分块链错误哨兵 → 错误码（spec §10 错误码族）
func chunkErrCode(err error) string {
	switch {
	case errors.Is(err, ErrChunkNotFound), errors.Is(err, indexer.ErrChunkNotFound):
		return ErrCodeChunkNotFound
	case errors.Is(err, indexer.ErrChunkOpUnsupported):
		return ErrCodeChunkOpUnsupported
	default:
		return ErrCodeKBInternal
	}
}

// uploadErrCode 上传链错误哨兵 → 错误码（spec §5 错误码族）
func uploadErrCode(err error) string {
	switch {
	case errors.Is(err, ErrKBNotFound):
		return ErrCodeKBNotFound
	case errors.Is(err, ErrFileTooLarge):
		return "FILE_TOO_LARGE"
	case errors.Is(err, ErrKBUploadNotFound):
		return "KB_UPLOAD_NOT_FOUND"
	case errors.Is(err, ErrHashMismatch):
		return "UPLOAD_HASH_MISMATCH"
	case errors.Is(err, ErrDocDuplicate):
		return "DOC_DUPLICATE"
	default:
		return ErrCodeKBInternal
	}
}

// docErrCode 文档/解析链错误哨兵 → 错误码（spec §5 错误码族）
func docErrCode(err error) string {
	switch {
	case errors.Is(err, ErrDocNotFound), errors.Is(err, ErrTaskNotFound):
		return ErrCodeKBNotFound
	case errors.Is(err, ErrDocDuplicate):
		return "DOC_DUPLICATE"
	case errors.Is(err, ErrDocParseActive):
		return "TASK_ACTIVE"
	default:
		return ErrCodeKBInternal
	}
}

// okResponse 成功响应（对齐 repositories.buildErrorResponse 的工厂用法）
func okResponse(request *schema.AgentRequest, payload map[string]any) *schema.AgentResponse {
	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithResponseOK(true),
		schema.WithPayload(payload),
	)
}

// errorResponse 失败响应（OK=false + payload.error_code）。
// extra 可选附加上下文（如乐观锁冲突附 latest_revision），逐键并入 payload。
func errorResponse(request *schema.AgentRequest, message, code string, extra ...map[string]any) *schema.AgentResponse {
	payload := map[string]any{"error": message, "error_code": code}
	for _, m := range extra {
		for k, v := range m {
			payload[k] = v
		}
	}
	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithResponseOK(false),
		schema.WithPayload(payload),
	)
}

// parseParams 解析请求参数（AgentRequest.Params JSON）
func parseParams(request *schema.AgentRequest, target any) error {
	if len(request.Params) == 0 {
		return nil
	}
	return json.Unmarshal(request.Params, target)
}

// mustJSONAny 把模型转 map（单个对象）；json tag 已定义
func mustJSONValue(v any) map[string]any {
	out, _ := mustJSONAny(v).(map[string]any)
	if out == nil {
		return map[string]any{}
	}
	return out
}

// mustJSONAny 把任意模型经 JSON 往返转 payload 值（对象或数组）
func mustJSONAny(v any) any {
	data, err := json.Marshal(v)
	if err != nil {
		return map[string]any{}
	}
	var out any
	_ = json.Unmarshal(data, &out)
	return out
}

// kbIDs 提取 KB 列表的 id 集（启动自愈入参）
func kbIDs(kbs []KBInfo) []string {
	ids := make([]string, 0, len(kbs))
	for i := range kbs {
		ids = append(ids, kbs[i].ID)
	}
	return ids
}
