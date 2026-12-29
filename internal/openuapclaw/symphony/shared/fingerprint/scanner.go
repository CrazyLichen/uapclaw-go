package fingerprint

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// ──────────────────────────── 常量 ────────────────────────────

// scanBudget 扫描预算（对齐 _ScanBudget，可变）
type scanBudget struct {
	directories int
	assetFiles  int
	assetBytes  int64
}

// safeDirectoryEntry 目录项（对齐 _SafeDirectoryEntry）
type safeDirectoryEntry struct {
	name   string
	mode   os.FileMode
	isLink bool
	valid  bool
}

// scanCandidate 候选对（描述符 + 解析产物）
type scanCandidate struct {
	descriptor *models.CapabilityDescriptor
	parsed     *ParsedSkillManifest
}

// ScanResult 确定性排序的能力清单与非致命诊断（对齐 scanner.py:60）
type ScanResult struct {
	// Capabilities 能力描述符列表
	Capabilities []*models.CapabilityDescriptor
	// Diagnostics 诊断列表
	Diagnostics []ScanDiagnostic
	// Source 来源
	Source string
	// IONameVocabulary 语料词汇表
	IONameVocabulary *IONameVocabulary
}

// Descriptors 清单别名（对齐 scanner.py:87）
func (r *ScanResult) Descriptors() []*models.CapabilityDescriptor { return r.Capabilities }

// ContentHashes 接受能力 ID→内容哈希（对齐 scanner.py:91）
func (r *ScanResult) ContentHashes() map[string]string {
	out := map[string]string{}
	for _, item := range r.Capabilities {
		out[item.CapabilityID] = item.ContentHash
	}
	return out
}

// SourceSnapshot 稳定提供方快照（对齐 scanner.py:95）
func (r *ScanResult) SourceSnapshot() *models.SourceSnapshot {
	return BuildSourceSnapshot(r)
}

// ToDict JSON 安全清单（对齐 scanner.py:103）
func (r *ScanResult) ToDict() map[string]any {
	capabilities := make([]any, 0, len(r.Capabilities))
	for _, item := range r.Capabilities {
		data, _ := json.Marshal(item)
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		delete(m, "semantic_content")
		capabilities = append(capabilities, m)
	}
	diagnostics := make([]any, 0, len(r.Diagnostics))
	for _, d := range r.Diagnostics {
		diagnostics = append(diagnostics, d.ToDict())
	}
	return map[string]any{
		"capabilities":       capabilities,
		"diagnostics":        diagnostics,
		"source_snapshot":    r.SourceSnapshot(),
		"io_name_vocabulary": r.IONameVocabulary.ToDict(),
	}
}

// SkillFolderScanner 显式根目录下的 SKILL.md 发现器（对齐 scanner.py:122）
type SkillFolderScanner struct {
	Root                string
	Parser              *SkillManifestParser
	MaxDepth            *int
	MaxAssetFiles       int
	MaxAssetFileBytes   int64
	MaxTotalAssetBytes  int64
	MaxScanDirectories  int
	MaxDirectoryEntries int
	MaxEntrypoints      int
	MaxScanAssetFiles   int
	MaxScanAssetBytes   int64
	CapabilityType      string
	Source              string
}

// contentHashResult 内容哈希结果（对齐 _ContentHashResult）
type contentHashResult struct {
	contentHash string
	assetPaths  []string
	diagnostics []ScanDiagnostic
}

// ok 是否产出有效哈希（对齐 _ContentHashResult.ok）
func (c *contentHashResult) ok() bool { return c.contentHash != "" }

// hash64 sha256 包装
type hash64 struct {
	h interface {
		Write([]byte) (int, error)
		Sum([]byte) []byte
	}
}

// hex 十六进制摘要
func (s *hash64) hex() string {
	return hex.EncodeToString(s.h.Sum(nil))
}

// assetPair 资产对
type assetPair struct {
	path     string
	absolute string
}

// collectSafeAssetPaths 收集安全资产路径（对齐 _collect_safe_asset_paths）
func (s *SkillFolderScanner) collectSafeAssetPaths(skillRoot, scanRoot string, budget *scanBudget) ([]assetPair, []ScanDiagnostic, error) {
	assets := []assetPair{}
	diagnostics := []ScanDiagnostic{}
	pending := []string{skillRoot}
	for len(pending) > 0 {
		directory := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		children, err := readDirectoryEntries(directory, s.MaxScanDirectories, s.MaxDirectoryEntries, budget)
		if err != nil {
			if _, isInventory := err.(*exception.BaseError); isInventory && strings.Contains(err.Error(), "limit") {
				return nil, nil, err
			}
			diagnostics = append(diagnostics, ScanDiagnostic{
				Code:    "asset_directory_read_failed",
				Message: "asset directory could not be read while computing content hash",
				Path:    relativeDisplay(directory, skillRoot),
			})
			continue
		}
		subdirectories := []string{}
		for _, entry := range children {
			child := filepath.Join(directory, entry.name)
			relativePath := relativeDisplay(child, skillRoot)
			if !entry.valid {
				diagnostics = append(diagnostics, ScanDiagnostic{
					Code:    "asset_inspection_failed",
					Message: "asset could not be inspected while computing content hash",
					Path:    relativePath,
				})
				continue
			}
			if entry.isLink {
				continue
			}
			if entry.mode.IsDir() {
				if !excludeDirectory(entry.name) {
					subdirectories = append(subdirectories, child)
				}
				continue
			}
			if entry.mode.IsRegular() && !excludeFile(entry.name) {
				if budget.assetFiles >= s.MaxScanAssetFiles {
					return nil, nil, inventoryError("safe assets exceed the configured whole-scan file limit")
				}
				budget.assetFiles++
				assets = append(assets, assetPair{path: relativePath, absolute: child})
				if len(assets) > s.MaxAssetFiles {
					diagnostics = append(diagnostics, ScanDiagnostic{
						Code:    "asset_file_limit_exceeded",
						Message: "safe assets exceed the configured fingerprint hash file limit",
						Path:    ".",
					})
					return assets, diagnostics, nil
				}
			}
		}
		for i := len(subdirectories) - 1; i >= 0; i-- {
			pending = append(pending, subdirectories[i])
		}
	}
	sort.Slice(assets, func(i, j int) bool {
		a, b := assets[i].path, assets[j].path
		if !strings.EqualFold(a, b) {
			return strings.ToLower(a) < strings.ToLower(b)
		}
		return a < b
	})
	return assets, diagnostics, nil
}

// discoverEntrypoints 入口发现（对齐 _discover_entrypoints）
func (s *SkillFolderScanner) discoverEntrypoints(root string, budget *scanBudget) ([]string, []ScanDiagnostic, error) {
	entrypoints := []string{}
	diagnostics := []ScanDiagnostic{}
	type pendingDir struct {
		path  string
		depth int
	}
	pending := []pendingDir{{path: root, depth: 0}}
	for len(pending) > 0 {
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		children, err := readDirectoryEntries(current.path, s.MaxScanDirectories, s.MaxDirectoryEntries, budget)
		if err != nil {
			if current.path == root {
				return nil, nil, inventoryError("scan root changed or became unreadable during Skill discovery")
			}
			if strings.Contains(err.Error(), "limit") {
				return nil, nil, err
			}
			diagnostics = append(diagnostics, ScanDiagnostic{
				Code:    "directory_read_failed",
				Message: "directory could not be read during Skill discovery",
				Path:    relativeDisplay(current.path, root),
			})
			continue
		}
		subdirectories := []string{}
		for _, entry := range children {
			child := filepath.Join(current.path, entry.name)
			display := relativeDisplay(child, root)
			if !entry.valid {
				diagnostics = append(diagnostics, ScanDiagnostic{
					Code:    "path_inspection_failed",
					Message: "path could not be inspected during Skill discovery",
					Path:    display,
				})
				continue
			}
			if entry.isLink {
				diagnostics = append(diagnostics, ScanDiagnostic{
					Code:     "symlink_skipped",
					Message:  "symlink or reparse point was not traversed during Skill discovery",
					Severity: "warning",
					Path:     display,
				})
				continue
			}
			if entry.mode.IsRegular() && entry.name == "SKILL.md" {
				if len(entrypoints) >= s.MaxEntrypoints {
					return nil, nil, inventoryError("Skill discovery exceeds the configured entrypoint limit")
				}
				entrypoints = append(entrypoints, child)
				continue
			}
			if !entry.mode.IsDir() || excludeDirectory(entry.name) {
				continue
			}
			if s.MaxDepth == nil || current.depth < *s.MaxDepth {
				subdirectories = append(subdirectories, child)
			}
		}
		for i := len(subdirectories) - 1; i >= 0; i-- {
			pending = append(pending, pendingDir{path: subdirectories[i], depth: current.depth + 1})
		}
	}
	sort.Slice(entrypoints, func(i, j int) bool {
		a, b := relativeDisplay(entrypoints[i], root), relativeDisplay(entrypoints[j], root)
		if !strings.EqualFold(a, b) {
			return strings.ToLower(a) < strings.ToLower(b)
		}
		return a < b
	})
	return entrypoints, diagnostics, nil
}

// ──────────────────────────── 枚举 ────────────────────────────
// ScanDiagnostic 类型别名（对齐 scanner.py:53）
type ScanDiagnostic = ManifestDiagnostic

// 错误哨兵
type sentinelError string

// Error 返回哨兵错误的字符串内容（实现 error 接口）。
func (e sentinelError) Error() string { return string(e) }

// ──────────────────────────── 常量 ────────────────────────────
const (
	// hashProtocol 安全资产哈希协议前缀（对齐 scanner.py:23）
	hashProtocol = "openjiuwen-symphony-safe-assets-v1\x00"
	// sourceSnapshotProtocol 快照协议（对齐 scanner.py:24）
	sourceSnapshotProtocol = "symphony-source-snapshot-v1"
	// readChunkSize 分块读取大小（对齐 scanner.py:25）
	readChunkSize = 1024 * 1024
	// 各默认上限（对齐 scanner.py:26-32）
	defaultMaxAssetFiles       = 10000
	defaultMaxAssetFileBytes   = 256 * 1024 * 1024
	defaultMaxTotalAssetBytes  = 512 * 1024 * 1024
	defaultMaxScanDirectories  = 50000
	defaultMaxDirectoryEntries = 20000
	defaultMaxEntrypoints      = 10000
	defaultMaxScanAssetFiles   = 100000
	defaultMaxScanAssetBytes   = 2 * 1024 * 1024 * 1024
)

const (
	errAbort          = sentinelError("abort")
	errReadFailed     = sentinelError("read_failed")
	errInventoryLimit = sentinelError("inventory_limit")
)

// ──────────────────────────── 全局变量 ────────────────────────────
// excludedDirectoryNames 排除目录名集（对齐 _EXCLUDED_DIRECTORY_NAMES）
var excludedDirectoryNames = map[string]bool{
	".cache": true, ".git": true, ".hg": true, ".mypy_cache": true,
	".pytest_cache": true, ".ruff_cache": true, ".svn": true, ".tox": true,
	".venv": true, ".ssh": true, "__pycache__": true, "cache": true,
	"caches": true, "credential": true, "credentials": true, "key": true,
	"keys": true, "node_modules": true, "private_keys": true, "secret": true,
	"secrets": true,
}

// sensitiveFileTokens 敏感文件 token 集（对齐 _SENSITIVE_FILE_TOKENS）
var sensitiveFileTokens = map[string]bool{
	"credential": true, "credentials": true, "key": true, "keys": true,
	"password": true, "private": true, "secret": true, "secrets": true,
	"token": true, "tokens": true,
}

// keyMaterialSuffixes 密钥材料后缀（对齐 _KEY_MATERIAL_SUFFIXES）
var keyMaterialSuffixes = map[string]bool{
	".der": true, ".jks": true, ".key": true, ".keystore": true, ".p12": true,
	".pem": true, ".pfx": true, ".pkcs12": true, ".ppk": true, ".pub": true,
}

// sensitiveExactFilenames 精确敏感文件名（对齐 _SENSITIVE_EXACT_FILENAMES）
var sensitiveExactFilenames = map[string]bool{
	".netrc": true, ".npmrc": true, ".pypirc": true, "authorized_keys": true,
	"id_dsa": true, "id_ecdsa": true, "id_ed25519": true, "id_rsa": true,
}

// sensitiveDirTokens 目录敏感 token 集（对齐 _exclude_directory 内联集合）
var sensitiveDirTokens = map[string]bool{
	"credential": true, "credentials": true, "key": true, "keys": true,
	"password": true, "passwords": true, "private": true, "secret": true,
	"secrets": true, "token": true, "tokens": true,
}

// ──────────────────────────── 导出函数 ────────────────────────────
// NewSkillFolderScanner 构造（对齐 scanner.py:124 __init__：默认上限）
func NewSkillFolderScanner(root string, parser *SkillManifestParser, maxDepth *int, capabilityType, source string) (*SkillFolderScanner, error) {
	if parser == nil {
		p, err := DefaultSkillManifestParser()
		if err != nil {
			return nil, err
		}
		parser = p
	}
	capabilityTypeStr := capabilityType
	if capabilityTypeStr == "" {
		capabilityTypeStr = "skill"
	}
	sourceStr := source
	if sourceStr == "" {
		sourceStr = "skill-folder"
	}
	return &SkillFolderScanner{
		Root:                root,
		Parser:              parser,
		MaxDepth:            maxDepth,
		MaxAssetFiles:       defaultMaxAssetFiles,
		MaxAssetFileBytes:   defaultMaxAssetFileBytes,
		MaxTotalAssetBytes:  defaultMaxTotalAssetBytes,
		MaxScanDirectories:  defaultMaxScanDirectories,
		MaxDirectoryEntries: defaultMaxDirectoryEntries,
		MaxEntrypoints:      defaultMaxEntrypoints,
		MaxScanAssetFiles:   defaultMaxScanAssetFiles,
		MaxScanAssetBytes:   defaultMaxScanAssetBytes,
		CapabilityType:      capabilityTypeStr,
		Source:              sourceStr,
	}, nil
}

// Scan 安全扫描；单个坏技能不中断余下清单（对齐 scanner.py:147 scan）
func (s *SkillFolderScanner) Scan() (*ScanResult, error) {
	// 步骤 1：根校验 + 上限校验
	root, rootErr := validatedRoot(s.Root)
	if rootErr != nil {
		return nil, rootErr
	}
	if s.MaxDepth != nil && *s.MaxDepth < 0 {
		return nil, configError("max_depth must be a non-negative integer or None")
	}
	for _, limit := range []int{s.MaxAssetFiles, s.MaxScanDirectories, s.MaxDirectoryEntries, s.MaxEntrypoints, s.MaxScanAssetFiles} {
		if limit < 1 {
			return nil, configError("scanner discovery and asset limits must be positive integers")
		}
	}
	for _, limit := range []int64{s.MaxAssetFileBytes, s.MaxTotalAssetBytes, s.MaxScanAssetBytes} {
		if limit < 1 {
			return nil, configError("scanner discovery and asset limits must be positive integers")
		}
	}
	// 步骤 2：入口发现
	budget := &scanBudget{}
	entrypoints, discoveryDiagnostics, discErr := s.discoverEntrypoints(root, budget)
	if discErr != nil {
		return nil, discErr
	}
	diagnostics := append([]ScanDiagnostic{}, discoveryDiagnostics...)
	candidates := []scanCandidate{}
	// 步骤 3：逐入口解析 + 资产哈希
	for _, entrypoint := range entrypoints {
		relativeEntrypoint := relativeDisplay(entrypoint, root)
		hint := filepath.Base(filepath.Dir(entrypoint))
		if filepath.Dir(entrypoint) == root {
			hint = ""
		}
		parsed := s.Parser.Parse(entrypoint, root, hint, s.CapabilityType, s.Source, relativeEntrypoint)
		diagnostics = append(diagnostics, parsed.Diagnostics...)
		if parsed.Descriptor == nil {
			continue
		}
		hashResult, hashErr := s.hashSafeAssets(filepath.Dir(entrypoint), root, parsed.EntrypointContentHash, budget)
		if hashErr != nil {
			return nil, hashErr
		}
		// 资产诊断带清单身份（对齐 _with_manifest_identity）
		for i := range hashResult.diagnostics {
			hashResult.diagnostics[i] = withManifestIdentity(hashResult.diagnostics[i],
				parsed.Descriptor.CapabilityID, relativeEntrypoint)
		}
		diagnostics = append(diagnostics, hashResult.diagnostics...)
		if !hashResult.ok() {
			continue
		}
		metadata := map[string]any{"entrypoint": relativeEntrypoint}
		for k, v := range parsed.Descriptor.Metadata {
			metadata[k] = v
		}
		metadata["version"] = parsed.Descriptor.Metadata["version"]
		assetPaths := make([]any, 0, len(hashResult.assetPaths))
		for _, p := range hashResult.assetPaths {
			assetPaths = append(assetPaths, p)
		}
		metadata["asset_paths"] = assetPaths
		metadata["content_hash_algorithm"] = "sha256-safe-assets-v1"
		descriptor := parsed.Descriptor
		descriptor.ContentHash = hashResult.contentHash
		descriptor.Metadata = metadata
		candidates = append(candidates, scanCandidate{descriptor: descriptor, parsed: parsed})
	}
	// 步骤 4：重复 ID 拒绝 + 排序
	accepted := rejectDuplicateIDs(candidates, &diagnostics)
	sort.Slice(accepted, func(i, j int) bool {
		a, b := accepted[i], accepted[j]
		aKey := strings.ToLower(a.CapabilityID) + "\x00" + strings.ToLower(a.CapabilityType) +
			"\x00" + strings.ToLower(valueString(a.Metadata["entrypoint"]))
		bKey := strings.ToLower(b.CapabilityID) + "\x00" + strings.ToLower(b.CapabilityType) +
			"\x00" + strings.ToLower(valueString(b.Metadata["entrypoint"]))
		return aKey < bKey
	})
	sortDiagnostics(diagnostics)
	return &ScanResult{
		Capabilities:     accepted,
		Diagnostics:      diagnostics,
		Source:           s.Source,
		IONameVocabulary: BuildIONameVocabulary(accepted),
	}, nil
}

// Snapshot 清单 + 入口键哈希表（对齐 scanner.py:233 snapshot）
func (s *SkillFolderScanner) Snapshot() ([]*models.CapabilityDescriptor, map[string]string, error) {
	result, err := s.Scan()
	if err != nil {
		return nil, nil, err
	}
	hashes := map[string]string{}
	for _, item := range result.Capabilities {
		key := valueString(item.Metadata["entrypoint"])
		if key == "" {
			key = item.CapabilityID
		}
		hashes[key] = item.ContentHash
	}
	return result.Capabilities, hashes, nil
}

// BuildSourceSnapshot 无缓存目录态的确定性快照（对齐 scanner.py:266）
func BuildSourceSnapshot(result *ScanResult) *models.SourceSnapshot {
	type identity struct {
		id   string
		typ  string
		hash string
	}
	identities := make([]identity, 0, len(result.Capabilities))
	for _, item := range result.Capabilities {
		identities = append(identities, identity{item.CapabilityID, item.CapabilityType, item.ContentHash})
	}
	sort.Slice(identities, func(i, j int) bool {
		a, b := identities[i], identities[j]
		if a.id != b.id {
			return a.id < b.id
		}
		if a.typ != b.typ {
			return a.typ < b.typ
		}
		return a.hash < b.hash
	})
	capList := make([][]string, 0, len(identities))
	for _, identity := range identities {
		capList = append(capList, []string{identity.id, identity.typ, identity.hash})
	}
	canonical := map[string]any{
		"protocol":     sourceSnapshotProtocol,
		"source":       result.Source,
		"capabilities": capList,
	}
	encoded, _ := json.Marshal(canonical)
	sum := sha256.Sum256(encoded)
	contentHash := hex.EncodeToString(sum[:])
	count := len(result.Capabilities)
	snapshot, err := models.NewSourceSnapshot(contentHash, result.Source, contentHash, nil, &count, map[string]any{
		"algorithm":       "sha256",
		"protocol":        sourceSnapshotProtocol,
		"identity_fields": []any{"capability_id", "capability_type", "content_hash"},
	})
	if err != nil {
		panic(err)
	}
	return snapshot
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// hashSafeAssets 安全资产哈希（对齐 _hash_safe_assets：协议前缀 + 长度前缀路径 + 内容分块 + 一致性校验）
func (s *SkillFolderScanner) hashSafeAssets(skillRoot, scanRoot, expectedEntrypointHash string,
	budget *scanBudget) (*contentHashResult, error) {
	assetPaths, collectDiags, err := s.collectSafeAssetPaths(skillRoot, scanRoot, budget)
	if err != nil {
		return nil, err
	}
	diagnostics := append([]ScanDiagnostic{}, collectDiags...)
	if len(diagnostics) > 0 {
		fatal := false
		for _, item := range diagnostics {
			if item.Severity == "error" {
				fatal = true
			}
		}
		if fatal {
			return &contentHashResult{diagnostics: diagnostics}, nil
		}
	}
	digest := sha256.New()
	digest.Write([]byte(hashProtocol))
	totalBytes := int64(0)
	entrypointVerified := expectedEntrypointHash == ""
	for _, pair := range assetPaths {
		relativePath, absolutePath := pair.path, pair.absolute
		encodedPath := []byte(relativePath)
		var lenBuf [8]byte
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(encodedPath)))
		digest.Write(lenBuf[:])
		digest.Write(encodedPath)
		file, openErr := OpenRegularFileNoFollowFile(absolutePath, scanRoot)
		if openErr != nil {
			diagnostics = append(diagnostics, ScanDiagnostic{
				Code:    "asset_read_failed",
				Message: "safe asset could not be opened without following symlinks",
				Path:    relativePath,
			})
			return &contentHashResult{diagnostics: diagnostics}, nil
		}
		if file == nil {
			diagnostics = append(diagnostics, ScanDiagnostic{
				Code:    "asset_changed_during_scan",
				Message: "asset stopped being a regular file during hashing",
				Path:    relativePath,
			})
			return &contentHashResult{diagnostics: diagnostics}, nil
		}
		hashOutcome := func() string {
			defer func() { _ = file.Close() }()
			fstat, err := file.Stat()
			if err != nil {
				return "read_failed"
			}
			if fstat.Size() > s.MaxAssetFileBytes || totalBytes+fstat.Size() > s.MaxTotalAssetBytes {
				diagnostics = append(diagnostics, ScanDiagnostic{
					Code:    "asset_size_limit_exceeded",
					Message: "safe assets exceed the configured fingerprint hash byte limit",
					Path:    relativePath,
				})
				return "abort"
			}
			if budget.assetBytes+fstat.Size() > s.MaxScanAssetBytes {
				return "inventory_limit"
			}
			totalBytes += fstat.Size()
			budget.assetBytes += fstat.Size()
			var sizeBuf [16]byte
			binary.BigEndian.PutUint64(sizeBuf[8:], uint64(fstat.Size()))
			digest.Write(sizeBuf[:])
			bytesRead := int64(0)
			var entrypointDigest hash64
			isEntrypoint := relativePath == "SKILL.md"
			if isEntrypoint {
				entrypointDigest.h = sha256.New()
			}
			buf := make([]byte, readChunkSize)
			for {
				n, rerr := file.Read(buf)
				if n > 0 {
					_, _ = digest.Write(buf[:n])
					if isEntrypoint {
						_, _ = entrypointDigest.h.Write(buf[:n])
					}
					bytesRead += int64(n)
				}
				if rerr != nil {
					break
				}
			}
			finalStat, serr := file.Stat()
			if serr != nil {
				return "read_failed"
			}
			if bytesRead != fstat.Size() || finalStat.Size() != fstat.Size() ||
				finalStat.ModTime().UnixNano() != fstat.ModTime().UnixNano() {
				diagnostics = append(diagnostics, ScanDiagnostic{
					Code:    "asset_changed_during_scan",
					Message: "asset changed while its content hash was being computed",
					Path:    relativePath,
				})
				return "abort"
			}
			if isEntrypoint {
				if entrypointDigest.hex() != expectedEntrypointHash {
					diagnostics = append(diagnostics, ScanDiagnostic{
						Code:    "manifest_changed_during_scan",
						Message: "SKILL.md changed between parsing and content hashing",
						Path:    relativePath,
					})
					return "abort"
				}
				entrypointVerified = true
			}
			return ""
		}()
		if hashOutcome == "inventory_limit" {
			return nil, inventoryError("safe assets exceed the configured whole-scan byte limit")
		}
		if hashOutcome == "abort" {
			return &contentHashResult{diagnostics: diagnostics}, nil
		}
		if hashOutcome == "read_failed" {
			diagnostics = append(diagnostics, ScanDiagnostic{
				Code:    "asset_read_failed",
				Message: "safe asset could not be read while computing content hash",
				Path:    relativePath,
			})
			return &contentHashResult{diagnostics: diagnostics}, nil
		}
	}
	if !entrypointVerified {
		diagnostics = append(diagnostics, ScanDiagnostic{
			Code:    "manifest_changed_during_scan",
			Message: "SKILL.md disappeared between parsing and content hashing",
			Path:    "SKILL.md",
		})
		return &contentHashResult{diagnostics: diagnostics}, nil
	}
	paths := make([]string, 0, len(assetPaths))
	for _, pair := range assetPaths {
		paths = append(paths, pair.path)
	}
	return &contentHashResult{contentHash: fmt.Sprintf("%x", digest.Sum(nil)), assetPaths: paths, diagnostics: diagnostics}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// validatedRoot 根校验（对齐 _validated_root）
func validatedRoot(root string) (string, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", inventoryError("scan root does not exist or cannot be inspected")
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		return "", inventoryError("scan root does not exist or cannot be inspected")
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", inventoryError("symlinked scan roots are not allowed")
	}
	if !info.IsDir() {
		return "", inventoryError("scan root must be a directory")
	}
	return absolute, nil
}

// readDirectoryEntries 有界目录读取（对齐 _read_directory_entries）
func readDirectoryEntries(directory string, maxDirectories, maxEntries int, budget *scanBudget) ([]safeDirectoryEntry, error) {
	if budget.directories >= maxDirectories {
		return nil, inventoryError("Skill scan exceeds the configured directory limit")
	}
	budget.directories++
	entries := []safeDirectoryEntry{}
	dirEntries, err := os.ReadDir(directory)
	if err != nil {
		return nil, err
	}
	for _, dirEntry := range dirEntries {
		if len(entries) >= maxEntries {
			return nil, inventoryError("a scanned directory exceeds the configured entry limit")
		}
		entry := safeDirectoryEntry{name: dirEntry.Name()}
		info, statErr := dirEntry.Info()
		if statErr != nil {
			entry.valid = false
		} else {
			entry.mode = info.Mode()
			entry.isLink = info.Mode()&os.ModeSymlink != 0
			entry.valid = true
		}
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := strings.ToLower(entries[i].name), strings.ToLower(entries[j].name)
		if a != b {
			return a < b
		}
		return entries[i].name < entries[j].name
	})
	return entries, nil
}

// rejectDuplicateIDs 重复 ID 拒绝（对齐 _reject_duplicate_ids）
func rejectDuplicateIDs(candidates []scanCandidate, diagnostics *[]ScanDiagnostic) []*models.CapabilityDescriptor {
	grouped := map[string][]scanCandidate{}
	for _, candidate := range candidates {
		key := strings.ToLower(nfkcText(candidate.descriptor.CapabilityID))
		grouped[key] = append(grouped[key], candidate)
	}
	accepted := []*models.CapabilityDescriptor{}
	keys := make([]string, 0, len(grouped))
	for key := range grouped {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		group := grouped[key]
		if len(group) == 1 {
			accepted = append(accepted, group[0].descriptor)
			continue
		}
		paths := []string{}
		for _, item := range group {
			paths = append(paths, valueString(item.descriptor.Metadata["entrypoint"]))
		}
		sort.Strings(paths)
		for _, item := range group {
			capID := item.descriptor.CapabilityID
			*diagnostics = append(*diagnostics, ScanDiagnostic{
				Code:         "duplicate_capability_id",
				Message:      "duplicate capability ID was rejected",
				Path:         valueString(item.descriptor.Metadata["entrypoint"]),
				CapabilityID: &capID,
				Details:      map[string]any{"conflicting_entrypoints": paths},
			})
		}
	}
	return accepted
}

// withManifestIdentity 诊断带清单身份（对齐 _with_manifest_identity）
func withManifestIdentity(diagnostic ScanDiagnostic, capabilityID, entrypoint string) ScanDiagnostic {
	assetPath := diagnostic.Path
	folder := filepath.ToSlash(filepath.Dir(entrypoint))
	combined := assetPath
	if folder != "." && assetPath != "" {
		combined = folder + "/" + assetPath
	}
	path := entrypoint
	if assetPath != "" {
		path = combined
	}
	return ScanDiagnostic{
		Code: diagnostic.Code, Message: diagnostic.Message, Severity: diagnostic.Severity,
		Path: path, CapabilityID: &capabilityID, Details: diagnostic.Details,
	}
}

// sortDiagnostics 诊断排序（对齐 _diagnostic_sort_key）
func sortDiagnostics(diagnostics []ScanDiagnostic) {
	sort.Slice(diagnostics, func(i, j int) bool {
		a, b := diagnostics[i], diagnostics[j]
		aID, bID := "", ""
		if a.CapabilityID != nil {
			aID = *a.CapabilityID
		}
		if b.CapabilityID != nil {
			bID = *b.CapabilityID
		}
		aKey := strings.ToLower(a.Path) + "\x00" + a.Code + "\x00" + aID
		bKey := strings.ToLower(b.Path) + "\x00" + b.Code + "\x00" + bID
		return aKey < bKey
	})
}

// excludeDirectory 目录排除判定（对齐 _exclude_directory）
func excludeDirectory(name string) bool {
	lowered := strings.ToLower(name)
	if lowered == ".env" || strings.HasPrefix(lowered, ".env.") || lowered == ".envrc" {
		return true
	}
	if excludedDirectoryNames[lowered] || strings.HasSuffix(lowered, ".cache") {
		return true
	}
	normalized := models.NormalizeSensitiveName(name)
	tokens := map[string]bool{}
	for _, part := range strings.Split(normalized, "_") {
		tokens[part] = true
	}
	if models.IsSensitiveName(name) {
		return true
	}
	for token := range tokens {
		if sensitiveDirTokens[token] {
			return true
		}
	}
	return false
}

// excludeFile 文件排除判定（对齐 _exclude_file）
func excludeFile(name string) bool {
	lowered := strings.ToLower(name)
	if lowered == ".env" || strings.HasPrefix(lowered, ".env.") || lowered == ".envrc" {
		return true
	}
	if lowered == ".git" || lowered == "__pycache__" || lowered == "cache" {
		return true
	}
	if sensitiveExactFilenames[lowered] {
		return true
	}
	if keyMaterialSuffixes[filepath.Ext(lowered)] {
		return true
	}
	if strings.HasSuffix(lowered, ".pyc") || strings.HasSuffix(lowered, ".pyo") {
		return true
	}
	stem := filepath.Base(name)
	if ext := filepath.Ext(name); ext != "" {
		stem = strings.TrimSuffix(stem, ext)
	}
	normalizedStem := models.NormalizeSensitiveName(stem)
	tokens := map[string]bool{}
	for _, part := range strings.Split(normalizedStem, "_") {
		tokens[part] = true
	}
	if models.IsSensitiveName(stem) {
		return true
	}
	for token := range tokens {
		if sensitiveFileTokens[token] {
			return true
		}
	}
	return false
}

// relativeDisplay 相对展示路径（对齐 _relative_display）
func relativeDisplay(path, root string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return filepath.Base(path)
	}
	if rel == "." {
		return "."
	}
	return filepath.ToSlash(rel)
}

// inventoryError 清单非法错误（对齐 _raise_inventory_error）
func inventoryError(reason string) error {
	return exception.BuildError(exception.StatusComponentSymphonyInventoryInvalid,
		exception.WithParam("reason", reason))
}

// configError 配置错误（对齐 _raise_config_error）
func configError(reason string) error {
	return exception.BuildError(exception.StatusComponentSymphonyConfigError,
		exception.WithParam("reason", reason))
}
