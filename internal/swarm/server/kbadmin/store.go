package kbadmin

import (
	"fmt"
	"os"
	"path/filepath"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// ──────────────────────────── 结构体 ────────────────────────────

// Store kbadmin 域 SQLite 存储（AutoMigrate 自建五表，agent_teams 业务表惯例）
type Store struct {
	// db GORM 句柄
	db *gorm.DB
}

// ──────────────────────────── 导出函数 ────────────────────────────

// AllModels 返回模型切片（AutoMigrate 与集成测试共用）
func AllModels() []any {
	return []any{&KBInfo{}, &KBDoc{}, &KBChunkMeta{}, &KBChunkRevision{}, &KBTask{}, &KBTag{}}
}

// OpenStore 打开（或创建）kbadmin SQLite 存储并自动迁移五表。
// busy_timeout + WAL：worker 池并发写 + 多连接读写下，默认 journal 下锁竞争
// 会以 "database is locked" 冒泡为业务错误（实测 30.2 集成链路 flaky 根因）
func OpenStore(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("创建 kbadmin 数据目录失败: %w", err)
	}
	db, err := gorm.Open(sqlite.Open("file:"+dbPath+"?_busy_timeout=5000&_journal_mode=WAL"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Warn),
	})
	if err != nil {
		return nil, fmt.Errorf("打开 kbadmin 存储失败: %w", err)
	}
	if err := db.AutoMigrate(AllModels()...); err != nil {
		return nil, fmt.Errorf("kbadmin 五表 AutoMigrate 失败: %w", err)
	}
	return &Store{db: db}, nil
}

// DB 返回 GORM 句柄（DAO 使用）
func (s *Store) DB() *gorm.DB { return s.db }

// KB 返回 kb_info DAO
func (s *Store) KB() *KBDAO { return NewKBDAO(s.db) }

// Doc 返回 kb_doc DAO
func (s *Store) Doc() *DocDAO { return NewDocDAO(s.db) }

// Chunk 返回分块 DAO
func (s *Store) Chunk() *ChunkDAO { return NewChunkDAO(s.db) }

// Task 返回 kb_task DAO
func (s *Store) Task() *TaskDAO { return NewTaskDAO(s.db) }

// Tag 标签库数据访问（WeKnora tag 实体对齐）
func (s *Store) Tag() *TagDAO { return NewTagDAO(s.db) }

// Close 关闭底层连接
func (s *Store) Close() error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}
