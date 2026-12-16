package kbadmin

// chroma_compact.go chroma shim WAL→hnsw 落盘显式 compact（2026-12-16 批）。
//
// 机制（chroma-go-local v0.3.4）：upsert 只写 embeddings_queue（WAL）+ 内存
// hnsw，显式 compact 才消费 WAL 并把索引落盘（shim 无启动 WAL 回放）——
// 从不 compact 时重启后 hnsw 段目录缺失即空索引，检索恒空（kb.search 恒
// 0 hits，用户 Windows 0.6.6 实测 + 本地干净环境复现）。触发点：
//  1. doc 解析管线完成（写后落盘，worker.go completed 收口）
//  2. kbadmin 域启动自愈（WAL pending>0 即补 compact——顺带修复既有损坏数据，
//     用户无需删目录重传）
//  3. 删除/回滚路径（删除向量随 compact 从索引剔除，防"doc not found"陈旧命中）
//
// 并发约束：chroma sqlite journal_mode=delete（非 WAL），compact 的独立
// Embedded 实例与主 PersistentClient 并发持锁有 SQLITE_BUSY 风险——调用时机
// 选在管线收尾/域启动串行点，失败仅 Warn（下次启动自愈再补），不阻塞主链。

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	localchroma "github.com/amikos-tech/chroma-go-local"
	sqlite "gorm.io/driver/sqlite"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 常量 ────────────────────────────

// KBChunkCollectionName KB 的 chroma+bleve 统一 collection/index 名
// （kb_<kbID>_chunks；写入/检索/删除三链跨进程对称绑定，见 kb_service
// CreateCollection 注释）
func KBChunkCollectionName(kbID string) string { return "kb_" + kbID + "_chunks" }

// ──────────────────────────── 导出函数 ────────────────────────────

// CompactKBChromaStore 对 KB 的 chroma 库执行显式 compact（WAL 消费 + hnsw
// 落盘）。chromaPath 为该 KB 的 chroma 目录（{dataDir}/{kbID}/chroma）；
// dbName/collectionName 与 CreateCollection 的构造参数一致（kb_{kbID}）。
// 幂等：无 pending WAL 时为 no-op（PendingOpsAfter==Before）。
func CompactKBChromaStore(chromaPath, dbName, collectionName string) error {
	if _, err := os.Stat(filepath.Join(chromaPath, "chroma.sqlite3")); err != nil {
		// 库尚未创建（新 KB 未写入过）——跳过
		return nil
	}
	EnsureChromaRuntimeLib()
	// FFI 库懒加载（libOnce：CHROMA_LIB_PATH 就位后 Init；v2 client 亦走同入口）
	if err := localchroma.Init(""); err != nil {
		return fmt.Errorf("加载 chroma 运行库失败: %w", err)
	}
	embedded, err := localchroma.NewEmbedded(
		localchroma.WithEmbeddedPersistPath(chromaPath),
	)
	if err != nil {
		return fmt.Errorf("启动 chroma embedded 实例失败: %w", err)
	}
	defer func() { _ = embedded.Close() }()
	result, err := embedded.CompactCollection(localchroma.CompactCollectionRequest{
		Name:         collectionName,
		DatabaseName: dbName,
	})
	if err != nil {
		return fmt.Errorf("chroma compact 失败: %w", err)
	}
	if result != nil {
		for _, cr := range result.Collections {
			logger.Info(logComponent).Str("collection", cr.Name).
				Int64("pending_before", int64(ptrU64(cr.PendingOpsBefore))).
				Int64("pending_after", int64(ptrU64(cr.PendingOpsAfter))).
				Str("compact_error", cr.Error).
				Msg("chroma compact collection result")
			if cr.Error != "" {
				logger.Warn(logComponent).Str("collection", cr.Name).
					Str("compact_error", cr.Error).
					Msg("chroma compact collection reported error")
			}
		}
	}
	logger.Info(logComponent).Str("collection", collectionName).
		Str("db", dbName).
		Msg("chroma store compacted (wal consumed, hnsw persisted)")
	return nil
}

// ptrU64 空安全取 uint64 指针值
func ptrU64(p *uint64) uint64 {
	if p == nil {
		return 0
	}
	return *p
}

// ChromaWALPendingCount 读 chroma sqlite 的 embeddings_queue 待 compact 记录数
// （chroma 文件不存在/表缺失返回 0——调用方据此决定是否触发自愈 compact）。
func ChromaWALPendingCount(chromaPath string) int64 {
	// chroma 的 sqlite 库文件独立于 kbadmin 台账库（journal delete 模式）——
	// 直开只读计数，busy_timeout 兜底
	db, err := sql.Open(sqlite.DriverName, "file:"+filepath.Join(chromaPath, "chroma.sqlite3")+"?_busy_timeout=5000")
	if err != nil {
		return 0
	}
	defer func() { _ = db.Close() }()
	var n int64
	if err := db.QueryRow(
		"SELECT COUNT(*) FROM embeddings_queue").Scan(&n); err != nil {
		return 0
	}
	return n
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// compactKBAfterWrite 管线/删除写后落盘（Warn 软失败——compact 失败不阻塞
// 主链，重启自愈兜底）
func (f *RetrievalKBFactory) compactKBAfterWrite(kbID string) {
	chromaPath := filepath.Join(f.dataDir, kbID, "chroma")
	if err := CompactKBChromaStore(chromaPath, "kb_"+kbID, KBChunkCollectionName(kbID)); err != nil {
		logger.Warn(logComponent).Str("kb_id", kbID).Err(err).
			Msg("kb chroma compact after write failed (startup self-heal will retry)")
	}
}

// selfHealKBChromaStores 域启动自愈：对每个 KB 的 chroma 库，WAL 有 pending
// 记录即补 compact（hnsw 目录缺失/数据损坏场景由 compact 从 sqlite 重建落盘）
func (f *RetrievalKBFactory) selfHealKBChromaStores(kbIDs []string) {
	for _, kbID := range kbIDs {
		chromaPath := filepath.Join(f.dataDir, kbID, "chroma")
		if ChromaWALPendingCount(chromaPath) <= 0 {
			continue
		}
		logger.Warn(logComponent).Str("kb_id", kbID).
			Msg("chroma wal pending detected on startup, self-heal compact")
		if err := CompactKBChromaStore(chromaPath, "kb_"+kbID, KBChunkCollectionName(kbID)); err != nil {
			logger.Error(logComponent).Str("kb_id", kbID).Err(err).
				Msg("kb chroma startup self-heal compact failed")
		}
	}
}
