package kbadmin

import (
	"errors"
	"os"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 结构体 ────────────────────────────

// UploadedFile kb.file.upload_complete 收尾结果（X 边界拍板：不含解析任务字段，
// 触发解析挂点 ⤵️30.2 由 30.2 批在此返回结构上扩展）。
type UploadedFile struct {
	UploadID  string `json:"upload_id"`
	KBID      string `json:"kb_id"`
	FileName  string `json:"file_name"`
	Size      int64  `json:"size"`
	FinalPath string `json:"final_path"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// SetUploadStore 注入槽位表（Domain 组装期调用；UploadStore 生命周期独立于 SQLite）
func (s *DocService) SetUploadStore(ups *UploadStore) { s.uploads = ups }

// InitUpload kb.doc.upload 编排：校验 KB 存在 → 登记槽位并认领去重落盘路径。
// Python 对应物：无（30.5 新增；数据面分帧复用 27.8 file.upload_chunk 协议语义）。
func (s *DocService) InitUpload(kbID, fileName string, totalSize int64, expectedHash string) (*UploadSlot, error) {
	kb, err := s.store.KB().Get(kbID)
	if err != nil {
		return nil, ErrKBNotFound
	}
	// D-30-5-1 收口：上限按 KB config 可调（无配置回退 defaultMaxFileMB=256，2026-12-16 拍板偏离 WeKnora 50 口径）
	cfg := ParseKBConfig(kb.ConfigJSON)
	return s.uploads.InitUpload(kbID, fileName, totalSize, expectedHash,
		int64(cfg.MaxFileMB)*1024*1024)
}

// CompleteUpload kb.file.upload_complete 编排：sha256 复算一致后返回文件标识。
// **不触发解析**（30.5 X 边界拍板，⤵️30.2 在此加挂点：接管文件 + 建解析任务）。
// 文件保留在 kb_uploads/{upload_id}/{file_name} 原位，FinalPath 即该路径。
func (s *DocService) CompleteUpload(uploadID string) (*UploadedFile, error) {
	return s.CompleteUploadWithOverride(uploadID, nil)
}

// pendingParseOverrides upload→解析覆盖/上传元数据暂存（upload 帧携带 →
// complete 帧消费；UploadSlot 结构 1:1 对齐不动，走旁路缓存，TTL 清理随槽位
// release）。31.5m：chunker 单键泛化为 chunker/enhance/image_caption 三键一次
// 下发；31.5m-ui：folder_path/tag_ids 上传元数据同通道。
type pendingUploadState struct {
	override *DocParseOverride
	meta     *DocUploadMeta
}

// DocUploadMeta 上传元数据（WeKnora 上传确认目的地/标签指派对齐）。
type DocUploadMeta struct {
	// FolderPath 目标文档夹路径（空 = 库根）
	FolderPath string `json:"folder_path,omitempty"`
	// TagIDs 指派的库标签 ID 集（校验归属后落 kb_doc.tag_ids_json）
	TagIDs []string `json:"tag_ids,omitempty"`
	// Title 文档标题覆盖（URL 导入网页标题抽取链写入；空 = 跟随 FileName，
	// 对齐 WeKnora file 上传 Title=FileName 双列同值）
	Title string `json:"title,omitempty"`
}

// CompleteUploadWithOverride 完成上传并应用文档级解析覆盖（nil = 跟随 KB）。
func (s *DocService) CompleteUploadWithOverride(uploadID string, o *DocParseOverride, meta ...*DocUploadMeta) (*UploadedFile, error) {
	st := &pendingUploadState{override: o}
	if len(meta) > 0 {
		st.meta = meta[0]
	}
	if *st != (pendingUploadState{}) {
		pendingParseOverrides.Lock()
		pendingParseOverrides.m[uploadID] = st
		pendingParseOverrides.Unlock()
	}
	return s.completeUpload(uploadID)
}

// pendingUploadTake 取并清掉该 upload 的解析覆盖与上传元数据（complete 消费一次）。
func (s *DocService) pendingUploadTake(uploadID string) *pendingUploadState {
	pendingParseOverrides.Lock()
	defer pendingParseOverrides.Unlock()
	st, ok := pendingParseOverrides.m[uploadID]
	if ok {
		delete(pendingParseOverrides.m, uploadID)
	}
	return st
}

// completeUpload 完成上传槽位登记并创建解析任务，返回上传文件信息。
func (s *DocService) completeUpload(uploadID string) (*UploadedFile, error) {
	slot, err := s.uploads.Complete(uploadID)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(slot.ResolvedPath)
	if err != nil {
		return nil, err
	}
	// D-30-5-2 挂点（30.2 收口）：落盘成功接管文件 + 建解析任务。
	// hash 用槽位登记的期望值（Complete 已复算校验一致；空则 SubmitParseTask 内兜底计算）。
	// 挂点失败不吞上传结果：文件已安全落盘，解析可手动 reparse 重试。
	st := s.pendingUploadTake(slot.UploadID)
	var override *DocParseOverride
	var meta *DocUploadMeta
	if st != nil {
		override, meta = st.override, st.meta
	}
	if _, _, err := s.SubmitParseTask(slot.KBID, slot.FileName, slot.ResolvedPath,
		fi.Size(), slot.ExpectedHash, override, meta); err != nil {
		// DOC_DUPLICATE 是确定性拒绝（前端需按码切 duplicate 相位）——上抛；
		// 其余挂点失败不吞上传结果：文件已安全落盘，解析可手动 reparse 重试
		if errors.Is(err, ErrDocDuplicate) {
			return nil, err
		}
		logger.Error(logComponent).Str("upload_id", slot.UploadID).
			Str("kb_id", slot.KBID).Err(err).
			Msg("parse task submission after upload failed")
	}
	return &UploadedFile{
		UploadID: slot.UploadID, KBID: slot.KBID, FileName: slot.FileName,
		Size: fi.Size(), FinalPath: slot.ResolvedPath,
	}, nil
}

// CancelUpload kb.doc.cancel_upload 编排：清理临时分片
func (s *DocService) CancelUpload(uploadID string) error { return s.uploads.Cancel(uploadID) }

// DownloadChunk kb.doc.download 数据面编排：KB 暂存文件有界分块读（反向流式，
// 前端聚合为 blob URL——聚合 UI ⤵️30.8）。
func (s *DocService) DownloadChunk(path string, offset, limit int) ([]byte, bool, error) {
	if limit <= 0 {
		limit = 512 * 1024
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, ErrKBUploadNotFound
		}
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if offset < 0 || int64(offset) > fi.Size() {
		return nil, false, ErrKBUploadNotFound
	}
	buf := make([]byte, limit)
	n, err := f.ReadAt(buf, int64(offset))
	if err != nil && n == 0 {
		return nil, false, ErrKBUploadNotFound
	}
	return buf[:n], int64(offset+n) >= fi.Size(), nil
}

// ──────────────────────────── 全局变量 ────────────────────────────
var pendingParseOverrides = struct {
	sync.Mutex
	m map[string]*pendingUploadState
}{m: map[string]*pendingUploadState{}}
