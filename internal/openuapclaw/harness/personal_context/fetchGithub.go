// GitHub REST/archive 抓取 provider（基建半边：模块级助手函数）。
// 对应 Python 代码：openjiuwen/harness/personal_context/fetch/github.py（一比一移植，
// 本文件对应 github.py:63-978 类外函数段；服务类见 fetchGithubService.go）。
// provider 刻意把 GitHub 专属逻辑收敛在单一生产类中；类外小函数只负责
// 请求解码与安全的 ZIP 物化，不持有状态、不成为额外的 PersonalContext 类。
package personal_context

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
)

// ──────────────────────────── 常量 ────────────────────────────

// githubAPIRoot GitHub REST API 根地址。Python: github.py:25 _API_ROOT
// （var：集成测试经 httptest 上游重写注入；生产恒默认值）
var githubAPIRoot = "https://api.github.com"

// githubBatchSize 批大小。Python: github.py:26 _BATCH_SIZE
const githubBatchSize = 20

// githubDefaultMaxItems 单 run 默认上限。Python: github.py:27 _DEFAULT_MAX_ITEMS
const githubDefaultMaxItems = 25

// githubMaxArchiveBytes 压缩包大小上限（200MiB）。Python: github.py:28
const githubMaxArchiveBytes = 200 * 1024 * 1024

// githubMaxExtractedBytes 解压后总大小上限（1GiB）。Python: github.py:29
const githubMaxExtractedBytes = 1024 * 1024 * 1024

// githubMaxArchiveFiles 压缩包条目数上限。Python: github.py:30
const githubMaxArchiveFiles = 100_000

// githubRequestTimeoutSeconds 请求总超时（20 分钟）。Python: github.py:31
const githubRequestTimeoutSeconds = 20 * 60

// githubChunkSize 流式读取块大小（1MiB）。Python: github.py:32
const githubChunkSize = 1024 * 1024

// githubMaxContentChars 内容字符上限。Python: github.py:33
const githubMaxContentChars = 2_000_000

// githubMaxJSONResponseBytes JSON 响应体上限（16MiB）。Python: github.py:34
const githubMaxJSONResponseBytes = 16 * 1024 * 1024

// githubMaxMetadataRequests 元数据请求预算。Python: github.py:35
const githubMaxMetadataRequests = 100

// githubDateFloor/GitHubDateCeiling 时间窗边界。Python: github.py:37-38
var (
	githubDateFloor   = time.Date(1970, 1, 2, 0, 0, 0, 0, time.UTC)
	githubDateCeiling = time.Date(2099, 12, 30, 0, 0, 0, 0, time.UTC)
)

// ──────────────────────────── 全局变量 ────────────────────────────

// githubURLRedactPattern 错误详情中的 URL 掩码。Python: github.py:74 re.sub(r"https?://\S+")
var githubURLRedactPattern = regexp.MustCompile(`https?://\S+`)

// githubSHAPattern 合法 commit SHA 形态。Python: github.py:36 _SHA
var githubSHAPattern = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)

// githubMetadataRequest 元数据请求回调形态。
// Python: github.py:40 _MetadataRequest = Callable[..., Awaitable[object | None]]
type githubMetadataRequest func(url string, token string, params map[string]any, allowNotFound bool) (any, error)

// ──────────────────────────── 非导出函数 ────────────────────────────

// githubFetchError 抓取执行错误。Python: github.py:63-65 _fetch_error
func githubFetchError(message string, cause error) error {
	opts := []exception.ErrorOption{exception.WithMsg(message)}
	if cause != nil {
		opts = append(opts, exception.WithCause(cause))
	}
	return BuildError(StatusCodeContextProactiveFetchExecutionError, opts...)
}

// githubCoerceFetchError 已是 BaseError 的原样透传，否则包装。
// Python: github.py:67-69 _coerce_fetch_error
func githubCoerceFetchError(message string, cause error) error {
	if _, ok := cause.(*exception.BaseError); ok {
		return cause
	}
	return githubFetchError(message, cause)
}

// githubSafeDetail 错误详情脱敏：token 替换 + URL 掩码 + 512 字符截断。
// Python: github.py:71-75 _safe_detail
func githubSafeDetail(err error, token string) string {
	detail := strings.ReplaceAll(err.Error(), token, "<redacted>")
	detail = githubURLRedactPattern.ReplaceAllString(detail, "<redacted-url>")
	if detail == "" {
		return fmt.Sprintf("%T", err)
	}
	if len(detail) > 512 {
		return detail[:512]
	}
	return detail
}

// githubServiceRoot 服务物化根目录。Python: github.py:77-79 _service_root
func githubServiceRoot(home string, serviceID string) (string, error) {
	segment, err := ServiceStorageSegment(serviceID)
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "materialized-sources", "github", segment), nil
}

// githubCandidatePath 候选目录。Python: github.py:81-83 _candidate_path
func githubCandidatePath(home string, serviceID string) (string, error) {
	root, err := githubServiceRoot(home, serviceID)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "candidate"), nil
}

// githubMarkerPath marker 文件路径。Python: github.py:85-87 _marker_path
func githubMarkerPath(candidate string) string {
	return filepath.Join(candidate, ".personal-context-marker.json")
}

// githubResolve 等价 pathlib.Path.resolve（软链接解析 + 绝对化）。
func githubResolve(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		// 目标尚不存在时按父目录解析（Path.resolve(strict=False) 语义）
		parent := filepath.Dir(abs)
		if resolvedParent, err := filepath.EvalSymlinks(parent); err == nil {
			return filepath.Join(resolvedParent, filepath.Base(abs))
		}
		return abs
	}
	return resolved
}

// githubInside path 是否位于 root 内。Python: github.py:89-95 _inside
func githubInside(path string, root string) bool {
	resolved := githubResolve(path)
	rootResolved := githubResolve(root)
	rel, err := filepath.Rel(rootResolved, resolved)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "."
}

// githubReadMarker 读取候选 marker（损坏/越界 → 错误；缺失 → nil）。
// Python: github.py:97-110 _read_marker
func githubReadMarker(candidate string) (map[string]any, error) {
	marker := githubMarkerPath(candidate)
	info, err := os.Lstat(marker)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, githubFetchError("GitHub candidate marker is invalid", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, githubFetchError("GitHub candidate marker is invalid", nil)
	}
	if !info.Mode().IsRegular() {
		return nil, githubFetchError("GitHub candidate marker is invalid", nil)
	}
	raw, err := os.ReadFile(marker)
	if err != nil {
		return nil, githubFetchError("GitHub candidate marker is invalid", err)
	}
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, githubFetchError("GitHub candidate marker is invalid", err)
	}
	if _, ok := value["run_id"].(string); !ok {
		return nil, githubFetchError("GitHub candidate marker is invalid", nil)
	}
	return value, nil
}

// githubRemoveTree 递归删除目录（symlink/非目录拒绝）。Python: github.py:112-117 _remove_tree
func githubRemoveTree(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return githubFetchError("GitHub materialized path is not a directory", err)
		}
		return nil // 不存在视为已删除（Python path.exists() 分支不进入）
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return githubFetchError("GitHub materialized path is not a directory", nil)
	}
	if err := os.RemoveAll(path); err != nil {
		return githubFetchError("GitHub materialized path is not a directory", err)
	}
	return nil
}

// githubValidateLayout 递归删除前拒绝不安全的候选路径。Python: github.py:119-127 _validate_layout
func githubValidateLayout(root string) error {
	info, err := os.Lstat(root)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return githubFetchError("GitHub materialized service path is not a directory", nil)
		}
	} else if !os.IsNotExist(err) {
		return githubFetchError("GitHub materialized service path is not a directory", err)
	}
	candidate := filepath.Join(root, "candidate")
	info, err = os.Lstat(candidate)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return githubFetchError("GitHub materialized candidate path is not a directory", nil)
		}
	} else if !os.IsNotExist(err) {
		return githubFetchError("GitHub materialized candidate path is not a directory", err)
	}
	return nil
}

// githubPruneEmptyMaterializedRoots 清理空物化根（自下而上三级）。
// Python: github.py:129-133 _prune_empty_materialized_roots
func githubPruneEmptyMaterializedRoots(serviceRoot string) {
	for _, dir := range []string{serviceRoot, filepath.Dir(serviceRoot), filepath.Dir(filepath.Dir(serviceRoot))} {
		_ = os.Remove(dir) // rmdir 仅成功于空目录，OSError 静默（contextlib.suppress）
	}
}

// githubDiscardCandidate 删除候选目录并清理空根。Python: github.py:135-141 _discard_candidate
func githubDiscardCandidate(root string) error {
	if err := githubValidateLayout(root); err != nil {
		return err
	}
	candidate := filepath.Join(root, "candidate")
	if _, err := os.Lstat(candidate); err == nil {
		if err := githubRemoveTree(candidate); err != nil {
			return err
		}
	}
	githubPruneEmptyMaterializedRoots(root)
	return nil
}

// githubWriteMarker 原子写入 marker（tmp + fsync + replace）。
// Python: github.py:143-156 _write_marker
func githubWriteMarker(candidate string, runID string, owner string, repo string, headSHA string) error {
	marker := githubMarkerPath(candidate)
	temporary := marker + ".tmp"
	payload := map[string]any{"run_id": runID, "owner": owner, "repo": repo, "head_sha": headSHA}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return githubFetchError("GitHub candidate marker write failed", err)
	}
	encoded = append(encoded, '\n')
	if err := os.WriteFile(temporary, encoded, 0o644); err != nil {
		return githubFetchError("GitHub candidate marker write failed", err)
	}
	if err := os.Rename(temporary, marker); err != nil {
		_ = os.Remove(temporary) // missing_ok
		return githubFetchError("GitHub candidate marker write failed", err)
	}
	return nil
}

// githubValidateArchiveName 校验压缩包内路径并返回 posix 分段。
// Python: github.py:158-167 _validate_archive_name
func githubValidateArchiveName(name string) ([]string, error) {
	if name == "" {
		return nil, githubFetchError("GitHub archive contains an unsafe path", nil)
	}
	if strings.Contains(name, "\\") || strings.HasPrefix(name, "/") ||
		regexp.MustCompile(`^[A-Za-z]:`).MatchString(name) {
		return nil, githubFetchError("GitHub archive contains an unsafe path", nil)
	}
	parts := strings.Split(strings.Trim(name, "/"), "/")
	if len(parts) == 0 || (len(parts) == 1 && parts[0] == "") {
		return nil, githubFetchError("GitHub archive contains an unsafe path", nil)
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return nil, githubFetchError("GitHub archive contains an unsafe path", nil)
		}
	}
	return parts, nil
}

// githubArchiveEntry 压缩包条目与其归一化相对路径的配对。
type githubArchiveEntry struct {
	// Info zip 条目
	Info *zip.File
	// Relative 归一化相对路径
	Relative string
}

// githubArchiveRelativeNames 校验全部条目并计算去前缀后的相对路径表。
// Python: github.py:169-195 _archive_relative_names
func githubArchiveRelativeNames(archive *zip.Reader) ([]githubArchiveEntry, error) {
	type parsedEntry struct {
		file  *zip.File
		parts []string
	}
	parsed := make([]parsedEntry, 0, len(archive.File))
	for _, info := range archive.File {
		parts, err := githubValidateArchiveName(info.Name)
		if err != nil {
			return nil, err
		}
		mode := info.FileInfo().Mode()
		if mode&os.ModeSymlink != 0 || (mode&os.ModeType != 0 && !info.FileInfo().IsDir()) {
			return nil, githubFetchError("GitHub archive contains a link or special file", nil)
		}
		parsed = append(parsed, parsedEntry{file: info, parts: parts})
	}

	// 首段唯一时整树剥掉该共享前缀（GitHub zipball 顶层目录）
	var stripPrefix string
	prefixSet := map[string]bool{}
	prefixCount := 0
	for _, entry := range parsed {
		if len(entry.parts) > 1 {
			if !prefixSet[entry.parts[0]] {
				prefixSet[entry.parts[0]] = true
				prefixCount++
			}
		}
	}
	if prefixCount == 1 {
		for prefix := range prefixSet {
			stripPrefix = prefix
		}
	}

	result := make([]githubArchiveEntry, 0, len(parsed))
	seen := map[string]bool{}
	for _, entry := range parsed {
		parts := entry.parts
		if stripPrefix != "" && len(parts) > 1 && parts[0] == stripPrefix {
			parts = parts[1:]
		}
		if len(parts) == 0 {
			continue
		}
		relative := strings.Join(parts, "/")
		duplicateKey := strings.ToLower(relative)
		if seen[duplicateKey] {
			return nil, githubFetchError("GitHub archive contains duplicate paths", nil)
		}
		seen[duplicateKey] = true
		result = append(result, githubArchiveEntry{Info: entry.file, Relative: relative})
	}
	return result, nil
}

// githubExtractArchive 安全解压压缩包到候选目录（体积/条目/越界三重守卫）。
// Python: github.py:197-235 _extract_archive
func githubExtractArchive(archiveBytes []byte, candidate string) error {
	if len(archiveBytes) > githubMaxArchiveBytes {
		return githubFetchError("GitHub archive exceeds the compressed size limit", nil)
	}
	extractedBytes := 0
	archive, err := zip.NewReader(bytes.NewReader(archiveBytes), int64(len(archiveBytes)))
	if err != nil {
		return githubFetchError("GitHub archive cannot be safely extracted", err)
	}
	infos := archive.File
	if len(infos) > githubMaxArchiveFiles {
		return githubFetchError("GitHub archive contains too many files", nil)
	}
	names, err := githubArchiveRelativeNames(archive)
	if err != nil {
		return err
	}
	for _, entry := range names {
		info := entry.Info
		isDirectory := info.FileInfo().IsDir()
		target := githubResolve(filepath.Join(candidate, filepath.FromSlash(entry.Relative)))
		if !githubInside(target, candidate) {
			return githubFetchError("GitHub archive escapes the candidate directory", nil)
		}
		if isDirectory {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return githubFetchError("GitHub archive cannot be safely extracted", err)
			}
			continue
		}
		if extractedBytes+int(info.UncompressedSize64) > githubMaxExtractedBytes {
			return githubFetchError("GitHub archive exceeds the extracted size limit", nil)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return githubFetchError("GitHub archive cannot be safely extracted", err)
		}
		source, err := info.Open()
		if err != nil {
			return githubFetchError("GitHub archive cannot be safely extracted", err)
		}
		destination, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
		if err != nil {
			_ = source.Close()
			return githubFetchError("GitHub archive cannot be safely extracted", err)
		}
		written := 0
		buf := make([]byte, githubChunkSize)
		for {
			n, readErr := source.Read(buf)
			if n > 0 {
				written += n
				extractedBytes += n
				if extractedBytes > githubMaxExtractedBytes {
					_ = source.Close()
					_ = destination.Close()
					return githubFetchError("GitHub archive exceeds the extracted size limit", nil)
				}
				if _, writeErr := destination.Write(buf[:n]); writeErr != nil {
					_ = source.Close()
					_ = destination.Close()
					return githubFetchError("GitHub archive cannot be safely extracted", writeErr)
				}
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				_ = source.Close()
				_ = destination.Close()
				return githubFetchError("GitHub archive cannot be safely extracted", readErr)
			}
		}
		_ = source.Close()
		_ = destination.Close()
		if written != int(info.UncompressedSize64) {
			return githubFetchError("GitHub archive entry size is inconsistent", nil)
		}
	}
	return nil
}

// githubRequestJSON 带固定重试预算的 GitHub REST JSON 读取。
// Python: github.py:236-257 _request_json
func githubRequestJSON(ctx context.Context, requestURL string, token string, params map[string]any, allowNotFound bool) (any, error) {
	result, err := RetryProviderRead(func() (any, error) {
		return githubRequestJSONOnce(ctx, requestURL, token, params, allowNotFound)
	}, RetryReadOptions{
		Provider:      "github",
		OperationName: "rest_json",
		Classify:      githubReadRetryReason,
	})
	if err != nil {
		return nil, githubCoerceFetchError("GitHub request failed", err)
	}
	return result, nil
}

// githubReadRetryReason 网络分类或载荷分类取其一。
// Python: github.py:259-261 _github_read_retry_reason
func githubReadRetryReason(err error) string {
	if reason := ClassifyTransportError(err); reason != "" {
		return reason
	}
	return ClassifyPayloadError(err)
}

// githubRequestHeaders GitHub REST 请求头（REST 与 archive 下载共用）。
func githubRequestHeaders(token string) map[string]string {
	return map[string]string{
		"Accept":               "application/vnd.github+json",
		"Authorization":        "Bearer " + token,
		"X-GitHub-Api-Version": "2022-11-28",
		"User-Agent":           "jiuwen-personal-context",
	}
}

// githubRequestJSONOnce 单次 REST JSON 请求。Python: github.py:263-292 _request_json_once
func githubRequestJSONOnce(ctx context.Context, requestURL string, token string, params map[string]any, allowNotFound bool) (any, error) {
	httpClient := &http.Client{Timeout: githubRequestTimeoutSeconds * time.Second}
	requestParams := url.Values{}
	for key, value := range params {
		switch typed := value.(type) {
		case string:
			requestParams.Set(key, typed)
		case int:
			requestParams.Set(key, fmt.Sprintf("%d", typed))
		case float64:
			if typed == math.Trunc(typed) {
				requestParams.Set(key, fmt.Sprintf("%d", int64(typed)))
			} else {
				requestParams.Set(key, fmt.Sprintf("%g", typed))
			}
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, err
	}
	for key, value := range githubRequestHeaders(token) {
		req.Header.Set(key, value)
	}
	if len(requestParams) > 0 {
		req.URL.RawQuery = requestParams.Encode()
	}
	response, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == 404 && allowNotFound {
		return nil, nil
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, &httpStatusError{status: response.StatusCode, err: fmt.Errorf("GitHub request returned an unsuccessful HTTP status %d", response.StatusCode)}
	}
	return githubReadJSONResponse(response)
}

// githubDownloadArchive 带固定重试预算的 zipball 下载。
// Python: github.py:294-304 _download_archive
func githubDownloadArchive(ctx context.Context, downloadURL string, token string) ([]byte, error) {
	result, err := RetryProviderRead(func() ([]byte, error) {
		return githubDownloadArchiveOnce(ctx, downloadURL, token)
	}, RetryReadOptions{
		Provider:      "github",
		OperationName: "archive_http_read",
		Classify:      githubReadRetryReason,
	})
	if err != nil {
		return nil, githubCoerceFetchError("GitHub archive download failed", err)
	}
	return result, nil
}

// githubDownloadArchiveOnce 单次 zipball 下载（Content-Length + 流式累计双守卫）。
// Python: github.py:306-334 _download_archive_once
func githubDownloadArchiveOnce(ctx context.Context, downloadURL string, token string) ([]byte, error) {
	httpClient := &http.Client{Timeout: githubRequestTimeoutSeconds * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return nil, err
	}
	for key, value := range githubRequestHeaders(token) {
		req.Header.Set(key, value)
	}
	response, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, &httpStatusError{status: response.StatusCode, err: fmt.Errorf("GitHub archive request returned an unsuccessful HTTP status %d", response.StatusCode)}
	}
	if headerSize := response.Header.Get("Content-Length"); headerSize != "" {
		size, err := parsePositiveInt(headerSize)
		if err == nil && size > githubMaxArchiveBytes {
			return nil, githubFetchError("GitHub archive exceeds the compressed size limit", nil)
		}
	}
	chunks := make([][]byte, 0, 64)
	total := 0
	buf := make([]byte, githubChunkSize)
	for {
		n, readErr := response.Body.Read(buf)
		if n > 0 {
			total += n
			if total > githubMaxArchiveBytes {
				return nil, githubFetchError("GitHub archive exceeds the compressed size limit", nil)
			}
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			chunks = append(chunks, chunk)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}
	payload := bytes.Join(chunks, nil)
	if len(payload) == 0 {
		return nil, io.EOF // Python: EOFError("GitHub archive response is empty")
	}
	return payload, nil
}

// githubAsObject 响应必须是对象。Python: github.py:336-340 _as_object
func githubAsObject(value any, name string) (map[string]any, error) {
	typed, ok := value.(map[string]any)
	if !ok {
		return nil, githubFetchError(fmt.Sprintf("GitHub %s response is not an object", name), nil)
	}
	return typed, nil
}

// githubAsList 响应必须是对象列表。Python: github.py:342-346 _as_list
func githubAsList(value any, name string) ([]map[string]any, error) {
	typed, ok := value.([]any)
	if !ok {
		return nil, githubFetchError(fmt.Sprintf("GitHub %s response is not a list", name), nil)
	}
	result := make([]map[string]any, 0, len(typed))
	for _, item := range typed {
		object, ok := item.(map[string]any)
		if !ok {
			return nil, githubFetchError(fmt.Sprintf("GitHub %s response is not a list", name), nil)
		}
		result = append(result, object)
	}
	return result, nil
}

// githubJSONBytes 紧凑 JSON 序列化（键序排序），失败或超 2MiB → nil。
// Python: github.py:348-354 _json_bytes
func githubJSONBytes(value any) any {
	encoded, err := json.Marshal(value)
	if err != nil || len(encoded) > 2*1024*1024 {
		return nil
	}
	return encoded
}

// githubSHA256 字节或字符串的 SHA-256 十六进制。Python: github.py:356-358 _sha256
func githubSHA256(value any) string {
	switch typed := value.(type) {
	case string:
		sum := sha256.Sum256([]byte(typed))
		return hex.EncodeToString(sum[:])
	case []byte:
		sum := sha256.Sum256(typed)
		return hex.EncodeToString(sum[:])
	default:
		sum := sha256.Sum256([]byte(fmt.Sprintf("%v", value)))
		return hex.EncodeToString(sum[:])
	}
}

// githubJSONDigest 载荷指纹（序列化失败回退 repr）。
// Python: github.py:360-366 _json_digest
func githubJSONDigest(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		encoded = []byte(fmt.Sprintf("%#v", value))
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// githubISOValue 提取条目时间字段（commit 形态取嵌套 committer/author）。
// Python: github.py:368-380 _iso_value
func githubISOValue(item map[string]any, commit bool) (string, bool) {
	if commit {
		if nested, ok := item["commit"].(map[string]any); ok {
			if committer, ok := nested["committer"].(map[string]any); ok {
				if date, ok := committer["date"].(string); ok {
					return date, true
				}
			}
			if author, ok := nested["author"].(map[string]any); ok {
				if date, ok := author["date"].(string); ok {
					return date, true
				}
			}
		}
		return "", false
	}
	value, ok := item["updated_at"].(string)
	return value, ok
}

// githubReadJSONResponse 读取 JSON 响应体并拒绝无上限载荷。
// Python: github.py:382-414 _read_json_response
func githubReadJSONResponse(response *http.Response) (any, error) {
	if contentLength := response.Header.Get("Content-Length"); contentLength != "" {
		size, err := parsePositiveInt(contentLength)
		if err != nil {
			return nil, githubFetchError("GitHub JSON response has an invalid size", err)
		}
		if size > githubMaxJSONResponseBytes {
			return nil, githubFetchError("GitHub JSON response exceeds the size limit", nil)
		}
	}
	chunks := make([][]byte, 0, 16)
	total := 0
	buf := make([]byte, githubChunkSize)
	for {
		n, readErr := response.Body.Read(buf)
		if n > 0 {
			total += n
			if total > githubMaxJSONResponseBytes {
				return nil, githubFetchError("GitHub JSON response exceeds the size limit", nil)
			}
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			chunks = append(chunks, chunk)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}
	payload := bytes.Join(chunks, nil)
	if len(payload) == 0 {
		return nil, io.EOF // Python: EOFError("GitHub JSON response is empty")
	}
	var value any
	if err := json.Unmarshal(payload, &value); err != nil {
		return nil, err
	}
	return value, nil
}

// githubValidateSelectionCursor 游标仅允许 _selection 字段。
// Python: github.py:416-421 _validate_selection_cursor
func githubValidateSelectionCursor(cursor map[string]any) error {
	if cursor == nil {
		return nil
	}
	for key := range cursor {
		if key != "_selection" {
			return githubFetchError("GitHub cursor contains unsupported fields", nil)
		}
	}
	return nil
}

// githubHeadSHA 提取合法 40 位 SHA（多键回退 + commit 嵌套）。
// Python: github.py:423-433 _head_sha
func githubHeadSHA(value map[string]any) (string, bool) {
	direct := firstNonEmptyString(value["sha"], value["head_sha"], value["default_branch_sha"])
	if direct != "" && githubSHAPattern.MatchString(strings.TrimSpace(direct)) {
		return strings.TrimSpace(direct), true
	}
	if commit, ok := value["commit"].(map[string]any); ok {
		if nested, ok := commit["sha"].(string); ok && githubSHAPattern.MatchString(strings.TrimSpace(nested)) {
			return strings.TrimSpace(nested), true
		}
	}
	return "", false
}

// githubHeadTime 提取 HEAD 时间（head_commit_time/pushed_at → commit 嵌套）。
// Python: github.py:435-453 _head_time
func githubHeadTime(value map[string]any) (string, bool) {
	for _, key := range []string{"head_commit_time", "pushed_at"} {
		if direct, ok := value[key].(string); ok && strings.TrimSpace(direct) != "" {
			return strings.TrimSpace(direct), true
		}
	}
	commit, ok := value["commit"].(map[string]any)
	if !ok {
		return "", false
	}
	nested, ok := commit["commit"].(map[string]any)
	if !ok {
		nested = commit
	}
	for _, actorName := range []string{"committer", "author"} {
		if actor, ok := nested[actorName].(map[string]any); ok {
			if date, ok := actor["date"].(string); ok && strings.TrimSpace(date) != "" {
				return strings.TrimSpace(date), true
			}
		}
	}
	return "", false
}

// githubReadmeText README base64 解码与空态回退。
// Python: github.py:455-467 _readme_text
func githubReadmeText(readme map[string]any, owner string, repo string) (string, error) {
	content, ok := readme["content"].(string)
	if !ok {
		return "", githubFetchError("GitHub README response has no content", nil)
	}
	var text string
	if encoding, _ := readme["encoding"].(string); encoding == "base64" {
		decoded, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(content), ""))
		if err != nil {
			return "", githubFetchError("GitHub README is not valid UTF-8 base64", err)
		}
		text = string(decoded)
	} else {
		text = content
	}
	if strings.TrimSpace(text) == "" {
		return owner + "/" + repo + " README", nil
	}
	return text, nil
}

// githubResourceContent 资源正文提取（issue body / commit message 回退链）。
// Python: github.py:469-482 _github_resource_content
func githubResourceContent(payload map[string]any, stableID string, isCommit bool) string {
	var content string
	if isCommit {
		if nested, ok := payload["commit"].(map[string]any); ok {
			if message, ok := nested["message"].(string); ok {
				content = message
			}
		}
	} else if body, ok := payload["body"].(string); ok {
		content = body
	}
	if strings.TrimSpace(content) == "" {
		if title, ok := payload["title"].(string); ok && title != "" {
			content = title
		} else if sha, ok := payload["sha"].(string); ok && sha != "" {
			content = sha
		} else {
			content = stableID
		}
	}
	return content
}

// githubCandidate 候选构造（时间缺失按 mode 校验 + 时间窗过滤）。
// Python: github.py:484-508 _github_candidate
func githubCandidate(item *RawChangeItem, lane string, candidateTime string, timeRange map[string]any, runStartedAt time.Time, extra map[string]any) (map[string]any, error) {
	normalizedTime := candidateTime
	if candidateTime == "" {
		mode, _ := timeRange["mode"].(string)
		if mode != "all" {
			return nil, githubFetchError(fmt.Sprintf("GitHub %s candidate has no usable time", lane), nil)
		}
		normalizedTime = "1970-01-01T00:00:00Z"
	}
	inRange, err := CandidateInTimeRange(normalizedTime, timeRange, runStartedAt)
	if err != nil {
		return nil, err
	}
	if !inRange {
		return nil, nil
	}
	candidate := map[string]any{
		"stable_id":      item.LogicalID,
		"revision_id":    item.RevisionID,
		"candidate_time": normalizedTime,
		"resource_lane":  lane,
		"locator":        item.OriginalRef,
		"item":           item,
	}
	for key, value := range extra {
		candidate[key] = value
	}
	return candidate, nil
}

// githubParseCandidateTime RFC3339 解析（缺时区拒绝）。
// Python: github.py:510-522 _parse_candidate_time
func githubParseCandidateTime(value any, label string) (time.Time, error) {
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return time.Time{}, githubFetchError(fmt.Sprintf("GitHub %s candidate has no usable time", label), nil)
	}
	parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(text))
	if err != nil {
		return time.Time{}, githubFetchError(fmt.Sprintf("GitHub %s candidate has an invalid time", label), err)
	}
	return parsed, nil
}

// githubFormatCandidateTime 归一化 UTC RFC3339（整秒省略小数，对齐 Python isoformat）。
// Python: github.py:524-526 _format_candidate_time
func githubFormatCandidateTime(value time.Time) string {
	utc := value.UTC()
	if utc.Nanosecond() == 0 {
		return utc.Format("2006-01-02T15:04:05Z")
	}
	return utc.Format("2006-01-02T15:04:05.999999Z07:00")
}

// githubSelectionReceipts 游标 _selection.completed 中的合法回执。
// Python: github.py:528-538 _selection_receipts
func githubSelectionReceipts(cursor map[string]any) []map[string]any {
	if cursor == nil {
		return nil
	}
	selection, ok := cursor["_selection"].(map[string]any)
	if !ok {
		return nil
	}
	completed, ok := selection["completed"].([]any)
	if !ok {
		return nil
	}
	result := make([]map[string]any, 0, len(completed))
	for _, receipt := range completed {
		if typed, ok := receipt.(map[string]any); ok {
			result = append(result, typed)
		}
	}
	return result
}

// githubKnownLaneIDs 游标中指定 lane 的已见 stable_id 集合。
// Python: github.py:540-550 _known_lane_ids
func githubKnownLaneIDs(cursor map[string]any, lane string) map[string]bool {
	known := map[string]bool{}
	for _, receipt := range githubSelectionReceipts(cursor) {
		if laneValue, _ := receipt["resource_lane"].(string); laneValue == lane {
			known[receiptString(receipt, "stable_id")] = true
		}
	}
	return known
}

// githubCandidatePriority 候选优先级（修订变更或新近可见 → 0）。
// Python: github.py:552-569 _candidate_priority
func githubCandidatePriority(candidate map[string]any, cursor map[string]any) (int, error) {
	receiptRevisions := map[string]bool{}
	candidateLane, _ := candidate["resource_lane"].(string)
	candidateStableID, _ := candidate["stable_id"].(string)
	for _, receipt := range githubSelectionReceipts(cursor) {
		if laneValue, _ := receipt["resource_lane"].(string); laneValue != candidateLane {
			continue
		}
		if idValue, _ := receipt["stable_id"].(string); idValue != candidateStableID {
			continue
		}
		receiptRevisions[receiptString(receipt, "revision_id")] = true
	}
	revision, _ := candidate["revision_id"].(string)
	changedRevision := len(receiptRevisions) > 0 && !receiptRevisions[revision]
	var latest any
	if cursor != nil {
		if selection, ok := cursor["_selection"].(map[string]any); ok {
			latest = selection["latest_seen_time"]
		}
	}
	laneLabel := candidateLane
	if laneLabel == "" {
		laneLabel = "resource"
	}
	candidateParsed, err := githubParseCandidateTime(candidate["candidate_time"], laneLabel)
	if err != nil {
		return 0, err
	}
	newlyVisible := false
	if latest == nil {
		newlyVisible = true
	} else {
		latestParsed, err := githubParseCandidateTime(latest, "cursor")
		if err != nil {
			return 0, err
		}
		newlyVisible = candidateParsed.After(latestParsed)
	}
	if changedRevision || newlyVisible {
		return 0, nil
	}
	return 1, nil
}

// githubBoundedLaneCandidates 就地按游标选择截断候选列表。
// Python: github.py:571-586 _bounded_lane_candidates
func githubBoundedLaneCandidates(candidates []map[string]any, cursor map[string]any, limit int, includeFailed bool) ([]map[string]any, error) {
	selected, err := SelectLatestCandidates(candidates, cursor, limit, includeFailed)
	if err != nil {
		return nil, err
	}
	return selected, nil
}

// githubLaneCanStop 判定 lane 是否已可停止翻页。
// Python: github.py:588-611 _lane_can_stop
func githubLaneCanStop(candidates []map[string]any, cursor map[string]any, limit int, unreadTimeUpperBound time.Time, knownIDs map[string]bool, seenKnownIDs map[string]bool, includeFailed bool) (bool, error) {
	selected, err := SelectLatestCandidates(candidates, cursor, limit, includeFailed)
	if err != nil {
		return false, err
	}
	if len(selected) < limit {
		return false, nil
	}
	nth := selected[len(selected)-1]
	laneLabel, _ := nth["resource_lane"].(string)
	if laneLabel == "" {
		laneLabel = "resource"
	}
	nthTime, err := githubParseCandidateTime(nth["candidate_time"], laneLabel)
	if err != nil {
		return false, err
	}
	if !unreadTimeUpperBound.Before(nthTime) {
		return false, nil
	}
	priority, err := githubCandidatePriority(nth, cursor)
	if err != nil {
		return false, err
	}
	if priority == 0 {
		return true, nil
	}
	for id := range knownIDs {
		if !seenKnownIDs[id] {
			return false, nil
		}
	}
	return true, nil
}

// githubResourceCandidate 资源候选构造（issue/pull/commit 共用）。
// Python: github.py:613-655 _resource_candidate
func githubResourceCandidate(payload map[string]any, owner string, repo string, resource string, label string, isCommit bool, timeRange map[string]any, runStartedAt time.Time) (map[string]any, error) {
	var identifier any
	if isCommit {
		identifier = payload["sha"]
	} else {
		identifier = payload["number"]
	}
	if identifier == nil {
		return nil, nil
	}
	stableID := fmt.Sprintf("github:%s/%s:%s:%v", owner, repo, label, identifier)
	candidateTime, _ := githubISOValue(payload, isCommit)
	content := githubResourceContent(payload, stableID, isCommit)
	rawSnapshot := githubJSONBytes(payload)
	truncated := len(content) > githubMaxContentChars
	bounded := content
	if truncated {
		bounded = content[:githubMaxContentChars]
	}
	title := firstNonEmptyString(payload["title"])
	if title == "" {
		lines := strings.SplitN(content, "\n", 2)
		if len(lines) > 0 && lines[0] != "" {
			title = lines[0]
		} else {
			title = stableID
		}
	}
	originalRef, ok := payload["html_url"].(string)
	if !ok || originalRef == "" {
		originalRef = fmt.Sprintf("https://github.com/%s/%s", owner, repo)
	}
	metadata := map[string]any{
		"resource":             resource,
		"repository":           fmt.Sprintf("github:%s/%s", owner, repo),
		"number":               identifier,
		"updated_at":           candidateTime,
		"content_truncated":    truncated,
		"raw_snapshot_omitted": rawSnapshot == nil,
	}
	item := &RawChangeItem{
		LogicalID:   stableID,
		RevisionID:  githubJSONDigest(payload),
		Operation:   "upsert",
		Title:       &title,
		Content:     &bounded,
		OriginalRef: originalRef,
		Metadata:    metadata,
		RawSnapshot: rawSnapshot,
	}
	return githubCandidate(item, label, candidateTime, timeRange, runStartedAt, nil)
}

// githubRemoteCommitBounds 时间窗映射到 GitHub since/until 边界。
// Python: github.py:657-674 _remote_commit_bounds
func githubRemoteCommitBounds(start time.Time, startValid bool, end time.Time, endValid bool) (time.Time, bool, time.Time, bool) {
	var since time.Time
	var sinceValid bool
	var until time.Time
	var untilValid bool
	if startValid {
		if start.After(githubDateCeiling) {
			since = githubDateCeiling
			sinceValid = true
		} else if !start.Before(githubDateFloor) {
			since = start.Add(-time.Second)
			sinceValid = true
		}
	}
	if endValid {
		if end.Before(githubDateFloor) {
			until = githubDateFloor
			untilValid = true
		} else if !end.After(githubDateCeiling) {
			until = end.Add(time.Second)
			untilValid = true
		}
	}
	return since, sinceValid, until, untilValid
}

// githubWindowContains 候选时间是否落在 [start, end) 窗口内。
// Python: github.py:676-678 _window_contains
func githubWindowContains(candidateTime time.Time, start time.Time, startValid bool, end time.Time, endValid bool) bool {
	if startValid && candidateTime.Before(start) {
		return false
	}
	if endValid && !candidateTime.Before(end) {
		return false
	}
	return true
}

// githubRecentDays 解析 recent_days（bool/非整数拒绝）。
func githubRecentDays(timeRange map[string]any) (int, bool, error) {
	switch typed := timeRange["recent_days"].(type) {
	case bool:
		return 0, false, githubFetchError("GitHub recent time range is invalid", nil)
	case int:
		return typed, true, nil
	case float64:
		if typed != math.Trunc(typed) {
			return 0, false, githubFetchError("GitHub recent time range is invalid", nil)
		}
		return int(typed), true, nil
	default:
		return 0, false, githubFetchError("GitHub recent time range is invalid", nil)
	}
}

// githubDiscoverResourceList 分页发现 issue/pull 资源候选（updated 排序单调性校验）。
// Python: github.py:680-799 _discover_resource_list
func githubDiscoverResourceList(ctx context.Context, requestJSON githubMetadataRequest, owner string, repo string, token string, resource string, endpointName string, label string, timeRange map[string]any, runStartedAt time.Time, cursor map[string]any, limit int, includeFailed bool) ([]map[string]any, error) {
	requiresCompleteListing := resource == "pull_requests"
	candidates := make([]map[string]any, 0)
	knownIDs := githubKnownLaneIDs(cursor, label)
	seenKnownIDs := map[string]bool{}
	seenRecords := map[string]bool{}
	seenPayloads := map[string]string{}
	pageFingerprints := map[string]bool{}
	var previousTime time.Time
	var previousTimeValid bool
	endpoint := fmt.Sprintf("%s/repos/%s/%s/%s", githubAPIRoot, owner, repo, endpointName)
	var lowerBound time.Time
	var lowerBoundValid bool
	mode, _ := timeRange["mode"].(string)
	switch mode {
	case "recent":
		recentDays, ok, err := githubRecentDays(timeRange)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, githubFetchError("GitHub recent time range is invalid", nil)
		}
		lowerBound = runStartedAt.UTC().AddDate(0, 0, -recentDays)
		lowerBoundValid = true
	case "fixed":
		parsed, err := githubParseCandidateTime(timeRange["start_at"], "fixed range")
		if err != nil {
			return nil, err
		}
		lowerBound = parsed
		lowerBoundValid = true
	}

	for page := 1; page <= githubMaxMetadataRequests; page++ {
		payload, err := requestJSON(endpoint, token, map[string]any{
			"page": page, "per_page": 100, "state": "all",
			"sort": "updated", "direction": "desc",
		}, false)
		if err != nil {
			return nil, err
		}
		current, err := githubAsList(payload, endpointName)
		if err != nil {
			return nil, err
		}
		if len(current) > 100 {
			return nil, githubFetchError(fmt.Sprintf("GitHub %s response exceeds requested page size", endpointName), nil)
		}
		fingerprint := githubJSONDigest(current)
		if pageFingerprints[fingerprint] {
			return nil, githubFetchError(fmt.Sprintf("GitHub %s pagination repeated a page", endpointName), nil)
		}
		pageFingerprints[fingerprint] = true
		if len(current) == 0 {
			return candidates, nil
		}
		advanced := false
		for _, item := range current {
			timeValue, _ := githubISOValue(item, false)
			candidateTime, err := githubParseCandidateTime(timeValue, label)
			if err != nil {
				return nil, err
			}
			if !requiresCompleteListing {
				if previousTimeValid && candidateTime.After(previousTime) {
					return nil, githubFetchError(fmt.Sprintf("GitHub %s response is not ordered by updated time", endpointName), nil)
				}
				previousTime = candidateTime
				previousTimeValid = true
			}
			identifier := item["number"]
			payloadDigest := githubJSONDigest(item)
			recordKey := payloadDigest
			if identifier != nil {
				recordKey = fmt.Sprintf("%v", identifier)
			}
			if seenRecords[recordKey] {
				if requiresCompleteListing && seenPayloads[recordKey] != payloadDigest {
					return nil, githubFetchError(fmt.Sprintf("GitHub %s payload changed during pagination", endpointName), nil)
				}
				continue
			}
			seenRecords[recordKey] = true
			if requiresCompleteListing {
				seenPayloads[recordKey] = payloadDigest
			}
			advanced = true
			if resource == "issues" {
				if _, hasPR := item["pull_request"]; hasPR {
					continue
				}
			}
			if identifier == nil {
				continue
			}
			stableID := fmt.Sprintf("github:%s/%s:%s:%v", owner, repo, label, identifier)
			if knownIDs[stableID] {
				seenKnownIDs[stableID] = true
			}
			candidate, err := githubResourceCandidate(item, owner, repo, resource, label, false, timeRange, runStartedAt)
			if err != nil {
				return nil, err
			}
			if candidate != nil {
				candidates = append(candidates, candidate)
			}
		}
		candidates, err = githubBoundedLaneCandidates(candidates, cursor, limit, includeFailed)
		if err != nil {
			return nil, err
		}
		if !advanced {
			return nil, githubFetchError(fmt.Sprintf("GitHub %s pagination did not advance", endpointName), nil)
		}
		if len(current) < 100 {
			return candidates, nil
		}
		if requiresCompleteListing {
			continue
		}
		if lowerBoundValid && previousTimeValid && previousTime.Before(lowerBound) {
			return candidates, nil
		}
		canStop, err := githubLaneCanStop(candidates, cursor, limit, previousTime, knownIDs, seenKnownIDs, includeFailed)
		if err != nil {
			return nil, err
		}
		if canStop {
			return candidates, nil
		}
	}
	return nil, githubFetchError(fmt.Sprintf("GitHub %s pagination exceeded the metadata request budget", endpointName), nil)
}

// githubDiscoverCommits 分窗口扫描 commit 候选（窗口对半细分 + 指数回溯）。
// Python: github.py:801-954 _discover_commits
func githubDiscoverCommits(ctx context.Context, requestJSON githubMetadataRequest, owner string, repo string, token string, headSHA string, headTime time.Time, timeRange map[string]any, runStartedAt time.Time, cursor map[string]any, limit int, includeFailed bool) ([]map[string]any, error) {
	candidates := make([]map[string]any, 0)
	knownIDs := githubKnownLaneIDs(cursor, "commit")
	seenKnownIDs := map[string]bool{}
	observedRevisions := map[string]string{}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/commits", githubAPIRoot, owner, repo)

	// scan_window 闭包（Python: github.py:824-925）：
	// 返回 (canStop, error)；canStop 仅在 start 非空时有意义。
	var scanWindow func(start time.Time, startValid bool, end time.Time, endValid bool) (bool, error)
	scanWindow = func(start time.Time, startValid bool, end time.Time, endValid bool) (bool, error) {
		since, sinceValid, until, untilValid := githubRemoteCommitBounds(start, startValid, end, endValid)
		baseParams := map[string]any{"sha": headSHA, "per_page": 100}
		if sinceValid {
			baseParams["since"] = githubFormatCandidateTime(since)
		}
		if untilValid {
			baseParams["until"] = githubFormatCandidateTime(until)
		}

		// read_page 闭包（Python: github.py:826-841）：窗口边界经闭包捕获
		readPage := func(page int) ([]map[string]any, error) {
			params := map[string]any{}
			for key, value := range baseParams {
				params[key] = value
			}
			params["page"] = page
			payload, err := requestJSON(endpoint, token, params, false)
			if err != nil {
				return nil, err
			}
			current, err := githubAsList(payload, "commits")
			if err != nil {
				return nil, err
			}
			if len(current) > 100 {
				return nil, githubFetchError("GitHub commits response exceeds requested page size", nil)
			}
			for _, item := range current {
				timeValue, _ := githubISOValue(item, true)
				candidateTime, err := githubParseCandidateTime(timeValue, "commit")
				if err != nil {
					return nil, err
				}
				if sinceValid && candidateTime.Before(since) {
					return nil, githubFetchError("GitHub commit time is outside the requested window", nil)
				}
				if untilValid && candidateTime.After(until) {
					return nil, githubFetchError("GitHub commit time is outside the requested window", nil)
				}
			}
			return current, nil
		}

		first, err := readPage(1)
		if err != nil {
			return false, err
		}
		canSplitWindow := len(first) == 100 && startValid && endValid
		if canSplitWindow && end.Sub(start) > time.Second {
			midpoint := start.Add(end.Sub(start) / 2)
			stopRight, err := scanWindow(midpoint, true, end, endValid)
			if err != nil {
				return false, err
			}
			if stopRight {
				return true, nil
			}
			return scanWindow(start, startValid, midpoint, true)
		}

		page := 1
		current := first
		querySeen := map[string]bool{}
		pageFingerprints := map[string]bool{}
		for {
			fingerprint := githubJSONDigest(current)
			if pageFingerprints[fingerprint] {
				return false, githubFetchError("GitHub commits pagination repeated a page", nil)
			}
			pageFingerprints[fingerprint] = true
			advanced := false
			for _, payload := range current {
				shaValue, ok := payload["sha"].(string)
				if !ok || strings.TrimSpace(shaValue) == "" {
					return false, githubFetchError("GitHub commit response has no SHA", nil)
				}
				sha := strings.TrimSpace(shaValue)
				if !querySeen[sha] {
					querySeen[sha] = true
					advanced = true
				}
				timeValue, _ := githubISOValue(payload, true)
				candidateTime, err := githubParseCandidateTime(timeValue, "commit")
				if err != nil {
					return false, err
				}
				if !githubWindowContains(candidateTime, start, startValid, end, endValid) {
					continue
				}
				revision := githubJSONDigest(payload)
				if previousRevision, seen := observedRevisions[sha]; seen {
					if previousRevision != revision {
						return false, githubFetchError("GitHub commit payload changed during discovery", nil)
					}
					continue
				}
				observedRevisions[sha] = revision
				stableID := fmt.Sprintf("github:%s/%s:commit:%s", owner, repo, sha)
				if knownIDs[stableID] {
					seenKnownIDs[stableID] = true
				}
				candidate, err := githubResourceCandidate(payload, owner, repo, "commits", "commit", true, timeRange, runStartedAt)
				if err != nil {
					return false, err
				}
				if candidate != nil {
					candidates = append(candidates, candidate)
				}
			}
			candidates, err = githubBoundedLaneCandidates(candidates, cursor, limit, includeFailed)
			if err != nil {
				return false, err
			}
			if len(current) > 0 && !advanced {
				return false, githubFetchError("GitHub commits pagination did not advance", nil)
			}
			if len(current) < 100 {
				break
			}
			page++
			current, err = readPage(page)
			if err != nil {
				return false, err
			}
		}

		if !startValid {
			return true, nil
		}
		return githubLaneCanStop(candidates, cursor, limit, start, knownIDs, seenKnownIDs, includeFailed)
	}

	mode, _ := timeRange["mode"].(string)
	if mode == "recent" { //nolint:staticcheck // QF1003 与 Python if 链步骤对齐
		recentDays, _, err := githubRecentDays(timeRange)
		if err != nil {
			return nil, err
		}
		_, err = scanWindow(
			runStartedAt.UTC().AddDate(0, 0, -recentDays), true,
			runStartedAt.UTC().Add(time.Second), true,
		)
		return candidates, err
	}
	if mode == "fixed" {
		startAt, err := githubParseCandidateTime(timeRange["start_at"], "fixed range")
		if err != nil {
			return nil, err
		}
		endAt, err := githubParseCandidateTime(timeRange["end_at"], "fixed range")
		if err != nil {
			return nil, err
		}
		_, err = scanWindow(startAt, true, endAt, true)
		return candidates, err
	}
	if mode != "all" {
		return nil, githubFetchError("GitHub time range is invalid", nil)
	}

	pivot := headTime
	if pivot.Before(githubDateFloor) {
		pivot = githubDateFloor
	}
	if pivot.After(githubDateCeiling) {
		pivot = githubDateCeiling
	}
	stop, err := scanWindow(pivot, true, time.Time{}, false)
	if err != nil {
		return nil, err
	}
	if stop {
		return candidates, nil
	}
	upper := pivot
	span := 24 * time.Hour
	for upper.After(githubDateFloor) {
		start := upper.Add(-span)
		if start.Before(githubDateFloor) {
			start = githubDateFloor
		}
		stop, err := scanWindow(start, true, upper, true)
		if err != nil {
			return nil, err
		}
		if stop {
			return candidates, nil
		}
		if start.Equal(githubDateFloor) {
			break
		}
		upper = start
		span *= 2
	}
	_, err = scanWindow(time.Time{}, false, githubDateFloor, true)
	return candidates, err
}

// githubValidatedFetchCandidate 取回候选项并校验形状（code lane 附加校验）。
// Python: github.py:956-978 _validated_fetch_candidate
func githubValidatedFetchCandidate(candidate map[string]any) (*RawChangeItem, string, error) {
	for _, fieldName := range []string{"stable_id", "revision_id", "candidate_time", "resource_lane", "locator"} {
		value, ok := candidate[fieldName].(string)
		if !ok || strings.TrimSpace(value) == "" {
			return nil, "", githubFetchError("GitHub candidate is invalid", nil)
		}
	}
	itemRef, _ := candidate["stable_id"].(string)
	if len(itemRef) > 256 {
		return nil, "", githubFetchError("GitHub candidate stable ID is too long", nil)
	}
	item, ok := candidate["item"].(*RawChangeItem)
	if !ok {
		return nil, "", githubFetchError("GitHub candidate item is invalid", nil)
	}
	if lane, _ := candidate["resource_lane"].(string); lane == "code" {
		owner, ownerOK := candidate["owner"].(string)
		repo, repoOK := candidate["repo"].(string)
		headSHA, shaOK := candidate["head_sha"].(string)
		materializedPath, pathOK := candidate["materialized_source_path"].(string)
		stringsValid := ownerOK && strings.TrimSpace(owner) != "" && repoOK && strings.TrimSpace(repo) != ""
		shaValid := shaOK && githubSHAPattern.MatchString(headSHA)
		pathValid := pathOK && filepath.IsAbs(materializedPath)
		if !stringsValid || !shaValid || !pathValid {
			return nil, "", githubFetchError("GitHub code candidate is invalid", nil)
		}
	}
	return item, itemRef, nil
}

// firstNonEmptyString 多候选键中取第一个非空字符串。
func firstNonEmptyString(values ...any) string {
	for _, value := range values {
		if text, ok := value.(string); ok && text != "" {
			return text
		}
	}
	return ""
}

// receiptString 回执字段字符串读取（缺失回空串，对齐 Python str(receipt.get(...) or "")）。
func receiptString(receipt map[string]any, key string) string {
	value, _ := receipt[key].(string)
	return value
}

// parsePositiveInt 正整数头部解析（非法即错）。
func parsePositiveInt(value string) (int, error) {
	var parsed int
	if _, err := fmt.Sscanf(strings.TrimSpace(value), "%d", &parsed); err != nil {
		return 0, err
	}
	return parsed, nil
}
