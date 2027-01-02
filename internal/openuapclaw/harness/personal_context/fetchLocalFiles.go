// fetchLocalFiles.go —— 本地目录 PersonalContext 抓取 provider。
// 对应 Python 代码：openjiuwen/harness/personal_context/fetch/local_files.py（一比一移植）。
package personal_context

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	pdf "github.com/ledongthuc/pdf"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
)

// ──────────────────────────── 常量 ────────────────────────────

// localFilesSupportedExtensions 支持的扩展名集合。Python: local_files.py:33 _SUPPORTED_EXTENSIONS
var localFilesSupportedExtensions = map[string]bool{".md": true, ".txt": true, ".json": true, ".pdf": true}

// localFilesSkippedDirectories 跳过目录集合。Python: local_files.py:34 _SKIPPED_DIRECTORIES
var localFilesSkippedDirectories = map[string]bool{
	".git": true, ".venv": true, "node_modules": true, "__pycache__": true, ".personal_context": true,
}

// localFilesBatchSize 单批候选数。Python: local_files.py:35 _BATCH_SIZE
const localFilesBatchSize = 20

// localFilesDefaultMaxItems 单 run 缺省上限。Python: local_files.py:36 _DEFAULT_MAX_ITEMS
const localFilesDefaultMaxItems = 100

// localFilesTextMaxSize 文本文件大小上限。Python: local_files.py:37 _TEXT_MAX_SIZE
const localFilesTextMaxSize = 1 * 1024 * 1024

// localFilesPDFMaxSize PDF 大小上限。Python: local_files.py:38 _PDF_MAX_SIZE
const localFilesPDFMaxSize = 20 * 1024 * 1024

// localFilesRawSnapshotMaxSize 原始快照保留上限。Python: local_files.py:39 _RAW_SNAPSHOT_MAX_SIZE
const localFilesRawSnapshotMaxSize = 2 * 1024 * 1024

// localFilesMaxContentChars 正文最大字符数。Python: local_files.py:40 _MAX_CONTENT_CHARS
const localFilesMaxContentChars = 2_000_000

// localFilesReadChunkSize 分块读取块大小。Python: local_files.py:41 _READ_CHUNK_SIZE
const localFilesReadChunkSize = 64 * 1024

// ──────────────────────────── 结构体 ────────────────────────────

// LocalFilesFetchService 本地目录抓取服务：扫描一个配置目录并产出文件变更。
// Python: local_files.py:43 LocalFilesFetchService
type LocalFilesFetchService struct {
	// config 服务配置
	config *PersonalContextFetchServiceConfig
	// home PersonalContext 根目录
	home string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewLocalFilesFetchService 缝1 工厂构造（config, home=... 等价形态）。
func NewLocalFilesFetchService(config *PersonalContextFetchServiceConfig, home string) (ContextFetchService, error) {
	return &LocalFilesFetchService{config: config, home: home}, nil
}

// PrepareRun 返回一次 run 的完整内存候选列表。
// Python: local_files.py:45-96 prepare_run（六步一比一）
func (s *LocalFilesFetchService) PrepareRun(ctx context.Context, runID string, runStartedAt time.Time,
	cursor map[string]any, includeFailed bool) ([]map[string]any, error) {
	_ = runID // Python: del run_id
	// 步骤①：游标校验（Python :50 _validate_selection_cursor；ValueError → fetch 执行错误包装）
	if err := localFilesValidateSelectionCursor(cursor); err != nil {
		return nil, localFilesFetchError("local files preparation failed", err)
	}
	// 步骤②：解析根目录（Python :52）
	root, err := localFilesRootDir(s.config)
	if err != nil {
		return nil, localFilesFetchError("local files preparation failed", err)
	}
	// 步骤③：有界重试扫描（Python :53-56 retry_provider_read(directory_scan)）
	metadata, err := RetryProviderRead(func() ([]map[string]any, error) {
		return localFilesScanFiles(root)
	}, RetryReadOptions{Provider: "local_files", OperationName: "directory_scan", Classify: ClassifyFileError})
	if err != nil {
		return nil, localFilesFetchError("local files preparation failed", err)
	}
	// 步骤④：构造候选（Python :57-79）
	candidates := make([]map[string]any, 0, len(metadata))
	for _, item := range metadata {
		mtimeNS, err := localFilesInteger(item["mtime_ns"], "mtime_ns")
		if err != nil {
			return nil, localFilesFetchError("local files preparation failed", err)
		}
		size, err := localFilesInteger(item["size"], "size")
		if err != nil {
			return nil, localFilesFetchError("local files preparation failed", err)
		}
		absPath, err := filepath.Abs(fmt.Sprintf("%v", item["path"]))
		if err != nil {
			return nil, localFilesFetchError("local files preparation failed", err)
		}
		candidateTime := time.Unix(0, mtimeNS).UTC().Format("2006-01-02T15:04:05.000000Z07:00")
		candidate := map[string]any{
			"relative_path":  item["relative_path"],
			"path":           absPath,
			"mtime_ns":       mtimeNS,
			"size":           size,
			"extension":      item["extension"],
			"stable_id":      localFilesNormcase(absPath),
			"revision_id":    localFilesCandidateRevisionID(mtimeNS, size),
			"candidate_time": candidateTime,
			"resource_lane":  "file",
			"locator":        absPath,
			"root_dir":       root,
		}
		inRange, err := CandidateInTimeRange(candidateTime, s.config.TimeRange, runStartedAt)
		if err != nil {
			return nil, localFilesFetchError("local files preparation failed", err)
		}
		if inRange {
			candidates = append(candidates, candidate)
		}
	}
	// 步骤⑤：上限（Python :80 limit = max_items_per_run or _DEFAULT_MAX_ITEMS）
	limit := localFilesDefaultMaxItems
	if s.config.MaxItemsPerRun != nil && *s.config.MaxItemsPerRun > 0 {
		limit = *s.config.MaxItemsPerRun
	}
	// 步骤⑥：latest-first 选择（Python :81 select_latest_candidates）
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return SelectLatestCandidates(candidates, cursor, limit, includeFailed)
}

// Fetch 按候选顺序产出完整批次。
// Python: local_files.py:95-109 fetch（AsyncIterator → 回调产出，偏差 D-24.3a-3）
func (s *LocalFilesFetchService) Fetch(ctx context.Context, runID string, cursor map[string]any,
	candidates []map[string]any, yield func(*FetchBatch) error) error {
	_ = runID // Python: del run_id
	nextCursor := map[string]any{}
	for key, value := range cursor {
		nextCursor[key] = value
	}
	// Python: root = await asyncio.to_thread(_root_dir, self._config)
	root, err := localFilesRootDir(s.config)
	if err != nil {
		return localFilesFetchError("local files fetch failed", err)
	}
	// Python: if not candidates: yield FetchBatch(batch_id="batch-0", items=(), next_cursor=next_cursor); return
	if len(candidates) == 0 {
		batch, batchErr := localFilesEmptyBatch(nextCursor)
		if batchErr != nil {
			return localFilesFetchError("local files fetch failed", batchErr)
		}
		return yield(batch)
	}
	// Python: for start in range(0, len(candidates), _BATCH_SIZE)；batch_index 局部计数器
	batchIndex := 0
	for start := 0; start < len(candidates); start += localFilesBatchSize {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := start + localFilesBatchSize
		if end > len(candidates) {
			end = len(candidates)
		}
		chunk := candidates[start:end]
		batch, batchErr := localFilesMaterializeBatch(chunk, root, nextCursor, batchIndex)
		if batchErr != nil {
			return localFilesFetchError("local files fetch failed", batchErr)
		}
		if err := yield(batch); err != nil {
			return err
		}
		batchIndex++
	}
	return nil
}

// CommitRun 整个 run 成功后提交 provider 临时状态（local_files 无临时状态）。
// Python: local_files.py 无覆写 → base.py:50 空实现
func (s *LocalFilesFetchService) CommitRun(ctx context.Context, runID string) error {
	return nil
}

// AbortRun run 中止后丢弃 provider 临时状态（local_files 无临时状态）。
// Python: local_files.py 无覆写 → base.py:55 空实现
func (s *LocalFilesFetchService) AbortRun(ctx context.Context, runID string) error {
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// localFilesFileError 文件执行错误。Python: local_files.py:99-101 _file_error
func localFilesFileError(message string, cause error) error {
	opts := []exception.ErrorOption{exception.WithMsg(message)}
	if cause != nil {
		opts = append(opts, exception.WithCause(cause))
	}
	return BuildError(StatusCodeContextProactiveFileExecutionError, opts...)
}

// localFilesFetchError 抓取执行错误。Python: local_files.py:103-105 _fetch_error
func localFilesFetchError(message string, cause error) error {
	opts := []exception.ErrorOption{exception.WithMsg(message)}
	if cause != nil {
		opts = append(opts, exception.WithCause(cause))
	}
	return BuildError(StatusCodeContextProactiveFetchExecutionError, opts...)
}

// localFilesRootDir 解析并校验配置的根目录。Python: local_files.py:112-119 _root_dir
func localFilesRootDir(config *PersonalContextFetchServiceConfig) (string, error) {
	value, _ := config.Source["root_dir"].(string)
	if strings.TrimSpace(value) == "" {
		return "", localFilesFileError("local files root directory is invalid", nil)
	}
	expanded := localFilesExpandUser(value)
	root, err := filepath.Abs(expanded)
	if err != nil {
		return "", localFilesFileError("local files root directory is invalid", err)
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return "", localFilesFileError("local files root directory is unavailable", nil)
	}
	return root, nil
}

// localFilesExpandUser 展开 ~ 前缀（Path.expanduser 等价；Windows 仅支持整路径前缀）。
func localFilesExpandUser(value string) string {
	if value == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
	}
	if strings.HasPrefix(value, "~/") || strings.HasPrefix(value, "~\\") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, value[2:])
		}
	}
	return value
}

// localFilesNormcase 路径规范小写（os.path.normcase：Windows 小写化，POSIX 原样）。
func localFilesNormcase(value string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(value)
	}
	return value
}

// localFilesValidateSelectionCursor 校验游标仅含 _selection 字段。
// Python: local_files.py:122-127 _validate_selection_cursor
func localFilesValidateSelectionCursor(cursor map[string]any) error {
	if cursor == nil {
		return nil
	}
	for key := range cursor {
		if key != selectionKey {
			return fmt.Errorf("local files cursor contains unsupported fields")
		}
	}
	return nil
}

// localFilesInteger 校验整数（bool 视为非法）。Python: local_files.py:130-134 _integer
func localFilesInteger(value any, name string) (int64, error) {
	switch typed := value.(type) {
	case int:
		return int64(typed), nil
	case int64:
		return typed, nil
	case float64:
		if typed != float64(int64(typed)) {
			return 0, fmt.Errorf("cursor %s is invalid", name)
		}
		return int64(typed), nil
	default:
		return 0, fmt.Errorf("cursor %s is invalid", name)
	}
}

// localFilesInside 判断路径是否位于 root 内。Python: local_files.py:158-164 _inside
func localFilesInside(path, root string) bool {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

// localFilesScanError 目录遍历错误转文件错误。Python: local_files.py:166-168 _scan_error
func localFilesScanError(err error) error {
	return localFilesFileError("local files directory scan failed", err)
}

// localFilesCandidateRevisionID 候选指纹（mtime:size 摘要）。Python: local_files.py:78
func localFilesCandidateRevisionID(mtimeNS, size int64) string {
	digest := sha256.Sum256([]byte(fmt.Sprintf("%d:%d", mtimeNS, size)))
	return hex.EncodeToString(digest[:])
}

// localFilesScanFiles 返回有界元数据（正文延后物化）。
// Python: local_files.py:169-273 _scan_files（os.walk topdown → 有序递归遍历）
func localFilesScanFiles(root string) ([]map[string]any, error) {
	candidates := []map[string]any{}
	var walk func(current string) error
	walk = func(current string) error {
		entries, readErr := os.ReadDir(current)
		if readErr != nil {
			return localFilesScanError(readErr)
		}
		// 目录与文件均按 (casefold, name) 排序（Python sorted(key=lambda v: (v.casefold(), v))）
		sort.Slice(entries, func(i, j int) bool {
			ni, nj := entries[i].Name(), entries[j].Name()
			li, lj := strings.ToLower(ni), strings.ToLower(nj)
			if li != lj {
				return li < lj
			}
			return ni < nj
		})
		for _, entry := range entries {
			path := filepath.Join(current, entry.Name())
			if entry.IsDir() {
				// 跳过目录与目录 symlink（followlinks=False）
				if localFilesSkippedDirectories[strings.ToLower(entry.Name())] || entry.Type()&os.ModeSymlink != 0 {
					continue
				}
				resolved, resolveErr := filepath.EvalSymlinks(path)
				if resolveErr != nil {
					return localFilesFileError("local files directory metadata read failed", resolveErr)
				}
				info, statErr := os.Stat(resolved)
				if statErr != nil {
					return localFilesFileError("local files directory metadata read failed", statErr)
				}
				if !info.IsDir() {
					continue
				}
				if !localFilesInside(resolved, root) {
					continue
				}
				if err := walk(path); err != nil {
					return err
				}
				continue
			}
			// 文件：symlink / 扩展名过滤
			if entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			extension := strings.ToLower(filepath.Ext(entry.Name()))
			if !localFilesSupportedExtensions[extension] {
				continue
			}
			resolved, resolveErr := filepath.EvalSymlinks(path)
			if resolveErr != nil {
				continue
			}
			if !localFilesInside(resolved, root) {
				continue
			}
			info, statErr := os.Stat(resolved)
			if statErr != nil {
				return localFilesFileError("local files metadata read failed", statErr)
			}
			if !info.Mode().IsRegular() {
				continue
			}
			relative, relErr := filepath.Rel(root, resolved)
			if relErr != nil {
				continue
			}
			candidates = append(candidates, map[string]any{
				"relative_path": filepath.ToSlash(relative),
				"path":          resolved,
				"mtime_ns":      info.ModTime().UnixNano(),
				"size":          info.Size(),
				"extension":     extension,
			})
		}
		return nil
	}
	if err := walk(root); err != nil {
		return nil, err
	}
	return candidates, nil
}

// ──────────────────────────── Fetch 半边助手 ────────────────────────────

// localFilesEmptyBatch 构造空候选批（batch-0）。
// Python: local_files.py:106-108 FetchBatch(batch_id="batch-0", items=(), next_cursor=next_cursor)
func localFilesEmptyBatch(nextCursor map[string]any) (*FetchBatch, error) {
	return NewFetchBatch(map[string]any{
		"batch_id":    "batch-0",
		"items":       []any{},
		"next_cursor": localFilesAnyCursor(nextCursor),
	})
}

// localFilesAnyCursor 把游标 map 归一为 JSON 值形态（NewFetchBatch 校验入口）。
func localFilesAnyCursor(cursor map[string]any) map[string]any {
	if cursor == nil {
		return nil
	}
	return deepCopyMap(cursor)
}

// localFilesMaxSize 单扩展名大小上限。Python: local_files.py:311-313 _max_size
func localFilesMaxSize(extension string) int64 {
	if strings.ToLower(extension) == ".pdf" {
		return localFilesPDFMaxSize
	}
	return localFilesTextMaxSize
}

// localFilesCandidateItemRef 校验候选形状并返回相对路径引用。
// Python: local_files.py:137-155 _candidate_item_ref
func localFilesCandidateItemRef(candidate map[string]any, root string) (string, error) {
	relativePath, _ := candidate["relative_path"].(string)
	if strings.TrimSpace(relativePath) == "" || len(relativePath) > 256 {
		return "", localFilesFetchError("local file candidate relative path is invalid", nil)
	}
	pathValue, hasPath := candidate["path"]
	_, hasExtension := candidate["extension"].(string)
	if !hasPath || !hasExtension {
		return "", localFilesFetchError("local file candidate shape is invalid", nil)
	}
	path, err := filepath.Abs(fmt.Sprintf("%v", pathValue))
	if err != nil {
		return "", localFilesFetchError("local file candidate path is invalid", err)
	}
	if !localFilesInside(path, root) {
		return "", localFilesFetchError("local file candidate path is invalid", nil)
	}
	relative, err := filepath.Rel(root, path)
	if err != nil || filepath.ToSlash(relative) != relativePath {
		return "", localFilesFetchError("local file candidate path is invalid", nil)
	}
	if _, err := localFilesInteger(candidate["mtime_ns"], "mtime_ns"); err != nil {
		return "", localFilesFetchError("local file candidate path is invalid", err)
	}
	if _, err := localFilesInteger(candidate["size"], "size"); err != nil {
		return "", localFilesFetchError("local file candidate path is invalid", err)
	}
	return relativePath, nil
}

// localFilesReadChecked 有界读取并在读前后校验元数据。
// Python: local_files.py:316-349 _read_checked
func localFilesReadChecked(path string, extension string) ([]byte, error) {
	before, statErr := os.Stat(path)
	if statErr != nil {
		return nil, localFilesFileError("local file read failed", statErr)
	}
	maximum := localFilesMaxSize(extension)
	if before.Size() > maximum {
		return nil, localFilesFileError("local file read failed",
			fmt.Errorf("file exceeds the provider size limit"))
	}
	handle, openErr := os.Open(path)
	if openErr != nil {
		return nil, localFilesFileError("local file read failed", openErr)
	}
	defer handle.Close() // nolint
	var chunks [][]byte
	var total int64
	for {
		remaining := maximum - total
		chunkSize := int64(localFilesReadChunkSize)
		if remaining+1 < chunkSize {
			chunkSize = remaining + 1
		}
		buf := make([]byte, chunkSize)
		read, readErr := handle.Read(buf)
		if read > 0 {
			chunks = append(chunks, buf[:read])
			total += int64(read)
			if total > maximum {
				return nil, localFilesFileError("local file read failed",
					fmt.Errorf("file exceeds the provider size limit"))
			}
		}
		if readErr != nil {
			if readErr.Error() == "EOF" || errors.Is(readErr, io.EOF) {
				break
			}
			return nil, localFilesFileError("local file read failed", readErr)
		}
	}
	after, statErr := os.Stat(path)
	if statErr != nil {
		return nil, localFilesFileError("local file read failed", statErr)
	}
	if after.ModTime().UnixNano() != before.ModTime().UnixNano() ||
		after.Size() != before.Size() || total != before.Size() {
		return nil, localFilesFileError("local file read failed",
			syscall.Errno(retryFileChangedErrnoValue()))
	}
	return bytes.Join(chunks, nil), nil
}

// retryFileChangedErrnoValue ESTALE 的数值形态（读前读后不一致 → file_changed 可重试）。
func retryFileChangedErrnoValue() int {
	return int(syscall.ESTALE)
}

// localFilesRevisionID 内容摘要。Python: local_files.py:406-408 _revision_id
func localFilesRevisionID(content []byte) string {
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:])
}

// localFilesLogicalID 逻辑标识。Python: local_files.py:410-412 _logical_id
func localFilesLogicalID(root, relativePath string) string {
	rootDigest := sha256.Sum256([]byte(root))
	return fmt.Sprintf("local_files:%s:%s", hex.EncodeToString(rootDigest[:]), relativePath)
}

// localFilesReadPDF 提取 PDF 文本层（pdfplumber → ledongthuc/pdf 等价）。
// Python: local_files.py:384-403 _read_pdf
func localFilesReadPDF(path string) (string, bool, error) {
	handle, openErr := os.Open(path)
	if openErr != nil {
		return "", false, localFilesFileError("local PDF extraction failed", openErr)
	}
	defer handle.Close() // nolint
	stat, statErr := handle.Stat()
	if statErr != nil {
		return "", false, localFilesFileError("local PDF extraction failed", statErr)
	}
	reader, readErr := pdf.NewReader(handle, stat.Size())
	if readErr != nil {
		return "", false, localFilesFileError("local PDF extraction failed", readErr)
	}
	var parts []string
	total := 0
	for page := 1; page <= reader.NumPage(); page++ {
		text, extractErr := reader.Page(page).GetPlainText(nil)
		if extractErr != nil {
			continue
		}
		parts = append(parts, text)
		total += len(text)
		if total >= localFilesMaxContentChars {
			return strings.Join(parts, ""), true, nil
		}
	}
	return strings.Join(parts, ""), false, nil
}

// localFilesMaterializeCandidate 物化一个候选（有界读取 + 截断 + 快照）。
// Python: local_files.py:352-381 _materialize_candidate
func localFilesMaterializeCandidate(candidate map[string]any) (map[string]any, error) {
	path := fmt.Sprintf("%v", candidate["path"])
	extension := fmt.Sprintf("%v", candidate["extension"])
	rawBytes, err := localFilesReadChecked(path, extension)
	if err != nil {
		return nil, err
	}
	contentRevisionID := localFilesRevisionID(rawBytes)
	var content string
	contentTruncated := false
	if extension == ".pdf" {
		content, contentTruncated, err = localFilesReadPDF(path)
		if err != nil {
			return nil, err
		}
	} else {
		content = string(rawBytes)
		if len(content) > localFilesMaxContentChars {
			content = content[:localFilesMaxContentChars]
			contentTruncated = true
		}
	}
	current, statErr := os.Stat(path)
	if statErr != nil {
		return nil, localFilesFileError("local file materialization failed", statErr)
	}
	mtimeNS, err := localFilesInteger(candidate["mtime_ns"], "mtime_ns")
	if err != nil {
		return nil, localFilesFileError("local file materialization failed", err)
	}
	size, err := localFilesInteger(candidate["size"], "size")
	if err != nil {
		return nil, localFilesFileError("local file materialization failed", err)
	}
	if current.ModTime().UnixNano() != mtimeNS || current.Size() != size {
		return nil, localFilesFileError("local file materialization failed",
			fmt.Errorf("file changed between fingerprint and materialization"))
	}
	materialized := deepCopyMap(candidate)
	materialized["content_revision_id"] = contentRevisionID
	materialized["content"] = content
	if len(rawBytes) <= localFilesRawSnapshotMaxSize {
		materialized["raw_snapshot"] = rawBytes
	} else {
		materialized["raw_snapshot"] = nil
	}
	materialized["content_truncated"] = contentTruncated
	return materialized, nil
}

// localFilesChangeItem 变更项构造。Python: local_files.py:413-420 _change_item
func localFilesChangeItem(root string, change map[string]any) (*RawChangeItem, error) {
	relativePath := fmt.Sprintf("%v", change["relative_path"])
	absolutePath := fmt.Sprintf("%v", change["path"])
	size, err := localFilesInteger(change["size"], "size")
	if err != nil {
		return nil, localFilesFileError("local file change is invalid", err)
	}
	mtimeNS, err := localFilesInteger(change["mtime_ns"], "mtime_ns")
	if err != nil {
		return nil, localFilesFileError("local file change is invalid", err)
	}
	content, _ := change["content"].(string)
	title := relativePath
	metadata := map[string]any{
		"path":                   relativePath,
		"root_dir":               root,
		"size":                   float64(size),
		"mtime_ns":               float64(mtimeNS),
		"raw_snapshot_available": change["raw_snapshot"] != nil,
		"content_truncated":      change["content_truncated"],
	}
	return NewRawChangeItem(map[string]any{
		"logical_id":   localFilesLogicalID(root, relativePath),
		"revision_id":  fmt.Sprintf("%v", change["content_revision_id"]),
		"operation":    "upsert",
		"title":        title,
		"content":      content,
		"original_ref": absolutePath,
		"metadata":     metadata,
		"raw_snapshot": change["raw_snapshot"],
	})
}

// localFilesMaterializeBatch 物化一段候选并产出批次。
// Python: local_files.py:102-129（fetch 内层循环一比一）
func localFilesMaterializeBatch(chunk []map[string]any, root string,
	nextCursor map[string]any, batchIndex int) (*FetchBatch, error) {
	items := []any{}
	successOffsets := []any{}
	skippedOffsets := []any{}
	failures := []any{}
	for offset, candidate := range chunk {
		itemRef, refErr := localFilesCandidateItemRef(candidate, root)
		if refErr != nil {
			return nil, refErr
		}
		materialized, materializeErr := RetryProviderRead(func() (map[string]any, error) {
			return localFilesMaterializeCandidate(candidate)
		}, RetryReadOptions{Provider: "local_files", OperationName: "file_read", Classify: ClassifyFileError})
		if materializeErr != nil {
			// Python: 仅 FILE_EXECUTION_ERROR 记失败，其余码上抛（local_files.py:113-121）
			var baseErr *exception.BaseError
			if errors.As(materializeErr, &baseErr) &&
				baseErr.Code() == StatusCodeContextProactiveFileExecutionError.Code() {
				failures = append(failures, map[string]any{
					"offset":   float64(offset),
					"item_ref": itemRef,
					"code":     StatusCodeContextProactiveFileExecutionError.Code(),
					"message":  "文件读取或解析失败",
				})
				continue
			}
			return nil, materializeErr
		}
		content, _ := materialized["content"].(string)
		if materialized["content"] == nil {
			return nil, localFilesFetchError("local file materialization returned invalid content", nil)
		}
		if strings.TrimSpace(content) == "" {
			skippedOffsets = append(skippedOffsets, float64(offset))
			continue
		}
		item, itemErr := localFilesChangeItem(root, materialized)
		if itemErr != nil {
			return nil, itemErr
		}
		items = append(items, localFilesItemToMap(item))
		successOffsets = append(successOffsets, float64(offset))
	}
	return NewFetchBatch(map[string]any{
		"batch_id":        fmt.Sprintf("batch-%d", batchIndex),
		"items":           items,
		"attempted_count": float64(len(chunk)),
		"success_offsets": successOffsets,
		"skipped_offsets": skippedOffsets,
		"failures":        failures,
		"next_cursor":     localFilesAnyCursor(nextCursor),
	})
}

// localFilesItemToMap RawChangeItem 回填为构造 map（批次再校验入口）。
// 可空指针字段展开为值（对齐 Python model_dump：str | None，而非指针）。
func localFilesItemToMap(item *RawChangeItem) map[string]any {
	var title any
	if item.Title != nil {
		title = *item.Title
	}
	var content any
	if item.Content != nil {
		content = *item.Content
	}
	return map[string]any{
		"logical_id":   item.LogicalID,
		"revision_id":  item.RevisionID,
		"operation":    item.Operation,
		"title":        title,
		"content":      content,
		"original_ref": item.OriginalRef,
		"metadata":     item.Metadata,
		"raw_snapshot": item.RawSnapshot,
	}
}
