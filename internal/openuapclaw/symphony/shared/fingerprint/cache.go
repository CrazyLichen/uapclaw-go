package fingerprint

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// logComponent 组件日志
const cacheLogComponent = logger.ComponentAgentCore

// ──────────────────────────── 常量 ────────────────────────────

// cacheFilename 缓存文件名（对齐 cache.py:19）
const cacheFilename = ".fingerprint-cache.json"

// cacheSchemaVersion 缓存 schema 版本（对齐 cache.py:20）
const cacheSchemaVersion = "4"

// ──────────────────────────── 结构体 ────────────────────────────

// FingerprintCacheSnapshot 单一配置签名下的已校验私有缓存状态（对齐 cache.py:24）
type FingerprintCacheSnapshot struct {
	// Entries 能力标识→缓存条目
	Entries map[string]map[string]any
	// IONameVocabulary I/O 名称词汇表
	IONameVocabulary *IONameVocabulary
}

// FingerprintCache 绑定构建设置签名的缓存存取（对齐 cache.py:35）
type FingerprintCache struct {
	// path 缓存文件路径
	path string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewFingerprintCache 构造（对齐 cache.py:37 __init__）
func NewFingerprintCache(artifactRoot string) *FingerprintCache {
	return &FingerprintCache{path: filepath.Join(artifactRoot, cacheFilename)}
}

// Load 加载缓存快照（对齐 cache.py:40 load：文件缺失/不可读/版本不匹配/签名不匹配/
// entries 形态非法/词汇表非法 → 空快照降级）
func (c *FingerprintCache) Load(settingsSignature string) *FingerprintCacheSnapshot {
	if _, err := os.Stat(c.path); err != nil {
		return emptyCacheSnapshot()
	}
	payload, err := ReadJSON(c.path)
	if err != nil {
		logger.Warn(cacheLogComponent).
			Str("error_type", errorTypeName(err)).
			Msg("Ignoring unreadable Symphony fingerprint cache")
		return emptyCacheSnapshot()
	}
	if valueString(payload["schema_version"]) != cacheSchemaVersion {
		return emptyCacheSnapshot()
	}
	if valueString(payload["settings_signature"]) != settingsSignature {
		return emptyCacheSnapshot()
	}
	entriesAny, ok := payload["entries"].(map[string]any)
	if !ok {
		return emptyCacheSnapshot()
	}
	rawVocabulary, ok := payload["io_name_vocabulary"].(map[string]any)
	if !ok {
		return emptyCacheSnapshot()
	}
	vocabulary, err := IONameVocabularyFromDict(rawVocabulary)
	if err != nil {
		logger.Warn(cacheLogComponent).
			Msg("Ignoring invalid Symphony I/O-name vocabulary cache")
		return emptyCacheSnapshot()
	}
	entries := map[string]map[string]any{}
	for capabilityID, entryAny := range entriesAny {
		entry, ok := entryAny.(map[string]any)
		if ok && strings.TrimSpace(capabilityID) != "" {
			entries[capabilityID] = entry
		}
	}
	return &FingerprintCacheSnapshot{Entries: entries, IONameVocabulary: vocabulary}
}

// Publish 原子发布缓存（对齐 cache.py:76 publish）
func (c *FingerprintCache) Publish(settingsSignature string, entries map[string]map[string]any, vocabulary *IONameVocabulary) error {
	entriesAny := map[string]any{}
	for id, entry := range entries {
		entriesAny[id] = entry
	}
	payload := map[string]any{
		"schema_version":     cacheSchemaVersion,
		"settings_signature": settingsSignature,
		"io_name_vocabulary": vocabulary.ToDict(),
		"entries":            entriesAny,
	}
	if err := AtomicWriteJSON(c.path, payload); err != nil {
		return fmt.Errorf("fingerprint cache publish: %w", err)
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// emptyCacheSnapshot 空快照（对齐 FingerprintCacheSnapshot() 默认）
func emptyCacheSnapshot() *FingerprintCacheSnapshot {
	return &FingerprintCacheSnapshot{
		Entries:          map[string]map[string]any{},
		IONameVocabulary: EmptyIONameVocabulary(),
	}
}

// errorTypeName 错误类型名（与 artifact.go 同款）
func errorTypeNameCache(err error) string { return errorTypeName(err) }
