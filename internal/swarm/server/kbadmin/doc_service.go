package kbadmin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/indexer"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/attachments"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// DocService 文档管理编排（30.2 真实现：解析任务/重解析/取消/列表；
// 上传分帧编排见 doc_upload.go，数据面见 upload_store.go）
type DocService struct {
	// store kbadmin SQLite 存储
	store *Store
	// uploads 30.5 上传槽位表
	uploads *UploadStore
	// enqueue 解析任务提交口（worker 装配期接线；nil 时任务仅落库不入队——测试用）
	enqueue func(taskID string)
	// cancelFn 取消在途任务的回调（worker 装配期接线；nil 走 DAO 直接标 cancelled）
	cancelFn func(taskID string) bool
	// kbFactory chunk 级向量操作接线（30.6c 删除链；具体类型直调同域拍板）
	kbFactory *RetrievalKBFactory
	// uploadsRoot 导入落盘根（30.6c ImportManual/ImportURL；与 UploadStore 同根惯例）
	uploadsRoot string
}

// BatchItem 批量操作单条结果（30.6c 响应契约）
type BatchItem struct {
	// ID 目标条目标识
	ID string `json:"id"`
	// OK 单条成败
	OK bool `json:"ok"`
	// Error 失败原因（成功为空）
	Error string `json:"error,omitempty"`
	// TaskID 重解析成功时的新任务标识
	TaskID string `json:"task_id,omitempty"`
}

// ──────────────────────────── 枚举 ────────────────────────────
// docURLFetcher URL 抓取函数签名（注入缝）
type docURLFetcherFunc func(rawURL string) (body []byte, ext string, err error)

// ──────────────────────────── 常量 ────────────────────────────
// DeleteCtx 文档删除链（30.6c spec §1；chunk.delete 同语义：向量库先行 →
// DAO 删 kb_chunk_meta + kb_doc，revision 历史保留可查）。
// docDeleteVectorConcurrency 删除向量分块的并行度上限（chroma 单 client
// 并发保护，31.5m 反馈④）
const docDeleteVectorConcurrency = 8

// ctx 命名避让方法集内既有 Delete（历史签名，转发见下）。
func (s *DocService) Delete(ctx context.Context, docID string) error {
	doc, err := s.store.Doc().Get(docID)
	if err != nil {
		return err
	}
	// 31.5c 反馈⑥：先取消在途解析任务（文件已删，worker 继续解析会产生孤儿分块
	// 与"日志仍在提取"现象）——worker 在途走 ctx 取消收尾，pending 无执行体直接标 cancelled
	tasks, terr := s.store.Task().ListByDoc(docID)
	if terr == nil {
		for i := range tasks {
			if tasks[i].Status == "pending" || tasks[i].Status == "processing" {
				_ = s.CancelParse(tasks[i].ID)
			}
		}
	}
	metas, err := s.store.Chunk().ListByDoc(docID)
	if err != nil {
		return err
	}
	if s.kbFactory != nil && len(metas) > 0 {
		idx, err := s.kbFactory.CreateIndexer(ctx, doc.KBID)
		if err != nil {
			return err
		}
		editor, ok := idx.(indexer.ChunkEditor)
		if !ok {
			return fmt.Errorf("%w: indexer %T", indexer.ErrChunkOpUnsupported, idx)
		}
		indexName := "kb_" + doc.KBID + "_chunks"
		// 向量库先行（设计文档 §7 操作顺序固定）。31.5m 反馈④：有界并行删除
		// （大文档逐块串行是删除超时的主因）；单块失败聚合不中断——全部失败
		// 汇总上抛（文档不删、可重试；幂等靠 embedStep DeleteIndex 先删后建）。
		// ctx 超时/取消优先于聚合错误上抛
		var wg sync.WaitGroup
		sem := make(chan struct{}, docDeleteVectorConcurrency)
		var mu sync.Mutex
		var failed []string
		for i := range metas {
			wg.Add(1)
			go func(chunkID string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				if _, err := editor.DeleteChunk(ctx, indexName, chunkID); err != nil {
					mu.Lock()
					failed = append(failed, chunkID)
					mu.Unlock()
				}
			}(metas[i].ID)
		}
		wg.Wait()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if len(failed) > 0 {
			return fmt.Errorf("删除向量分块失败 %d/%d（如 %s...）", len(failed), len(metas), failed[0])
		}
	}
	// DAO 半边（文档删除清台账行；revision 历史保留）
	if err := s.store.Chunk().DeleteByDoc(docID); err != nil {
		return err
	}
	if err := s.store.Doc().Delete(docID); err != nil {
		return err
	}
	// 磁盘半边（对齐 WeKnora knowledge_delete.go:626-635——台账行删完后清理
	// 上传源文件；失败仅 warn 不回滚，"只孤儿存储不孤儿行"防 reparse/重删
	// 僵尸）。删库链路 30.10 已有同款清理，单文档删除补齐同一半边：
	// kb_uploads/{upload_id}/ 整目录（含解析 images/ 同级件），路径必须落在
	// kb_uploads 根内（防 MetaJSON 被改后的路径逃逸）。
	if doc.MetaJSON != "" {
		var meta struct {
			FinalPath string `json:"final_path"`
		}
		if json.Unmarshal([]byte(doc.MetaJSON), &meta) == nil && meta.FinalPath != "" {
			uploadsRoot := filepath.Join(pathutil.WorkspaceDir(), "kb_uploads")
			cleanDir := filepath.Clean(filepath.Dir(meta.FinalPath))
			if strings.HasPrefix(cleanDir+string(filepath.Separator), uploadsRoot+string(filepath.Separator)) {
				if err := os.RemoveAll(cleanDir); err != nil {
					logger.Warn(logComponent).Str("doc_id", docID).Str("dir", cleanDir).Err(err).
						Msg("doc upload source dir removal failed")
				}
			}
		}
	}
	return nil
}

// BatchDelete 批量删除：逐条独立执行，单失败不中断，返回逐条结果
func (s *DocService) BatchDelete(ctx context.Context, docIDs []string) ([]BatchItem, error) {
	out := make([]BatchItem, 0, len(docIDs))
	for _, id := range docIDs {
		err := s.Delete(ctx, id)
		out = append(out, BatchItem{ID: id, OK: err == nil, Error: errString(err)})
	}
	return out, nil
}

// UpdateDoc 文档改名/移动（30.6c；纯 DAO，已入库 chunk 不受影响）
func (s *DocService) UpdateDoc(docID, fileName, folderPath string) (*KBDoc, error) {
	doc, err := s.store.Doc().Get(docID)
	if err != nil {
		return nil, err
	}
	if fileName != "" {
		doc.FileName = fileName
	}
	if folderPath != "" {
		doc.FolderPath = folderPath
	}
	doc.UpdatedAt = time.Now().Unix()
	if err := s.store.Doc().Update(doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// BatchReparse 批量重解析：逐条 Reparse，单失败不中断，返回逐条结果
func (s *DocService) BatchReparse(docIDs []string) ([]BatchItem, error) {
	out := make([]BatchItem, 0, len(docIDs))
	for _, id := range docIDs {
		task, err := s.Reparse(id, nil)
		if err != nil {
			out = append(out, BatchItem{ID: id, OK: false, Error: errString(err)})
			continue
		}
		out = append(out, BatchItem{ID: id, OK: true, TaskID: task.ID})
	}
	return out, nil
}

// ──────────────────────────── 全局变量 ────────────────────────────
// ErrDocDuplicate 同 KB 内 content_hash 冲突（spec §4 DOC_DUPLICATE）
var ErrDocDuplicate = errors.New("doc duplicate in kb")

// ErrDocParseActive 文档解析在途（pending/processing 不可 reparse）
var ErrDocParseActive = errors.New("doc parse in progress")

// docURLFetcher 生产实现：net/http 拉取；扩展名按 URL 路径推断，缺省 .html
var docURLFetcher docURLFetcherFunc = func(rawURL string) ([]byte, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, "", fmt.Errorf("非法 URL: %s", rawURL)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, "", fmt.Errorf("仅支持 http/https: %s", rawURL)
	}
	resp, err := http.Get(rawURL)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("URL 拉取失败: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 50<<20))
	if err != nil {
		return nil, "", err
	}
	ext := strings.ToLower(filepath.Ext(u.Path))
	switch ext {
	case ".html", ".htm", ".md", ".txt", ".pdf", ".json":
	default:
		ext = ".html" // 缺省走 Web parser（13.14）
	}
	return body, ext, nil
}

// ──────────────────────────── 导出函数 ────────────────────────────
// NewDocService 构造 DocService（kbFactory 可空——删除链以外的调用方零感知）
func NewDocService(store *Store, kbFactory *RetrievalKBFactory) *DocService {
	return &DocService{store: store, kbFactory: kbFactory}
}

// SetUploadsRoot 注入导入落盘根（30.6c；NewDomain 装配期调用，与 UploadStore 同根）
func (s *DocService) SetUploadsRoot(root string) { s.uploadsRoot = root }

// SetEnqueue 注入任务唤醒回调（worker 装配期调用）
func (s *DocService) SetEnqueue(fn func(taskID string)) { s.enqueue = fn }

// SetCancelFn 注入在途取消回调（worker 装配期调用）
func (s *DocService) SetCancelFn(fn func(taskID string) bool) { s.cancelFn = fn }

// SubmitParseTask 建解析任务：KB 存在校验 → hash 去重 → 建 kb_doc(pending) +
// kb_task(pending) → 唤醒 worker（spec §3 数据流入口）。override 为文档级
// 解析覆盖（31.5m：chunker/enhance/image_caption 三键；nil = 跟随 KB）。
// meta 为上传元数据（31.5m-ui：folder_path/tag_ids；nil = 库根/无标签）。
func (s *DocService) SubmitParseTask(kbID, fileName, finalPath string, size int64, contentHash string, override *DocParseOverride, meta ...*DocUploadMeta) (*KBTask, *KBDoc, error) {
	if _, err := s.store.KB().Get(kbID); err != nil {
		return nil, nil, ErrKBNotFound
	}
	// 去重判据：同 KB 内已存在同 hash 且非 failed/cancelled 的文档（可重传修复）
	existing, err := s.store.Doc().ListByKB(kbID)
	if err != nil {
		return nil, nil, err
	}
	for _, d := range existing {
		if d.ContentHash == contentHash && d.ParseStatus != "failed" && d.ParseStatus != "cancelled" {
			return nil, nil, ErrDocDuplicate
		}
	}
	// contentHash 为空时现场计算（upload 链已在 Complete 复算过，此为兜底）
	if contentHash == "" {
		var herr error
		if contentHash, herr = fileSha256(finalPath); herr != nil {
			return nil, nil, herr
		}
	}
	now := time.Now().Unix()
	// Title 文档标题（对齐 WeKnora knowledge_create.go:184-185——file 上传
	// Title=FileName 双列同值；meta.Title 显式覆盖=URL 网页标题抽取链）
	title := fileName
	if len(meta) > 0 && meta[0] != nil && meta[0].Title != "" {
		title = meta[0].Title
	}
	doc := &KBDoc{ID: uuid.NewString(), KBID: kbID, FileName: fileName, Title: title,
		ParseStatus: "pending", ContentHash: contentHash,
		MetaJSON:       mustJSONString(metaWithParseOverride(size, finalPath, override)),
		LastActivityAt: now, CreatedAt: now, UpdatedAt: now}
	// 31.5m-ui：上传元数据（文件夹/标签指派）落文档行；tag_ids 校验归属
	if len(meta) > 0 && meta[0] != nil {
		doc.FolderPath = meta[0].FolderPath
		if len(meta[0].TagIDs) > 0 {
			tags, err := s.store.Tag().ListByIDs(meta[0].TagIDs)
			if err != nil {
				return nil, nil, err
			}
			valid := make([]string, 0, len(tags))
			for _, t := range tags {
				if t.KBID == kbID {
					valid = append(valid, t.ID)
				}
			}
			if len(valid) > 0 {
				doc.TagIDsJSON = mustJSONString(valid)
			}
		}
	}
	if err := s.store.Doc().Create(doc); err != nil {
		return nil, nil, err
	}
	task := &KBTask{ID: uuid.NewString(), DocID: doc.ID, KBID: kbID,
		Status: "pending", CreatedAt: now}
	if err := s.store.Task().Create(task); err != nil {
		_ = s.store.Doc().Delete(doc.ID) // 回滚
		return nil, nil, err
	}
	if s.enqueue != nil {
		s.enqueue(task.ID)
	}
	return task, doc, nil
}

// Reparse 重解析：failed/cancelled/completed 文档建新任务行（旧行保留作历史，spec §3）。
// override 非 nil 时改写文档级解析覆盖（31.5m 对齐 WeKnora batch-reparse 可带
// process_config：重解析即改配置的入口；nil = 沿用上传时文档配置）。
func (s *DocService) Reparse(docID string, override *DocParseOverride) (*KBTask, error) {
	doc, err := s.store.Doc().Get(docID)
	if err != nil {
		return nil, ErrDocNotFound
	}
	if doc.ParseStatus == "pending" || doc.ParseStatus == "processing" {
		return nil, ErrDocParseActive
	}
	if override != nil {
		var oldMeta struct {
			Size      int64  `json:"size"`
			FinalPath string `json:"final_path"`
		}
		_ = json.Unmarshal([]byte(doc.MetaJSON), &oldMeta)
		doc.MetaJSON = mustJSONString(metaWithParseOverride(oldMeta.Size, oldMeta.FinalPath, override))
	}
	now := time.Now().Unix()
	doc.ParseStatus = "pending"
	doc.RetryCount++
	doc.ErrorMsg = ""
	doc.StallState = "normal"
	doc.UpdatedAt = now
	if err := s.store.Doc().Update(doc); err != nil {
		return nil, err
	}
	// 清旧 chunk 台账行（向量库侧由 embedStep 先删后建对齐；两侧同步防陈旧累积）
	if err := s.store.Chunk().DeleteByDoc(docID); err != nil {
		return nil, err
	}
	task := &KBTask{ID: uuid.NewString(), DocID: doc.ID, KBID: doc.KBID,
		Status: "pending", CreatedAt: now}
	if err := s.store.Task().Create(task); err != nil {
		return nil, err
	}
	if s.enqueue != nil {
		s.enqueue(task.ID)
	}
	return task, nil
}

// CancelParse 取消解析：worker 在途走 ctx 取消（收尾落 cancelled 终态）；
// 否则 DAO 直接标 cancelled（pending 任务无执行体）
func (s *DocService) CancelParse(taskID string) error {
	task, err := s.store.Task().Get(taskID)
	if err != nil {
		return ErrTaskNotFound
	}
	if task.Status == "pending" || task.Status == "processing" {
		if s.cancelFn != nil && s.cancelFn(taskID) {
			return nil // worker 收尾统一落终态（含推送）
		}
		task.Status = "cancelled"
		task.CancelReason = "user_cancel"
		task.FinishedAt = time.Now().Unix()
		if err := s.store.Task().Update(task); err != nil {
			return err
		}
		doc, derr := s.store.Doc().Get(task.DocID)
		if derr == nil {
			doc.ParseStatus = "cancelled"
			doc.UpdatedAt = time.Now().Unix()
			_ = s.store.Doc().Update(doc)
		}
	}
	return nil
}

// List 文档列表（kb.doc.list；status 非空走状态过滤）
func (s *DocService) List(kbID, status string) ([]KBDoc, error) {
	if status != "" {
		return s.store.Doc().ListByKBAndStatus(kbID, status)
	}
	return s.store.Doc().ListByKB(kbID)
}

// Get 文档详情（kb.doc.get）
func (s *DocService) Get(docID string) (*KBDoc, error) { return s.store.Doc().Get(docID) }

// ──────────────────────────── 非导出函数 ────────────────────────────
// mustJSONString map→JSON 字符串（失败返回 "{}"，仅元数据展示字段）
func mustJSONString(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(data)
}

// errString 错误转串（nil → 空）
func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ImportManual 手动文本导入（30.6c spec §1 方案 A′）：文本落盘为 .txt →
// 复用 SubmitParseTask 全管线（零重写解析链，与上传同管道）。
// root 为落盘根（生产装配 WorkspaceDir()/kb_uploads，与 UploadStore 同根）。
func (s *DocService) ImportManual(kbID, fileName, content string, root string) (*KBTask, *KBDoc, error) {
	if _, err := s.store.KB().Get(kbID); err != nil {
		return nil, nil, err
	}
	if fileName == "" {
		fileName = "manual_" + uuid.NewString()[:8] + ".txt"
	}
	if filepath.Ext(fileName) == "" {
		fileName += ".txt"
	}
	dir := filepath.Join(root, "manual", kbID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, err
	}
	target := filepath.Join(dir, attachments.SafeUploadFilename(fileName, "manual"))
	if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
		return nil, nil, err
	}
	sum := sha256.Sum256([]byte(content))
	hash := hex.EncodeToString(sum[:])
	return s.SubmitParseTask(kbID, filepath.Base(target), target, int64(len(content)), hash, nil)
}

// ImportURL URL 导入（30.6c spec §1 拍板②方案 A）：net/http 拉取 → 落盘 →
// 既有解析链（扩展名由 URL 路径推断，缺省 .html 走 13.14 Web parser）。
// fetcher 为注入缝（单测 httptest；生产恒 httpDefaultFetcher——先例同
// chunkEmbedFactory 追认④）。
func (s *DocService) ImportURL(kbID, rawURL string, root string) (*KBTask, *KBDoc, error) {
	if _, err := s.store.KB().Get(kbID); err != nil {
		return nil, nil, err
	}
	body, ext, err := docURLFetcher(rawURL)
	if err != nil {
		return nil, nil, err
	}
	name := fmt.Sprintf("url_%s%s", uuid.NewString()[:8], ext)
	dir := filepath.Join(root, "manual", kbID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, err
	}
	target := filepath.Join(dir, attachments.SafeUploadFilename(name, "url"))
	if err := os.WriteFile(target, body, 0o644); err != nil {
		return nil, nil, err
	}
	sum := sha256.Sum256(body)
	hash := hex.EncodeToString(sum[:])
	// 网页标题抽取（对齐 WeKnora knowledge_process.go:4304-4306 extractedTitle
	// ——html <title> 写 DocTitle；无 <title> 回退 FileName；FileName 保持
	// URL 派生名，对齐 WK Title/FileName 分列语义）
	meta := &DocUploadMeta{}
	if t := extractHTMLTitle(body); t != "" {
		meta.Title = t
	}
	return s.SubmitParseTask(kbID, name, target, int64(len(body)), hash, nil, meta)
}

// htmlTitleRe 网页 <title> 抽取（大小写不敏感、容忍属性；首匹配即返回）
var htmlTitleRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

// extractHTMLTitle 抽取 html 文档 <title> 文本（对齐 WeKnora
// knowledge_process.go:4304-4306 extractedTitle——剥离标签内文本 + HTML
// 实体解码；无 <title>/空白返回空，调用方回退 FileName）
func extractHTMLTitle(body []byte) string {
	m := htmlTitleRe.FindSubmatch(body)
	if len(m) < 2 {
		return ""
	}
	return strings.TrimSpace(html.UnescapeString(string(m[1])))
}

// docEnhanceOverride 读 doc.MetaJSON 的文档级增强覆盖（31.5m；nil = 未下发）。
func docEnhanceOverride(doc *KBDoc) *DocEnhanceOverride {
	var meta struct {
		Enhance *DocEnhanceOverride `json:"enhance,omitempty"`
	}
	_ = json.Unmarshal([]byte(doc.MetaJSON), &meta)
	return meta.Enhance
}

// docEnhanceRuntime 组装增强运行时配置：文档级覆盖优先，未下发默认关闭
// （QuestionCount 默认 3——手动补做链 GenerateQuestions 显式入口照常可用）。
func docEnhanceRuntime(doc *KBDoc) EnhanceConfig {
	cfg := EnhanceConfig{Enabled: false, QuestionCount: defaultQuestionCount}
	if o := docEnhanceOverride(doc); o != nil {
		cfg.Enabled = o.Enabled
		cfg.SummaryEnabled = o.SummaryEnabled
		cfg.Model = o.Model
		if o.QuestionCount > 0 {
			cfg.QuestionCount = o.QuestionCount
			if cfg.QuestionCount > defaultQuestionCountMax {
				cfg.QuestionCount = defaultQuestionCountMax
			}
		}
	}
	return cfg
}

// metaWithParseOverride 组装 doc.MetaJSON：final_path 之上叠加文档级解析覆盖
// （31.5m：切分/增强/图像描述三键随上传下发；nil 段 = 跟随 KB 配置）。
func metaWithParseOverride(size int64, finalPath string, override *DocParseOverride) map[string]any {
	meta := map[string]any{"size": size, "final_path": finalPath}
	if override == nil {
		return meta
	}
	// 31.5m-ui：整结构体序列化（此前手挑键丢失 separators/token_limit/languages/
	// parent_child/summary_enabled——worker 侧按完整 ChunkerConfig 反序列化）
	if override.Chunker != nil {
		meta["chunker"] = override.Chunker
	}
	if override.Enhance != nil {
		meta["enhance"] = override.Enhance
	}
	if override.ImageCaption != nil {
		meta["image_caption"] = override.ImageCaption
	}
	return meta
}
