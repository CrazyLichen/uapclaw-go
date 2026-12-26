// GitCode REST/Git 抓取 provider（基建半边：模块级助手函数）。
// 对应 Python 代码：openjiuwen/harness/personal_context/fetch/gitcode.py（一比一移植，
// 本文件对应 gitcode.py:81-798 类外函数段；服务类见 fetchGitcodeService.go）。
// provider 拥有一个已配置仓库；模块助手把协议解码与有界读取留在唯一生产类之外。
package personal_context

import (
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
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 常量 ────────────────────────────

// gitcodeAPIRoot GitCode REST API 根地址。Python: gitcode.py:29 _API_ROOT
// （var：集成测试经 httptest 上游重写注入；生产恒默认值）
var gitcodeAPIRoot = "https://api.gitcode.com/api/v5"

// gitcodeWebRoot GitCode Web 根地址。Python: gitcode.py:30 _WEB_ROOT
const gitcodeWebRoot = "https://gitcode.com"

// gitcodeBatchSize 批大小。Python: gitcode.py:31
const gitcodeBatchSize = 20

// gitcodeDefaultMaxItems 单 run 默认上限。Python: gitcode.py:32
const gitcodeDefaultMaxItems = 25

// gitcodeRequestTimeoutSeconds 请求总超时（20 分钟）。Python: gitcode.py:33
const gitcodeRequestTimeoutSeconds = 20 * 60

// gitcodeMaxContentChars 内容字符上限。Python: gitcode.py:34
const gitcodeMaxContentChars = 2_000_000

// gitcodeMaxJSONResponseBytes JSON 响应体上限（16MiB）。Python: gitcode.py:35
const gitcodeMaxJSONResponseBytes = 16 * 1024 * 1024

// gitcodeChunkSize 流式读取块大小（1MiB）。Python: gitcode.py:36
const gitcodeChunkSize = 1024 * 1024

// gitcodeMaxGitOutputBytes Git 子命令输出上限（16MiB）。Python: gitcode.py:37
const gitcodeMaxGitOutputBytes = 16 * 1024 * 1024

// gitcodeMaxGitFiles Git 树/工作区条目数上限。Python: gitcode.py:38
const gitcodeMaxGitFiles = 100_000

// gitcodeMaxWorktreeBytes 工作区总大小上限（1GiB）。Python: gitcode.py:39
const gitcodeMaxWorktreeBytes = 1024 * 1024 * 1024

// gitcodeMaxGitPathBytes / gitcodeMaxGitComponentBytes 路径字节数限制。Python: gitcode.py:40-41
const (
	gitcodeMaxGitPathBytes      = 4096
	gitcodeMaxGitComponentBytes = 255
)

// gitcodeWindowsReserved Windows 保留名集合。Python: gitcode.py:57-67 _WINDOWS_RESERVED
var gitcodeWindowsReserved = func() map[string]bool {
	reserved := map[string]bool{"aux": true, "clock$": true, "con": true, "nul": true, "prn": true}
	for index := 1; index <= 9; index++ {
		reserved[fmt.Sprintf("com%d", index)] = true
		reserved[fmt.Sprintf("lpt%d", index)] = true
	}
	return reserved
}()

// ──────────────────────────── 全局变量 ────────────────────────────

// gitcodeSHAPattern 合法 commit SHA 形态。Python: gitcode.py:42 _SHA
var gitcodeSHAPattern = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)

// gitcodeSafeBranchPattern 已废弃（RE2 不支持 lookahead，语义化实现见 gitcodeSafeBranchValid）。
// 保留注释锚点；Python: gitcode.py:43 _SAFE_BRANCH

// gitcodeSafeBranchValid 安全分支名校验。
// Python: gitcode.py:43 _SAFE_BRANCH（lookahead/lookbehind 正则 → RE2 不支持，
// 按语义过程式等价实现：不以 -/. 开头、不含 ..//@{\\、仅 [A-Za-z0-9._/-]、
// 长度 1-255、不以 /. 结尾）
func gitcodeSafeBranchValid(value string) bool {
	if len(value) < 1 || len(value) > 255 {
		return false
	}
	first := value[0]
	if first == '-' || first == '/' || first == '.' {
		return false
	}
	last := value[len(value)-1]
	if last == '/' || last == '.' {
		return false
	}
	if strings.Contains(value, "..") || strings.Contains(value, "//") ||
		strings.Contains(value, "@{") || strings.Contains(value, "\\") {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '/' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// gitcodeURLRedactPattern 错误详情中的 URL 掩码。Python: gitcode.py:93
var gitcodeURLRedactPattern = regexp.MustCompile(`https?://\S+`)

// gitcodeReadmeInlineLinkPattern README 内联链接形态。Python: gitcode.py:44-49 _README_INLINE_LINK
var gitcodeReadmeInlineLinkPattern = regexp.MustCompile(
	`(!?\[[^\]\r\n]*\]\()` +
		`(<[^<>\r\n]+>|[^\s)\r\n]+)` +
		`(\s+(?:"[^"]*"|'[^']*'|\([^)]*\)))?` +
		`(\))`)

// gitcodeURISchemePattern URI scheme 前缀。Python: gitcode.py:50-51 _URI_SCHEME
var gitcodeURISchemePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)

// ──────────────────────────── 非导出函数 ────────────────────────────

// gitcodeFetchError 抓取执行错误。Python: gitcode.py:81-83 _fetch_error
func gitcodeFetchError(message string, cause error) error {
	opts := []exception.ErrorOption{exception.WithMsg(message)}
	if cause != nil {
		opts = append(opts, exception.WithCause(cause))
	}
	return BuildError(StatusCodeContextProactiveFetchExecutionError, opts...)
}

// gitcodeCoerceFetchError 已是 BaseError 原样透传。Python: gitcode.py:85-87
func gitcodeCoerceFetchError(message string, cause error) error {
	if _, ok := cause.(*exception.BaseError); ok {
		return cause
	}
	return gitcodeFetchError(message, cause)
}

// gitcodeSafeDetail 错误详情脱敏。Python: gitcode.py:89-93 _safe_detail
func gitcodeSafeDetail(err error, pat string) string {
	detail := strings.ReplaceAll(err.Error(), pat, "<redacted>")
	detail = gitcodeURLRedactPattern.ReplaceAllString(detail, "<redacted-url>")
	if detail == "" {
		return fmt.Sprintf("%T", err)
	}
	if len(detail) > 512 {
		return detail[:512]
	}
	return detail
}

// gitcodeServiceRoot 服务物化根目录。Python: gitcode.py:95-97 _service_root
func gitcodeServiceRoot(home string, serviceID string) (string, error) {
	segment, err := ServiceStorageSegment(serviceID)
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "materialized-sources", "gitcode", segment), nil
}

// gitcodeCandidatePath 候选目录。Python: gitcode.py:99-101 _candidate_path
func gitcodeCandidatePath(home string, serviceID string) (string, error) {
	root, err := gitcodeServiceRoot(home, serviceID)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "candidate"), nil
}

// gitcodeMarkerPath marker 文件路径。Python: gitcode.py:103-105 _marker_path
func gitcodeMarkerPath(candidate string) string {
	return filepath.Join(candidate, ".personal-context-marker.json")
}

// gitcodeRetryReadonlyRemoval 只读文件删除重试（shutil.rmtree onerror 等价）。
// Python: gitcode.py:107-122 _retry_readonly_removal——PermissionError 时 chmod 0o200 后重删；
// Go os.RemoveAll 对只读文件同样失败，按同语义 chmod 后重试。
func gitcodeRetryReadonlyRemoval(path string) error {
	err := os.RemoveAll(path)
	if err == nil {
		return nil
	}
	if !os.IsPermission(err) {
		return err
	}
	info, lstatErr := os.Lstat(path)
	if lstatErr != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return err
	}
	if chmodErr := os.Chmod(path, 0o200); chmodErr != nil {
		return err
	}
	return os.RemoveAll(path)
}

// gitcodeExtendedPath Windows 长路径前缀（\\?\ 与 UNC）。
// Python: gitcode.py:124-135 _extended_path。
// 偏差（spec ⑧）：非 Windows 恒原样返回；Windows 盘符/UNC 分支本批按 GOOS 直通
// 语义落地（runtime.GOOS != "windows" 恒走原样），完整 Windows 语义随批3 平台批裁决。
func gitcodeExtendedPath(path string) string {
	return path
}

// gitcodeRemoveTree 递归删除目录（symlink/非目录拒绝 + 只读重试）。
// Python: gitcode.py:137-142 _remove_tree
func gitcodeRemoveTree(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return gitcodeFetchError("GitCode materialized path is not a directory", err)
		}
		return nil
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return gitcodeFetchError("GitCode materialized path is not a directory", nil)
	}
	// shutil.rmtree(extended_path, onerror=_retry_readonly_removal) 等价：
	// 先试直删，权限失败 chmod 后重试（Python 对树内逐文件 onerror；
	// Go RemoveAll 粒度近似，偏差登记 spec §8）
	if err := os.RemoveAll(gitcodeExtendedPath(path)); err != nil {
		if retryErr := gitcodeRetryReadonlyRemoval(gitcodeExtendedPath(path)); retryErr != nil {
			return gitcodeFetchError("GitCode materialized path is not a directory", retryErr)
		}
	}
	return nil
}

// gitcodeValidateLayout 递归删除前拒绝不安全的候选/凭据路径。
// Python: gitcode.py:144-151 _validate_layout
func gitcodeValidateLayout(root string) error {
	info, err := os.Lstat(root)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return gitcodeFetchError("GitCode materialized service path is not a directory", nil)
		}
	} else if !os.IsNotExist(err) {
		return gitcodeFetchError("GitCode materialized service path is not a directory", err)
	}
	for _, name := range []string{"candidate", "credentials"} {
		path := filepath.Join(root, name)
		info, err = os.Lstat(path)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return gitcodeFetchError(fmt.Sprintf("GitCode materialized %s path is not a directory", name), nil)
			}
		} else if !os.IsNotExist(err) {
			return gitcodeFetchError(fmt.Sprintf("GitCode materialized %s path is not a directory", name), err)
		}
	}
	return nil
}

// gitcodePruneEmptyMaterializedRoots 清理空物化根。Python: gitcode.py:153-157
func gitcodePruneEmptyMaterializedRoots(serviceRoot string) {
	for _, dir := range []string{serviceRoot, filepath.Dir(serviceRoot), filepath.Dir(filepath.Dir(serviceRoot))} {
		_ = os.Remove(dir)
	}
}

// gitcodeDiscardCandidate 删除候选目录。Python: gitcode.py:159-163 _discard_candidate
func gitcodeDiscardCandidate(root string) error {
	if err := gitcodeValidateLayout(root); err != nil {
		return err
	}
	if err := gitcodeRemoveTree(filepath.Join(root, "candidate")); err != nil {
		return err
	}
	gitcodePruneEmptyMaterializedRoots(root)
	return nil
}

// gitcodeDiscardCredentials 删除凭据目录。Python: gitcode.py:165-169 _discard_credentials
func gitcodeDiscardCredentials(root string) error {
	if err := gitcodeValidateLayout(root); err != nil {
		return err
	}
	if err := gitcodeRemoveTree(filepath.Join(root, "credentials")); err != nil {
		return err
	}
	gitcodePruneEmptyMaterializedRoots(root)
	return nil
}

// gitcodeReadMarker 读取候选 marker。Python: gitcode.py:171-184 _read_marker
func gitcodeReadMarker(candidate string) (map[string]any, error) {
	marker := gitcodeMarkerPath(candidate)
	info, err := os.Lstat(marker)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, gitcodeFetchError("GitCode candidate marker is invalid", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, gitcodeFetchError("GitCode candidate marker is invalid", nil)
	}
	if !info.Mode().IsRegular() {
		return nil, gitcodeFetchError("GitCode candidate marker is invalid", nil)
	}
	raw, err := os.ReadFile(marker)
	if err != nil {
		return nil, gitcodeFetchError("GitCode candidate marker is invalid", err)
	}
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, gitcodeFetchError("GitCode candidate marker is invalid", err)
	}
	if _, ok := value["run_id"].(string); !ok {
		return nil, gitcodeFetchError("GitCode candidate marker is invalid", nil)
	}
	return value, nil
}

// gitcodeWriteMarker 原子写入 marker。Python: gitcode.py:186-199 _write_marker
func gitcodeWriteMarker(candidate string, runID string, owner string, repo string, headSHA string) error {
	marker := gitcodeMarkerPath(candidate)
	temporary := marker + ".tmp"
	payload := map[string]any{"run_id": runID, "owner": owner, "repo": repo, "head_sha": headSHA}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return gitcodeFetchError("GitCode candidate marker write failed", err)
	}
	encoded = append(encoded, '\n')
	if err := os.WriteFile(temporary, encoded, 0o644); err != nil {
		return gitcodeFetchError("GitCode candidate marker write failed", err)
	}
	if err := os.Rename(temporary, marker); err != nil {
		_ = os.Remove(temporary)
		return gitcodeFetchError("GitCode candidate marker write failed", err)
	}
	return nil
}

// gitcodeValidateBranch 分支名安全校验。Python: gitcode.py:201-206 _validate_branch
func gitcodeValidateBranch(branch string) (string, error) {
	value := strings.TrimSpace(branch)
	if !gitcodeSafeBranchValid(value) || strings.HasSuffix(value, ".lock") {
		return "", gitcodeFetchError("GitCode default branch is unsafe", nil)
	}
	return value, nil
}

// gitcodeValidateGitPath Git 树路径安全校验。Python: gitcode.py:208-226 _validate_git_path
func gitcodeValidateGitPath(value string) error {
	encoded := len(value)
	if value == "" || encoded > gitcodeMaxGitPathBytes {
		return gitcodeFetchError("GitCode tree path exceeds the path limit", nil)
	}
	if strings.Contains(value, "\\") || strings.HasPrefix(value, "/") ||
		regexp.MustCompile(`^[A-Za-z]:`).MatchString(value) {
		return gitcodeFetchError("GitCode tree contains an unsafe path", nil)
	}
	parts := strings.Split(value, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return gitcodeFetchError("GitCode tree contains an unsafe path", nil)
		}
	}
	for _, part := range parts {
		if len(part) > gitcodeMaxGitComponentBytes {
			return gitcodeFetchError("GitCode tree path exceeds the path limit", nil)
		}
		if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return gitcodeFetchError("GitCode tree contains an unsafe path", nil)
		}
		for _, forbidden := range []string{"<", ">", ":", "\"", "|", "?", "*"} {
			if strings.Contains(part, forbidden) {
				return gitcodeFetchError("GitCode tree contains an unsafe path", nil)
			}
		}
		for _, character := range part {
			if character < 32 {
				return gitcodeFetchError("GitCode tree contains an unsafe path", nil)
			}
		}
		if strings.EqualFold(part, ".git") ||
			gitcodeWindowsReserved[strings.ToLower(strings.SplitN(part, ".", 2)[0])] {
			return gitcodeFetchError("GitCode tree contains an unsafe path", nil)
		}
	}
	return nil
}

// gitcodeValidateGitTree 校验 git ls-tree -z -l 输出，返回 (条目数, 总字节)。
// Python: gitcode.py:228-265 _validate_git_tree
func gitcodeValidateGitTree(payload []byte) (int, int, error) {
	if payload == nil {
		return 0, 0, gitcodeFetchError("GitCode tree output is invalid", nil)
	}
	split := bytes.Split(payload, []byte{0})
	entries := split
	if len(entries) > 0 && len(entries[len(entries)-1]) == 0 {
		entries = entries[:len(entries)-1]
	}
	if len(entries) > gitcodeMaxGitFiles {
		return 0, 0, gitcodeFetchError("GitCode tree contains too many files", nil)
	}
	seen := map[string]bool{}
	totalSize := 0
	for _, entry := range entries {
		parts := bytes.SplitN(entry, []byte{'\t'}, 2)
		if len(parts) != 2 {
			return 0, 0, gitcodeFetchError("GitCode tree output is invalid", nil)
		}
		fields := strings.Fields(string(parts[0]))
		if len(fields) != 4 {
			return 0, 0, gitcodeFetchError("GitCode tree output is invalid", nil)
		}
		mode := fields[0]
		kind := fields[1]
		objectID := fields[2]
		var size int
		if _, err := fmt.Sscanf(fields[3], "%d", &size); err != nil {
			return 0, 0, gitcodeFetchError("GitCode tree output is invalid", err)
		}
		path := string(parts[1])
		if (mode != "100644" && mode != "100755") || kind != "blob" || !gitcodeSHAPattern.MatchString(objectID) {
			return 0, 0, gitcodeFetchError("GitCode tree contains a link, submodule, or special file", nil)
		}
		if size < 0 {
			return 0, 0, gitcodeFetchError("GitCode tree output is invalid", nil)
		}
		if err := gitcodeValidateGitPath(path); err != nil {
			return 0, 0, err
		}
		duplicateKey := strings.ToLower(path)
		if seen[duplicateKey] {
			return 0, 0, gitcodeFetchError("GitCode tree contains duplicate paths", nil)
		}
		seen[duplicateKey] = true
		totalSize += size
		if totalSize > gitcodeMaxWorktreeBytes {
			return 0, 0, gitcodeFetchError("GitCode tree exceeds the size limit", nil)
		}
	}
	return len(entries), totalSize, nil
}

// gitcodeValidateWorktree 校验解出后的工作区（symlink/reparse/硬链接/特殊文件守卫）。
// Python: gitcode.py:267-309 _validate_worktree。
// 偏差（spec ⑦/⑧ 同款口径）：reparse point 检测在非 Windows 恒 false（Go 不暴露
// st_file_attributes）；硬链接经 st_nlink>1 判定（Go os.Stat 的 Nlink）。
func gitcodeValidateWorktree(candidate string) (int, int, error) {
	files := 0
	totalSize := 0
	seenFileIDs := map[[2]uint64]bool{}
	scanRoot := gitcodeExtendedPath(candidate)
	pending := []string{scanRoot}
	for len(pending) > 0 {
		directory := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		entries, err := os.ReadDir(directory)
		if err != nil {
			return 0, 0, gitcodeFetchError("GitCode worktree cannot be inspected", err)
		}
		for _, entry := range entries {
			full := filepath.Join(directory, entry.Name())
			if directory == scanRoot && entry.Name() == ".git" {
				continue
			}
			relative, err := filepath.Rel(scanRoot, full)
			if err != nil {
				return 0, 0, gitcodeFetchError("GitCode worktree cannot be inspected", err)
			}
			if err := gitcodeValidateGitPath(filepath.ToSlash(relative)); err != nil {
				return 0, 0, err
			}
			info, statErr := os.Lstat(full)
			if statErr != nil {
				return 0, 0, gitcodeFetchError("GitCode worktree cannot be inspected", statErr)
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return 0, 0, gitcodeFetchError("GitCode worktree contains a link or reparse point", nil)
			}
			if info.IsDir() {
				pending = append(pending, full)
				continue
			}
			if !info.Mode().IsRegular() {
				return 0, 0, gitcodeFetchError("GitCode worktree contains a special file", nil)
			}
			// 硬链接守卫（Python: gitcode.py:296-299）：
			// nlink>1 或（文件 ID 可用且重复出现）
			dev, ino, idAvailable := statDevIno(info)
			if statNlink(info) > 1 || (idAvailable && (dev != 0 || ino != 0) && seenFileIDs[[2]uint64{dev, ino}]) {
				return 0, 0, gitcodeFetchError("GitCode worktree contains a hardlink", nil)
			}
			if idAvailable {
				seenFileIDs[[2]uint64{dev, ino}] = true
			}
			files++
			totalSize += int(info.Size())
			if files > gitcodeMaxGitFiles {
				return 0, 0, gitcodeFetchError("GitCode worktree contains too many files", nil)
			}
			if totalSize > gitcodeMaxWorktreeBytes {
				return 0, 0, gitcodeFetchError("GitCode worktree exceeds the size limit", nil)
			}
		}
	}
	return files, totalSize, nil
}

// gitcodeWriteAskpass 写 askpass 包装并返回注入凭据的环境。
// Python: gitcode.py:311-358 _write_askpass。
// 偏差（spec §8）：Python 走 askpass.py + $PERSONAL_CONTEXT_GIT_PYTHON 解释器；
// Go 侧 wrapper 直接回显环境变量（语义等价：username 提示回 USERNAME，其余回 PASSWORD）。
func gitcodeWriteAskpass(root string, username string, pat string) ([]string, error) {
	if err := os.Mkdir(root, 0o700); err != nil {
		return nil, gitcodeFetchError("GitCode credentials path is not a directory", err)
	}
	_ = os.Chmod(root, 0o700)
	wrapperName := "askpass.sh"
	wrapperBody := "#!/bin/sh\n" +
		"prompt=$(printf '%s' \"$1\" | tr 'A-Z' 'a-z')\n" +
		"case \"$prompt\" in\n" +
		"  *username*) printf '%s\\n' \"$PERSONAL_CONTEXT_GIT_USERNAME\" ;;\n" +
		"  *) printf '%s\\n' \"$PERSONAL_CONTEXT_GIT_PASSWORD\" ;;\n" +
		"esac\n"
	wrapper := filepath.Join(root, wrapperName)
	if err := os.WriteFile(wrapper, []byte(wrapperBody), 0o700); err != nil {
		return nil, gitcodeFetchError("GitCode credentials path is not a directory", err)
	}
	if err := os.Chmod(wrapper, 0o700); err != nil {
		return nil, gitcodeFetchError("GitCode credentials path is not a directory", err)
	}
	environment := append(os.Environ(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS_REQUIRE=force",
		"GIT_LFS_SKIP_SMUDGE=1",
		"GIT_ASKPASS="+wrapper,
		"PERSONAL_CONTEXT_GIT_USERNAME="+username,
		"PERSONAL_CONTEXT_GIT_PASSWORD="+pat,
	)
	return environment, nil
}

// gitcodeGitCommand git 命令行（凭据/钩子/长路径三个 -c 前缀）。
// Python: gitcode.py:360-372 _git_command
func gitcodeGitCommand(hooks string, args ...string) []string {
	command := []string{
		"git",
		"-c", "credential.helper=",
		"-c", "core.hooksPath=" + hooks,
		"-c", "core.longpaths=true",
	}
	return append(command, args...)
}

// gitcodeReadSubprocessStream 有界读取子进程流。Python: gitcode.py:374-387
func gitcodeReadSubprocessStream(pipe io.ReadCloser) ([]byte, error) {
	if pipe == nil {
		return []byte{}, nil
	}
	chunks := make([][]byte, 0, 16)
	total := 0
	buf := make([]byte, gitcodeChunkSize)
	for {
		n, readErr := pipe.Read(buf)
		if n > 0 {
			total += n
			if total > gitcodeMaxGitOutputBytes {
				return nil, gitcodeFetchError("GitCode Git command output exceeds the size limit", nil)
			}
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			chunks = append(chunks, chunk)
		}
		if readErr == io.EOF || readErr == nil && n == 0 {
			return bytes.Join(chunks, nil), nil
		}
		if readErr != nil {
			return nil, readErr
		}
	}
}

// gitcodeRunGitCommand 运行 git 子命令（超时杀进程 + stderr URL 掩码）。
// Python: gitcode.py:389-439 _run_git_command
func gitcodeRunGitCommand(ctx context.Context, args []string, cwd string, env []string, timeout time.Duration) ([]byte, error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	command := exec.CommandContext(runCtx, args[0], args[1:]...)
	command.Dir = cwd
	command.Env = env
	stdin, err := command.StdinPipe()
	if err == nil {
		_ = stdin.Close() // stdin=DEVNULL 等价
	}
	stdoutPipe, err := command.StdoutPipe()
	if err != nil {
		return nil, gitcodeFetchError("GitCode Git command could not start", err)
	}
	stderrPipe, err := command.StderrPipe()
	if err != nil {
		return nil, gitcodeFetchError("GitCode Git command could not start", err)
	}
	if err := command.Start(); err != nil {
		return nil, gitcodeFetchError("GitCode Git command could not start", err)
	}
	type streamResult struct {
		data []byte
		err  error
	}
	stdoutCh := make(chan streamResult, 1)
	stderrCh := make(chan streamResult, 1)
	go func() {
		data, readErr := gitcodeReadSubprocessStream(stdoutPipe)
		stdoutCh <- streamResult{data, readErr}
	}()
	go func() {
		data, readErr := gitcodeReadSubprocessStream(stderrPipe)
		stderrCh <- streamResult{data, readErr}
	}()
	stdoutResult := <-stdoutCh
	stderrResult := <-stderrCh
	waitErr := command.Wait()
	if runCtx.Err() == context.DeadlineExceeded {
		_ = command.Process.Kill()
		_ = command.Wait()
		return nil, gitcodeFetchError("GitCode Git command timed out", nil)
	}
	if stdoutResult.err != nil || stderrResult.err != nil {
		return nil, gitcodeFetchError("GitCode Git command output exceeds the size limit", nil)
	}
	if waitErr != nil {
		detail := gitcodeURLRedactPattern.ReplaceAllString(string(stderrResult.data), "<redacted-url>")
		detail = strings.TrimSpace(detail)
		if len(detail) > 512 {
			detail = detail[:512]
		}
		suffix := ""
		if detail != "" {
			suffix = ": " + detail
		}
		exitCode := 1
		if exitErr, ok := waitErr.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		}
		return nil, gitcodeFetchError(fmt.Sprintf("GitCode Git command failed with exit code %d%s", exitCode, suffix), nil)
	}
	return stdoutResult.data, nil
}

// gitcodeRequestJSON 带固定重试预算的 REST JSON 读取。Python: gitcode.py:441-462
func gitcodeRequestJSON(ctx context.Context, requestURL string, pat string, params map[string]any, allowNotFound bool) (any, error) {
	result, err := RetryProviderRead(func() (any, error) {
		return gitcodeRequestJSONOnce(ctx, requestURL, pat, params, allowNotFound)
	}, RetryReadOptions{
		Provider:      "gitcode",
		OperationName: "rest_json",
		Classify:      gitcodeReadRetryReason,
	})
	if err != nil {
		return nil, gitcodeCoerceFetchError("GitCode request failed", err)
	}
	return result, nil
}

// gitcodeReadRetryReason 网络或载荷分类取其一。Python: gitcode.py:464-466
func gitcodeReadRetryReason(err error) string {
	if reason := ClassifyTransportError(err); reason != "" {
		return reason
	}
	return ClassifyPayloadError(err)
}

// gitcodeRequestJSONOnce 单次 REST JSON 请求。Python: gitcode.py:468-496
func gitcodeRequestJSONOnce(ctx context.Context, requestURL string, pat string, params map[string]any, allowNotFound bool) (any, error) {
	httpClient := &http.Client{Timeout: gitcodeRequestTimeoutSeconds * time.Second}
	requestParams := url.Values{}
	if params != nil {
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
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+pat)
	req.Header.Set("User-Agent", "jiuwen-personal-context")
	if len(requestParams) > 0 {
		req.URL.RawQuery = requestParams.Encode()
	}
	response, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode == 404 && allowNotFound {
		return nil, nil
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, &httpStatusError{status: response.StatusCode, err: fmt.Errorf("GitCode request returned an unsuccessful HTTP status %d", response.StatusCode)}
	}
	return gitcodeReadJSONResponse(response)
}

// gitcodeReadJSONResponse 有界 JSON 读取。Python: gitcode.py:498-528
func gitcodeReadJSONResponse(response *http.Response) (any, error) {
	if contentLength := response.Header.Get("Content-Length"); contentLength != "" {
		size, err := parsePositiveInt(contentLength)
		if err != nil {
			return nil, gitcodeFetchError("GitCode JSON response has an invalid size", err)
		}
		if size > gitcodeMaxJSONResponseBytes {
			return nil, gitcodeFetchError("GitCode JSON response exceeds the size limit", nil)
		}
	}
	chunks := make([][]byte, 0, 16)
	total := 0
	buf := make([]byte, gitcodeChunkSize)
	for {
		n, readErr := response.Body.Read(buf)
		if n > 0 {
			total += n
			if total > gitcodeMaxJSONResponseBytes {
				return nil, gitcodeFetchError("GitCode JSON response exceeds the size limit", nil)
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
		return nil, io.EOF
	}
	var value any
	if err := json.Unmarshal(payload, &value); err != nil {
		return nil, err
	}
	return value, nil
}

// gitcodeAsObject 响应必须是对象。Python: gitcode.py:530-534
func gitcodeAsObject(value any, name string) (map[string]any, error) {
	typed, ok := value.(map[string]any)
	if !ok {
		return nil, gitcodeFetchError(fmt.Sprintf("GitCode %s response is not an object", name), nil)
	}
	return typed, nil
}

// gitcodeAsList 响应必须是对象列表。Python: gitcode.py:536-540
func gitcodeAsList(value any, name string) ([]map[string]any, error) {
	typed, ok := value.([]any)
	if !ok {
		return nil, gitcodeFetchError(fmt.Sprintf("GitCode %s response is not a list", name), nil)
	}
	result := make([]map[string]any, 0, len(typed))
	for _, item := range typed {
		object, ok := item.(map[string]any)
		if !ok {
			return nil, gitcodeFetchError(fmt.Sprintf("GitCode %s response is not a list", name), nil)
		}
		result = append(result, object)
	}
	return result, nil
}

// gitcodeJSONBytes 紧凑 JSON 序列化（≤2MiB）。Python: gitcode.py:542-548
func gitcodeJSONBytes(value any) any {
	encoded, err := json.Marshal(value)
	if err != nil || len(encoded) > 2*1024*1024 {
		return nil
	}
	return encoded
}

// gitcodeSHA256 SHA-256 十六进制。Python: gitcode.py:550-552
func gitcodeSHA256(value any) string {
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

// gitcodeJSONDigest 载荷指纹。Python: gitcode.py:554-560
func gitcodeJSONDigest(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		encoded = []byte(fmt.Sprintf("%#v", value))
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// gitcodeValidateSelectionCursor 游标仅允许 _selection。Python: gitcode.py:562-567
func gitcodeValidateSelectionCursor(cursor map[string]any) error {
	if cursor == nil {
		return nil
	}
	for key := range cursor {
		if key != "_selection" {
			return gitcodeFetchError("GitCode cursor contains unsupported fields", nil)
		}
	}
	return nil
}

// gitcodeHeadSHA 提取 HEAD SHA（default_branch_sha/sha/id → commit 嵌套）。
// Python: gitcode.py:569-579
func gitcodeHeadSHA(value map[string]any) (string, bool) {
	direct := firstNonEmptyString(value["default_branch_sha"], value["sha"], value["id"])
	if direct != "" && gitcodeSHAPattern.MatchString(strings.TrimSpace(direct)) {
		return strings.TrimSpace(direct), true
	}
	if commit, ok := value["commit"].(map[string]any); ok {
		nested := firstNonEmptyString(commit["id"], commit["sha"])
		if nested != "" && gitcodeSHAPattern.MatchString(strings.TrimSpace(nested)) {
			return strings.TrimSpace(nested), true
		}
	}
	return "", false
}

// gitcodeHeadTime 提取 HEAD 时间。Python: gitcode.py:581-593
func gitcodeHeadTime(value map[string]any) (string, bool) {
	for _, key := range []string{"head_commit_time", "pushed_at", "committed_date", "created_at"} {
		if direct, ok := value[key].(string); ok && strings.TrimSpace(direct) != "" {
			return strings.TrimSpace(direct), true
		}
	}
	if commit, ok := value["commit"].(map[string]any); ok {
		for _, key := range []string{"committed_date", "created_at"} {
			if nested, ok := commit[key].(string); ok && strings.TrimSpace(nested) != "" {
				return strings.TrimSpace(nested), true
			}
		}
	}
	return "", false
}

// gitcodeResourceTime 资源时间提取。Python: gitcode.py:595-608
func gitcodeResourceTime(item map[string]any, isCommit bool) string {
	var keys []string
	if isCommit {
		keys = []string{"committed_date", "created_at", "authored_date"}
	} else {
		keys = []string{"updated_at", "created_at"}
	}
	for _, key := range keys {
		if value, ok := item[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	if isCommit {
		if nested, ok := item["commit"].(map[string]any); ok {
			for _, key := range []string{"committed_date", "created_at", "authored_date"} {
				if value, ok := nested[key].(string); ok && strings.TrimSpace(value) != "" {
					return strings.TrimSpace(value)
				}
			}
		}
	}
	return ""
}

// gitcodeReadmeText README base64 解码。Python: gitcode.py:610-620
func gitcodeReadmeText(readme map[string]any) (string, error) {
	content, ok := readme["content"].(string)
	if !ok {
		return "", gitcodeFetchError("GitCode README response has no content", nil)
	}
	if encoding, _ := readme["encoding"].(string); encoding == "base64" {
		decoded, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(content), ""))
		if err != nil {
			return "", gitcodeFetchError("GitCode README is not valid UTF-8 base64", err)
		}
		return string(decoded), nil
	}
	return content, nil
}

// gitcodeRewriteReadmeLinks README 相对链接对不可变 revision 绝对化。
// Python: gitcode.py:622-643 _rewrite_readme_links
func gitcodeRewriteReadmeLinks(markdown string, owner string, repo string, revision string) string {
	return gitcodeReadmeInlineLinkPattern.ReplaceAllStringFunc(markdown, func(match string) string {
		groups := gitcodeReadmeInlineLinkPattern.FindStringSubmatch(match)
		if groups == nil {
			return match
		}
		prefix, wrappedTarget, title, suffix := groups[1], groups[2], groups[3], groups[4]
		target := wrappedTarget
		if strings.HasPrefix(wrappedTarget, "<") {
			target = wrappedTarget[1 : len(wrappedTarget)-1]
		}
		if target == "" || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "?") ||
			gitcodeURISchemePattern.MatchString(target) {
			return match
		}
		isImage := strings.HasPrefix(prefix, "!")
		view := "blob"
		if isImage {
			view = "raw"
		}
		base := fmt.Sprintf("%s/%s/%s/%s/%s/README.md", gitcodeWebRoot, owner, repo, view, revision)
		if strings.HasPrefix(target, "/") && !strings.HasPrefix(target, "//") {
			target = strings.TrimLeft(target, "/")
			base = fmt.Sprintf("%s/%s/%s/%s/%s/", gitcodeWebRoot, owner, repo, view, revision)
		}
		joined := resolveRelativeURL(base, target)
		absolute := urlQuoteSafe(joined, ":/?#[]@!$&'()*+,;=%")
		return prefix + absolute + title + suffix
	})
}

// resolveRelativeURL 等价 urllib.parse.urljoin（本仓用到的相对形态子集）。
func resolveRelativeURL(base string, target string) string {
	baseURL, err := url.Parse(base)
	if err != nil {
		return target
	}
	relative, err := url.Parse(target)
	if err != nil {
		return target
	}
	return baseURL.ResolveReference(relative).String()
}

// urlQuoteSafe 等价 urllib.parse.quote(value, safe=...)：
// 保留字母数字与 _.-~，以及 safe 集合内字符；其余按 UTF-8 百分号编码。
func urlQuoteSafe(value string, safe string) string {
	alwaysSafe := "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_.-~"
	var builder strings.Builder
	for _, character := range value {
		char := string(character)
		if strings.ContainsRune(alwaysSafe, character) || strings.ContainsRune(safe, character) {
			builder.WriteString(char)
			continue
		}
		for _, b := range []byte(char) {
			fmt.Fprintf(&builder, "%%%02X", b)
		}
	}
	return builder.String()
}

// gitcodeResourceContent 资源正文提取。Python: gitcode.py:645-653
func gitcodeResourceContent(payload map[string]any, stableID string, isCommit bool) string {
	var content string
	if isCommit {
		if message, ok := payload["message"].(string); ok {
			content = message
		} else if nested, ok := payload["commit"].(map[string]any); ok {
			if message, ok := nested["message"].(string); ok {
				content = message
			}
		}
	} else if body, ok := payload["body"].(string); ok {
		content = body
	}
	if strings.TrimSpace(content) == "" {
		for _, key := range []string{"title", "id", "sha"} {
			if value, ok := payload[key].(string); ok && value != "" {
				content = value
				break
			}
		}
		if content == "" {
			content = stableID
		}
	}
	return content
}

// gitcodeCandidate 候选构造（时间缺失：非 all 模式跳过单条不炸全 run）。
// Python: gitcode.py:655-685 _candidate
func gitcodeCandidate(item *RawChangeItem, lane string, candidateTime string, timeRange map[string]any, runStartedAt time.Time, extra map[string]any) (map[string]any, error) {
	normalizedTime := candidateTime
	if candidateTime == "" {
		mode, _ := timeRange["mode"].(string)
		if mode != "all" {
			logger.Warn(logger.ComponentAgentCore).
				Str("lane", lane).Str("logical_id", item.LogicalID).
				Msg("GitCode candidate has no usable time; skipping it")
			return nil, nil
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

// gitcodeCommitIdentifier commit 标识（id/sha）。Python: gitcode.py:687-692
func gitcodeCommitIdentifier(payload map[string]any) string {
	value := firstNonEmptyString(payload["id"], payload["sha"])
	return strings.TrimSpace(value)
}

// gitcodeIsPullRequestIssue issue 形态的 PR 判定。Python: gitcode.py:694-699
func gitcodeIsPullRequestIssue(payload map[string]any) bool {
	if _, ok := payload["pull_request"]; ok {
		return true
	}
	kind, ok := payload["type"].(string)
	if !ok {
		return false
	}
	normalized := strings.ReplaceAll(kind, "_", " ")
	normalized = strings.ToLower(normalized)
	return normalized == "pull request" || normalized == "merge request"
}

// gitcodeSelectFairCandidates 单例 lane 保全 + 剩余配额按 lane 轮转均分。
// Python: gitcode.py:701-774 _select_fair_candidates
func gitcodeSelectFairCandidates(candidates []map[string]any, cursor map[string]any, limit int, includeFailed bool) ([]map[string]any, error) {
	pending, err := SelectLatestCandidates(candidates, cursor, maxInt(1, len(candidates)), includeFailed)
	if err != nil {
		return nil, err
	}
	if len(pending) <= limit {
		return pending, nil
	}

	type candidateKey struct {
		lane       string
		stableID   string
		revisionID string
	}
	keyOf := func(candidate map[string]any) candidateKey {
		return candidateKey{
			lane:       candidateString(candidate, "resource_lane"),
			stableID:   candidateString(candidate, "stable_id"),
			revisionID: candidateString(candidate, "revision_id"),
		}
	}
	selected := make([]map[string]any, 0, limit)
	for _, candidate := range pending {
		if candidateString(candidate, "resource_lane") == "readme" ||
			candidateString(candidate, "resource_lane") == "code" {
			if len(selected) < limit {
				selected = append(selected, candidate)
			}
		}
	}
	remaining := limit - len(selected)
	repeatableLanes := []string{"issue", "pull_request", "commit"}
	queues := map[string][]map[string]any{}
	for _, lane := range repeatableLanes {
		for _, candidate := range pending {
			if candidateString(candidate, "resource_lane") == lane {
				queues[lane] = append(queues[lane], candidate)
			}
		}
	}
	for remaining > 0 {
		anyRemaining := false
		for _, lane := range repeatableLanes {
			if remaining == 0 {
				break
			}
			if len(queues[lane]) > 0 {
				selected = append(selected, queues[lane][0])
				queues[lane] = queues[lane][1:]
				remaining--
				anyRemaining = true
			}
		}
		if !anyRemaining {
			break
		}
	}

	selectedKeys := map[candidateKey]bool{}
	for _, candidate := range selected {
		selectedKeys[keyOf(candidate)] = true
	}
	if remaining > 0 {
		for _, candidate := range pending {
			if !selectedKeys[keyOf(candidate)] {
				selected = append(selected, candidate)
				selectedKeys[keyOf(candidate)] = true
				remaining--
				if remaining == 0 {
					break
				}
			}
		}
	}
	order := map[candidateKey]int{}
	for index, candidate := range pending {
		order[keyOf(candidate)] = index
	}
	// 稳定排序恢复 pending 顺序（Python sort 按 order 键）
	for i := 1; i < len(selected); i++ {
		for j := i; j > 0 && order[keyOf(selected[j])] < order[keyOf(selected[j-1])]; j-- {
			selected[j], selected[j-1] = selected[j-1], selected[j]
		}
	}
	return selected, nil
}

// gitcodeValidatedFetchCandidate 候选项校验（code lane 附加校验）。
// Python: gitcode.py:776-798 _validated_fetch_candidate
func gitcodeValidatedFetchCandidate(candidate map[string]any) (*RawChangeItem, string, error) {
	for _, fieldName := range []string{"stable_id", "revision_id", "candidate_time", "resource_lane", "locator"} {
		value, ok := candidate[fieldName].(string)
		if !ok || strings.TrimSpace(value) == "" {
			return nil, "", gitcodeFetchError("GitCode candidate is invalid", nil)
		}
	}
	itemRef, _ := candidate["stable_id"].(string)
	if len(itemRef) > 256 {
		return nil, "", gitcodeFetchError("GitCode candidate stable ID is too long", nil)
	}
	item, ok := candidate["item"].(*RawChangeItem)
	if !ok {
		return nil, "", gitcodeFetchError("GitCode candidate item is invalid", nil)
	}
	if lane, _ := candidate["resource_lane"].(string); lane == "code" {
		owner := candidateString(candidate, "owner")
		repo := candidateString(candidate, "repo")
		branch := candidateString(candidate, "default_branch")
		headSHA := candidateString(candidate, "head_sha")
		materializedPath := candidateString(candidate, "materialized_source_path")
		stringsValid := strings.TrimSpace(owner) != "" && strings.TrimSpace(repo) != "" && strings.TrimSpace(branch) != ""
		shaValid := gitcodeSHAPattern.MatchString(headSHA)
		pathValid := filepath.IsAbs(materializedPath)
		if !stringsValid || !shaValid || !pathValid {
			return nil, "", gitcodeFetchError("GitCode code candidate is invalid", nil)
		}
	}
	return item, itemRef, nil
}

// maxInt 整数最大值助手。
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// candidateString 候选映射字符串读取。
func candidateString(candidate map[string]any, key string) string {
	value, _ := candidate[key].(string)
	return value
}
